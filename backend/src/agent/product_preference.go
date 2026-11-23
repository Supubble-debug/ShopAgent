package agent

// A model proposes intent; the server owns provenance, modality vetoes, catalog
// identity, application, and final status. State is per-run, never a user profile.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

type preferenceClaim struct {
	Action          string `json:"action"`
	Object          string `json:"object"`
	Scope           string `json:"scope"`
	SourceMessageID string `json:"source_message_id"`
	Quote           string `json:"quote"`
	Condition       string `json:"condition"`
}
type preferenceDecision struct {
	Claim               preferenceClaim `json:"claim"`
	ContextRunID        string          `json:"context_run_id"`
	ProductIDs          []string        `json:"product_ids"`
	SelectionProductIDs []string        `json:"selection_product_ids"`
	Names               []string        `json:"names"`
	Status              string          `json:"status"`
	Code                string          `json:"code,omitempty"`
}
type productPreferenceState struct {
	mu           sync.Mutex
	requirements map[string]productRequirementResolution
	resolved     bool
	effective    []userExclusion
}

func preferenceState(ctx context.Context, run domain.AgentRun) *productPreferenceState {
	if scope, ok := productUserScopeForRun(ctx, run); ok {
		return scope.Preferences
	}
	return nil
}

func (s *productPreferenceState) cachedRequirements(sources domain.ProductUserSources, query string) (productRequirementResolution, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, ok := s.requirements[productRequirementCacheKey(sources, query)]
	return result, ok
}

func (s *productPreferenceState) rememberRequirements(sources domain.ProductUserSources, query string, result productRequirementResolution) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.requirements == nil {
		s.requirements = map[string]productRequirementResolution{}
	}
	s.requirements[productRequirementCacheKey(sources, query)] = result
}

func preferenceSignal(text string) bool {
	return containsAny(text, []string{"不", "别", "算了", "排除", "放弃", "换掉", "放下", "略过", "跳过", "断念", "避开"})
}
func exactPreferenceTerm(text, term string) bool {
	return literalPreferenceSpan(text, term) >= 0
}

// ASCII object tokens must have word boundaries: Air != chair or airpods.
func literalPreferenceSpan(text, term string) int {
	text = strings.ToLower(text)
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" {
		return -1
	}
	for offset := 0; offset <= len(text)-len(term); {
		i := strings.Index(text[offset:], term)
		if i < 0 {
			return -1
		}
		i += offset
		word := func(r rune) bool { return r < 128 && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') }
		a, b := []rune(term), []rune(text[:i])
		tail := []rune(text[i+len(term):])
		if (len(b) == 0 || !word(a[0]) || !word(b[len(b)-1])) && (len(tail) == 0 || !word(a[len(a)-1]) || !word(tail[0])) {
			return i
		}
		offset = i + len(term)
	}
	return -1
}

