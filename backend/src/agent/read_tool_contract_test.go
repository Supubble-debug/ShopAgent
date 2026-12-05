package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type readConfigSpy struct {
	configcenter.Center
	calls int
}

func (s *readConfigSpy) GetMap(ctx context.Context) map[string]string {
	s.calls++
	return s.Center.GetMap(ctx)
}

type readImageEmbedder struct{ spy *readToolSpy }

func (e readImageEmbedder) EmbedReader(context.Context, io.Reader) ([]float32, error) {
	e.spy.calls["EmbedReader"]++
	return []float32{1}, nil
}
func (e readImageEmbedder) EmbedSource(_ context.Context, source string) ([]float32, error) {
	e.spy.calls["EmbedSource"]++
	e.spy.searchQuery = source
	return []float32{1}, nil
}
func (e readImageEmbedder) Dimension() int { return 1 }
func readImageRuntime(s *readToolSpy) *Runtime {
	r := readRuntime(s)
	s.storedFileOK = true
	r.imageTools = &imageToolDependencies{Embedder: readImageEmbedder{spy: s}, ReadObject: func(_ context.Context, key string) (io.ReadCloser, error) {
		s.calls["ReadObject"]++
		s.searchQuery = key
		return io.NopCloser(strings.NewReader("fake image")), nil
	}}
	return r
}

func TestReadToolsFieldPresenceTypesLengthsAndLimits(t *testing.T) {
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for _, f := range []struct {
		tool, field, badType string
		required             bool
		min, max             int
	}{
		{toolSearchProducts, "query", `1`, true, 1, 1024}, {toolSearchProducts, "constraints", `[]`, false, 0, 0}, {toolSearchProducts, "negative", `false`, false, 0, 0},
		{toolSearchProducts, "rerank_model_enabled", `0`, false, 0, 0}, {toolSearchProducts, "llm_filter_enabled", `"false"`, false, 0, 0},
		{toolSearchImage, "file_id", `1`, false, 0, 64}, {toolSearchImage, "object_key", `[]`, false, 0, 512}, {toolSearchImage, "image_url", `true`, false, 0, 2048},
		{toolSearchKnowledge, "query", `1`, false, 0, 1024}, {toolSearchKnowledge, "document_title", `{}`, false, 0, 256}, {toolSearchKnowledge, "document_id", `false`, false, 0, 64}, {toolSearchKnowledge, "product_id", `1`, false, 0, 64},
		{toolGetOrder, "order_id", `0`, true, 1, 64}, {toolListOrders, "status", `[]`, false, 0, 0}, {toolListUserCoupons, "status", `true`, false, 0, 0},
		{toolListPromotions, "merchant_id", `2`, false, 0, 64}, {toolListReviews, "product_id", `false`, true, 1, 64},
	} {
		cases := []struct{ value, code string }{{"null", "null_not_allowed"}, {f.badType, "invalid_type"}}
		if f.required {
			cases = append(cases, struct{ value, code string }{"<missing>", "missing_field"})
		}
		if f.min > 0 {
			cases = append(cases, struct{ value, code string }{`" "`, "invalid_value"})
		}
		if f.max > 0 {
			cases = append(cases, struct{ value, code string }{quote(strings.Repeat("中", f.max+1)), "invalid_value"})
		}
		for _, tc := range cases {
			for _, direct := range []bool{true, false} {
				t.Run(f.tool+"/"+f.field+"/"+tc.code+map[bool]string{true: "/direct", false: "/dispatch"}[direct], func(t *testing.T) {
					s := newReadToolSpy()
					r := readImageRuntime(s)
					config := &readConfigSpy{Center: r.configs}
					r.configs = config
					obs := invokeReadTool(r, f.tool, changedReadArguments(t, f.tool, f.field, tc.value), direct)
					assertWriteArgumentError(t, obs, tc.code, f.field)
					if len(s.calls) != 0 || config.calls != 0 {
						t.Fatalf("bad field reached dependency: %v config=%d", s.calls, config.calls)
					}
				})
			}
		}
	}
	for _, tool := range []string{toolSearchProducts, toolSearchImage, toolSearchKnowledge, toolListOrders, toolListCoupons, toolListUserCoupons, toolListPromotions, toolListReviews} {
		max := 10
		if tool == toolSearchKnowledge {
			max = 8
		}
		if tool == toolListCoupons || tool == toolListUserCoupons || tool == toolListPromotions || tool == toolListReviews {
			max = 20
		}
		s := newReadToolSpy()
		obs := invokeReadTool(readImageRuntime(s), tool, changedReadArguments(t, tool, "limit", fmt.Sprint(max+1)), true)
		assertWriteArgumentError(t, obs, "invalid_value", "limit")
		if len(s.calls) != 0 {
			t.Fatal(s.calls)
		}
		for _, limit := range []int{1, max} {
			s := newReadToolSpy()
			obs := invokeReadTool(readImageRuntime(s), tool, changedReadArguments(t, tool, "limit", fmt.Sprint(limit)), true)
			if !obs.OK {
				t.Fatal(tool, limit, observationForModel(obs))
			}
			if tool == toolSearchImage && s.imageLimit != limit {
				t.Fatal("image limit changed", s.imageLimit)
			}
		}
	}
}

