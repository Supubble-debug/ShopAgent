package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type specificationStore struct {
	*cartTargetStore
	queryErr, readErr error
	truncated         bool
	lookups           int
}

func (s *specificationStore) LookupCartProducts(ctx context.Context, anchor string) ([]domain.ProductCard, bool, error) {
	s.lookups++
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if s.queryErr != nil {
		return nil, false, s.queryErr
	}
	out := []domain.ProductCard{}
	for _, p := range s.products {
		if strings.Contains(cartCompact(p.Name+" "+p.Brand), anchor) {
			out = append(out, p.ProductCard)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProductID < out[j].ProductID })
	return out, s.truncated, nil
}
func (s *specificationStore) GetCartProduct(ctx context.Context, id string) (domain.ProductDetail, []domain.ProductSKU, bool, error) {
	if s.readErr != nil {
		return domain.ProductDetail{}, nil, false, s.readErr
	}
	p, ok := s.products[id]
	return p, s.skus[id], ok, ctx.Err()
}
func specificationFixture(t *testing.T) (*Runtime, *specificationStore, domain.AgentRun, domain.ProductUserSources) {
	r, base, run, src := cartTargetFixture(t, true)
	s := &specificationStore{cartTargetStore: base}
	r.replaceStoreForTest(s)
	for _, tc := range []struct{ id, name string }{
		{"p_phone_pro", "Apple iPhone 17 Pro 6.3英寸 A19 Pro 256GB 全网通旗舰手机"},
		{"p_phone_max", "Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB 大屏旗舰手机"},
		{"p_phone_x", "Apple iPhone X 智能手机"}, {"p_phone_xr", "Apple iPhone XR 智能手机"}, {"p_phone_xs", "Apple iPhone XS 智能手机"},
	} {
		p := domain.ProductCard{ProductID: tc.id, Name: tc.name, Brand: "Apple", SkuID: tc.id + "_256_orange", Status: "active", StockStatus: "in_stock"}
		s.products[tc.id] = domain.ProductDetail{ProductCard: p, StockQuantity: 100}
		s.skus[tc.id] = []domain.ProductSKU{
			{ProductID: tc.id, SkuID: p.SkuID, SkuName: p.Name, StockQuantity: 100, StockStatus: "in_stock", Specs: map[string]string{"存储": "256GB", "颜色": "橙色"}},
			{ProductID: tc.id, SkuID: tc.id + "_512_blue", SkuName: p.Name, StockQuantity: 100, StockStatus: "in_stock", Specs: map[string]string{"存储": "512GB", "颜色": "蓝色"}},
			{ProductID: tc.id, SkuID: tc.id + "_256_blue", SkuName: p.Name, StockQuantity: 100, StockStatus: "in_stock", Specs: map[string]string{"存储": "256GB", "颜色": "蓝色"}},
		}
	}
	return r, s, run, src
}
func specificationInvoke(t *testing.T, r *Runtime, s *specificationStore, run domain.AgentRun, src domain.ProductUserSources, q string) (reactRunResult, error) {
	t.Helper()
	src.Current.Content = q
	ctx := withProductUserSources(context.Background(), run, src.Current, src.History)
	res, handled, err := r.runNonGuideAction(ctx, run, runPlan{Route: "non_guide", Intent: "cart_service"}, q, func(domain.SSEEvent) error { return nil })
	if !handled {
		t.Fatalf("explicit request escaped cart resolver: %s", q)
	}
	if directory := os.Getenv("CART_SPEC_REPORT_DIR"); directory != "" {
		if e := os.MkdirAll(directory, 0755); e != nil {
			t.Fatal(e)
		}
		raw, _ := json.MarshalIndent(map[string]any{"query": q, "answer": res.LastText, "observations": res.Observations, "writes": s.writes, "traces": s.ListAgentTrace(context.Background(), run.AccountID, run.RunID), "catalog_queries": s.lookups}, "", "  ")
		name := strings.NewReplacer("/", "_", " ", "_", ":", "_").Replace(t.Name())
		if e := os.WriteFile(filepath.Join(directory, name+".json"), raw, 0644); e != nil {
			t.Fatal(e)
		}
	}
	return res, err
}
func TestCartSpecificationCurrentHistoryAuthorization(t *testing.T) {
	for _, tc := range []struct {
		q, id string
		n     int
	}{
		{"把3台刚才第二款加入购物车", "p_digital_006", 3},
		{"请把刚才推荐的第四款加入购物车", "p_digital_012", 1},
		{"把之前推荐的第二款加入购物车", "p_digital_006", 1},
		{"刚才已经把第二款加入购物车了", "", 0},
		{"之前把第二款加入购物车了", "", 0},
		{"如果把第二款加入购物车", "", 0},
		{"不要把第二款加入购物车", "", 0},
		{"例如把第二款加入购物车", "", 0},
		{"他说把第二款加入购物车", "", 0},
		{"怎么把第二款加入购物车？", "", 0},
	} {
		t.Run(tc.q, func(t *testing.T) {
			r, s, run, src := specificationFixture(t)
			res, e := specificationInvoke(t, r, s, run, src, tc.q)
			if e != nil {
				t.Fatal(e)
			}
			if tc.id == "" {
				if len(s.writes) != 0 {
					t.Fatal(s.writes)
				}
				return
			}
			if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{tc.id, tc.id + "_1", tc.n}) {
				t.Fatal(res, s.writes)
			}
		})
	}
}
func TestCartSpecificationNamedCatalogAndFixedFacts(t *testing.T) {
	for _, tc := range []struct {
		q, id, sku string
		n          int
	}{
		{"把两台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车", "p_phone_max", "p_phone_max_256_orange", 2},
		{"给我加一台iPhone X", "p_phone_x", "p_phone_x_256_orange", 1},
		{"往购物车里加一台iphoneX", "p_phone_x", "p_phone_x_256_orange", 1},
		{"把两台iphone XR加入购物车", "p_phone_xr", "p_phone_xr_256_orange", 2},
		{"把iPhone XS加入购物车", "p_phone_xs", "p_phone_xs_256_orange", 1},
		{"把ihoneX加入购物车", "", "", 0},
		{"把iPhone加入购物车", "", "", 0},
	} {
		t.Run(tc.q, func(t *testing.T) {
			r, s, run, src := specificationFixture(t)
			src.History = nil
			res, e := specificationInvoke(t, r, s, run, src, tc.q)
			if e != nil {
				t.Fatal(e)
			}
			if tc.id == "" {
				if len(s.writes) != 0 || res.LastText == "" {
					t.Fatal(res, s.writes)
				}
				return
			}
			if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{tc.id, tc.sku, tc.n}) || strings.Contains(res.LastText, "请确认") {
				t.Fatal(res, s.writes)
			}
		})
	}
}
func TestCartSpecificationExplicitIDUsesSpecs(t *testing.T) {
	for _, tc := range []struct {
		q, sku string
		n      int
	}{
		{"把 p_digital_012 的64GB版本加两台加入购物车", "sku_64_silver", 2},
		{"把 p_digital_012 的64GB版本加两台", "sku_64_silver", 2},
		{"把 p_digital_012 的银色64GB版本加入购物车", "sku_64_silver", 1},
		{"把 p_digital_012 加入购物车", "", 1},
		{"把 p_digital_012 的128GB版本加入购物车", "NO_WRITE", 0},
		{"把 p_digital_012 的紫色版本加入购物车", "NO_WRITE", 0},
		{"把 p_digital_012 Apple iPhone X 加入购物车", "NO_WRITE", 0},
	} {
		t.Run(tc.q, func(t *testing.T) {
			r, s, run, src := specificationFixture(t)
			id := "p_digital_012"
			s.skus[id] = []domain.ProductSKU{
				{ProductID: id, SkuID: "sku_32_default", StockQuantity: 100, StockStatus: "in_stock", Specs: map[string]string{"内存": "32GB", "颜色": "黑色"}},
				{ProductID: id, SkuID: "sku_64_silver", StockQuantity: 100, StockStatus: "in_stock", Specs: map[string]string{"内存": "64GB", "颜色": "银色"}},
			}
			display := s.runs["display"]
			display.Blocks[3].Product.SkuID = "sku_32_default"
			s.runs["display"] = display
			res, e := specificationInvoke(t, r, s, run, src, tc.q)
			if e != nil {
				t.Fatal(e)
			}
			if tc.sku == "NO_WRITE" {
				if len(s.writes) != 0 || strings.Contains(res.LastText, "已将") {
					t.Fatal(res, s.writes)
				}
				if strings.Contains(tc.q, "128GB") && !strings.Contains(res.LastText, "规格") {
					t.Fatal("wrong identity clarification", res.LastText)
				}
				return
			}
			if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{id, tc.sku, tc.n}) {
				t.Fatal(res, s.writes)
			}
		})
	}
}
func TestCartSpecificationCatalogFailures(t *testing.T) {
	for _, mode := range []string{"query_error", "read_error", "truncated", "not_found", "inactive", "duplicate_model"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, src := specificationFixture(t)
			src.History = nil
			q := "给我加两台iPhone X"
			switch mode {
			case "query_error":
				s.queryErr = fmt.Errorf("offline SQL failure")
			case "read_error":
				s.readErr = fmt.Errorf("offline SKU read failure")
			case "truncated":
				s.truncated = true
			case "not_found":
				delete(s.products, "p_phone_x")
			case "inactive":
				p := s.products["p_phone_x"]
				p.Status = "inactive"
				s.products[p.ProductID] = p
			case "duplicate_model":
				p := s.products["p_phone_x"]
				p.ProductID = "p_phone_x_other"
				s.products[p.ProductID] = p
				s.skus[p.ProductID] = nil
			}
			res, e := specificationInvoke(t, r, s, run, src, q)
			if e != nil {
				t.Fatal(e)
			}
			if len(s.writes) != 0 || len(s.operations) != 0 {
				t.Fatal(res, s.writes)
			}
			if (mode == "query_error" || mode == "read_error") && !strings.Contains(res.LastText, "查询失败") {
				t.Fatal("fault became absence", res.LastText)
			}
			if mode == "inactive" && !strings.Contains(res.LastText, "可售") {
				t.Fatal(res.LastText)
			}
		})
	}
}
func TestCartSpecificationPendingKeepsCapacity(t *testing.T) {
	r, s, run, src := specificationFixture(t)
	src.History = nil
	id := "p_phone_max"
	p := s.products[id]
	p.SkuID = ""
	s.products[id] = p
	q := "把两台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车"
	first, e := specificationInvoke(t, r, s, run, src, q)
	if e != nil || len(s.writes) != 0 || !strings.Contains(first.LastText, "颜色") || strings.Contains(first.LastText, "具体哪款") {
		t.Fatal(first, e, s.writes)
	}
	prior := run
	prior.Status = domain.RunStatusCompleted
	prior.Content = first.LastText
	s.runs[run.RunID] = prior
	src.History = append(src.History, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: q, FinalAnswer: first.LastText, CreatedAt: time.Now()})
	run.RunID = "reply"
	run.MessageID = "reply_message"
	src.Current.MessageID = run.MessageID
	res, e := specificationInvoke(t, r, s, run, src, "蓝色")
	if e != nil || len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{id, id + "_256_blue", 2}) {
		t.Fatal(res, e, s.writes)
	}
}

