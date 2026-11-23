package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type cartTargetWrite struct {
	ProductID, SkuID string
	Quantity         int
}
type legacyCartCatalog struct {
	*writeToolSpy
	catalog *cartTargetStore
}

func (s *legacyCartCatalog) GetProduct(ctx context.Context, id string) (domain.ProductDetail, bool) {
	return s.catalog.GetProduct(ctx, id)
}
func (s *legacyCartCatalog) ListProductSKUs(ctx context.Context, id string) []domain.ProductSKU {
	return s.catalog.ListProductSKUs(ctx, id)
}

type cartTargetStore struct {
	mu      sync.Mutex
	history []domain.ConversationRecord
	*writeToolSpy
	products map[string]domain.ProductDetail
	skus     map[string][]domain.ProductSKU
	runs     map[string]domain.AgentRun
	writes   []cartTargetWrite
	canceled bool
	fail     bool
}

func (s *cartTargetStore) GetProduct(_ context.Context, id string) (domain.ProductDetail, bool) {
	p, ok := s.products[id]
	return p, ok
}
func (s *cartTargetStore) ListProductSKUs(_ context.Context, id string) []domain.ProductSKU {
	return s.skus[id]
}
func (s *cartTargetStore) GetAgentRun(_ context.Context, account, id string) (domain.AgentRun, bool) {
	v, ok := s.runs[id]
	return v, ok && v.AccountID == account
}
func (s *cartTargetStore) ListAgentTrace(_ context.Context, account, id string) []domain.AgentTraceEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []domain.AgentTraceEvent{}
	for _, v := range s.traces {
		if v.AccountID == account && v.RunID == id {
			out = append(out, domain.AgentTraceEvent{AccountID: account, RunID: id, Stage: v.Stage, EventType: v.EventType, Status: v.Status, MetadataJSON: v.MetadataJSON})
		}
	}
	return out
}
func (s *cartTargetStore) RecordAgentTrace(_ context.Context, tr domain.AgentTraceInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traces = append(s.traces, tr)
	return nil
}
func (s *cartTargetStore) GetAccount(context.Context, string) (domain.Account, bool) {
	return domain.Account{}, false
}
func (s *cartTargetStore) ListRecentConversationRecords(_ context.Context, account, session string, _ time.Time, n int) []domain.ConversationRecord {
	if account != "acct_test" || session != "session" || n != 5 {
		panic("cart source scope changed")
	}
	return s.history
}
func (s *cartTargetStore) IsRunCanceled(context.Context, string) bool { return s.canceled }
func (s *cartTargetStore) ExecuteToolOperation(ctx context.Context, op domain.ToolOperation) (domain.ToolOperationResult, error) {
	if err := ctx.Err(); err != nil {
		return domain.ToolOperationResult{}, err
	}
	if s.fail {
		return domain.ToolOperationResult{}, fmt.Errorf("isolated execution failure")
	}
	if v, ok := s.operationResults[op.OperationID]; ok {
		v.Replayed = true
		return v, nil
	}
	a := op.Request
	s.writes = append(s.writes, cartTargetWrite{a.ProductID, a.SkuID, a.Quantity})
	p := s.products[a.ProductID]
	cart := domain.Cart{Items: []domain.CartItem{{ProductID: a.ProductID, SkuID: a.SkuID, Name: p.Name, Quantity: a.Quantity}}}
	v := domain.ToolOperationResult{Snapshot: domain.ToolOperationSnapshot{Version: 1, Tool: toolAddCartItem, Cart: &cart}}
	s.operationResults[op.OperationID] = v
	return v, nil
}
func cartTargetFixture(t *testing.T, four bool) (*Runtime, *cartTargetStore, domain.AgentRun, domain.ProductUserSources) {
	t.Helper()
	s := &cartTargetStore{writeToolSpy: newWriteToolSpy(), products: map[string]domain.ProductDetail{}, skus: map[string][]domain.ProductSKU{}, runs: map[string]domain.AgentRun{}}
	ids := []string{"p_digital_020", "p_digital_006", "p_digital_012"}
	names := []string{"Apple MacBook Air 13英寸 M5 16GB 512GB", "Apple MacBook Pro 14英寸 M5 16GB 512GB", "Apple MacBook Pro 16英寸 M5 Pro芯片 32GB 1TB"}
	if four {
		ids = []string{ids[0], ids[1], "p_dummyjson_078", ids[2]}
		names = []string{names[0], names[1], "MacBook Pro 14 英寸深空灰", names[2]}
	}
	now := time.Now()
	prior := domain.AgentRun{RunID: "display", MessageID: "display_message", AccountID: "acct_test", SessionID: "session", Status: domain.RunStatus("completed"), CreatedAt: now, UpdatedAt: now}
	for i, id := range ids {
		p := domain.ProductCard{ProductID: id, SkuID: id + "_1", Name: names[i], Status: "active", StockStatus: "in_stock"}
		s.products[id] = domain.ProductDetail{ProductCard: p, StockQuantity: 100}
		s.skus[id] = []domain.ProductSKU{{ProductID: id, SkuID: p.SkuID, SkuName: p.Name, StockQuantity: 100, StockStatus: "in_stock"}}
		b := domain.AgentBlock{Type: "product_card", Product: &p}
		prior.Blocks = append(prior.Blocks, b)
		prior.Segments = append(prior.Segments, domain.AgentSegment{Type: "text", Text: fmt.Sprintf("%d. %s", i+1, p.Name)}, domain.AgentSegment{Type: "block", Block: &b})
	}
	s.runs[prior.RunID] = prior
	run := domain.AgentRun{RunID: "cart", MessageID: "cart_message", AccountID: prior.AccountID, SessionID: prior.SessionID}
	sources := domain.ProductUserSources{Current: domain.UserMessage{AccountID: run.AccountID, SessionID: run.SessionID, MessageID: run.MessageID}, History: []domain.ConversationRecord{{RunID: prior.RunID, MessageID: prior.MessageID, AccountID: prior.AccountID, SessionID: prior.SessionID, UserQuery: "推荐电脑", CreatedAt: now, UpdatedAt: now}}}
	r := testWriteRuntime(s.writeToolSpy)
	r.replaceStoreForTest(s)
	return r, s, run, sources
}
func cartTargetInvoke(t *testing.T, r *Runtime, run domain.AgentRun, sources domain.ProductUserSources, q string) (reactRunResult, error) {
	t.Helper()
	sources.Current.Content = q
	ctx := withProductUserSources(context.Background(), run, sources.Current, sources.History)
	// Deliberately use retrieval order, different from visible cards in C.
	return r.runFastCartAdd(ctx, run, "当前用户问题："+q+"\n\n相关历史商品：p_dummyjson_078 p_digital_020 p_digital_006 p_digital_012", func(domain.SSEEvent) error { return nil })
}
func TestCartTargetNaturalSelection(t *testing.T) {
	for _, tc := range []struct {
		q, id string
		n     int
		four  bool
	}{
		{"往购物车里加两台14寸 pro", "p_digital_006", 2, false}, {"往购物车里加一台14寸 pro", "p_digital_006", 1, false},
		{"往购物车里添加两台macbook", "", 2, false}, {"往购物车里加一台第四款", "p_digital_012", 1, true},
		{"往购物车里加两台MacBook Pro 16英寸 (M5 Pro芯片)", "p_digital_012", 2, true}, {"往购物车里加两台14寸Pro", "", 2, true},
		{"往购物车里加MacBook Pro 16寸", "p_digital_012", 1, true}, {"往购物车里加一台MacBook Pro 16寸32GB 1TB", "p_digital_012", 1, true},
	} {
		t.Run(tc.q, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, tc.four)
			res, e := cartTargetInvoke(t, r, run, src, tc.q)
			if e != nil {
				t.Fatal(e)
			}
			if tc.id == "" {
				if len(s.writes) != 0 || !strings.Contains(res.LastText, "2") {
					t.Fatalf("ambiguous must retain quantity: %+v %s", s.writes, res.LastText)
				}
				return
			}
			want := cartTargetWrite{tc.id, tc.id + "_1", tc.n}
			if len(s.writes) != 1 || s.writes[0] != want {
				t.Fatalf("want %+v; writes=%+v answer=%s", want, s.writes, res.LastText)
			}
			if len(res.Observations) != 1 || !res.Observations[0].OK {
				t.Fatal(res)
			}
		})
	}
}
func TestCartTargetTraceContainsSelection(t *testing.T) {
	r, s, run, src := cartTargetFixture(t, true)
	_, e := cartTargetInvoke(t, r, run, src, "往购物车里加一台第四款")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, tr := range s.traces {
		if tr.Stage == "cart.selection" {
			var v map[string]any
			if json.Unmarshal([]byte(tr.MetadataJSON), &v) != nil {
				t.Fatal(tr)
			}
			if tr.Status == "ok" && strings.Contains(tr.MetadataJSON, "p_digital_012") && strings.Contains(tr.MetadataJSON, "display") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("missing selected target/provenance trace", s.traces)
	}
}

func legacyCartCatalogSpy(s *writeToolSpy) *legacyCartCatalog {
	p := domain.ProductCard{ProductID: "p_test", Name: "13英寸测试鼠标", SkuID: "sku_test", Status: "active", StockStatus: "in_stock"}
	return &legacyCartCatalog{writeToolSpy: s, catalog: &cartTargetStore{products: map[string]domain.ProductDetail{"p_test": {ProductCard: p, StockQuantity: 1000}}, skus: map[string][]domain.ProductSKU{"p_test": {{ProductID: "p_test", SkuID: "sku_test", StockQuantity: 1000, StockStatus: "in_stock"}}}}}
}

func TestCartTargetSafetyPreflight(t *testing.T) {
	for _, mode := range []string{"cross_account", "cross_session", "stale", "missing_run", "wrong_message", "failed_source", "no_cards", "tool_candidates_only", "outside_turn_window", "missing_catalog", "off_sale", "stock", "sku_stock", "foreign_sku", "missing_sku", "ambiguous_sku", "duplicate_14", "multiple_lists", "ordinal_range", "negation", "example", "reported", "question", "no_authorization", "history_only", "invalid_count", "model_number", "price"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, true)
			q := "往购物车里加两台第四款"
			p := s.products["p_digital_012"]
			display := s.runs["display"]
			switch mode {
			case "cross_account":
				src.History[0].AccountID = "other"
			case "cross_session":
				src.History[0].SessionID = "other"
			case "stale":
				src.History[0].CreatedAt = time.Now().Add(-25 * time.Hour)
			case "missing_run":
				delete(s.runs, "display")
			case "wrong_message":
				display.MessageID = "other"
				s.runs["display"] = display
			case "failed_source":
				display.Status = domain.RunStatusFailed
				s.runs["display"] = display
			case "no_cards":
				display.Segments = nil
				display.Blocks = nil
				s.runs["display"] = display
			case "tool_candidates_only":
				display.Segments = nil
				display.Blocks = nil
				s.runs["display"] = display
				src.History[0].ProductIDs = []string{"p_digital_012"}
				src.History[0].ProductRefs = []domain.ProductCard{p.ProductCard}
			case "outside_turn_window":
				for i := 0; i < 5; i++ {
					h := domain.ConversationRecord{RunID: fmt.Sprint("filler", i), MessageID: fmt.Sprint("filler_message", i), AccountID: run.AccountID, SessionID: run.SessionID, CreatedAt: time.Now()}
					src.History = append(src.History, h)
					s.runs[h.RunID] = domain.AgentRun{RunID: h.RunID, MessageID: h.MessageID, AccountID: h.AccountID, SessionID: h.SessionID, Status: domain.RunStatusCompleted}
				}
			case "missing_catalog":
				delete(s.products, p.ProductID)
			case "off_sale":
				p.Status = "inactive"
				s.products[p.ProductID] = p
			case "stock":
				p.StockQuantity = 1
				s.products[p.ProductID] = p
			case "sku_stock":
				s.skus[p.ProductID][0].StockQuantity = 1
			case "foreign_sku":
				s.skus[p.ProductID][0].ProductID = "other"
			case "missing_sku":
				s.skus[p.ProductID] = nil
			case "ambiguous_sku":
				for i := range display.Blocks {
					display.Blocks[i].Product.SkuID = ""
				}
				s.runs["display"] = display
				sku := s.skus[p.ProductID][0]
				sku.SkuID = "another"
				s.skus[p.ProductID] = append(s.skus[p.ProductID], sku)
			case "duplicate_14":
				q = "往购物车里加两台14寸Pro"
			case "multiple_lists":
				display.Segments = append(display.Segments, domain.AgentSegment{Type: "text", Text: "1. 新列表"}, display.Segments[1])
				s.runs["display"] = display
			case "ordinal_range":
				q = "往购物车里加两台第九款"
			case "negation":
				q = "不要把 p_digital_012 加入购物车"
			case "example":
				q = "例如把 p_digital_012 加入购物车"
			case "reported":
				q = "你说把 p_digital_012 加入购物车"
			case "question":
				q = "如何把 p_digital_012 加入购物车？"
			case "no_authorization":
				q = "第四款"
			case "history_only":
				q = "往购物车里加两台"
				src.History = nil
			case "invalid_count":
				q = "往购物车里加两三台第四款"
			case "model_number":
				q = "往购物车里加M5 Pro 16寸"
			case "price":
				q = "往购物车里加21999元的16寸Pro"
				p.Name += " 21999元"
				s.products[p.ProductID] = p
				s.skus[p.ProductID][0].Price = "21999"
			}
			res, e := cartTargetInvoke(t, r, run, src, q)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "model_number" || mode == "price" {
				if len(s.writes) != 1 || s.writes[0].Quantity != 1 {
					t.Fatalf("numeric spec became count: %+v %s", s.writes, res.LastText)
				}
				return
			}
			if len(s.writes) != 0 || len(s.operations) != 0 || strings.Contains(res.LastText, "已将") {
				t.Fatalf("unsafe write: %+v %v %s", s.writes, s.operations, res.LastText)
			}
		})
	}
}

