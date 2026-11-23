package agent

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type productUserKey struct{}
type productUserScope struct {
	AccountID, RunID string
	Sources          domain.ProductUserSources
	Preferences      *productPreferenceState
	hasSources       bool
}
type userExclusion struct {
	ProductIDs         []string `json:"product_ids,omitempty"`
	ContextProductIDs  []string `json:"context_product_ids,omitempty"`
	Scope              string   `json:"scope,omitempty"`
	ContextRunID       string   `json:"context_run_id,omitempty"`
	CatalogBrandLabels []string `json:"catalog_brand_alias_labels,omitempty"`
	Value              string   `json:"value"`
	Speaker            string   `json:"speaker"`
	MessageID          string   `json:"source_message_id"`
	RunID              string   `json:"source_run_id"`
	Quote              string   `json:"quote"`
	Action             string   `json:"action"`
}

func withProductUserSources(ctx context.Context, run domain.AgentRun, message domain.UserMessage, history []domain.ConversationRecord) context.Context {
	if message.AccountID == "" {
		message.AccountID = run.AccountID
	}
	if message.SessionID == "" {
		message.SessionID = run.SessionID
	}
	history = append([]domain.ConversationRecord{}, history...)
	history = slices.DeleteFunc(history, func(record domain.ConversationRecord) bool { return record.PreferenceEditPending })
	for i := range history {
		if history[i].AccountID == "" {
			history[i].AccountID = run.AccountID
		}
		if history[i].SessionID == "" {
			history[i].SessionID = run.SessionID
		}
	}
	return context.WithValue(ctx, productUserKey{}, productUserScope{
		AccountID:   run.AccountID,
		RunID:       run.RunID,
		Sources:     domain.ProductUserSources{Current: message, History: history},
		Preferences: &productPreferenceState{},
		hasSources:  true,
	})
}

func productUserScopeForRun(ctx context.Context, run domain.AgentRun) (productUserScope, bool) {
	scope, ok := ctx.Value(productUserKey{}).(productUserScope)
	return scope, ok && scope.AccountID == run.AccountID && scope.RunID == run.RunID
}

// Direct search and ReAct callers can share a run's cache while still reading
// original messages through the store fallback if sources were not supplied.
func withProductPreferenceState(ctx context.Context, run domain.AgentRun) context.Context {
	scope, ok := productUserScopeForRun(ctx, run)
	if !ok {
		scope = productUserScope{AccountID: run.AccountID, RunID: run.RunID}
	}
	if scope.Preferences != nil {
		return ctx
	}
	scope.Preferences = &productPreferenceState{}
	return context.WithValue(ctx, productUserKey{}, scope)
}

func (r *Runtime) productUserSources(ctx context.Context, run domain.AgentRun) (domain.ProductUserSources, error) {
	if scope, ok := productUserScopeForRun(ctx, run); ok && scope.hasSources {
		return scope.Sources, validatePreferenceSources(run, scope.Sources)
	}
	if reader := r.storeDependencies().productUserSources; reader != nil && run.RunID != "" && run.AccountID != "" {
		values := map[string]string{}
		if r.configs != nil {
			values = r.configs.GetMap(ctx)
		}
		hours, turns := intFromMap(values, "memory.window_hours", 24), intFromMap(values, "memory.window_turns", 5)
		if hours <= 0 {
			hours = 24
		}
		if turns <= 0 || turns > 20 {
			turns = 5
		}
		sources, err := reader.ProductUserSources(ctx, run.AccountID, run.RunID, time.Now().Add(-time.Duration(hours)*time.Hour), turns)
		if err != nil {
			return sources, err
		}
		sources.History = slices.DeleteFunc(sources.History, func(record domain.ConversationRecord) bool { return record.PreferenceEditPending })
		return sources, validatePreferenceSources(run, sources)
	}
	return domain.ProductUserSources{}, errors.New("user_source_unavailable")
}

var exclusionClause = regexp.MustCompile(`^(?:我|请|帮我)?(?:还是|仍然|现在|这次)?(?:不要(?:推荐)?|不买|不考虑|排除|别推荐|不推荐)\s*(.+)$`)
var softExclusionClause = regexp.MustCompile(`^(?:我|请|帮我)?(?:尽量|最好)(?:不要(?:推荐)?|不买|不考虑|别(?:推荐|选|买)?|避开)\s*(.+)$`)
var allowClause = regexp.MustCompile(`^(?:我)?(?:(?:现在|这次)(?:也|可以)?(?:可以)?(?:考虑|接受|推荐|想买|要|想看)|(?:也)?(?:可以|愿意|能)(?:考虑|接受))\s*(.+?)(?:吧|了)?$`)
var cancelExclusion = regexp.MustCompile(`^取消对(.+?)的排除$`)
var businessCommandObject = regexp.MustCompile(`^(?:下单|支付|付款|结算|执行|操作|加购|删除|取消订单|推荐了|忘记)`)

