package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

const invalidMemoryQuotes = `{"has_relevant_memory":true,"memory_summary":"清单代号为“松果4729"，帐篷预算为1370元。","referenced_product_ids":["p_tent"],"used_record_ids":["first"]}`
const correctedMemoryQuotes = `{"has_relevant_memory":true,"memory_summary":"清单代号为“松果4729\"，帐篷预算为1370元。","referenced_product_ids":["p_tent"],"used_record_ids":["first"]}`

type memoryRepairStore struct {
	*generationBudgetStore
	records  []domain.ConversationRecord
	deadline time.Time
	stopped  bool
}

func (s *memoryRepairStore) ListRecentConversationRecords(_ context.Context, _, _ string, since time.Time, limit int) []domain.ConversationRecord {
	if limit != 5 || time.Since(since) < 23*time.Hour || time.Since(since) > 25*time.Hour {
		panic("memory window changed")
	}
	return s.records
}
func (s *memoryRepairStore) RunExecutionDeadline(context.Context, string, string) (time.Time, error) {
	return s.deadline, nil
}
func (s *memoryRepairStore) CheckRunExecution(context.Context, string, string) error {
	if s.stopped {
		return context.Canceled
	}
	return nil
}
func newMemoryRepairRuntime() (*Runtime, *memoryRepairStore) {
	s := &memoryRepairStore{generationBudgetStore: &generationBudgetStore{writeToolSpy: newWriteToolSpy()}, records: []domain.ConversationRecord{
		{RunID: "first", MessageID: "msg-first", UserQuery: "清单代号松果4729，帐篷预算1370元。原始尾部约束：不接受替代代号。", FinalAnswer: "已记下。", ProductIDs: []string{"p_tent"}, ToolEvidence: []domain.ConversationToolEvidence{{EventID: "tool-first", RunID: "first", Speaker: "tool", Historical: true}}},
		{RunID: "unrelated", MessageID: "msg-unrelated", UserQuery: "无关的最近一轮：三加四等于几？", FinalAnswer: "七。"},
	}}
	r := NewRuntime(s, configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "agent.followups_enabled", ConfigValue: "false"}}), slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfig{Models: ModelConfig{BaseURL: "http://model.invalid", APIKey: "synthetic-only", SmallModel: "local-model", LargeModel: "local-model", RequestTimeout: time.Second}})
	return r, s
}
func memoryHTTPResponse(content string) *http.Response {
	b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}}}})
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(b)))}
}
func TestMemoryJSONRepairFaults(t *testing.T) {
	for _, tc := range []struct {
		name, first, second string
		want                bool
		requests            int
	}{
		{"invalid_quotes", invalidMemoryQuotes, correctedMemoryQuotes, true, 2},
		{"valid_json", correctedMemoryQuotes, "", true, 1},
		{"valid_missing_sources", strings.ReplaceAll(correctedMemoryQuotes, `["first"]`, `[]`), "", false, 1},
		{"valid_unknown_record", strings.ReplaceAll(correctedMemoryQuotes, `"first"`, `"forged"`), "", false, 1},
		{"still_invalid", invalidMemoryQuotes, invalidMemoryQuotes, false, 2},
		{"unknown_record", invalidMemoryQuotes, strings.ReplaceAll(correctedMemoryQuotes, `"first"`, `"forged"`), false, 2},
		{"unknown_product", invalidMemoryQuotes, strings.ReplaceAll(correctedMemoryQuotes, `"p_tent"`, `"forged"`), false, 2},
		{"missing_sources", invalidMemoryQuotes, strings.ReplaceAll(correctedMemoryQuotes, `["first"]`, `[]`), false, 2},
		{"null", invalidMemoryQuotes, `null`, false, 2},
		{"canceled_before_repair", invalidMemoryQuotes, correctedMemoryQuotes, false, 1},
		{"run_canceled", invalidMemoryQuotes, correctedMemoryQuotes, false, 1},
		{"repair_canceled", invalidMemoryQuotes, correctedMemoryQuotes, false, 2},
		{"repair_timeout", invalidMemoryQuotes, correctedMemoryQuotes, false, 2},
		{"expired_run", invalidMemoryQuotes, correctedMemoryQuotes, false, 0},
		{"repair_budget_blocked", invalidMemoryQuotes, correctedMemoryQuotes, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := newMemoryRepairRuntime()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.name == "repair_timeout" {
				s.deadline = time.Now().Add(180 * time.Millisecond)
			}
			if tc.name == "expired_run" {
				s.deadline = time.Now().Add(-time.Millisecond)
			}
			if tc.name == "repair_budget_blocked" {
				cfg := r.llm.Config()
				cfg.BudgetPolicy = policyJSON(syntheticPolicy("http://model.invalid", "enforce"))
				cfg.TokenCounter = func(string, string, bool) modelbudget.Counter { return memoryRepairCounter{} }
				r.baseConfig.Models = cfg
				r.llm.UpdateConfig(cfg)
			}
			calls := 0
			var firstDeadline time.Time
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				var body struct {
					Messages []ChatMessage `json:"messages"`
					Format   any           `json:"response_format"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				if body.Format != nil {
					t.Fatal("unverified API parameter")
				}
				deadline, _ := req.Context().Deadline()
				if calls == 1 {
					firstDeadline = deadline
					if tc.name == "canceled_before_repair" {
						cancel()
					}
					if tc.name == "run_canceled" {
						s.stopped = true
					}
					return memoryHTTPResponse(tc.first), nil
				}
				if calls > 2 {
					t.Fatal("unbounded retry")
				}
				if deadline.After(firstDeadline) {
					t.Fatal("repair reset original deadline")
				}
				if len(body.Messages) != 2 || body.Messages[1].Content != tc.first || !strings.Contains(body.Messages[0].Content, "不得改写事实") {
					t.Fatal("repair did not preserve original response/instructions")
				}
				if tc.name == "repair_canceled" {
					cancel()
					return nil, ctx.Err()
				}
				if tc.name == "repair_timeout" {
					<-req.Context().Done()
					return nil, req.Context().Err()
				}
				return memoryHTTPResponse(tc.second), nil
			})
			start := time.Now()
			m := r.buildConversationMemory(ctx, domain.AgentRun{RunID: "current", AccountID: "a", SessionID: "s"}, "刚才提到的第一条消息说了什么？")

			if calls != tc.requests || m.HasRelevantMemory != tc.want {
				t.Fatalf("calls=%d memory=%+v", calls, m)
			}
			q := r.formatQueryWithMemory("回忆第一条消息", m)
			if tc.want {
				if len(m.UsedRecordIDs) != 1 || m.UsedRecordIDs[0] != "first" || !strings.Contains(q, s.records[0].UserQuery) || strings.Contains(q, s.records[1].UserQuery) {
					t.Fatal(q)
				}
			} else if q != "回忆第一条消息" || len(m.UsedRecordIDs) != 0 || m.MemorySummary != "" {
				t.Fatal("injected failed selection", q)
			}
			if tc.name == "repair_timeout" && time.Since(start) > 600*time.Millisecond {
				t.Fatal("remaining run time ignored")
			}
			repairs, failures, budgets := 0, 0, 0
			for _, tr := range s.traces {
				if tr.Stage == "memory.retrieval.json_repair" {
					repairs++
				}
				if tr.EventType == "selection_fallback" {
					failures++
				}
				if tr.Stage == "model.budget" {
					budgets++
				}
			}
			if repairs > 1 || (!tc.want && failures != 1) || budgets < calls {
				t.Fatalf("trace mismatch repair=%d fallback=%d budget=%d", repairs, failures, budgets)
			}
		})
	}
}

type memoryRepairCounter struct{}

func (memoryRepairCounter) Count(payload []byte) (modelbudget.Count, error) {
	n := 10
	if strings.Contains(string(payload), "JSON 语法纠正器") {
		n = 1000000
	}
	return modelbudget.Count{Tokens: n, Method: "synthetic", Version: "1", Source: "memory_repair_test"}, nil
}

func TestMemoryJSONRepairRuntimeAnswerReceivesOriginal(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprint(invalid), func(t *testing.T) {
			r, s := newMemoryRepairRuntime()
			memoryCalls, answerCalls := 0, 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				var body struct {
					Messages []ChatMessage `json:"messages"`
					Stream   bool          `json:"stream"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				system := body.Messages[0].Content
				if strings.Contains(system, "短期会话记忆检索器") || strings.Contains(system, "JSON 语法纠正器") {
					memoryCalls++
					if invalid && memoryCalls == 1 {
						return memoryHTTPResponse(invalidMemoryQuotes), nil
					}
					return memoryHTTPResponse(correctedMemoryQuotes), nil
				}
				if body.Stream {
					answerCalls++
					text := body.Messages[1].Content
					for _, want := range []string{s.records[0].UserQuery, "source_message_id=msg-first", "source_run_id=first", `"speaker":"user"`, `"speaker":"assistant"`, "tool-first"} {
						if !strings.Contains(text, want) {
							t.Fatalf("answer model missing %q: %s", want, text)
						}
					}
					if strings.Contains(text, s.records[1].UserQuery) || strings.Contains(text, "清单代号为") {
						t.Fatal("summary/unselected source reached answer model", text)
					}
					return readModelResponse("<final>清单代号松果4729，帐篷预算1370元。</final>"), nil
				}
				if strings.Contains(body.Messages[len(body.Messages)-1].Content, "reasoning、route") {
					return memoryHTTPResponse(`{"route":"non_guide"}`), nil
				}
				return memoryHTTPResponse(`{"intent":"general_chat","summary":"正在回忆首条内容"}`), nil
			})
			var answer strings.Builder
			if err := r.Stream(context.Background(), domain.AgentRun{RunID: "current", AccountID: "a", SessionID: "s"}, domain.UserMessage{MessageID: "new", Content: "回忆第一条消息的代号和帐篷预算"}, func(e domain.SSEEvent) error {
				if e.Type == "text_delta" {
					answer.WriteString(e.Delta)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			if invalid {
				wantCalls = 2
			}
			if memoryCalls != wantCalls || answerCalls != 1 || !strings.Contains(answer.String(), "1370") {
				t.Fatal(memoryCalls, answerCalls, answer.String())
			}
		})
	}
}

func TestMemoryJSONRepairStructuredOutputCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint, model string
		thinking, wantFormat  bool
	}{
		{"verified_dashscope_non_thinking", defaultDashScopeBaseURL, "qwen3.5-flash", false, true},
		{"unknown_endpoint", "http://model.invalid", "qwen3.5-flash", false, false},
		{"unknown_model", defaultDashScopeBaseURL, "unverified-model", false, false},
		{"thinking_mode", defaultDashScopeBaseURL, "qwen3.5-flash", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, s := newMemoryRepairRuntime()
			r.baseConfig.Models.BaseURL = tc.endpoint
			r.baseConfig.Models.SmallModel = tc.model
			r.baseConfig.Models.EnableThinking = tc.thinking
			calls := 0
			hashes := []string{}
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				calls++
				payload, err := io.ReadAll(req.Body)
				if err != nil {
					t.Fatal(err)
				}
				hashes = append(hashes, modelbudget.Hash(string(payload)))
				var body map[string]json.RawMessage
				if err := json.Unmarshal(payload, &body); err != nil {
					t.Fatal(err)
				}
				if calls == 1 {
					if body["response_format"] != nil {
						t.Fatal("normal request changed")
					}
					return memoryHTTPResponse(invalidMemoryQuotes), nil
				}
				if calls != 2 {
					t.Fatal("more than one correction")
				}
				if tc.wantFormat {
					if string(body["response_format"]) != `{"type":"json_object"}` {
						t.Fatal("verified correction missing JSON Object format")
					}
				} else if body["response_format"] != nil {
					t.Fatal("unverified interface received new parameter")
				}
				return memoryHTTPResponse(correctedMemoryQuotes), nil
			})
			m := r.buildConversationMemory(context.Background(), domain.AgentRun{RunID: "current", AccountID: "a", SessionID: "s"}, "回忆第一条消息")
			if calls != 2 || !m.HasRelevantMemory || len(m.UsedRecordIDs) != 1 || m.UsedRecordIDs[0] != "first" {
				t.Fatal(calls, m)
			}
			budgets := 0
			for _, tr := range s.traces {
				if tr.Stage == "model.budget" {
					var d struct {
						Budget modelbudget.Report `json:"budget"`
					}
					if err := json.Unmarshal([]byte(tr.MetadataJSON), &d); err != nil {
						t.Fatal(err)
					}
					if budgets >= len(hashes) || d.Budget.RequestHash != hashes[budgets] {
						t.Fatal("budget omitted final response_format payload")
					}
					budgets++
				}
			}
			if budgets != 2 {
				t.Fatal("missing existing model budget traces", budgets)
			}
		})
	}
}