func TestCartTargetPendingFollowup(t *testing.T) {
	for _, reply := range []string{"第四款", "MacBook Pro 16英寸", "往购物车里加第四款"} {
		t.Run(reply, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, true)
			q := "往购物车里添加两台macbook"
			first, e := cartTargetInvoke(t, r, run, src, q)
			if e != nil || len(s.writes) != 0 {
				t.Fatal(first, e)
			}
			previous := run
			previous.Status = domain.RunStatusCompleted
			previous.Content = first.LastText
			s.runs[previous.RunID] = previous
			src.History = append(src.History, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: q, FinalAnswer: first.LastText, CreatedAt: time.Now()})
			run.RunID = "reply"
			run.MessageID = "reply_message"
			src.Current.MessageID = run.MessageID
			src.Current.Content = reply
			ctx := withProductUserSources(context.Background(), run, src.Current, src.History)
			result, handled, e := r.runNonGuideAction(ctx, run, runPlan{Route: "guide"}, reply, func(domain.SSEEvent) error { return nil })
			// An explicit add request normally has the non-guide planner route.
			if strings.Contains(reply, "购物车") {
				result, handled, e = r.runNonGuideAction(ctx, run, runPlan{Route: "non_guide", Intent: "cart_service"}, reply, func(domain.SSEEvent) error { return nil })
			}
			if e != nil || !handled || len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{"p_digital_012", "p_digital_012_1", 2}) {
				t.Fatalf("lost pending qty/list: %+v %v %v %s", s.writes, handled, e, result.LastText)
			}
		})
	}
}
func TestCartTargetRetryCancelFailureAndMulti(t *testing.T) {
	for _, mode := range []string{"retry", "distinct_request", "canceled_context", "canceled_store", "execute_failure", "emit_failure", "explicit_ids_each", "explicit_ids_default", "ordinals_each", "total_ambiguous", "multi_preflight", "no_implicit_all", "default_no_implicit_all", "deadline"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, true)
			q := "往购物车里加两台第四款"
			ctx := context.Background()
			emit := func(domain.SSEEvent) error { return nil }
			switch mode {
			case "canceled_context":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "canceled_store":
				s.canceled = true
			case "execute_failure":
				s.fail = true
			case "emit_failure":
				emit = func(domain.SSEEvent) error { return fmt.Errorf("delivery failed") }
			case "explicit_ids_default":
				q = "把 p_digital_006 和 p_digital_012 加入购物车"
			case "deadline":
				var cancel context.CancelFunc
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			case "explicit_ids_each":
				q = "把 p_digital_006 和 p_digital_012 各两台加入购物车"
			case "ordinals_each":
				q = "往购物车里加第二款和第四款各两台"
			case "total_ambiguous":
				q = "往购物车里加第二款和第四款总共两台"
			case "multi_preflight":
				q = "把 p_digital_006 和 p_digital_012 各两台加入购物车"
				delete(s.skus, "p_digital_012")
			case "no_implicit_all":
				q = "往购物车里加一台"
			case "default_no_implicit_all":
				q = "往购物车里加"
			}
			src.Current.Content = q
			ctx = withProductUserSources(ctx, run, src.Current, src.History)
			res, e := r.runFastCartAdd(ctx, run, q, emit)
			switch mode {
			case "retry", "distinct_request":
				if e != nil || len(s.writes) != 1 {
					t.Fatal(res, e, s.writes)
				}
				if mode == "distinct_request" {
					run.RunID = "cart2"
					run.MessageID = "message2"
					src.Current.MessageID = run.MessageID
					ctx = withProductUserSources(context.Background(), run, src.Current, src.History)
				}
				res, e = r.runFastCartAdd(ctx, run, q, emit)
				want := 1
				if mode == "distinct_request" {
					want = 2
				}
				if e != nil || len(s.writes) != want || len(res.Observations) != 1 || !res.Observations[0].OK {
					t.Fatal(res, e, s.writes)
				}
				if mode == "retry" && res.Observations[0].Operation.State != "replayed" {
					t.Fatal(res)
				}
			case "explicit_ids_each", "explicit_ids_default", "ordinals_each":
				if e != nil || len(s.writes) != 2 {
					t.Fatal(res, e, s.writes)
				}
				for _, w := range s.writes {
					wantQuantity := 2
					if mode == "explicit_ids_default" {
						wantQuantity = 1
					}
					if w.Quantity != wantQuantity || (w.ProductID != "p_digital_006" && w.ProductID != "p_digital_012") {
						t.Fatal(s.writes)
					}
				}
			default:
				if len(s.writes) != 0 || strings.Contains(res.LastText, "已将") {
					t.Fatal(res, e, s.writes)
				}
			}
		})
	}
}
func TestCartTargetOtherCategoriesAndSKU(t *testing.T) {
	for _, mode := range []string{"default", "explicit_count", "chosen_spec", "sku_ambiguity", "size_boundary"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, false)
			id := "p_digital_006"
			p := s.products[id]
			p.Name = "山川旅行背包 28L 绿色"
			s.products[id] = p
			display := s.runs["display"]
			display.Blocks[1].Product.Name = p.Name
			s.runs["display"] = display
			s.skus[id] = []domain.ProductSKU{{ProductID: id, SkuID: id + "_1", SkuName: p.Name, Specs: map[string]string{"容量": "28L", "颜色": "绿色"}, StockQuantity: 20, StockStatus: "in_stock"}, {ProductID: id, SkuID: id + "_2", SkuName: p.Name, Specs: map[string]string{"容量": "32L", "颜色": "蓝色"}, StockQuantity: 20, StockStatus: "in_stock"}}
			q := "把旅行背包加入购物车"
			n := 1
			sku := id + "_1"
			switch mode {
			case "explicit_count":
				q = "把两件旅行背包加入购物车"
				n = 2
			case "chosen_spec":
				q = "把一件32L旅行背包加入购物车"
				sku = id + "_2"
			case "sku_ambiguity":
				display.Blocks[1].Product.SkuID = ""
				s.runs["display"] = display
			case "size_boundary":
				q = "把8L旅行背包加入购物车"
			}
			res, e := cartTargetInvoke(t, r, run, src, q)
			if e != nil {
				t.Fatal(e)
			}
			if mode == "sku_ambiguity" || mode == "size_boundary" {
				if len(s.writes) != 0 {
					t.Fatal(s.writes)
				}
				return
			}
			if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{id, sku, n}) {
				t.Fatal(res, s.writes)
			}
		})
	}
}

