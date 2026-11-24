package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// A displayed candidate is evidence of identity/order, never permission to write.
// Permission comes only from the current positive request (or a bounded pending
// request whose original user message is revalidated).
type cartCandidate struct {
	Product   domain.ProductCard `json:"product"`
	RunID     string             `json:"source_run_id"`
	MessageID string             `json:"source_message_id"`
	List      int                `json:"display_list"`
	Position  int                `json:"display_position"`
	Catalog   bool               `json:"current_catalog,omitempty"`
}
type cartSelection struct {
	Candidates       []cartCandidate `json:"candidates"`
	Targets          []cartTarget    `json:"targets,omitempty"`
	Quantity         int             `json:"quantity"`
	ExplicitQuantity bool            `json:"explicit_quantity"`
	Basis            string          `json:"selection_basis"`
	Reason           string          `json:"blocking_reason,omitempty"`
	OriginRunID      string          `json:"origin_run_id"`
	OriginMessageID  string          `json:"origin_message_id"`
	OriginQuery      string          `json:"origin_query"`
	Pending          bool            `json:"pending"`
	CatalogAnchor    string          `json:"catalog_anchor,omitempty"`
	CatalogComplete  bool            `json:"catalog_scope_complete,omitempty"`
}
type cartTarget struct {
	ProductID      string              `json:"product_id"`
	SkuID          string              `json:"sku_id"`
	ValidatedSkuID string              `json:"validated_sku_id"`
	Specs          []cartSKUConstraint `json:"sku_constraints,omitempty"`
}

