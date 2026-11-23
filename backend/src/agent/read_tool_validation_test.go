package agent

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

type readToolSpy struct {
	*writeToolSpy
	plans        []rag.RetrievalPlan
	searchQuery  string
	imageLimit   int
	fileID       string
	orders       []domain.Order
	coupons      []domain.UserCoupon
	products     []domain.ProductCard
	storedFileOK bool
}

func newReadToolSpy() *readToolSpy { return &readToolSpy{writeToolSpy: newWriteToolSpy()} }
func (s *readToolSpy) SearchProductsLimit(_ context.Context, query string, _ int) []domain.ProductCard {
	s.calls[toolSearchProducts]++
	s.searchQuery = query
	return s.products
}
func (s *readToolSpy) SearchKnowledgeByPlan(_ context.Context, plan rag.RetrievalPlan) (domain.RetrievalResult, error) {
	s.calls[toolSearchKnowledge]++
	s.plans = append(s.plans, plan)
	return domain.RetrievalResult{ExecutionStatus: "ok", EvidenceStatus: "no_match"}, nil
}
func (s *readToolSpy) SearchProductsByImageVector(_ context.Context, _ []float32, limit int) ([]domain.ProductCard, error) {
	s.calls[toolSearchImage]++
	s.imageLimit = limit
	return []domain.ProductCard{}, nil
}
func (s *readToolSpy) GetStoredFile(_ context.Context, id string) (domain.StoredFile, bool) {
	s.calls["GetStoredFile"]++
	s.fileID = id
	return domain.StoredFile{ObjectKey: "stored/" + id}, s.storedFileOK
}
func (s *readToolSpy) ListUserOrders(context.Context, string) []domain.Order {
	s.calls[toolListOrders]++
	return s.orders
}
func (s *readToolSpy) GetOrder(context.Context, string, string) (domain.Order, bool) {
	s.calls[toolGetOrder]++
	return domain.Order{OrderID: "ord_test"}, true
}
func (s *readToolSpy) PreviewCartDiscount(context.Context, string) domain.DiscountPreview {
	s.calls[toolPreviewDiscount]++
	return domain.DiscountPreview{}
}
func (s *readToolSpy) ListCoupons(context.Context, string) []domain.Coupon {
	s.calls[toolListCoupons]++
	return []domain.Coupon{}
}
func (s *readToolSpy) ListUserCoupons(context.Context, string) []domain.UserCoupon {
	s.calls[toolListUserCoupons]++
	return s.coupons
}
func (s *readToolSpy) ListPromotions(context.Context, string) []domain.PromotionRule {
	s.calls[toolListPromotions]++
	return []domain.PromotionRule{}
}
func (s *readToolSpy) ListProductReviews(context.Context, string) []domain.ProductReview {
	s.calls[toolListReviews]++
	return []domain.ProductReview{}
}

var validReadArguments = map[string]string{
	toolSearchProducts: `{"query":"鼠标"}`, toolSearchImage: `{"file_id":"file_test"}`, toolSearchKnowledge: `{"query":"保修"}`,
	toolGetCart: `{}`, toolListOrders: `{}`, toolGetOrder: `{"order_id":"ord_test"}`, toolPreviewDiscount: `{}`,
	toolListCoupons: `{}`, toolListUserCoupons: `{}`, toolListPromotions: `{}`, toolListReviews: `{"product_id":"p_test"}`,
}