func TestCartTargetPriceIsNotQuantity(t *testing.T) {
	for _, tc := range []struct {
		q string
		n int
	}{
		{"把 p_digital_012 加入购物车，售价1370块钱", 1},
		{"把 p_digital_012 价格21999块 加入购物车 两台", 2},
		{"把21999块的 p_digital_012 加入购物车 一台", 1},
	} {
		t.Run(tc.q, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, true)
			res, e := cartTargetInvoke(t, r, run, src, tc.q)
			if e != nil || len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{"p_digital_012", "", tc.n}) {
				t.Fatal(res, e, s.writes)
			}
		})
	}
}
func TestCartTargetPendingCannotOutliveAuthorization(t *testing.T) {
	for _, mode := range []string{"original_expired", "original_missing", "forged_trace", "current_override", "retry_changed_sku", "cancel_during_status"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, src := cartTargetFixture(t, true)
			if mode == "retry_changed_sku" {
				if _, e := cartTargetInvoke(t, r, run, src, "往购物车里加一台第四款"); e != nil {
					t.Fatal(e)
				}
				p := s.runs["display"]
				p.Blocks[3].Product.SkuID = "replacement"
				s.runs["display"] = p
				s.skus["p_digital_012"][0].SkuID = "replacement"
				res, e := cartTargetInvoke(t, r, run, src, "往购物车里加一台第四款")
				if e != nil || len(s.writes) != 1 || !strings.Contains(res.LastText, "变化") {
					t.Fatal(res, e, s.writes)
				}
				return
			}
			if mode == "cancel_during_status" {
				src.Current.Content = "往购物车里加一台第四款"
				ctx := withProductUserSources(context.Background(), run, src.Current, src.History)
				_, e := r.runFastCartAdd(ctx, run, src.Current.Content, func(e domain.SSEEvent) error {
					if e.Type == "status" {
						s.canceled = true
					}
					return nil
				})
				if e != context.Canceled || len(s.writes) != 0 || len(s.operations) != 0 {
					t.Fatal(e, s.writes)
				}
				return
			}
			q := "往购物车里添加两台macbook"
			res, e := cartTargetInvoke(t, r, run, src, q)
			if e != nil {
				t.Fatal(e)
			}
			prior := run
			prior.Status = domain.RunStatusCompleted
			prior.Content = res.LastText
			s.runs[run.RunID] = prior
			src.History = append(src.History, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: q, FinalAnswer: res.LastText, CreatedAt: time.Now()})
			switch mode {
			case "original_expired":
				src.History[1].CreatedAt = time.Now().Add(-25 * time.Hour)
			case "original_missing":
				src.History[1].UserQuery = "用户只查询推荐，从未授权加购"
			case "forged_trace":
				s.traces = nil
			}
			run.RunID = "reply"
			run.MessageID = "reply_message"
			src.Current.MessageID = run.MessageID
			reply := "第四款"
			if mode == "current_override" {
				reply = "往购物车里加一台第二款"
			}
			src.Current.Content = reply
			ctx := withProductUserSources(context.Background(), run, src.Current, src.History)
			res, _, e = r.runNonGuideAction(ctx, run, runPlan{Route: "guide"}, reply, func(domain.SSEEvent) error { return nil })
			if e != nil {
				t.Fatal(e)
			}
			if mode == "current_override" {
				if len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{"p_digital_006", "p_digital_006_1", 1}) {
					t.Fatal(res, s.writes)
				}
			} else if len(s.writes) != 0 {
				t.Fatal(res, s.writes)
			}
		})
	}
}