var cartOrdinal = regexp.MustCompile(`第\s*([0-9零〇一二两三四五六七八九十百]+)\s*(?:款|个|件|台)`)
var cartListStart = regexp.MustCompile(`(?:^|\n)\s*(?:1[.、．]|一[、．])\s*`)
var cartWords = regexp.MustCompile(`[a-z]+[0-9]+[a-z]*|[a-z]+|[0-9]+(?:\.[0-9]+)?(?:英寸|gb|tb|cm|mm|元)?|[\p{Han}]+`)
var cartUnits = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*(英寸|寸|gb|tb|cm|mm|元)`)

// A monetary use of 块 is not a purchase count. Leave ordinary "两块肥皂"
// to the existing strict quantity parser; only explicit price grammar is masked.
var cartMoney = regexp.MustCompile(`(?:(?:价格|售价|单价|预算)(?:为|是)?\s*|[￥¥]\s*)([0-9]+(?:\.[0-9]+)?)\s*(?:块钱?|元)|([0-9]+(?:\.[0-9]+)?)\s*块钱|([0-9]+(?:\.[0-9]+)?)\s*块(?:的|那款|那个|这款|这个)`)

func cartTargetQuantity(q string) (int, bool, *toolArgumentError) {
	return cartAddQuantity(cartMoney.ReplaceAllString(currentActionQuery(q), ""))
}

var cartModelSuffix = regexp.MustCompile(`([a-z]+[0-9]+)\s+([a-z]+)\b`)

func cartNormalize(s string) string {
	s = strings.ToLower(s)
	s = cartUnits.ReplaceAllStringFunc(s, func(v string) string { return strings.ReplaceAll(strings.ReplaceAll(v, " ", ""), "寸", "英寸") })
	s = strings.ReplaceAll(s, "英英寸", "英寸")
	return cartModelSuffix.ReplaceAllString(s, "${1}${2}")
}
func cartCompact(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '.' {
			return r
		}
		return -1
	}, cartNormalize(s))
}
func cartDescriptors(q string) []string {
	q = cartMoney.ReplaceAllString(q, "")
	q = productIDPattern.ReplaceAllString(q, "")
	q = strings.NewReplacer("刚才推荐的", " ", "之前推荐的", " ", "刚才", " ", "之前", " ", "推荐的", " ", "版本", " ", "给我", " ", "为我", " ").Replace(q)
	q = cartOrdinal.ReplaceAllString(q, "")
	q = cartNamedCountPattern.ReplaceAllString(q, "")
	q = cartCountPattern.ReplaceAllString(q, "")
	q = cartPrefixAddPattern.ReplaceAllString(q, "")
	q = strings.NewReplacer("加入购物车", " ", "加到购物车", " ", "放进购物车", " ", "加购物车", " ", "购物车", " ", "加购", " ", "添加", " ", "加入", " ", "帮我", " ", "请", " ", "把", " ", "各", " ", "这款", " ", "该商品", " ", "该", " ", "商品", " ", "数量", " ", "芯片", " ", "内存", " ", "存储", " ", "硬盘", " ", "的", " ", "吧", " ", "了", " ").Replace(q)
	tokens := cartWords.FindAllString(cartNormalize(q), -1)
	out := []string{}
	for _, token := range tokens {
		if !containsString([]string{"和", "与", "以及", "总共", "加"}, token) {
			out = append(out, token)
		}
	}
	return out
}
func cartMatches(tokens []string, text string) bool {
	text = cartNormalize(text)
	for _, tok := range tokens {
		token := cartCompact(tok)
		if token == "" {
			continue
		}
		pattern := regexp.QuoteMeta(token)
		compact := cartCompact(text)
		if token[0] >= '0' && token[0] <= '9' {
			pattern = `(?:^|[^0-9])` + pattern
		}
		if token[0] >= 'a' && token[0] <= 'z' {
			// Keep word boundaries so "pro" does not select "projector".
			pattern = `(?:^|[^a-z])` + pattern + `(?:$|[^a-z0-9])`
			compact = text
		}
		if !regexp.MustCompile(pattern).MatchString(compact) && !cartJoinedName(token, text) {
			return false
		}
	}
	return true
}

// Keep conditional, quoted, interrogative and tentative writes out of the
// deterministic cart path. Shopping preference tools do not use this guard.
func nonAffirmativeCartRequest(text string) bool {
	return strings.ContainsAny(text, "?？“”\"") || strings.HasSuffix(strings.TrimRight(strings.TrimSpace(text), "。！!"), "吗") ||
		strings.HasSuffix(strings.TrimSpace(text), "呢") ||
		containsAny(text, []string{"你说", "他说", "她说", "有人说", "据说", "助手说"}) ||
		containsAny(text, []string{"如果", "假如", "要是", "除非", "尽量", "最好", "优先", "倾向", "不太想"})
}

func cartPositive(q string) bool {
	if ((strings.Contains(q, "刚才") || strings.Contains(q, "之前")) && cartAddRequest(q) && !cartCurrentDirective.MatchString(strings.TrimSpace(q))) || nonAffirmativeCartRequest(q) || cartPastCommand.MatchString(strings.TrimSpace(q)) || cartCompletedAdd.MatchString(strings.TrimSpace(q)) || containsAny(q, []string{"不要", "别加", "不加", "取消", "示例", "例如", "比如", "已经", "说过", "能否", "能不能", "可不可以", "如何", "怎么", "不用", "不是", "除了", "不选", "还是", "或者", "任选", "随便"}) {
		return false
	}
	return true
}

// Read the persisted client display, not ProductIDs, tool retrievals, model prose
// or summaries. Segment order is also what the clients render. A restarted
// numbered list separates lists; no grouping is taken from retrieval order.
func displayedCartCandidates(prior domain.AgentRun) []cartCandidate {
	out := []cartCandidate{}
	list, pos := 0, 0
	add := func(b *domain.AgentBlock) {
		if b == nil || b.Type != "product_card" || b.Product == nil || b.Product.ProductID == "" {
			return
		}
		pos++
		out = append(out, cartCandidate{Product: *b.Product, RunID: prior.RunID, MessageID: prior.MessageID, List: list, Position: pos})
	}
	if len(prior.Segments) > 0 {
		for _, seg := range prior.Segments {
			if seg.Type == "text" && cartListStart.MatchString(seg.Text) && pos > 0 {
				list++
				pos = 0
			}
			if seg.Type == "block" {
				add(seg.Block)
			}
		}
	} else {
		for i := range prior.Blocks {
			add(&prior.Blocks[i])
		}
	}
	return out
}
func (r *Runtime) cartSources(ctx context.Context, run domain.AgentRun) (domain.ProductUserSources, []cartCandidate, error) {
	sources, err := r.productUserSources(ctx, run)
	if err != nil {
		return sources, nil, err
	}
	if run.SessionID == "" || run.AccountID == "" {
		return sources, nil, fmt.Errorf("missing account/session")
	}
	hours, turns := r.intConfig(ctx, "memory.window_hours", 24), r.intConfig(ctx, "memory.window_turns", 5)
	if hours <= 0 {
		hours = 24
	}
	if turns <= 0 {
		turns = 5
	}
	// Keep the existing window even when a caller supplied stale history.
	// agent_runs DATETIME is second precision; CreateRun may still carry the
	// pre-insert fractional timestamp, whereas history is read back from SQL.
	if len(sources.History) > turns {
		sources.History = sources.History[len(sources.History)-turns:]
	}
	out := []cartCandidate{}
	valid := []domain.ConversationRecord{}
	for _, h := range sources.History {
		if h.AccountID != run.AccountID || h.SessionID != run.SessionID || h.CreatedAt.IsZero() || h.CreatedAt.Before(time.Now().Add(-time.Duration(hours)*time.Hour)) || (!run.CreatedAt.IsZero() && h.CreatedAt.After(run.CreatedAt.Round(time.Second))) {
			continue
		}
		prior, ok := r.store.GetAgentRun(ctx, run.AccountID, h.RunID)
		if !ok || prior.AccountID != run.AccountID || prior.SessionID != run.SessionID || prior.MessageID != h.MessageID || prior.RunID != h.RunID || string(prior.Status) != "completed" {
			continue
		}
		valid = append(valid, h)
		out = append(out, displayedCartCandidates(prior)...)
	}
	sources.History = valid
	return sources, out, nil
}
func (r *Runtime) pendingCartSelection(ctx context.Context, run domain.AgentRun, sources domain.ProductUserSources) (cartSelection, bool) {
	if len(sources.History) == 0 {
		return cartSelection{}, false
	}
	last := sources.History[len(sources.History)-1]
	traces := r.store.ListAgentTrace(ctx, run.AccountID, last.RunID)
	for i := len(traces) - 1; i >= 0; i-- {
		tr := traces[i]
		if tr.Stage != "cart.selection" || tr.EventType != "resolve" {
			continue
		}
		var prev cartSelection
		if json.Unmarshal([]byte(tr.MetadataJSON), &prev) != nil || !prev.Pending {
			return cartSelection{}, false
		}
		for _, h := range sources.History {
			if h.RunID == prev.OriginRunID && h.MessageID == prev.OriginMessageID && h.UserQuery == prev.OriginQuery && cartAddRequest(h.UserQuery) && cartPositive(h.UserQuery) {
				n, explicit, e := cartTargetQuantity(h.UserQuery)
				if e == nil && n == prev.Quantity && explicit == prev.ExplicitQuantity {
					return prev, true
				}
			}
		}
		return cartSelection{}, false
	}
	return cartSelection{}, false
}
func (r *Runtime) cartContinuation(ctx context.Context, run domain.AgentRun, q string) bool {
	if cartAddRequest(q) || !cartPositive(q) {
		return false
	}
	// A textual pending marker is only a cheap gate. Authorization is still
	// established below from server trace plus the original raw user message.
	sourceHint, sourceErr := r.productUserSources(ctx, run)
	if sourceErr != nil || len(sourceHint.History) == 0 {
		return false
	}
	hint := sourceHint.History[len(sourceHint.History)-1]
	answerHint := hint.FinalAnswer
	if answerHint == "" {
		if _, ok := productUserScopeForRun(ctx, run); ok {
			return false
		}
		previous, ok := r.store.GetAgentRun(ctx, run.AccountID, hint.RunID)
		if !ok || previous.AccountID != run.AccountID || previous.SessionID != run.SessionID || previous.MessageID != hint.MessageID {
			return false
		}
		answerHint = previous.Content
	}
	if !strings.Contains(answerHint, "本次新增数量保留为") {
		return false
	}
	// This is a routing hint only, including expired pending selections. The
	// resolver revalidates scope, age, original authorization and quantity;
	// failed validation must clarify rather than fall through to a free write.
	last := sourceHint.History[len(sourceHint.History)-1]
	traces := r.store.ListAgentTrace(ctx, run.AccountID, last.RunID)
	for i := len(traces) - 1; i >= 0; i-- {
		tr := traces[i]
		if tr.Stage != "cart.selection" || tr.EventType != "resolve" {
			continue
		}
		var pending cartSelection
		if json.Unmarshal([]byte(tr.MetadataJSON), &pending) != nil || !pending.Pending {
			return false
		}
		if cartOrdinal.MatchString(q) {
			return true
		}
		if len(pending.Targets) == 1 {
			for _, token := range cartDescriptors(q) {
				if cartHasUnit(token) || strings.HasSuffix(token, "色") || cartSpecHint(q, token) != "" {
					return true
				}
			}
		}
		ids := productIDsFromText(q)
		tokens := cartDescriptors(q)
		catalog := r.storeDependencies().catalog
		for _, c := range pending.Candidates {
			if containsString(ids, c.Product.ProductID) || (len(tokens) > 0 && cartMatches(tokens, c.Product.Name)) {
				return true
			}
			if len(tokens) > 0 {
				p, ok := catalog.GetProduct(ctx, c.Product.ProductID)
				if !ok {
					continue
				}
				text := p.Name
				for _, sku := range catalog.ListProductSKUs(ctx, c.Product.ProductID) {
					for _, value := range sku.Specs {
						text += " " + value
					}
				}
				if cartMatches(tokens, text) {
					return true
				}
			}
		}
		return false
	}
	return false
}
func (r *Runtime) resolveCartSelection(ctx context.Context, run domain.AgentRun, query string) (cartSelection, string, *toolArgumentError, error) {
	q := currentActionQuery(query)
	ctx, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	facts := cartFactsReader{runtime: r, cache: map[string]cartProductFacts{}}
	sel := cartSelection{OriginRunID: run.RunID, OriginMessageID: run.MessageID, OriginQuery: q}
	if err := ctx.Err(); err != nil {
		return sel, "", nil, err
	}
	if r.store.IsRunCanceled(ctx, run.RunID) {
		return sel, "", nil, context.Canceled
	}
	if !cartPositive(q) {
		sel.Reason = "not_positive_authorization"
		return sel, "这句话不能确认本次加购授权，请明确说明要加入哪款商品。", nil, nil
	}
	ids := productIDsFromText(q)
	for _, id := range ids {
		raw, _ := json.Marshal(map[string]any{"product_id": id})
		if _, err := decodeWriteToolArguments(toolAddCartItem, raw); err != nil {
			sel.Reason = "invalid_product_id"
			return sel, "", err, nil
		}
	}
	sources, candidates, sourceErr := r.cartSources(ctx, run)
	if ctx.Err() != nil {
		return sel, "", nil, ctx.Err()
	}
	sel.Candidates = candidates
	var quantityErr *toolArgumentError
	sel.Quantity, sel.ExplicitQuantity, quantityErr = cartTargetQuantity(q)
	if quantityErr != nil {
		sel.Reason = "invalid_quantity"
		return sel, "", quantityErr, nil
	}
	pending, hasPending := r.pendingCartSelectionIfAvailable(ctx, run, sources, sourceErr)
	if hasPending && !cartAddRequest(q) {
		for _, c := range pending.Candidates {
			if c.Catalog {
				candidates = append(candidates, c)
			}
		}
		sel.Candidates = candidates
	}

	refersPending := cartOrdinal.MatchString(q)
	for _, candidate := range pending.Candidates {
		if len(pending.Targets) > 0 {
			matchesTarget := false
			for _, target := range pending.Targets {
				if target.ProductID == candidate.Product.ProductID {
					matchesTarget = true
				}
			}
			if !matchesTarget {
				continue
			}
		}
		if containsString(ids, candidate.Product.ProductID) || (len(cartDescriptors(q)) > 0 && cartMatches(cartDescriptors(q), candidate.Product.Name)) {
			refersPending = true
		}
	}
	if hasPending && !sel.ExplicitQuantity && refersPending {
		sel.Quantity = pending.Quantity
		sel.ExplicitQuantity = pending.ExplicitQuantity
		sel.OriginRunID, sel.OriginMessageID, sel.OriginQuery = pending.OriginRunID, pending.OriginMessageID, pending.OriginQuery
	}
	if !cartAddRequest(q) {
		if !hasPending {
			sel.Reason = "missing_add_authorization"
			return sel, "请先说明要加入购物车的商品。", nil, nil
		}
		if !sel.ExplicitQuantity {
			sel.Quantity = pending.Quantity
			sel.ExplicitQuantity = pending.ExplicitQuantity
		}
		sel.OriginRunID, sel.OriginMessageID, sel.OriginQuery = pending.OriginRunID, pending.OriginMessageID, pending.OriginQuery
	}
	if !cartAddRequest(q) && hasPending && len(pending.Targets) == 1 {
		old := pending.Targets[0]
		sel.Basis = "pending_product"
		sel.Targets = []cartTarget{{ProductID: old.ProductID, SkuID: old.SkuID}}
	} else if len(ids) > 0 {
		sel.Basis = "explicit_id"
		// Legacy ID entry keeps its existing empty-SKU operation slot; validate the
		// same deterministic legacy SKU below rather than changing replay identity.
		for _, id := range ids {
			sel.Targets = append(sel.Targets, cartTarget{ProductID: id})
		}
	} else {
		if sourceErr != nil || (len(candidates) == 0 && cartOrdinal.MatchString(q)) {
			sel.Reason = "missing_reliable_candidates"
			return sel, "没有找到本会话有效的推荐商品卡片，请重新展示候选或点选商品后加购。", nil, nil
		}
		// Continuation uses the pending request's bounded candidate list, so an
		// intervening clarification without cards cannot silently retarget a list.
		if !cartAddRequest(q) && hasPending {
			bounded := []cartCandidate{}
			for _, c := range candidates {
				for _, old := range pending.Candidates {
					if len(pending.Targets) > 0 {
						allowed := false
						for _, target := range pending.Targets {
							if target.ProductID == c.Product.ProductID {
								allowed = true
							}
						}
						if !allowed {
							continue
						}
					}
					if c.RunID == old.RunID && c.List == old.List && c.Position == old.Position && c.Product.ProductID == old.Product.ProductID {
						bounded = append(bounded, c)
						break
					}
				}
			}
			candidates = bounded
			sel.Candidates = candidates
		}
		ords := cartOrdinal.FindAllStringSubmatch(q, -1)
		selected := []cartCandidate{}
		if len(ords) > 0 {
			sel.Basis = "display_ordinal"
			// An unqualified ordinal refers to the latest displayed recommendation.
			// Explicit references to older lists are not guessed.
			latest := ""
			lists := map[int]bool{}
			if len(candidates) > 0 {
				latest = candidates[len(candidates)-1].RunID
			}
			for _, c := range candidates {
				if c.RunID == latest {
					lists[c.List] = true
				}
			}
			if len(lists) != 1 || containsAny(q, []string{"上次", "前面", "上一个"}) {
				sel.Reason = "ambiguous_display_list"
			} else {
				for _, o := range ords {
					n, ok := parseCartCount(o[1])
					found := false
					if ok {
						for _, c := range candidates {
							if c.RunID == latest && c.Position == n {
								selected = append(selected, c)
								found = true
								break
							}
						}
					}
					if !found {
						sel.Reason = "ordinal_out_of_range"
					}
				}
			}
		} else {
			sel.Basis = "name_specification"
			tokens := cartDescriptors(q)
			selectNames := func(values []cartCandidate) error {
				for _, c := range values {
					f := facts.get(ctx, c.Product.ProductID)
					if f.Err != nil {
						return f.Err
					}
					if !f.Found {
						continue
					}
					_, conflicts := cartSpecAnalysis(q, tokens, f.Product, f.SKUs)
					if len(tokens) > 0 && len(conflicts) == 0 {
						selected = append(selected, c)
					}
				}
				return nil
			}
			if err := selectNames(candidates); err != nil {
				if ctx.Err() != nil {
					return sel, "", nil, ctx.Err()
				}
				sel.Reason = "catalog_query_failed"
				return sel, "商品目录查询失败，尚未加购，请稍后重试。", nil, nil
			}
			if len(selected) == 0 && cartAddRequest(q) && len(tokens) > 0 {
				sel.CatalogAnchor = cartCatalogAnchor(tokens)
				queried, reason, err := r.cartCatalogCandidates(ctx, run, tokens)
				if reason != "" {
					sel.Reason = reason
					if err != nil && ctx.Err() != nil {
						return sel, "", nil, ctx.Err()
					}
					if reason == "catalog_reader_unavailable" || reason == "catalog_query_failed" {
						return sel, "商品目录查询失败，当前无法确认商品，尚未加购。", nil, nil
					}
					if reason == "catalog_scope_incomplete" {
						return sel, "目录匹配范围较大，无法证明商品唯一。请补充完整型号或规格；本次新增数量保留为" + fmt.Sprint(sel.Quantity) + "件。", nil, nil
					}
					return sel, "请补充商品名称或型号，尚未加购；本次新增数量保留为" + fmt.Sprint(sel.Quantity) + "件。", nil, nil
				}
				sel.CatalogComplete = true
				sel.Basis = "catalog_name"
				candidates = queried
				sel.Candidates = candidates
				if err = selectNames(candidates); err != nil {
					if ctx.Err() != nil {
						return sel, "", nil, ctx.Err()
					}
					sel.Reason = "catalog_query_failed"
					return sel, "商品目录查询失败，尚未加购，请稍后重试。", nil, nil
				}
				if len(selected) == 0 {
					sel.Reason = "catalog_no_match"
					return sel, "当前目录在已核对的名称/型号范围内未匹配到该商品，请核对名称或型号；尚未加购。", nil, nil
				}
			}
		}

		seen := map[string]bool{}
		unique := []cartCandidate{}
		// Prefer latest presentation of the same product, not first retrieval hit.
		for i := len(selected) - 1; i >= 0; i-- {
			c := selected[i]
			if !seen[c.Product.ProductID] {
				seen[c.Product.ProductID] = true
				unique = append([]cartCandidate{c}, unique...)
			}
		}
		if sel.Reason != "" || len(unique) == 0 || (len(ords) == 0 && len(unique) > 1) {
			if sel.Reason == "" {
				sel.Reason = "ambiguous_target"
			}
			sel.Pending = true
			return sel, cartSelectionQuestion(sel), nil, nil
		}
		for _, c := range unique {

			sel.Targets = append(sel.Targets, cartTarget{ProductID: c.Product.ProductID, SkuID: c.Product.SkuID})
		}
	}
	if sel.ExplicitQuantity && len(sel.Targets) > 1 && (!strings.Contains(q, "各") || strings.Contains(q, "总共")) {
		sel.Reason = "ambiguous_quantity_mapping"
		return sel, "", &toolArgumentError{Code: "invalid_value", Field: "quantity", Reason: "数量无法可靠对应多个商品，请分别说明每个商品要新增几件；若每种同量，请明确说各加几件"}, nil
	}
	// All targets pass preflight before binding an operation or doing any write.
	for i := range sel.Targets {
		t := &sel.Targets[i]

		f := facts.get(ctx, t.ProductID)
		if f.Err != nil {
			if ctx.Err() != nil {
				return sel, "", nil, ctx.Err()
			}
			sel.Reason = "catalog_query_failed"
			return sel, "商品或规格查询失败，尚未加购，请稍后重试。", nil, nil
		}
		p, skus := f.Product, f.SKUs
		if !f.Found || p.Status != "active" {
			sel.Reason = "product_unavailable"
			return sel, "商品不存在或已不可售，请重新选择。", nil, nil
		}
		if p.StockQuantity < sel.Quantity || p.StockStatus == "out_of_stock" {
			sel.Reason = "insufficient_stock"
			return sel, "所选商品库存不足，尚未加购。", nil, nil
		}
		if len(skus) == 0 {
			sel.Reason = "sku_unavailable"
			return sel, "未能确认可售规格，尚未加购，请重新选择规格。", nil, nil
		}
		constraints, conflicts := cartSpecAnalysis(q, cartDescriptors(q), p, skus)
		if len(conflicts) > 0 {
			sel.Reason = "conflicting_selectors"
			return sel, "已定位商品“" + p.Name + "”，但名称/型号或所指对象与当前选择冲突（" + strings.Join(conflicts, "、") + "），尚未加购。请核对商品选择。", nil, nil
		}
		if !cartAddRequest(q) && hasPending {
			for _, old := range pending.Targets {
				if old.ProductID == t.ProductID {
					constraints = mergeCartSpecs(old.Specs, constraints)
				}
			}
		}
		t.Specs = constraints
		for _, constraint := range constraints {
			if cartAmbiguousSpec(constraint, skus) {
				sel.Reason = "ambiguous_sku_constraint"
				sel.Pending = true
				return sel, "已确定商品“" + p.Name + "”，请说明“" + constraint.Value + "”指哪项规格（" + strings.Join(constraint.Keys, " / ") + "），可回复具体规格名称和数值；本次新增数量保留为" + fmt.Sprint(sel.Quantity) + "件。", nil, nil
			}
		}
		matches := []domain.ProductSKU{}
		for _, sku := range skus {
			if sku.ProductID != t.ProductID {
				continue
			}
			compatible := true
			for _, c := range constraints {
				if !cartSKUHas(sku, c) {
					compatible = false
					break
				}
			}
			if compatible {
				matches = append(matches, sku)
			}
		}
		if len(matches) == 0 {
			sel.Reason = "spec_no_match"
			sel.Pending = true
			return sel, "已确定商品“" + p.Name + "”，但没有符合本次要求的规格，尚未加购。请核对容量、内存或颜色；本次新增数量保留为" + fmt.Sprint(sel.Quantity) + "件。", nil, nil
		}
		if sel.Basis == "explicit_id" && len(constraints) == 0 {
			// Preserve the old empty-SKU canonical operation only if the user
			// supplied no SKU constraint. The same chosen legacy SKU is checked.
			t.ValidatedSkuID = matches[0].SkuID
			for _, sku := range matches {
				if sku.SkuID < t.ValidatedSkuID {
					t.ValidatedSkuID = sku.SkuID
				}
			}
		} else {
			preferred := t.SkuID
			if sel.Basis == "catalog_name" {
				preferred = p.SkuID
			}
			chosen := ""
			preferredExists := false
			for _, sku := range skus {
				if sku.ProductID == t.ProductID && sku.SkuID == preferred {
					preferredExists = true
				}
			}
			for _, sku := range matches {
				if sku.SkuID == preferred {
					chosen = preferred
				}
			}
			if preferred != "" && !preferredExists && len(constraints) == 0 {
				sel.Reason = "stale_display_sku"
				return sel, "展示规格已失效，请重新选择规格，尚未加购。", nil, nil
			}
			if chosen == "" && len(matches) == 1 {
				chosen = matches[0].SkuID
			}
			if chosen == "" {
				sel.Reason = "ambiguous_sku"
				sel.Pending = true
				return sel, cartSKUQuestion(p, matches, sel.Quantity), nil, nil
			}
			t.SkuID = chosen
			t.ValidatedSkuID = chosen
		}

		valid := false
		for _, sku := range skus {
			if sku.SkuID == t.ValidatedSkuID && sku.ProductID == t.ProductID && sku.StockQuantity >= sel.Quantity && sku.StockStatus != "out_of_stock" {
				valid = true
			}
		}
		if !valid {
			sel.Reason = "sku_unavailable"
			return sel, "所选规格库存不足或不属于该商品，尚未加购。", nil, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return sel, "", nil, err
	}
	// A retry may replay the same operation; it cannot silently create a new
	// SKU slot after catalogue/display changes within the same request.
	if run.SessionID != "" && run.MessageID != "" {
		for _, tr := range r.store.ListAgentTrace(ctx, run.AccountID, run.RunID) {
			if tr.Stage != "cart.selection" || tr.Status != "ok" {
				continue
			}
			var old cartSelection
			if json.Unmarshal([]byte(tr.MetadataJSON), &old) != nil {
				continue
			}
			oldTargets := append([]cartTarget{}, old.Targets...)
			newTargets := append([]cartTarget{}, sel.Targets...)
			for i := range oldTargets {
				oldTargets[i].Specs = nil
			}
			for i := range newTargets {
				newTargets[i].Specs = nil
			}
			a, _ := json.Marshal(oldTargets)
			b, _ := json.Marshal(newTargets)
			if string(a) != string(b) || old.Quantity != sel.Quantity {
				sel.Reason = "retry_selection_conflict"
				return sel, "同一请求的目标或规格发生变化，未重复加购。请重新发起明确的加购请求。", nil, nil
			}
		}
	}
	return sel, "", nil, nil
}
func (r *Runtime) pendingCartSelectionIfAvailable(ctx context.Context, run domain.AgentRun, sources domain.ProductUserSources, sourceErr error) (cartSelection, bool) {
	if sourceErr != nil {
		return cartSelection{}, false
	}
	return r.pendingCartSelection(ctx, run, sources)
}
func cartSelectionQuestion(sel cartSelection) string {
	labels := []string{}
	seen := map[string]bool{}
	for _, c := range sel.Candidates {
		key := fmt.Sprintf("%s/%d/%d", c.RunID, c.List, c.Position)
		if seen[key] {
			continue
		}
		seen[key] = true
		if c.Catalog {
			labels = append(labels, c.Product.Name)
		} else {
			labels = append(labels, fmt.Sprintf("第%d款 %s", c.Position, c.Product.Name))
		}
	}
	if sel.Reason == "ambiguous_display_list" {
		return fmt.Sprintf("本次新增数量保留为%d件。所指推荐列表不明确，请补充商品名称及规格，或重新展示要选择的列表。候选为：%s。", sel.Quantity, strings.Join(labels, "；"))
	}
	return fmt.Sprintf("本次新增数量保留为%d件。请确认具体哪款：%s。", sel.Quantity, strings.Join(labels, "；"))
}
func (r *Runtime) traceCartSelection(ctx context.Context, run domain.AgentRun, sel cartSelection) {
	raw, _ := json.Marshal(sel)
	meta := map[string]any{}
	_ = json.Unmarshal(raw, &meta)
	status := "ok"
	if sel.Reason != "" {
		status = "blocked"
	}
	r.trace(ctx, run, "cart.selection", "resolve", "", status, 0, "", meta)
}