func TestCartSpecificationPendingUpdatesAndNewObject(t *testing.T) {
	for _, reply := range []string{"512GB蓝色", "128GB", "紫色", "把iPhone X加入购物车"} {
		t.Run(reply, func(t *testing.T) {
			r, s, run, src := specificationFixture(t)
			src.History = nil
			id := "p_phone_max"
			p := s.products[id]
			p.SkuID = ""
			s.products[id] = p
			q := "把两台Apple iPhone 17 Pro Max 6.9英寸 A19 Pro 256GB加入购物车"
			blocked, e := specificationInvoke(t, r, s, run, src, q)
			if e != nil || len(s.writes) != 0 {
				t.Fatal(blocked, e, s.writes)
			}
			prior := run
			prior.Status = domain.RunStatusCompleted
			prior.Content = blocked.LastText
			s.runs[run.RunID] = prior
			src.History = append(src.History, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: q, FinalAnswer: blocked.LastText, CreatedAt: time.Now()})
			run.RunID = "reply"
			run.MessageID = "reply_message"
			src.Current.MessageID = run.MessageID
			res, e := specificationInvoke(t, r, s, run, src, reply)
			if e != nil {
				t.Fatal(e)
			}
			switch reply {
			case "512GB蓝色":
				if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{id, id + "_512_blue", 2}) {
					t.Fatal(res, s.writes)
				}
			case "把iPhone X加入购物车":
				if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{"p_phone_x", "p_phone_x_256_orange", 1}) {
					t.Fatal("new target inherited pending quantity", res, s.writes)
				}
			default:
				if len(s.writes) != 0 || !strings.Contains(res.LastText, "规格") {
					t.Fatal("invalid spec bypassed pending", res, s.writes)
				}
			}
		})
	}
}