func validatePreferenceSources(run domain.AgentRun, sources domain.ProductUserSources) error {
	if sources.Current.AccountID != "" && sources.Current.AccountID != run.AccountID || sources.Current.SessionID != "" && run.SessionID != "" && sources.Current.SessionID != run.SessionID || run.MessageID != "" && sources.Current.MessageID != run.MessageID {
		return errors.New("current source identity mismatch")
	}
	seen := map[string]bool{sources.Current.MessageID: true}
	for _, h := range sources.History {
		if h.AccountID != "" && h.AccountID != run.AccountID || h.SessionID != "" && run.SessionID != "" && h.SessionID != run.SessionID {
			return errors.New("history source identity mismatch")
		}
		if h.MessageID != "" && seen[h.MessageID] {
			return errors.New("duplicate source message ID")
		}
		seen[h.MessageID] = true
	}
	return nil
}
func preferenceModality(text string) string {
	if containsAny(text, []string{"如果", "假如", "要是", "除非"}) {
		return "conditional"
	}
	if strings.ContainsAny(text, "?？") || strings.HasSuffix(strings.TrimRight(strings.TrimSpace(text), "。！!"), "吗") || strings.HasSuffix(strings.TrimSpace(text), "呢") {
		return "question"
	}
	if strings.ContainsAny(text, "“”\"") || containsAny(text, []string{"你说", "他说", "她说", "有人说", "据说", "助手说"}) {
		return "reported"
	}
	if containsAny(text, []string{"尽量", "最好", "优先", "倾向", "不太想"}) {
		return "soft_preference"
	}
	return ""
}
func (r *Runtime) preferenceContextProducts(ctx context.Context, history []domain.ConversationRecord) (string, []domain.ProductCard, error) {
	for i := len(history) - 1; i >= 0; i-- {
		ids := append([]string{}, history[i].ProductIDs...)
		for _, e := range history[i].ToolEvidence {
			if e.Speaker == "tool" && e.Status == "ok" {
				ids = append(ids, e.ProductIDs...)
			}
		}
		ids = uniqueNonEmpty(ids)
		if len(ids) == 0 {
			continue
		}
		if len(ids) > 20 {
			return "", nil, errors.New("selection context exceeds 20 catalog objects")
		}
		cards := []domain.ProductCard{}
		catalog := r.storeDependencies().catalog
		for _, id := range ids {
			if ctx.Err() != nil {
				return "", nil, ctx.Err()
			}
			p, ok := catalog.GetProduct(ctx, id)
			if !ok || p.ProductID != id {
				return "", nil, errors.New("selection catalog object unavailable")
			}
			cards = append(cards, p.ProductCard)
		}
		return history[i].RunID, cards, nil
	}
	return "", nil, nil
}
func normalizePreferenceObject(object string, cards []domain.ProductCard) ([]string, []string, error) {
	ids, names := []string{}, []string{}
	families := map[string]bool{}
	for _, p := range cards {
		index := literalPreferenceSpan(p.Name, object)
		if index < 0 {
			continue
		}
		// Catalog prefix+brand+category anchors the abbreviated object. Different
		// families sharing a token (MacBook Air / iPad Air / Nike Air) are ambiguous.
		family := canonPreference(p.Brand) + "|" + p.CategoryID + "|" + canonPreference(strings.ToLower(p.Name)[:index])
		families[family] = true
		ids = appendUnique(ids, p.ProductID)
		names = append(names, p.Name)
	}
	if len(ids) == 0 {
		return nil, nil, errors.New("object does not identify a catalog name in this selection")
	}
	if len(families) != 1 {
		return nil, nil, errors.New("object names several different catalog families")
	}
	return ids, names, nil
}
func (r *Runtime) preferenceCallContext(ctx context.Context, run domain.AgentRun, model string) (context.Context, context.CancelFunc, error) {
	ctx = r.budgetContext(ctx, run, modelRoleProductFilter, model)
	call := ctx.Value(budgetCallKey{}).(budgetCall)
	timeout := r.llm.http.Timeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	if d := call.snapshot.RequestTimeout; d > 0 && d < timeout {
		timeout = d
	}
	if ms := modelbudget.ParseContext(call.rawContextPolicy).MaxCallMS; ms > 0 && time.Duration(ms)*time.Millisecond < timeout {
		timeout = time.Duration(ms) * time.Millisecond
	}
	if call.runDeadline != nil {
		deadline, err := call.runDeadline(ctx)
		if err != nil {
			return ctx, func() {}, err
		}
		if !deadline.IsZero() && time.Until(deadline) < timeout {
			timeout = time.Until(deadline)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	return ctx, cancel, nil
}
func strictPreferenceJSON(raw string, target any) error {
	top := decodeToolArgumentObject(json.RawMessage(raw), []string{"claim"}, false, "")
	if top.err != nil {
		return errors.New(top.err.Code)
	}
	if claim, ok := top.fields["claim"]; ok {
		child := decodeToolArgumentObject(claim, []string{"action", "object", "scope", "source_message_id", "quote", "condition"}, false, "claim")
		if child.err != nil {
			return errors.New(child.err.Code)
		}
	}
	// No field salvage, fence trimming or speculative quote repair.
	if !json.Valid([]byte(raw)) {
		return errors.New("preference response is not complete JSON")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &object) != nil || object == nil {
		return errors.New("preference response must be an object")
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(target)
}
func (r *Runtime) confirmPreference(ctx context.Context, run domain.AgentRun, message domain.UserMessage, sourceRun, contextRun string, cards []domain.ProductCard) (result preferenceDecision) {
	result = preferenceDecision{Status: "pending", Code: "negative_semantics_unconfirmed", ContextRunID: contextRun}
	defer func() {
		status := "ok"
		if result.Status == "pending" {
			status = "failed"
		}
		r.trace(ctx, run, "product.preference", "decision", "", status, 0, "", map[string]any{"decision": result, "source_message_id": message.MessageID, "source_run_id": sourceRun})
	}()
	fail := func(code string, err error) preferenceDecision {
		result.Code = code
		r.trace(ctx, run, "product.preference", "confirmation", "", "failed", 0, err.Error(), map[string]any{"decision": result, "source_message_id": message.MessageID})
		return result
	}
	if message.MessageID == "" || run.AccountID == "" || run.SessionID == "" {
		return fail("negative_source_invalid", errors.New("semantic confirmation requires account/session/message identity"))
	}
	if r.llm == nil || !r.llm.Enabled() {
		return fail("negative_semantics_unconfirmed", errors.New("semantic model unavailable"))
	}
	model := r.modelForRole(ctx, modelRoleProductFilter, r.llm.SmallModel())
	callCtx, cancel, err := r.preferenceCallContext(ctx, run, model)
	defer cancel()
	if err != nil {
		return fail("negative_semantics_unconfirmed", err)
	}
	// Only this original USER message and independently read catalog identities are
	// model inputs. No assistant prose, memory_summary, tool examples or confidence.
	catalog := make([]map[string]string, 0, len(cards))
	for _, p := range cards {
		catalog = append(catalog, map[string]string{"product_id": p.ProductID, "name": p.Name, "brand": p.Brand, "category_id": p.CategoryID})
	}
	payload, _ := json.Marshal(map[string]any{"source_message_id": message.MessageID, "user_text": message.Content, "scope": "current_selection", "context_run_id": contextRun, "catalog": catalog})
	messages := []ChatMessage{{Role: "system", Content: r.stringConfig(ctx, "agent.prompt.product_preference", configcenter.DefaultProductPreferencePrompt)}, {Role: "user", Content: string(payload)}}
	started := time.Now()
	raw, err := r.completeMemorySelection(callCtx, model, messages, 0)
	var output struct {
		Claim preferenceClaim `json:"claim"`
	}
	if err == nil {
		err = strictPreferenceJSON(raw, &output)
	}
	r.traceLLM(ctx, run, "product.preference.extract", model, started, err, llmPromptMetadata(messages, 0, map[string]any{"parsed_claim": output.Claim}))
	if err != nil {
		return fail("negative_semantics_unconfirmed", err)
	}
	claim := output.Claim
	result.Claim = claim
	if claim.SourceMessageID != message.MessageID || claim.Quote == "" || !strings.Contains(message.Content, claim.Quote) {
		return fail("negative_source_invalid", errors.New("source ID or exact original quote does not match"))
	}
	if claim.Scope != "current_selection" {
		return fail("negative_scope_invalid", errors.New("only the current selection scope is accepted"))
	}
	if !containsString([]string{"exclude", "allow", "soft_preference", "question", "conditional", "reported", "none", "ambiguous"}, claim.Action) {
		return fail("negative_semantics_unconfirmed", errors.New("unknown preference action"))
	}
	if claim.Action == "exclude" || claim.Action == "allow" || claim.Action == "soft_preference" {
		if mode := preferenceModality(message.Content); mode != "" && mode != claim.Action {
			return fail("negative_semantics_unconfirmed", fmt.Errorf("hard action conflicts with source modality: %s", mode))
		}
	}
	if claim.Action == "conditional" {
		result.Code = "negative_condition_pending"
		return result
	}
	if claim.Action == "ambiguous" {
		result.Code = "negative_object_ambiguous"
		return result
	}
	if containsString([]string{"question", "reported", "none"}, claim.Action) {
		result.Status = "not_exclusion"
		result.Code = ""
		return result
	}
	if (claim.Action == "exclude" || claim.Action == "soft_preference") && !preferenceSignal(claim.Quote) {
		return fail("negative_source_invalid", errors.New("quote does not express an exclusion or avoidance"))
	}
	if claim.Object == "" || !exactPreferenceTerm(claim.Quote, claim.Object) {
		return fail("negative_source_invalid", errors.New("object is not a literal span of the original quote"))
	}
	ids, names, err := normalizePreferenceObject(claim.Object, cards)
	if err != nil {
		return fail("negative_object_ambiguous", err)
	}
	result.ProductIDs, result.Names = ids, names
	result.SelectionProductIDs = productCardIDs(cards)
	result.Status = "confirmed"
	result.Code = ""
	r.trace(ctx, run, "product.preference", "confirmation", model, "ok", 0, "", map[string]any{"decision": result, "validation": []string{"same_account_session", "exact_original_user_quote", "modality_checked", "catalog_identity_and_family"}})
	return result
}

func (r *Runtime) productSemanticExclusions(ctx context.Context, run domain.AgentRun, sources domain.ProductUserSources, labels []string) []userExclusion {
	state := preferenceState(ctx, run)
	if state == nil {
		state = &productPreferenceState{}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.resolved {
		r.trace(ctx, run, "product.preference", "cache_reused", "", "ok", 0, "", map[string]any{"effective_exclusions": state.effective, "original_sources_unchanged": true})
		return state.effective
	}
	latestRules := exclusionEvents(domain.ProductUserSources{Current: sources.Current}, run.RunID)
	ordered := []userExclusion{}
	messages := append([]domain.ConversationRecord{}, sources.History...)
	messages = append(messages, domain.ConversationRecord{RunID: run.RunID, MessageID: sources.Current.MessageID, SessionID: sources.Current.SessionID, AccountID: sources.Current.AccountID, UserQuery: sources.Current.Content})
	for index, source := range messages {
		current := index == len(messages)-1
		fast := exclusionEvents(domain.ProductUserSources{Current: domain.UserMessage{Content: source.UserQuery, MessageID: source.MessageID}}, source.RunID)
		if source.MessageID == "" {
			continue
		}
		ordered = append(ordered, fast...)
		revoked := false
		if !current {
			for _, rule := range latestRules {
				if rule.Action == "clear_all" || rule.Action == "allow" && exactPreferenceTerm(source.UserQuery, rule.Value) {
					revoked = true
				}
			}
		}
		if revoked {
			continue
		}
		uncovered := 0
		for _, clause := range strings.FieldsFunc(source.UserQuery, func(r rune) bool { return strings.ContainsRune("，,。；;\n", r) }) {
			if productPriceOrContinuationClause(clause) || productBudgetMention(clause) {
				continue
			}
			known := exclusionEvents(domain.ProductUserSources{Current: domain.UserMessage{Content: strings.TrimSpace(clause)}}, source.RunID)
			if preferenceSignal(clause) && len(known) == 0 && preferenceModality(clause) != "question" {
				uncovered++
			}
		}
		mode := preferenceModality(source.UserQuery)
		if uncovered != 1 || mode == "question" || mode == "reported" || mode == "conditional" || len(productInquiryTargets(source.UserQuery)) > 0 {
			continue
		}
		contextRun, cards, err := r.preferenceContextProducts(ctx, messages[:index])
		if err != nil || contextRun == "" {
			continue
		}
		decision := r.confirmPreference(ctx, run, domain.UserMessage{MessageID: source.MessageID, Content: source.UserQuery}, source.RunID, contextRun, cards)
		if decision.Status != "confirmed" {
			continue
		}
		claim := decision.Claim
		ordered = append(ordered, userExclusion{Value: claim.Object, Speaker: "user", MessageID: source.MessageID, RunID: source.RunID, Quote: claim.Quote, Action: claim.Action, ProductIDs: decision.ProductIDs, Scope: "current_selection", ContextRunID: decision.ContextRunID, ContextProductIDs: decision.SelectionProductIDs})
	}
	active := effectiveExclusions(ordered, labels)
	for i := range active {
		for _, label := range labels {
			if containsString(brandComponents(label), canonPreference(active[i].Value)) {
				active[i].CatalogBrandLabels = append(active[i].CatalogBrandLabels, label)
			}
		}
	}
	state.resolved = true
	state.effective = active
	return active
}

// Recognize a standalone edit without interpreting its brand as a shopping object.
func standaloneProductPreferenceEdit(message domain.UserMessage, runID string) []userExclusion {
	_, edit := splitPreferenceTaskReference(message.Content)
	content := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(edit), "。！!"))
	if message.MessageID == "" || strings.ContainsAny(content, "，,；;\n") || explicitDocumentTitle(content) != "" || cartAddRequest(content) {
		return nil
	}
	events := exclusionEvents(domain.ProductUserSources{Current: message}, runID)
	for _, event := range events {
		if containsAny(event.Value, []string{"推荐", "选购", "购买", "帮我", "查询", "搜索", "资料", "文档", "订单", "购物车"}) ||
			event.Action == "allow" && containsAny(event.Quote, []string{"推荐", "想买", "想看"}) {
			return nil
		}
	}
	return events
}

func productPreferenceEditReply(events []userExclusion) string {
	names := strings.Join(sortedExclusionValues(events), "、")
	switch events[0].Action {
	case "clear_all":
		return "已记下，后续选购可以重新考虑之前排除的商品。"
	case "allow":
		return "已记下，后续选购可以考虑" + names + "。"
	default:
		return "已记下，后续选购将按您的要求排除" + names + "。"
	}
}

var explicitProductSelection = regexp.MustCompile(`^(?:(?:请|帮我|给我)\s*)?(?:推荐|想买|买|选购|考虑)\s*(?:(?:一|几|两|[0-9]+)[款台个件双套]\s*)?(.+?)$`)
var explicitComparison = regexp.MustCompile(`^(?:(?:请|帮我)\s*)?(?:把|将)\s*(.+?)\s*(?:也)?(?:纳入|加入|放进)(?:对比|比较)$`)

func selectionObject(text string) string {
	for _, clause := range monetaryClause.Split(text, -1) {
		clause = strings.TrimSpace(clause)
		if preferenceModality(clause) != "" {
			continue
		}
		for _, pattern := range []*regexp.Regexp{explicitProductSelection, explicitComparison} {
			if m := pattern.FindStringSubmatch(clause); len(m) > 0 {
				return strings.TrimSpace(m[1])
			}
		}
	}
	return ""
}

func namedProductSelection(p domain.ProductCard, object string) bool {
	name := strings.Join(strings.Fields(p.Name), " ")
	if literalPreferenceSpan(name, object) == 0 {
		return true
	}
	for _, brand := range append(brandComponents(p.Brand), canonPreference(p.Brand)) {
		if brand != "" && literalPreferenceSpan(name, brand) == 0 {
			if literalPreferenceSpan(strings.TrimSpace(name[len(brand):]), object) == 0 {
				return true
			}
		}
	}
	return false
}

// This positive selection is grounded in the requested title prefix and the
// catalog's co-recorded brand names. Negative abbreviation checks still use
// their stricter context/family validation.
func namedSelectionCards(object string, products []domain.ProductCard, categories []domain.Category) []domain.ProductCard {
	if object == "" || categoryScopeMatchesInquiry(productCategoryScopeForQuery(categories, object), object) {
		return nil
	}
	if productCategoryRules[object].family != "" {
		return nil
	}
	labels := make([]string, 0, len(products))
	for _, p := range products {
		labels = append(labels, p.Brand)
	}
	categoryNames := map[string]string{}
	var addCategoryNames func([]domain.Category)
	addCategoryNames = func(nodes []domain.Category) {
		for _, node := range nodes {
			categoryNames[node.CategoryID] = node.Name
			addCategoryNames(node.Children)
		}
	}
	addCategoryNames(categories)
	matches := []domain.ProductCard{}
	for _, p := range products {
		// Prefer the item itself over accessories whose title mentions it.
		if containsAny(categoryNames[p.CategoryID], []string{"配件", "周边"}) &&
			!containsAny(object, []string{"配件", "周边"}) && !strings.HasSuffix(canonPreference(p.Name), canonPreference(object)) {
			continue
		}
		if !namedProductSelection(p, object) || containsString(brandComponents(p.Brand), canonPreference(object)) {
			continue
		}
		if len(matches) > 0 && !sameSelectionBrand(matches[0].Brand, p.Brand, labels) {
			return nil
		}
		matches = append(matches, p)
	}
	return matches
}

func sameSelectionBrand(first, second string, labels []string) bool {
	if canonPreference(first) == canonPreference(second) {
		return true
	}
	for _, a := range brandComponents(first) {
		for _, b := range brandComponents(second) {
			if overlapPreference(a, b, labels) {
				return true
			}
		}
	}
	return false
}

func productSelectionOverrides(sources domain.ProductUserSources, products []domain.ProductCard, exclusions []userExclusion, categories []domain.Category) (map[string][]string, []domain.ProductCard) {
	sources = productPreferenceTaskSources(sources, categories)
	object := selectionObject(sources.Current.Content)
	if object == "" || productInquiryTargets(sources.Current.Content) != nil || businessCommandObject.MatchString(object) {
		return nil, nil
	}
	matches := namedSelectionCards(object, products, categories)
	if containsString([]string{"它", "这款", "这台", "这个", "该商品", "上述这款"}, object) {
		for i := len(sources.History) - 1; i >= 0; i-- {
			prior := sources.History[i]
			ids := uniqueNonEmpty(prior.ProductIDs)
			for _, evidence := range prior.ToolEvidence {
				if evidence.Speaker == "tool" && evidence.Tool == toolSearchProducts && evidence.Status == "ok" && evidence.RunID == prior.RunID {
					ids = appendUnique(ids, evidence.InquiryDisplayIDs...)
				}
			}
			if len(ids) == 1 {
				for _, p := range products {
					if p.ProductID == ids[0] {
						matches = []domain.ProductCard{p}
						break
					}
				}
			}
			if len(ids) != 0 || len(productInquiryTargets(prior.UserQuery)) != 0 {
				break
			}
		}
	}
	overrides := map[string][]string{}
	for _, p := range matches {
		for _, rule := range exclusions {
			if rule.MessageID != sources.Current.MessageID && productMatchesExclusion(p, rule) {
				overrides[p.ProductID] = appendUnique(overrides[p.ProductID], rule.MessageID)
			}
		}
	}
	return overrides, matches
}

func productMatchesExclusion(p domain.ProductCard, rule userExclusion) bool {
	if len(rule.ProductIDs) > 0 {
		return containsString(rule.ProductIDs, p.ProductID)
	}
	for _, value := range preferenceAliases(rule.Value, rule.CatalogBrandLabels) {
		if value != "" && exactPreferenceTerm(productSearchText(p), value) {
			return true
		}
	}
	return false
}

type excludedProduct struct {
	ID, Name, Price string
	Reasons         []string
}

func filterProductPurchasePreferences(products []domain.ProductCard, exclusions []userExclusion, overrides map[string][]string, messageID string) ([]domain.ProductCard, []string, []excludedProduct) {
	if len(exclusions) == 0 {
		return products, nil, nil
	}
	kept := make([]domain.ProductCard, 0, len(products))
	var dropped []string
	var excluded []excludedProduct
	for _, p := range products {
		var reasons []string
		for _, rule := range exclusions {
			if containsString(overrides[p.ProductID], rule.MessageID) || !productMatchesExclusion(p, rule) {
				continue
			}
			when := "此前"
			if rule.MessageID == messageID {
				when = "本次"
			}
			reasons = appendUnique(reasons, when+"提出的“"+redactTraceText(rule.Quote)+"”")
		}
		if len(reasons) == 0 {
			kept = append(kept, p)
			continue
		}
		dropped = append(dropped, p.ProductID)
		excluded = append(excluded, excludedProduct{ID: p.ProductID, Name: p.Name, Price: p.Price, Reasons: reasons})
	}
	return kept, dropped, excluded
}

func (input productRerankInput) withPurchaseExceptions(products []domain.ProductCard, overrides map[string][]string) productRerankInput {
	names := []string{}
	for _, p := range products {
		if len(overrides[p.ProductID]) != 0 {
			names = appendUnique(names, p.Name)
		}
	}
	if len(names) != 0 {
		input.Query += "\n用户已明确选购以下对象，这些对象适用单独的购买偏好例外：" + strings.Join(names, "、")
	}
	return input
}