func TestReadToolsNestedObjectsAndArrayBounds(t *testing.T) {
	quote := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for _, parent := range []string{"constraints", "negative"} {
		for _, field := range []string{"brands", "terms", "categories"} {
			max := 128
			if field == "brands" {
				max = 64
			}
			path := parent + "." + field
			for _, tc := range []struct{ value, code, field string }{
				{`null`, "null_not_allowed", path}, {`{}`, "invalid_type", path}, {`[null]`, "null_not_allowed", path + "[0]"}, {`[1]`, "invalid_type", path + "[0]"}, {`[true]`, "invalid_type", path + "[0]"}, {`[[]]`, "invalid_type", path + "[0]"}, {`[" "]`, "invalid_value", path + "[0]"},
				{`[` + quote(strings.Repeat("中", max+1)) + `]`, "invalid_value", path + "[0]"}, {`[` + strings.Repeat(`"x",`, 20) + `"x"]`, "invalid_value", path},
			} {
				t.Run(path+"/"+tc.code+"/"+tc.value[:min(20, len(tc.value))], func(t *testing.T) {
					raw := fmt.Sprintf(`{"query":"mouse",%q:{%q:%s}}`, parent, field, tc.value)
					s := newReadToolSpy()
					obs := invokeReadTool(readRuntime(s), toolSearchProducts, raw, true)
					assertWriteArgumentError(t, obs, tc.code, tc.field)
					if len(s.calls) != 0 {
						t.Fatal(s.calls)
					}
				})
			}
			for _, value := range []string{`[]`, `[` + strings.Repeat(quote(strings.Repeat("中", max))+`,`, 19) + quote(strings.Repeat("中", max)) + `]`} {
				s := newReadToolSpy()
				raw := fmt.Sprintf(`{"query":"mouse",%q:{%q:%s},"rerank_model_enabled":false,"llm_filter_enabled":false}`, parent, field, value)
				run := domain.AgentRun{RunID: "run_test", AccountID: "acct_test"}
				ctx := withProductUserSources(context.Background(), run, domain.UserMessage{Content: "不要" + strings.Repeat("中", max), MessageID: "source"}, nil)
				obs := readRuntime(s).toolSearchProducts(ctx, run, json.RawMessage(raw))
				if !obs.OK || s.calls[toolSearchProducts] != 1 {
					t.Fatal(observationForModel(obs), s.calls)
				}
			}
		}
	}
	for _, parent := range []string{"constraints", "negative"} {
		for _, tc := range []struct{ body, code, field string }{{`"brands":[],"brands":[]`, "duplicate_field", parent + ".brands"}, {`"Brands":[]`, "unknown_field", parent + ".Brands"}, {`"extra":[]`, "unknown_field", parent + ".extra"}} {
			s := newReadToolSpy()
			obs := invokeReadTool(readRuntime(s), toolSearchProducts, fmt.Sprintf(`{"query":"mouse",%q:{%s}}`, parent, tc.body), false)
			assertWriteArgumentError(t, obs, tc.code, tc.field)
			if len(s.calls) != 0 {
				t.Fatal(s.calls)
			}
		}
	}
}

