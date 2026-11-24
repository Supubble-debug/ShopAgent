package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

const unsafePreferenceAnswer = "已永久排除所有Air商品"

type preferenceChannelStore struct {
	*preferenceStreamStore
	canceled atomic.Bool
}

func (s *preferenceChannelStore) IsRunCanceled(context.Context, string) bool {
	return s.canceled.Load()
}

type preferenceChannelLog struct {
	mu     sync.Mutex
	events []domain.SSEEvent
}

func (l *preferenceChannelLog) add(e domain.SSEEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, e)
}
func (l *preferenceChannelLog) snapshot() []domain.SSEEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]domain.SSEEvent{}, l.events...)
}
func preferenceEventChannels(events []domain.SSEEvent) (text, content, block string) {
	for _, e := range events {
		switch e.Type {
		case "text_delta":
			text += e.Delta
		case "content_delta":
			if e.Part != nil && e.Part.Type == "text" {
				content += e.Part.Content
			}
		case "block_delta":
			if e.Block != nil && e.Block.Type == "text" {
				block += e.Block.Content
			}
		}
	}
	return
}
func preferenceWireDelta(value string) string {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": value}}}})
	return "data: " + string(b) + "\n\n"
}

// Reading the suffix proves the first SSE frame has already passed the model
// decoder/callback. This checks real streaming without a sleep-based assertion.
type preferenceBarrierReader struct {
	first            *strings.Reader
	rest             *strings.Reader
	reached, release chan struct{}
	once             sync.Once
}

func (b *preferenceBarrierReader) Read(p []byte) (int, error) {
	if b.first.Len() > 0 {
		return b.first.Read(p)
	}
	b.once.Do(func() { close(b.reached) })
	<-b.release
	return b.rest.Read(p)
}