func canonPreference(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.Trim(s, " \"'“”‘’")), " "))
}
func splitPreferenceObjects(s string) []string {
	s = strings.NewReplacer("以及", "、", "和", "、", "与", "、", "及", "、").Replace(s)
	return strings.FieldsFunc(s, func(r rune) bool { return r == '、' || r == '/' })
}

func clearsProductExclusions(text, clause string) bool {
	switch clause {
	case "取消之前的排除条件", "不限制品牌", "不再排除任何品牌":
		return true
	}
	clause = strings.TrimSpace(strings.TrimRight(clause, "！!"))
	switch clause {
	case "不限品牌", "品牌不限", "什么品牌都行", "什么牌子都可以":
		// A bare qualifier in a larger shopping request also means there is
		// no preferred brand. Only a standalone edit clears earlier bans.
		return clause == strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), "。！!"))
	case "品牌不限了", "取消排除", "不用排除品牌了":
		return preferenceModality(text) == "" && !cartAddRequest(text) &&
			!containsAny(text, []string{"购物车", "下单", "订单", "结算", "付款", "支付"})
	default:
		return false
	}
}

// Fast affirmative grammar. A miss is unknown, not evidence of no requirement;
// unresolved language is handled by the constrained semantic path.
func exclusionEvents(sources domain.ProductUserSources, runID string) []userExclusion {
	events := []userExclusion{}
	add := func(text, message, run string) {
		_, text = splitPreferenceTaskReference(text)
		clauses := strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("，,。；;\n", r) })
		for _, raw := range clauses {
			clause := strings.TrimSpace(raw)
			mode := preferenceModality(clause)
			if clause == "" || mode != "" && mode != "soft_preference" || len(productInquiryTargets(clause)) > 0 {
				continue
			}
			action, value := "", ""
			if mode == "soft_preference" {
				m := softExclusionClause.FindStringSubmatch(clause)
				// A short catalog token such as Air still needs selection context.
				if len(m) == 0 || modelVariant.MatchString(strings.TrimSpace(m[1])) {
					continue
				}
				action, value = "soft_preference", m[1]
			} else if clearsProductExclusions(text, clause) {
				action = "clear_all"
			} else if m := cancelExclusion.FindStringSubmatch(clause); len(m) > 0 {
				action = "allow"
				value = m[1]
			} else if m := allowClause.FindStringSubmatch(clause); len(m) > 0 {
				action = "allow"
				value = m[1]
			} else if m := exclusionClause.FindStringSubmatch(clause); len(m) > 0 {
				action = "exclude"
				value = m[1]
			} else {
				continue
			}
			if action == "clear_all" {
				events = append(events, userExclusion{Speaker: "user", MessageID: message, RunID: run, Quote: clause, Action: action})
				continue
			}
			for _, part := range splitPreferenceObjects(value) {
				part = strings.TrimSpace(part)
				if part == "" || len([]rune(part)) > 128 || businessCommandObject.MatchString(part) || containsAny(part, []string{"有没有", "有货", "是否", "库存", "购物车"}) {
					continue
				}
				events = append(events, userExclusion{Value: part, Speaker: "user", MessageID: message, RunID: run, Quote: clause, Action: action})
			}
		}
	}
	for _, record := range sources.History {
		add(record.UserQuery, record.MessageID, record.RunID)
	}
	add(sources.Current.Content, sources.Current.MessageID, runID)
	return events
}
func brandComponents(label string) []string {
	return strings.FieldsFunc(canonPreference(label), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}
func preferenceAliases(value string, labels []string) []string {
	out := []string{canonPreference(value)}
	for _, label := range labels {
		parts := brandComponents(label)
		if containsString(parts, canonPreference(value)) {
			out = append(out, parts...)
		}
	}
	return uniqueNonEmpty(out)
}
func overlapPreference(a, b string, labels []string) bool {
	for _, x := range preferenceAliases(a, labels) {
		for _, y := range preferenceAliases(b, labels) {
			if x == y {
				return true
			}
		}
	}
	return false
}
func effectiveExclusions(events []userExclusion, labels []string) []userExclusion {
	out := []userExclusion{}
	for _, event := range events {
		if event.Action == "clear_all" {
			out = nil
			continue
		}
		next := []userExclusion{}
		for _, old := range out {
			if !overlapPreference(old.Value, event.Value, labels) {
				next = append(next, old)
			}
		}
		out = next
		if event.Action == "exclude" || event.Action == "soft_preference" {
			out = append(out, event)
		}
	}
	return out
}
func (r *Runtime) productNegative(ctx context.Context, run domain.AgentRun, categories []domain.Category) (domain.ProductUserSources, []userExclusion, productSearchArguments) {
	sources, sourceErr := r.productUserSources(ctx, run)
	if sourceErr != nil {
		return domain.ProductUserSources{}, nil, productSearchArguments{}
	}
	preferenceSources := productPreferenceTaskSources(sources, categories)
	events := exclusionEvents(preferenceSources, run.RunID)
	labels := []string{}
	if reader := r.storeDependencies().brandLabels; reader != nil {
		values := []string{}
		for _, e := range events {
			if e.Value != "" {
				values = append(values, e.Value)
			}
		}
		values = uniqueNonEmpty(values)
		if len(values) > 20 {
			values = values[len(values)-20:]
		}
		if len(values) > 0 {
			if v, err := reader.ProductBrandLabels(ctx, values); err == nil {
				labels = v
			}
		}
	}
	active := r.productSemanticExclusions(ctx, run, preferenceSources, labels)
	return sources, active, structuredUserExclusions(active, labels)
}

func structuredUserExclusions(active []userExclusion, labels []string) productSearchArguments {
	applied := productSearchArguments{}
	// Requested terms are proposals, not the effective filter. Confirmed model
	// objects are exact catalog IDs; never feed abbreviated tokens to substring filtering.
	for _, e := range active {
		if len(e.ProductIDs) > 0 {
			continue
		}
		applied.Terms = append(applied.Terms, e.Value)
		for _, alias := range preferenceAliases(e.Value, labels) {
			if alias != canonPreference(e.Value) {
				applied.Brands = append(applied.Brands, alias)
			}
		}
	}
	return normalizeProductSearchArgument(applied)
}

// An explicit new-task boundary scopes purchase preferences. Stock questions
// alone do not switch tasks or revoke preferences.
func productPreferenceTaskSources(sources domain.ProductUserSources, categories []domain.Category) domain.ProductUserSources {
	recipient, separate, replaceTask, _ := purchaseTaskOpening(sources.Current.Content)
	if (separate || replaceTask) && len(productInquiryTargets(sources.Current.Content)) == 0 {
		sources.History = nil
		return sources
	}
	for i := len(sources.History) - 1; i >= 0; i-- {
		_, _, replaceTask, _ := purchaseTaskOpening(sources.History[i].UserQuery)
		if replaceTask {
			sources.History = sources.History[i:]
			break
		}
	}
	if recipient != "" {
		object := preferenceTaskObject(sources.Current.Content, nil, categories)
		matches := []preferenceContinuation{}
		for _, task := range recentPreferenceTasks(sources.History, categories) {
			if task.recipient == recipient && task.matches(object, recipient, shoppingTaskPurpose(sources.Current.Content), categories) {
				matches = append(matches, task)
			}
		}
		sources.History = nil
		if len(matches) == 1 {
			sources.History = matches[0].history
		}
		return sources
	}
	// A disjoint catalog category in a new explicit selection starts another
	// task. Unknown model names and ordinary stock questions are not boundaries.
	scopeOf := func(text string) productCategoryScope {
		if len(productInquiryTargets(text)) != 0 {
			return productCategoryScope{}
		}
		return productCategoryScopeForQuery(categories, selectionObject(text))
	}
	current := scopeOf(sources.Current.Content)
	if current.Status != "known_catalog_category_checked" {
		return sources
	}
	firstInTask := -1
	for i := len(sources.History) - 1; i >= 0; i-- {
		prior := scopeOf(sources.History[i].UserQuery)
		if prior.Status != "known_catalog_category_checked" {
			continue
		}
		overlaps := false
		for id := range current.Allowed {
			overlaps = overlaps || prior.Allowed[id]
		}
		if overlaps {
			firstInTask = i
			continue
		}
		if firstInTask >= 0 {
			sources.History = sources.History[firstInTask:]
		} else {
			sources.History = nil
		}
		break
	}
	return sources
}

var inquiryAfter = regexp.MustCompile(`(还有没有|有没有|是否有|是否在售)\s*(.+)$`)
var inquiryBefore = regexp.MustCompile(`^(.+?)(?:都|也)?(没有吗|没有么|有货吗|还在售吗|在售吗|还有吗|没有了?吗|有没有)[?？。！!]*$`)
var inquiryChallenge = regexp.MustCompile(`^(?:也|都)?没有\s*(.+?)[?？。！!]*$`)
var inquiryCorrection = regexp.MustCompile(`^(.+?)不是(?:也)?有\s*(.*?)的?吗[?？。！!]*$`)
var inquiryPricePrefix = regexp.MustCompile(`^(?:预算\s*)?[¥￥]?\s*` + priceNumber + `\s*(?:元|块钱?)?\s*(?:以内|以下|之内|封顶)\s*的?\s*`)
var inquiryPriceSuffix = regexp.MustCompile(`\s*(?:预算\s*)?[¥￥]?\s*` + priceNumber + `\s*(?:元|块钱?)?\s*(?:以内|以下|之内|封顶)\s*$`)
var inquiryDescription = regexp.MustCompile(`(?:^(?:给|带|支持|能|可以|用于|用来).+|一点|一些|便宜|耐用|省电|便携|简单|清晰|舒服|轻|重|高|低|强|快|大|小|长|短|色)的`)
var modelVariant = regexp.MustCompile(`(?i)^(?:pro|air|max|mini|plus|ultra)$`)

func openProductInquirySubject(subject string) bool {
	// These qualifiers ask the guide to choose among products. A price range
	// alone can still qualify a concrete stock inquiry.
	return containsAny(subject, []string{
		"推荐", "适合", "好用", "性价比", "送人", "送长辈", "送爸妈", "送礼",
		"续航", "轻薄", "降噪", "拍照", "办公", "游戏", "通勤", "类似",
	}) || inquiryDescription.MatchString(subject)
}

func productInquiryTargets(text string) []string {
	text = strings.TrimSpace(text)
	if containsAny(text, []string{"加购", "购物车", "下单", "支付", "优惠券", "订单"}) || explicitDocumentTitle(text) != "" {
		return nil
	}
	subject := ""
	explicitStock := false
	if m := inquiryAfter.FindStringSubmatch(text); len(m) > 0 {
		subject, explicitStock = m[2], m[1] == "是否在售"
	} else if m := inquiryBefore.FindStringSubmatch(text); len(m) > 0 {
		subject = m[1]
		explicitStock = m[2] == "有货吗" || m[2] == "在售吗" || m[2] == "还在售吗"
	} else if m := inquiryChallenge.FindStringSubmatch(text); len(m) > 0 {
		subject = m[1]
	} else if m := inquiryCorrection.FindStringSubmatch(text); len(m) > 0 && (m[2] == "" || productBudgetFromText(m[2], "") != nil) {
		subject = m[1]
	}
	subject = strings.TrimSpace(strings.TrimRight(subject, "?？。!！"))
	subject = strings.TrimSuffix(subject, "吗")
	subject = strings.TrimSuffix(subject, "呢")
	subject = strings.TrimSpace(subject)
	if productBudgetFromText(text, "") != nil {
		subject = strings.TrimSpace(inquiryPriceSuffix.ReplaceAllString(inquiryPricePrefix.ReplaceAllString(subject, ""), ""))
	}
	if subject == "" || strings.ContainsAny(subject, "，,；;\n") || len([]rune(subject)) > 256 {
		return nil
	}
	if !explicitStock && openProductInquirySubject(subject) {
		return nil
	}
	parts := splitPreferenceObjects(subject)
	if len(parts) > 4 {
		return nil
	}
	targets := []string{}
	family := ""
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if family != "" && modelVariant.MatchString(part) {
			part = family + " " + part
		}
		if len([]rune(part)) > 128 || part == "" || len(strings.Fields(part)) > 8 {
			return nil
		}
		targets = append(targets, part)
		words := strings.Fields(part)
		if len(targets) == 1 && len(words) > 1 {
			family = strings.Join(words[:len(words)-1], " ")
		}
	}
	return uniqueNonEmpty(targets)
}
func sortedExclusionValues(events []userExclusion) []string {
	values := []string{}
	for _, e := range events {
		values = append(values, e.Value)
	}
	sort.Strings(values)
	return values
}
