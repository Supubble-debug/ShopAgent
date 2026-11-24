package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestReActCartAddSearchesNamedProductBeforeWrite(t *testing.T) {
	s := newReadToolSpy()
	s.products = []domain.ProductCard{{ProductID: "p_mac", SkuID: "sku_mac", Name: "MacBook Pro", Price: "8999.00"}}
	r := testWriteRuntime(s.writeToolSpy)
	r.replaceStoreForTest(s)
	steps := 0
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		steps++
		switch steps {
		case 1:
			return readModelResponse(`{"type":"tool_call","tool":"search_products","arguments":{"query":"MacBook Pro","rerank_model_enabled":false,"llm_filter_enabled":false}}`), nil
		case 2:
			if s.calls[toolAddCartItem] != 0 || !strings.Contains(readModelObservation(t, req), `"product_ids":["p_mac"]`) {
				t.Fatal(s.calls)
			}
			return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_mac","sku_id":"sku_mac","quantity":2}}`), nil
		default:
			return readModelResponse("<final>已将两件 MacBook Pro 加入购物车。</final>"), nil
		}
	})
	run := domain.AgentRun{AccountID: "acct_test", RunID: "run_test"}
	result, err := r.runReactAgent(t.Context(), run, runPlan{Route: "non_guide", Intent: "cart_service"}, "把 MacBook Pro 加两件进购物车", nil, func(domain.SSEEvent) error { return nil })
	if err != nil || steps != 3 || len(result.Observations) != 2 || !result.Observations[1].OK ||
		s.calls[toolSearchProducts] != 1 || s.calls[toolAddCartItem] != 1 || s.productID != "p_mac" || s.skuID != "sku_mac" || s.quantity != 2 {
		t.Fatal(result, s.calls, s.quantity, err)
	}
}

type cartHistorySpy struct {
	*writeToolSpy
	runs map[string]domain.AgentRun
}

func (s cartHistorySpy) GetAgentRun(_ context.Context, account, id string) (domain.AgentRun, bool) {
	run, ok := s.runs[id]
	return run, ok && run.AccountID == account
}

func TestReActCartAddRejectsIDsWithoutDisplayEvidence(t *testing.T) {
	run := domain.AgentRun{AccountID: "acct_test", SessionID: "session", RunID: "current", MessageID: "message", CreatedAt: time.Now()}
	now := run.CreatedAt.Add(-time.Minute)
	card := func(id string) domain.AgentBlock {
		return domain.AgentBlock{Type: "product_card", Product: &domain.ProductCard{ProductID: id, Name: id}}
	}
	prior := domain.AgentRun{AccountID: run.AccountID, SessionID: run.SessionID, RunID: "prior", MessageID: "prior-message", Status: domain.RunStatusCompleted,
		Blocks: []domain.AgentBlock{card("p_seen"), {Type: "product_refs", ProductIDs: []string{"p_ref"}}}}
	other := domain.AgentRun{AccountID: run.AccountID, SessionID: "other-session", RunID: "other", MessageID: "other-message", Status: domain.RunStatusCompleted,
		Blocks: []domain.AgentBlock{card("p_other")}}
	stale := domain.AgentRun{AccountID: run.AccountID, SessionID: run.SessionID, RunID: "stale", MessageID: "stale-message", Status: domain.RunStatusCompleted,
		Blocks: []domain.AgentBlock{card("p_stale")}}
	history := []domain.ConversationRecord{
		{RunID: stale.RunID, MessageID: stale.MessageID, CreatedAt: now.Add(-48 * time.Hour)},
		{RunID: other.RunID, MessageID: other.MessageID, CreatedAt: now},
		{RunID: prior.RunID, MessageID: prior.MessageID, CreatedAt: now, UserQuery: "推荐几款电脑", ProductIDs: []string{"p_seen", "p_ref"},
			ToolEvidence: []domain.ConversationToolEvidence{{Tool: toolSearchProducts, DroppedIDs: []string{"p_rejected"}}}},
	}
	const original = "把刚才那台加两件"
	query := "当前用户问题：\n" + original + "\n\n相关会话记忆：\n模型摘要提到 p_fabricated"
	for _, id := range []string{"p_fabricated", "p_ref", "p_rejected", "p_other", "p_stale"} {
		t.Run(id, func(t *testing.T) {
			s := newWriteToolSpy()
			r := testWriteRuntime(s)
			r.replaceStoreForTest(cartHistorySpy{s, map[string]domain.AgentRun{prior.RunID: prior, other.RunID: other, stale.RunID: stale}})
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: original}, history)
			steps := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				steps++
				if steps == 1 {
					var in struct{ Messages []ChatMessage }
					if err := json.NewDecoder(req.Body).Decode(&in); err != nil {
						t.Fatal(err)
					}
					content := in.Messages[len(in.Messages)-1].Content
					if !strings.Contains(content, `"position":1,"product_id":"p_seen"`) {
						t.Fatal(content)
					}
					return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":%q,"quantity":2}}`, id)), nil
				}
				if got := readModelObservation(t, req); !strings.Contains(got, "缺少可信加购来源") {
					t.Fatal(got)
				}
				return readModelResponse("<final>请确认要加购哪款商品。</final>"), nil
			})
			result, err := r.runReactAgent(ctx, run, runPlan{Route: "non_guide", Intent: "cart_service"}, query, nil, func(domain.SSEEvent) error { return nil })
			if err != nil || steps != 2 || len(result.Observations) != 1 || result.Observations[0].OK ||
				s.calls[toolAddCartItem] != 0 || len(s.operations) != 0 {
				t.Fatal(result, s.calls, s.operations, err)
			}
		})
	}
}

func TestReActCartAddRejectsInvalidQuantityAndMissingProductID(t *testing.T) {
	for _, tc := range []struct{ args, code, field string }{
		{`{"product_id":"p_test","quantity":0}`, "invalid_value", "quantity"},
		{`{"product_id":"p_test","quantity":-2}`, "invalid_value", "quantity"},
		{`{"quantity":2}`, "missing_field", "product_id"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			s := newWriteToolSpy()
			r := testWriteRuntime(s)
			steps := 0
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				steps++
				if steps == 1 {
					return readModelResponse(`{"type":"tool_call","tool":"add_cart_item","arguments":` + tc.args + `}`), nil
				}
				assertWriteErrorInJSON(t, readModelObservation(t, req), tc.code, tc.field)
				return readModelResponse("<final>请确认商品和新增数量。</final>"), nil
			})
			run := domain.AgentRun{AccountID: "acct_test", RunID: "run_test"}
			result, err := r.runReactAgent(t.Context(), run, runPlan{Route: "non_guide", Intent: "cart_service"}, "把 p_test 加两件", nil, func(domain.SSEEvent) error { return nil })
			if err != nil || len(result.Observations) != 1 || s.calls[toolAddCartItem] != 0 || len(s.operations) != 0 {
				t.Fatal(result, s.calls, s.operations, err)
			}
			assertWriteArgumentError(t, result.Observations[0], tc.code, tc.field)
		})
	}
}