func TestProductPreferenceRuntimeAllAnswerChannels(t *testing.T) {
	for _, mode := range []string{"verified_with_cards", "historical_exclusion", "premature_final", "json_final", "partial", "generation_error", "canceled", "delivery_error", "delivery_partial", "ordinary_stream"} {
		t.Run(mode, func(t *testing.T) {
			query := "air就算了"
			if mode == "ordinary_stream" || mode == "historical_exclusion" {
				query = "推荐苹果笔记本"
			}
			r, spy, run, sourceCtx := preferenceFixture(t, query)
			spy.recallSet = true
			spy.recall = append([]domain.ProductCard{}, spy.products[:3]...)
			scope := sourceCtx.Value(productUserKey{}).(productUserScope)
			s := &preferenceChannelStore{preferenceStreamStore: &preferenceStreamStore{preferenceTestStore: spy, history: scope.Sources.History}}
			r.replaceStoreForTest(s)
			if mode == "historical_exclusion" {
				s.history = append(s.history,
					domain.ConversationRecord{RunID: "reject", MessageID: "reject", UserQuery: "不要苹果"},
					domain.ConversationRecord{RunID: "details", MessageID: "details", UserQuery: "希望适合办公"},
					domain.ConversationRecord{RunID: "size", MessageID: "size", UserQuery: "希望轻便"},
				)
			}
			for role, model := range map[string]string{modelRoleMemoryRetrieval: "memory", modelRolePlannerRoute: "route", modelRolePlannerGuideIntent: "intent", modelRoleNeedSummary: "need", modelRoleReactGuide: "answer"} {
				r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: "ai.model." + role, ConfigValue: model})
			}
			r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: "agent.followups_enabled", ConfigValue: "false"})
			reached, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			defer unblock()
			answerCalls := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var in struct {
					Model    string        `json:"model"`
					Messages []ChatMessage `json:"messages"`
				}
				if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
					return nil, err
				}
				switch in.Model {
				case "memory":
					return memoryHTTPResponse(`{"has_relevant_memory":true,"used_record_ids":["recommendation"],"referenced_product_ids":[]}`), nil
				case "route":
					return memoryHTTPResponse(`{"route":"guide"}`), nil
				case "intent":
					return memoryHTTPResponse(`{"intent":"category_shop_brand","level":"P4A"}`), nil
				case "need":
					return memoryHTTPResponse("正在核对选购条件。"), nil
				case "answer":
					answerCalls++
					if mode != "ordinary_stream" && mode != "premature_final" && mode != "json_final" && answerCalls == 1 {
						if mode == "historical_exclusion" {
							if !strings.Contains(in.Messages[1].Content, "不要苹果") {
								t.Error("original user preference missing from ReAct input")
							}
							return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"苹果笔记本电脑","negative":{"brands":["苹果"]},"llm_filter_enabled":false,"rerank_model_enabled":false}}`), nil
						}
						return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"苹果笔记本电脑","negative":{"terms":["Air"]},"llm_filter_enabled":false,"rerank_model_enabled":false}}`), nil
					}
					first := "<final>" + unsafePreferenceAnswer
					suffix := preferenceWireDelta("。</final>") + "data: [DONE]\n\n"
					if mode == "historical_exclusion" {
						first = "<final>本次没搜到符合偏好的笔记本，可以看看其他品牌<item>p_air</item>"
					}
					if mode == "verified_with_cards" {
						first += `<item>p_pro14</item><navigation_action>{"title":"测试非正文结构块","action":{"page":"products"}}</navigation_action><item>p_pro16</item>` + strings.Repeat("原始待核验文字。", 4)
					}
					if mode == "ordinary_stream" {
						first = "<final>普通回答的第一段已经开始传送，"
						suffix = preferenceWireDelta("普通回答第二段正常结束。</final>") + "data: [DONE]\n\n"
					}
					if mode == "json_final" {
						first = `{"type":"final","text":"` + unsafePreferenceAnswer + `"}`
						suffix = "data: [DONE]\n\n"
					}
					if mode == "partial" || mode == "canceled" {
						suffix = ""
					}
					if mode == "generation_error" {
						suffix = "data: {\"error\":{\"message\":\"synthetic generation failure\"}}\n\n"
					}
					body := &preferenceBarrierReader{first: strings.NewReader(preferenceWireDelta(first)), rest: strings.NewReader(suffix), reached: reached, release: release}
					return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(body)}, nil
				}
				return nil, fmt.Errorf("unexpected model %s", in.Model)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			log := &preferenceChannelLog{}
			deliveredContent := 0
			done := make(chan error, 1)
			go func() {
				done <- r.Stream(ctx, run, domain.UserMessage{MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, Content: query}, func(e domain.SSEEvent) error {
					if e.Type == "content_delta" && e.Part != nil && e.Part.Type == "text" {
						deliveredContent++
						if mode == "delivery_error" || mode == "delivery_partial" && deliveredContent == 2 {
							return fmt.Errorf("synthetic client write failure")
						}
					}
					log.add(e)
					return nil
				})
			}()
			if mode == "delivery_error" {
				if err := <-done; err == nil {
					t.Fatal("expected delivery error")
				}
				return
			}
			select {
			case <-reached:
			case err := <-done:
				t.Fatalf("runtime ended before stream barrier: %v", err)
			case <-ctx.Done():
				t.Fatal("model frame was not consumed")
			}
			before := log.snapshot()
			text, content, _ := preferenceEventChannels(before)
			if mode != "json_final" && mode != "delivery_error" {
				if text == "" || content != text {
					t.Fatalf("ordinary streaming delayed or channel mismatch: %q / %q", text, content)
				}
			} else if text != "" || content != "" {
				t.Fatalf("body arrived before JSON parsing or after delivery failed: %q / %q", text, content)
			}
			progress := false
			for _, e := range before {
				if e.Type == "status" || e.Type == "thinking_delta" {
					progress = true
				}
			}
			if !progress {
				t.Fatal("progress was blocked along with the answer")
			}
			if mode == "canceled" {
				s.canceled.Store(true)
				cancel()
			}
			unblock()
			var streamErr error
			select {
			case streamErr = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("runtime did not terminate")
			}
			events := log.snapshot()
			text, content, block := preferenceEventChannels(events)
			end := events[len(events)-1]
			if end.Type != "message_end" {
				t.Fatal("missing terminal event", end)
			}
			failed := mode == "partial" || mode == "generation_error" || mode == "canceled" || mode == "delivery_error" || mode == "delivery_partial"
			if failed {
				if streamErr == nil || end.RunStatus == domain.RunStatusCompleted || end.Generation.GenerationStatus == "success" || end.Generation.ProtocolComplete {
					t.Fatalf("failed stream reported success: err=%v end=%+v", streamErr, end)
				}
				if text != content || !strings.HasPrefix(end.Text, text) {
					t.Fatalf("inconsistent partial delivery: %q / %q / %q", text, content, end.Text)
				}
			} else {
				if streamErr != nil || text == "" || text != content || text != end.Text || end.RunStatus != domain.RunStatusCompleted {
					t.Fatalf("answer formats are not the verified final: err=%v text=%q content=%q end=%+v", streamErr, text, content, end)
				}
			}
			if mode == "verified_with_cards" {
				kinds := []string{}
				for _, e := range events {
					if e.Type == "content_delta" && e.Part != nil && e.Part.Type != "text" {
						kinds = append(kinds, e.Part.Type+":"+e.Part.Product.ProductID)
					}
					if e.Type == "block_delta" && e.Block != nil {
						kinds = append(kinds, e.Block.Type)
					}
				}
				if !reflect.DeepEqual(kinds, []string{"product_card:p_pro14", "navigation_action", "product_card:p_pro16"}) {
					t.Fatal("non-text event order/count changed", kinds)
				}
				if !strings.Contains(text, unsafePreferenceAnswer) || !strings.Contains(text, "Apple MacBook Air 13，标价 ¥8499（商品词“Air”）") {
					t.Fatal(text)
				}
			}
			if mode == "historical_exclusion" {
				const modelText = "本次没搜到符合偏好的笔记本，可以看看其他品牌。"
				if !strings.HasPrefix(text, modelText+"\n\n") || strings.Count(text, "Apple MacBook Air 13，标价 ¥8499（品牌“苹果”）") != 1 {
					t.Fatal(text)
				}
				for _, e := range events {
					if e.Part != nil && e.Part.Type == "product_card" {
						t.Fatal("historically excluded card was emitted", e.Part)
					}
				}
			}
			if !failed && mode != "ordinary_stream" && mode != "historical_exclusion" {
				rawFound := false
				for _, tr := range s.traces {
					if strings.HasPrefix(tr.Stage, "react.") && strings.Contains(tr.MetadataJSON, unsafePreferenceAnswer) {
						rawFound = true
					}
				}
				if !rawFound {
					t.Fatal("raw model output was removed from admin debug traces")
				}
			}
			if directory := os.Getenv("PREFERENCE_EVENT_REPORT_DIR"); directory != "" {
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
				data, _ := json.MarshalIndent(map[string]any{"kind": "complete_Runtime_Stream_offline", "scenario": mode, "before_model_completion": before, "events": events, "text_delta": text, "content_delta_text": content, "block_delta_text": block, "message_end": end, "stream_error": streamErr != nil, "admin_trace": s.traces}, "", "  ")
				if err := os.WriteFile(filepath.Join(directory, mode+".json"), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