func TestCartTargetPersistedTimestampPrecision(t *testing.T) {
	r, s, run, src := cartTargetFixture(t, true)
	run.CreatedAt = time.Now().Truncate(time.Second).Add(600 * time.Millisecond)
	src.History[0].CreatedAt = run.CreatedAt.Round(time.Second)
	res, e := cartTargetInvoke(t, r, run, src, "往购物车里加一台第四款")
	if e != nil || len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{"p_digital_012", "p_digital_012_1", 1}) {
		t.Fatal(res, e, s.writes)
	}
}

func TestCartTargetSKUClarificationRetainsTargetAndCount(t *testing.T) {
	r, s, run, src := cartTargetFixture(t, false)
	id := "p_digital_006"
	p := s.products[id]
	p.Name = "山川旅行背包 28L 绿色"
	s.products[id] = p
	display := s.runs["display"]
	display.Blocks[1].Product.Name = p.Name
	display.Blocks[1].Product.SkuID = ""
	s.runs["display"] = display
	s.skus[id] = []domain.ProductSKU{{ProductID: id, SkuID: "bag_green", Specs: map[string]string{"容量": "28L", "颜色": "绿色"}, StockQuantity: 10, StockStatus: "in_stock"}, {ProductID: id, SkuID: "bag_blue", Specs: map[string]string{"容量": "32L", "颜色": "蓝色"}, StockQuantity: 10, StockStatus: "in_stock"}}
	q := "把两件旅行背包加入购物车"
	blocked, e := cartTargetInvoke(t, r, run, src, q)
	if e != nil || len(s.writes) != 0 || !strings.Contains(blocked.LastText, "规格") {
		t.Fatal(blocked, e, s.writes)
	}
	prior := run
	prior.Status = domain.RunStatusCompleted
	prior.Content = blocked.LastText
	s.runs[run.RunID] = prior
	src.History = append(src.History, domain.ConversationRecord{RunID: run.RunID, MessageID: run.MessageID, AccountID: run.AccountID, SessionID: run.SessionID, UserQuery: q, FinalAnswer: blocked.LastText, CreatedAt: time.Now()})
	run.RunID = "sku_reply"
	run.MessageID = "sku_message"
	src.Current.MessageID = run.MessageID
	src.Current.Content = "蓝色"
	ctx := withProductUserSources(context.Background(), run, src.Current, src.History)
	res, handled, e := r.runNonGuideAction(ctx, run, runPlan{Route: "guide"}, "蓝色", func(domain.SSEEvent) error { return nil })
	if e != nil || !handled || len(s.writes) != 1 || s.writes[0] != (cartTargetWrite{id, "bag_blue", 2}) {
		t.Fatal(res, handled, e, s.writes)
	}
}