func readRuntime(s *readToolSpy) *Runtime {
	return &Runtime{store: s, configs: configcenter.NewMemoryCenter(nil)}
}
func invokeReadTool(r *Runtime, tool, raw string, direct bool) toolObservation {
	ctx := context.Background()
	args := json.RawMessage(raw)
	if direct {
		switch tool {
		case toolSearchProducts:
			return r.toolSearchProducts(ctx, domain.AgentRun{}, args)
		case toolSearchImage:
			return r.toolSearchImageProducts(ctx, domain.AgentRun{}, args, nil)
		case toolSearchKnowledge:
			return r.toolSearchKnowledge(ctx, args)
		case toolGetCart:
			return r.toolGetCart(ctx, "acct_test", args)
		case toolListOrders:
			return r.toolListOrders(ctx, "acct_test", args)
		case toolGetOrder:
			return r.toolGetOrder(ctx, "acct_test", args)
		case toolPreviewDiscount:
			return r.toolPreviewDiscount(ctx, "acct_test", args)
		case toolListCoupons:
			return r.toolListCoupons(ctx, "acct_test", args)
		case toolListUserCoupons:
			return r.toolListUserCoupons(ctx, "acct_test", args)
		case toolListPromotions:
			return r.toolListPromotions(ctx, args)
		case toolListReviews:
			return r.toolListProductReviews(ctx, args)
		}
	}
	return r.executeTool(ctx, domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}, reactAction{Tool: tool, Arguments: args}, toolExecutionContext{})
}
func changedReadArguments(t *testing.T, tool, field, value string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(validReadArguments[tool]), &fields); err != nil {
		t.Fatal(err)
	}
	if value == "<missing>" {
		delete(fields, field)
	} else {
		fields[field] = json.RawMessage(value)
	}
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func TestReadToolsRejectMalformedArgumentsBeforeDependencies(t *testing.T) {
	for tool := range validReadArguments {
		for _, tc := range []struct{ raw, code, field string }{
			{`{"query":"x",`, "invalid_json", "$"}, {`{} {}`, "invalid_json", "$"}, {` `, "invalid_json", "$"},
			{`{"query":"` + string([]byte{0xff}) + `"}`, "invalid_json", "$"},
			{`null`, "null_not_allowed", "$"}, {`[]`, "expected_object", "$"}, {`1`, "expected_object", "$"}, {`"x"`, "expected_object", "$"}, {`false`, "expected_object", "$"},
			{`{"probe":1,"probe":2}`, "duplicate_field", "probe"}, {changedReadArguments(t, tool, "unexpected", `1`), "unknown_field", "unexpected"},
		} {
			for _, direct := range []bool{true, false} {
				t.Run(tool+"/"+tc.raw+map[bool]string{true: "/direct", false: "/dispatch"}[direct], func(t *testing.T) {
					s := newReadToolSpy()
					obs := invokeReadTool(readRuntime(s), tool, tc.raw, direct)
					assertWriteArgumentError(t, obs, tc.code, tc.field)
					if len(s.calls) != 0 {
						t.Errorf("invalid input invoked dependencies: %v", s.calls)
					}
				})
			}
		}
	}
}
func TestReadToolsRejectIllegalLimitsBeforeDependencies(t *testing.T) {
	for _, tool := range []string{toolSearchProducts, toolSearchImage, toolSearchKnowledge, toolListOrders, toolListCoupons, toolListUserCoupons, toolListPromotions, toolListReviews} {
		max := 10
		if tool == toolSearchKnowledge {
			max = 8
		}
		if tool == toolListCoupons || tool == toolListUserCoupons || tool == toolListPromotions || tool == toolListReviews {
			max = 20
		}
		for _, tc := range []struct{ value, code string }{{`0`, "invalid_value"}, {`-1`, "invalid_value"}, {`99999999999999999999999`, "invalid_value"}, {`null`, "null_not_allowed"}, {`"5"`, "invalid_type"}, {`true`, "invalid_type"}, {`1.5`, "invalid_type"}, {`1e0`, "invalid_type"}, {`[]`, "invalid_type"}} {
			for _, direct := range []bool{true, false} {
				t.Run(tool+"/"+tc.value+map[bool]string{true: "/direct", false: "/dispatch"}[direct], func(t *testing.T) {
					s := newReadToolSpy()
					obs := invokeReadTool(readRuntime(s), tool, changedReadArguments(t, tool, "limit", tc.value), direct)
					assertWriteArgumentError(t, obs, tc.code, "limit")
					if len(s.calls) != 0 {
						t.Errorf("limit violation invoked dependencies: %v (max %d)", s.calls, max)
					}
				})
			}
		}
	}
}
func TestReadToolsNestedAndScopedInputCannotBeWashed(t *testing.T) {
	for _, raw := range []string{`{"query":"mouse","constraints":{"brands":["Q"],"oops":1}}`, `{"query":"mouse","constraints":{"brands":[],"brands":["Q"]}}`, `{"query":"mouse","negative":{"terms":[null]}}`} {
		s := newReadToolSpy()
		obs := invokeReadTool(readRuntime(s), toolSearchProducts, raw, true)
		if obs.OK || obs.Error == nil {
			t.Errorf("nested illegal input accepted: %s", observationForModel(obs))
		}
		if len(s.calls) != 0 {
			t.Errorf("nested input reached Store: %v", s.calls)
		}
	}
	for _, raw := range []string{`{"query":"first","query":"second"}`, `{"query":12}`, `null`, `[]`} {
		// The old helper erases these defects by decoding into a map before checking.
		s := newReadToolSpy()
		scoped, err := documentScopedArguments(json.RawMessage(raw), "可信标题")
		obs := toolObservation{}
		if err != nil {
			obs = argumentFailure(toolSearchKnowledge, err)
		} else {
			obs = rScopedRead(readRuntime(s), scoped)
		}
		if obs.OK || obs.Error == nil {
			t.Errorf("scope preprocessing washed invalid input %s into %s", raw, observationForModel(obs))
		}
		if len(s.calls) != 0 {
			t.Errorf("scoped illegal input queried Store: %v", s.calls)
		}
	}
}
func rScopedRead(r *Runtime, raw json.RawMessage) toolObservation {
	return r.toolSearchKnowledge(context.Background(), raw)
}

func TestReadToolsUnknownStatusesMustNotQuery(t *testing.T) {
	for _, tool := range []string{toolListOrders, toolListUserCoupons} {
		s := newReadToolSpy()
		obs := invokeReadTool(readRuntime(s), tool, changedReadArguments(t, tool, "status", `"not_a_state"`), true)
		assertWriteArgumentError(t, obs, "invalid_value", "status")
		if len(s.calls) != 0 {
			t.Errorf("invalid status queried: %v", s.calls)
		}
	}
}
