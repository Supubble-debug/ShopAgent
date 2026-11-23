package agent

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func productProjectionResponse(text string) *http.Response {
	body, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": text}}}})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body)))}
}

func TestProductRequirementPriceBoundaries(t *testing.T) {
	for _, tt := range []struct {
		text     string
		min, max int64
		hard     bool
	}{
		{"预算500元以内", 0, 50000, true},
		{"推荐 6000 元以内的手机", 0, 600000, true},
		{"推荐300到500元的鞋", 30000, 50000, true},
		{"预算1000元以内，衣服+裤子+鞋子", 0, 0, false},
		{"预算改成800元以内，颜色改成白色", 0, 80000, true},
		{"单价300到500元", 30000, 50000, true},
		{"价格不低于500元", 50000, 0, true},
		{"预算低于500元", 0, 49999, true},
		{"预算五百元以内", 0, 50000, true},
		{"预算一千五百元以内", 0, 150000, true},
		{"预算500.01元以内", 0, 50001, true},
		{"预算500元以内，最好400元左右", 0, 50000, true},
		{"预算500左右，合适可以贵一点", 0, 0, false},
		{"预算500元以内，贵点也行", 0, 0, false},
		{"预算不限", 0, 0, false},
		{"如果预算500以内就买", 0, 0, false},
		{"整套总预算500以内", 0, 0, false},
		{"优惠后价格500元以内", 0, 0, false},
		{"重量500克以下，步行10000步", 0, 0, false},
		{"预算一千五以内", 0, 0, false},
	} {
		t.Run(tt.text, func(t *testing.T) {
			b := productBudgetFromText(tt.text, "m")
			if !tt.hard {
				if b != nil {
					t.Fatalf("unexpected hard price: %+v", b)
				}
				return
			}
			if b == nil || b.MessageID != "m" || b.MaxCents != nil && *b.MaxCents != tt.max || b.MinCents != nil && *b.MinCents != tt.min || tt.max > 0 && b.MaxCents == nil || tt.min > 0 && b.MinCents == nil {
				t.Fatalf("budget=%+v", b)
			}
		})
	}
}

func TestProductRequirementEffectiveHistoryAndStaleArguments(t *testing.T) {
	r, s, run, requests := rerankInputFixture(t)
	s.products = []domain.ProductCard{{ProductID: "p_ok", Name: "白色运动鞋", Price: "799.99"}, {ProductID: "p_high", Name: "白色运动鞋", Price: "800.01"}, {ProductID: "p_unknown", Name: "白色运动鞋", Price: "unknown"}}
	history := []domain.ConversationRecord{
		{MessageID: "shoe", UserQuery: "夏天通勤的运动鞋，每天走路一万步，预算500以内，黑色。"},
		{MessageID: "phone", UserQuery: "买手机，预算2000以内。"},
	}
	current := "鞋的预算改成800以内，颜色改成白色。"
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: current}, history)
	originalTransport := r.llm.http.Transport
	selectionCalls := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/text-rerank") {
			return originalTransport.RoundTrip(req)
		}
		selectionCalls++
		var body struct {
			Messages []ChatMessage `json:"messages"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		if strings.Contains(body.Messages[1].Content, "助手伪造") {
			t.Fatal("assistant text used as user evidence")
		}
		return productProjectionResponse(`{"status":"resolved","task_anchor_message_id":"shoe","facts":[{"source_message_id":"shoe","field":"scenario","quote":"夏天通勤"},{"source_message_id":"shoe","field":"scenario","quote":"每天走路一万步"},{"source_message_id":"shoe","field":"budget","quote":"预算500以内"},{"source_message_id":"shoe","field":"color","quote":"黑色"},{"source_message_id":"message","field":"budget","quote":"预算改成800以内"},{"source_message_id":"message","field":"color","quote":"颜色改成白色"}]}`), nil
	})
	for i := 0; i < 2; i++ {
		obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","constraints":{"terms":["黑色","500以内","白色"]},"llm_filter_enabled":false}`)
		if !obs.OK || len(obs.ProductIDs) != 1 || obs.ProductIDs[0] != "p_ok" {
			t.Fatal(observationForModel(obs))
		}
	}
	if selectionCalls != 1 || len(*requests) != 2 {
		t.Fatal(selectionCalls, len(*requests))
	}
	for _, req := range *requests {
		q := req.Input.Query
		if !strings.Contains(q, "夏天通勤") || !strings.Contains(q, "一万步") || strings.Contains(q, "500") || strings.Contains(q, "黑色") || strings.Contains(q, "2000") {
			t.Fatal(q)
		}
		if len(req.Input.Documents) != 1 || !strings.Contains(req.Input.Documents[0], "799.99") {
			t.Fatal(req.Input.Documents)
		}
	}
}