func TestCartSpecificationFieldNamesDisambiguateValues(t *testing.T) {
	for _, tc := range []struct{ spec, sku string }{{"内存64GB", "sku_ram64"}, {"存储64GB", "sku_storage64"}, {"64GB", ""}} {
		t.Run(tc.spec, func(t *testing.T) {
			r, s, run, src := specificationFixture(t)
			id := "p_digital_012"
			s.skus[id] = []domain.ProductSKU{
				{ProductID: id, SkuID: "sku_ram64", StockQuantity: 100, StockStatus: "in_stock", Specs: map[string]string{"内存": "64GB", "存储": "1TB"}},
				{ProductID: id, SkuID: "sku_storage64", StockQuantity: 100, StockStatus: "in_stock", Specs: map[string]string{"内存": "32GB", "存储": "64GB"}},
			}
			q := "把 p_digital_012 的" + tc.spec + "版本加两台"
			res, e := specificationInvoke(t, r, s, run, src, q)
			if e != nil {
				t.Fatal(e)
			}
			if tc.sku != "" {
				if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{id, tc.sku, 2}) {
					t.Fatal(res, s.writes)
				}
				return
			}
			if len(s.writes) != 0 || !strings.Contains(res.LastText, "内存") || !strings.Contains(res.LastText, "存储") {
				t.Fatal("default guessed RAM/storage", res, s.writes)
			}
			prior := run
			prior.Content = res.LastText
			prior.Status = domain.RunStatusCompleted
			s.runs[run.RunID] = prior
			src.History = append(src.History, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: q, FinalAnswer: res.LastText, CreatedAt: time.Now()})
			run.RunID = "spec_field_reply"
			run.MessageID = "spec_field_message"
			src.Current.MessageID = run.MessageID
			res, e = specificationInvoke(t, r, s, run, src, "内存64GB")
			if e != nil || len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{id, "sku_ram64", 2}) {
				t.Fatal(res, e, s.writes)
			}
		})
	}
}

func TestCartSpecificationJoinedAliasStaysInsideCatalogField(t *testing.T) {
	r, s, run, src := specificationFixture(t)
	src.History = nil
	delete(s.products, "p_phone_x")
	delete(s.products, "p_phone_xr")
	delete(s.products, "p_phone_xs")
	p := domain.ProductCard{ProductID: "p_cross_field", Name: "Spare i", Brand: "PhoneX", Status: "active", StockStatus: "in_stock", SkuID: "cross_field_sku"}
	s.products[p.ProductID] = domain.ProductDetail{ProductCard: p, StockQuantity: 100}
	s.skus[p.ProductID] = []domain.ProductSKU{{ProductID: p.ProductID, SkuID: p.SkuID, StockQuantity: 100, StockStatus: "in_stock"}}
	res, e := specificationInvoke(t, r, s, run, src, "给我加一台iPhoneX")
	if e != nil || len(s.writes) != 0 || len(s.operations) != 0 {
		t.Fatal("joined unrelated name and brand into model alias", res, e, s.writes)
	}
}