func TestReadToolsDefaultsMissingAndQueryEnums(t *testing.T) {
	for _, tool := range []string{toolGetCart, toolPreviewDiscount, toolListOrders, toolListCoupons, toolListUserCoupons, toolListPromotions} {
		for _, raw := range []string{"", `{}`} {
			s := newReadToolSpy()
			obs := invokeReadTool(readRuntime(s), tool, raw, true)
			if !obs.OK || s.calls[tool] != 1 {
				t.Fatal(tool, raw, observationForModel(obs), s.calls)
			}
		}
	}
	for _, tool := range []string{toolSearchProducts, toolSearchKnowledge, toolGetOrder, toolListReviews} {
		s := newReadToolSpy()
		obs := invokeReadTool(readRuntime(s), tool, "", true)
		assertWriteArgumentError(t, obs, "missing_field", "$")
		if len(s.calls) != 0 {
			t.Fatal(s.calls)
		}
	}
	for _, tc := range []struct{ tool, field string }{{toolSearchProducts, "query"}, {toolGetOrder, "order_id"}, {toolListReviews, "product_id"}} {
		s := newReadToolSpy()
		obs := invokeReadTool(readRuntime(s), tc.tool, "{}", true)
		assertWriteArgumentError(t, obs, "missing_field", tc.field)
		if len(s.calls) != 0 {
			t.Fatal(s.calls)
		}
	}
	s := newReadToolSpy()
	obs := invokeReadTool(readRuntime(s), toolSearchKnowledge, "{}", true)
	assertWriteArgumentError(t, obs, "invalid_value", "$")
	for _, tc := range []struct {
		tool   string
		states []string
	}{{toolListOrders, []string{"", "pending_payment", "pending_ship", "shipped", "completed", "canceled", "closed_timeout", "refund_requested", "refunded"}}, {toolListUserCoupons, []string{"", "unused", "used", "expired"}}} {
		for _, state := range tc.states {
			s := newReadToolSpy()
			s.orders = []domain.Order{{Status: state}, {Status: "different"}}
			s.coupons = []domain.UserCoupon{{Status: state}, {Status: "different"}}
			raw := fmt.Sprintf(`{"status":%q}`, state)
			obs := invokeReadTool(readRuntime(s), tc.tool, raw, true)
			if !obs.OK {
				t.Fatal(observationForModel(obs))
			}
			if state != "" && tc.tool == toolListOrders && len(obs.Orders) != 1 {
				t.Fatal("query enum not filtered", state, obs.Orders)
			}
			if state != "" && tc.tool == toolListUserCoupons {
				items, ok := obs.Result["items"].([]map[string]any)
				if !ok || len(items) != 1 {
					t.Fatal("coupon query enum not filtered", state, obs.Result)
				}
			}
		}
	}
	for _, raw := range []string{`{"product_id":"p_test","query":""}`, `{"document_title":"资料"}`, `{"document_id":"doc_test","query":"  "}`, `{"query":"保修"}`} {
		s := newReadToolSpy()
		obs := invokeReadTool(readRuntime(s), toolSearchKnowledge, raw, true)
		if !obs.OK || len(s.plans) != 1 || s.plans[0].Rerank.TopK != 3 {
			t.Fatal(observationForModel(obs), s.plans)
		}
	}
}