func TestProductRequirementInvalidHistoryKeepsRecall(t *testing.T) {
	r, spy, run, requests := rerankInputFixture(t)
	spy.products = []domain.ProductCard{{ProductID: "shoe", Name: "运动鞋", Price: "650"}}
	original := r.llm.http.Transport
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/text-rerank") {
			return original.RoundTrip(req)
		}
		return productProjectionResponse(`{"status":"resolved","task_anchor_message_id":"old","facts":[{"source_message_id":"old","field":"budget","quote":"预算2000以内"}]}`), nil
	})
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "换一款，其他要求不变。"}, []domain.ConversationRecord{{MessageID: "old", UserQuery: "找鞋，预算500以内"}})
	obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
	if obs.Result["clarification_required"] == true || !containsString(obs.ProductIDs, "shoe") || len(*requests) != 1 || obs.Result["hard_constraints"] != nil {
		t.Fatal(observationForModel(obs))
	}
}

func TestProductRequirementOtherTaskCurrentBudgetCannotOverride(t *testing.T) {
	sources := domain.ProductUserSources{Current: domain.UserMessage{MessageID: "current", Content: "鞋继续按之前的要求找；另外手机预算2000元以内。"}, History: []domain.ConversationRecord{{MessageID: "shoe", UserQuery: "买运动鞋，预算500元以内，夏天通勤。"}}}
	resolved := productRequirementResolution{Status: "resolved", Anchor: "shoe", Facts: []productRequirementFact{{MessageID: "shoe", Field: "category", Quote: "运动鞋"}, {MessageID: "shoe", Field: "budget", Quote: "预算500元以内"}, {MessageID: "shoe", Field: "scenario", Quote: "夏天通勤"}}}
	if err := validateProductRequirements(&resolved, sources); err != nil || resolved.Budget == nil || resolved.Budget.MaxCents == nil || *resolved.Budget.MaxCents != 50000 {
		t.Fatal(err, resolved)
	}
}

func TestProductRequirementCurrentCorrectionRemovesEarlierSameMessageValue(t *testing.T) {
	text := "以前偏好黑色，颜色改成白色。"
	sources := domain.ProductUserSources{Current: domain.UserMessage{MessageID: "current", Content: text}}
	resolved := productRequirementResolution{Status: "resolved", Anchor: "current", Facts: []productRequirementFact{{MessageID: "current", Field: "color", Quote: "以前偏好黑色"}, {MessageID: "current", Field: "color", Quote: "颜色改成白色"}}}
	if err := validateProductRequirements(&resolved, sources); err != nil {
		t.Fatal(err)
	}
	clean, removed := resolved.groundConstraints(text, productSearchArguments{Terms: []string{"黑色", "白色"}})
	if len(clean.Terms) != 1 || clean.Terms[0] != "白色" || !containsString(removed, "黑色") {
		t.Fatal(clean, removed)
	}
}

func TestProductRequirementHardPriceAcrossFallbackModes(t *testing.T) {
	for _, mode := range []string{"model", "disabled", "failure", "no_match"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, requests := rerankInputFixture(t)
			s.products = []domain.ProductCard{{ProductID: "p_boundary", Name: "运动鞋", Price: "500.00"}, {ProductID: "p_high", Name: "运动鞋", Price: "500.01"}, {ProductID: "p_missing", Name: "运动鞋", Price: ""}}
			raw := `{"query":"运动鞋","llm_filter_enabled":false}`
			if mode == "disabled" {
				raw = `{"query":"运动鞋","llm_filter_enabled":false,"rerank_model_enabled":false}`
			}
			if mode == "failure" {
				r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("synthetic"))}, nil
				})
			}
			if mode == "no_match" {
				s.products = s.products[1:]
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "推荐运动鞋，预算500元以内"}, nil)
			obs := rerankSearch(r, ctx, run, raw)
			if !obs.OK {
				t.Fatal(observationForModel(obs))
			}
			if mode == "no_match" {
				if len(obs.ProductIDs) != 0 || len(*requests) != 0 || obs.Result["result_kind"] != "hard_constraints_no_match" {
					t.Fatal(observationForModel(obs))
				}
			} else if len(obs.ProductIDs) != 1 || obs.ProductIDs[0] != "p_boundary" {
				t.Fatal(observationForModel(obs))
			}
			if mode == "model" && (len(*requests) != 1 || len((*requests)[0].Input.Documents) != 1) {
				t.Fatal(requests)
			}
		})
	}
}