func TestReadToolsAcceptScalarStringBoundariesAndListDefaults(t *testing.T) {
	for _, f := range []struct {
		tool, field string
		max         int
	}{
		{toolSearchProducts, "query", 1024}, {toolSearchKnowledge, "query", 1024}, {toolSearchKnowledge, "document_title", 256},
		{toolSearchKnowledge, "document_id", 64}, {toolSearchKnowledge, "product_id", 64}, {toolGetOrder, "order_id", 64},
		{toolListPromotions, "merchant_id", 64}, {toolListReviews, "product_id", 64}, {toolSearchImage, "file_id", 64}, {toolSearchImage, "object_key", 512},
	} {
		value, _ := json.Marshal(strings.Repeat("中", f.max))
		s := newReadToolSpy()
		obs := invokeReadTool(readImageRuntime(s), f.tool, changedReadArguments(t, f.tool, f.field, string(value)), true)
		if !obs.OK {
			t.Fatal(f.tool, f.field, observationForModel(obs))
		}
	}
	urlPrefix := "https://images.invalid/"
	value, _ := json.Marshal(urlPrefix + strings.Repeat("x", 2048-len(urlPrefix)))
	s := newReadToolSpy()
	obs := invokeReadTool(readImageRuntime(s), toolSearchImage, changedReadArguments(t, toolSearchImage, "image_url", string(value)), true)
	if !obs.OK {
		t.Fatal(observationForModel(obs))
	}
	for _, tool := range []string{toolListOrders, toolListUserCoupons} {
		s := newReadToolSpy()
		for i := 0; i < 25; i++ {
			s.orders = append(s.orders, domain.Order{OrderID: fmt.Sprint(i), Status: "pending_payment"})
			s.coupons = append(s.coupons, domain.UserCoupon{UserCouponID: fmt.Sprint(i), Status: "unused"})
		}
		obs := invokeReadTool(readRuntime(s), tool, `{"status":"  "}`, true)
		if !obs.OK {
			t.Fatal(observationForModel(obs))
		}
		items, ok := obs.Result["items"].([]map[string]any)
		if !ok || len(items) != 5 {
			t.Fatal("missing limit must default to 5", tool, obs.Result)
		}
	}
}

func TestSearchProductPriceArgumentContract(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		min, max     int64
	}{
		{"omitted", "", -1, -1},
		{"one_sided_decimal", `,"min_price":999.5`, 99950, -1},
		{"one_sided_integer", `,"max_price":3000`, -1, 300000},
		{"inclusive_equal", `,"min_price":0.100,"max_price":1e-1`, 10, 10},
		{"explicit_zero", `,"min_price":0,"max_price":-0.00`, 0, 0},
		{"max_int64_cents", `,"max_price":92233720368547758.07`, -1, 9223372036854775807},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args, err := decodeReadToolArguments(toolSearchProducts, json.RawMessage(`{"query":"运动鞋"`+tc.fields+`}`))
			if err != nil {
				t.Fatal(err)
			}
			for i, got := range []*int64{args.MinPriceCents, args.MaxPriceCents} {
				want := []int64{tc.min, tc.max}[i]
				if (got == nil) != (want == -1) || (got != nil && *got != want) {
					t.Fatalf("bounds %v: expected %d cents at index %d, got %v", tc.fields, want, i, got)
				}
			}
		})
	}
	for _, tc := range []struct{ fields, code, field string }{
		{`"min_price":-1`, "invalid_value", "min_price"},
		{`"max_price":-0.01`, "invalid_value", "max_price"},
		{`"min_price":1000.01,"max_price":1000`, "invalid_value", "max_price"},
		{`"max_price":1.001`, "invalid_value", "max_price"},
		{`"max_price":92233720368547758.08`, "invalid_value", "max_price"},
		{`"max_price":1e9999999999`, "invalid_value", "max_price"},
		{`"max_price":"999.5"`, "invalid_type", "max_price"},
		{`"min_price":true`, "invalid_type", "min_price"},
		{`"max_price":null`, "null_not_allowed", "max_price"},
		{`"max_price":0,"max_price":1`, "duplicate_field", "max_price"},
		{`"max_price_cents":300000`, "unknown_field", "max_price_cents"},
	} {
		for _, direct := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/direct=%t", tc.fields, direct), func(t *testing.T) {
				s := newReadToolSpy()
				obs := invokeReadTool(readRuntime(s), toolSearchProducts, `{"query":"运动鞋",`+tc.fields+`}`, direct)
				assertWriteArgumentError(t, obs, tc.code, tc.field)
				if len(s.calls) != 0 {
					t.Fatal("invalid prices reached the store", s.calls)
				}
			})
		}
	}
}
