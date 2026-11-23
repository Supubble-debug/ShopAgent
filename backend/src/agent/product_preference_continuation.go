package agent

import (
	"context"
	"regexp"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type preferenceContinuationKey struct{}

type preferenceContinuation struct {
	object    string
	recipient string
	purpose   string
	history   []domain.ConversationRecord
	requests  map[string]string
	anchor    domain.ConversationRecord
	simple    bool
}

// The object must come from an explicit earlier shopping request. Category
// names come from the existing catalog, and named items need a matching card.
func preferenceTaskObject(text string, cards []domain.ProductCard, categories []domain.Category) string {
	_, _, _, opening := purchaseTaskOpening(text)
	object := selectionObject(opening)
	if object == "" && strings.HasPrefix(opening, "要") && productBudgetMention(opening) {
		object = selectionObject("推荐" + strings.TrimPrefix(opening, "要"))
	}
	if object == "" || len(productInquiryTargets(text)) > 0 {
		return ""
	}
	names := []string{}
	var collect func([]domain.Category)
	collect = func(nodes []domain.Category) {
		for _, node := range nodes {
			if node.Name != "" {
				names = append(names, node.Name)
			}
			collect(node.Children)
		}
	}
	collect(categories)
	for _, rule := range productCategoryDefinitions {
		if rule.family != "" {
			names = append(names, rule.name)
		}
	}
	best := ""
	for _, name := range names {
		if (strings.HasSuffix(object, name) || strings.HasSuffix(strings.TrimSpace(strings.TrimRight(text, "。！!")), name)) && len(name) > len(best) {
			best = name
		}
	}
	if len(namedSelectionCards(object, cards, categories)) > 0 {
		return object
	}
	return best
}

var taskListSeparator = regexp.MustCompile(`[，,。；;、+＋\n]|以及|或者|同时|另外|分别|还要|和|与`)
var taskRecipient = regexp.MustCompile(`^(?:我想|想|要|请|帮我)?(?:给|替|为)([^，,。；;！？?\n]{1,20}?)(?:买|选购|挑选|挑|选|推荐)\s*(.+)$`)
var taskRecipientReference = regexp.MustCompile(`^(?:给|替|为)([^，,。；;！？?\n]{1,20}?)(?:买|选购|挑选|挑|选)的(?:那项|那件|那款)?[，,\s]*(.*)$`)
var taskPurpose = regexp.MustCompile(`^(?:用途(?:是|为)?|使用场景(?:是|为)?|主要(?:用来|用于)|用于|用来)\s*(.+)$`)

func purchaseTaskOpening(text string) (recipient string, separate, replaceTask bool, opening string) {
	opening = strings.TrimSpace(text)
	for _, prefix := range []string{"换个选购任务", "换个商品", "换个话题", "换个主题", "现在改买", "改买"} {
		if strings.HasPrefix(opening, prefix) {
			opening = strings.TrimLeft(strings.TrimPrefix(opening, prefix), "，,：: ")
			// Changes with an explicit product still need a textual opening.
			if strings.HasSuffix(prefix, "买") && selectionObject(opening) == "" {
				opening = "买" + opening
			}
			replaceTask = true
			break
		}
	}
	for _, prefix := range []string{"另外", "另一个选购", "还想", "再给", "分别"} {
		if strings.HasPrefix(opening, prefix) {
			opening = strings.TrimLeft(strings.TrimPrefix(opening, prefix), "，,：: ")
			if prefix == "再给" {
				opening = "给" + opening
			}
			separate = true
			break
		}
	}
	if m := taskRecipient.FindStringSubmatch(opening); len(m) > 0 && !strings.HasPrefix(strings.TrimSpace(m[2]), "的") {
		recipient, opening = strings.TrimSpace(m[1]), "推荐"+m[2]
	}
	return
}

func splitPreferenceTaskReference(text string) (recipient, edit string) {
	if m := taskRecipientReference.FindStringSubmatch(strings.TrimSpace(text)); len(m) > 0 {
		return strings.TrimSpace(m[1]), m[2]
	}
	return "", text
}

func shoppingTaskPurpose(text string) string {
	for _, clause := range monetaryClause.Split(text, -1) {
		if m := taskPurpose.FindStringSubmatch(strings.TrimSpace(clause)); len(m) > 0 {
			return strings.TrimSpace(m[1])
		}
	}
	return ""
}

func sameShoppingObject(a, b string, categories []domain.Category) bool {
	if a == "" || b == "" {
		return false
	}
	if canonPreference(a) == canonPreference(b) {
		return true
	}
	x, y := productCategoryScopeForQuery(categories, a), productCategoryScopeForQuery(categories, b)
	if x.Status != "known_catalog_category_checked" || y.Status != x.Status ||
		!strings.Contains(x.Object, y.Object) && !strings.Contains(y.Object, x.Object) {
		return false
	}
	for id := range x.Allowed {
		if y.Allowed[id] {
			return true
		}
	}
	return false
}

func (task preferenceContinuation) matches(object, recipient, purpose string, categories []domain.Category) bool {
	return sameShoppingObject(task.object, object, categories) &&
		(recipient == "" || task.recipient == "" || recipient == task.recipient) &&
		(purpose == "" || task.purpose == "" || purpose == task.purpose)
}

// Keep task identity separate from the wording of a request. In particular a
// price refinement can belong to the same object without opening a new task.
func recentPreferenceTasks(history []domain.ConversationRecord, categories []domain.Category) []preferenceContinuation {
	tasks := []preferenceContinuation{}
	preface := []domain.ConversationRecord{}
	for i, h := range history {
		if h.MessageID == "" || h.PreferenceEditPending || len(productInquiryTargets(h.UserQuery)) > 0 {
			continue
		}
		recipient, separate, replaceTask, opening := purchaseTaskOpening(h.UserQuery)
		if replaceTask {
			tasks, preface = nil, nil
		}
		if edit, object := budgetEditObject(h.UserQuery); edit {
			if at, _ := focusBudgetTask(tasks, history[:i], object, categories); at >= 0 {
				tasks[at].history = append(tasks[at].history, h)
				tasks[at].requests[h.MessageID] = h.UserQuery
				tasks[at].simple = false
			}
			continue
		}
		selections := budgetTaskSelections(opening, categories)
		if len(selections) > 1 {
			for _, selection := range selections {
				recordPreferenceTask(&tasks, h, selection.object, recipient, "", selection.quote, separate, preface, categories)
			}
			preface = nil
			continue
		}
		if selectionObject(opening) == "" && len(selections) == 0 && preferenceTaskObject(opening, nil, categories) == "" {
			ref, _ := splitPreferenceTaskReference(h.UserQuery)
			at := -1
			for i, task := range tasks {
				if ref != "" && task.recipient == ref || ref == "" && len(tasks) == 1 {
					if at != -1 {
						at = -1
						break
					}
					at = i
				}
			}
			isEdit := len(standaloneProductPreferenceEdit(domain.UserMessage{MessageID: h.MessageID, Content: h.UserQuery}, h.RunID)) > 0
			if at >= 0 {
				tasks[at].history = append(tasks[at].history, h)
				tasks[at].simple = tasks[at].simple && isEdit
			} else if len(tasks) == 0 && isEdit && ref == "" {
				preface = append(preface, h)
			}
			continue
		}
		object, purpose := preferenceTaskObject(h.UserQuery, h.ProductRefs, categories), shoppingTaskPurpose(h.UserQuery)
		if object == "" && len(selections) == 1 {
			object = selections[0].object
		}
		// A multi-object opening is not safe to use as an automatic anchor.
		for _, clause := range taskListSeparator.Split(opening, -1) {
			if taskPurpose.MatchString(strings.TrimSpace(clause)) {
				continue
			}
			other := preferenceTaskObject("推荐"+clause, nil, categories)
			if other != "" && object != "" && !strings.Contains(other, object) && !strings.Contains(object, other) {
				object = ""
				break
			}
		}
		recordPreferenceTask(&tasks, h, object, recipient, purpose, "", separate, preface, categories)
		preface = nil
	}
	return tasks
}

func recordPreferenceTask(tasks *[]preferenceContinuation, h domain.ConversationRecord, object, recipient, purpose, budgetQuote string, separate bool, preface []domain.ConversationRecord, categories []domain.Category) {
	at := -1
	if !separate {
		for i, task := range *tasks {
			if task.matches(object, recipient, purpose, categories) {
				if at != -1 {
					at = -1
					break
				}
				at = i
			}
		}
	}
	if at < 0 {
		*tasks = append(*tasks, preferenceContinuation{object: object, recipient: recipient, purpose: purpose,
			anchor: h, simple: true, history: append(preface, h), requests: map[string]string{h.MessageID: budgetQuote}})
		return
	}
	task := &(*tasks)[at]
	if task.recipient == "" {
		task.recipient = recipient
	}
	if task.purpose == "" {
		task.purpose = purpose
	}
	task.history = append(task.history, h)
	task.requests[h.MessageID] = budgetQuote
	task.simple = task.simple && budgetQuote == "" && canonPreference(h.UserQuery) == canonPreference(task.anchor.UserQuery)
}

// Reuse the shopping task list; a parallel request has the same last
// source for both tasks and therefore does not establish a recent focus.
func focusBudgetTask(tasks []preferenceContinuation, history []domain.ConversationRecord, object string, categories []domain.Category) (int, []string) {
	order := make(map[string]int, len(history))
	for i, h := range history {
		order[h.MessageID] = i
	}
	focus, recent := -1, -1
	choices := []string{}
	for i, task := range tasks {
		if task.object == "" || object != "" && !sameShoppingObject(task.object, object, categories) {
			continue
		}
		var last int
		for id := range task.requests {
			last = max(last, order[id])
		}
		if last > recent {
			recent, focus = last, i
			choices = []string{task.object}
		} else if last == recent {
			focus = -1
			choices = appendUnique(choices, task.object)
		}
	}
	return focus, choices
}

func budgetEditObject(text string) (bool, string) {
	text = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text), "。！!"))
	if preferenceModality(text) != "" || selectionObject(text) != "" || multipleProductBudgets(text) || cartAddRequest(text) {
		return false, ""
	}
	price := parseProductPrice(text, "")
	if price.status != "strict" && price.status != "flexible" && price.status != "revoked" {
		return false, ""
	}
	for _, edit := range []string{"改成", "改为", "换成"} {
		if before, after, found := strings.Cut(text, edit); found && parseProductPrice(after, "").amount != nil {
			before = strings.TrimSpace(strings.TrimPrefix(before, "把"))
			for _, label := range []string{"预算", "价格", "价位", "单价"} {
				before = strings.TrimSuffix(before, label)
			}
			return true, strings.TrimSpace(strings.TrimSuffix(before, "的"))
		}
	}
	return productPriceAmount.FindString(text) == text && price.amount != nil, ""
}

type budgetTaskSelection struct{ object, quote string }

// Exact shopping objects on separate price-bearing clauses can share one
// source message without sharing its amount or comparison.
func budgetTaskSelections(text string, categories []domain.Category) []budgetTaskSelection {
	selections := []budgetTaskSelection{}
	lastObject := ""
	for _, raw := range taskListSeparator.Split(text, -1) {
		clause := strings.TrimSpace(raw)
		object := preferenceTaskObject(clause, nil, categories)
		if object != "" {
			lastObject = object
		}
		price := parseProductPrice(clause, "")
		if price.amount == nil && price.bounds == nil {
			continue
		}
		if object == "" {
			if span := productPriceAmount.FindStringIndex(clause); span != nil {
				before := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(clause[:span[0]]), "的"))
				if before != "" {
					object = preferenceTaskObject("推荐"+before, nil, categories)
				}
			}
		}
		if object == "" && currentProductGenericPriceClauses(clause) {
			object = lastObject
		}
		if object == "" {
			continue
		}
		lastObject = object
		for i := range selections {
			if selections[i].object == object {
				selections[i].quote = clause
				object = ""
				break
			}
		}
		if object != "" {
			selections = append(selections, budgetTaskSelection{object, clause})
		}
	}
	return selections
}

func productPreferenceContinuation(sources domain.ProductUserSources, categories []domain.Category) (preferenceContinuation, []string) {
	recipient, _ := splitPreferenceTaskReference(sources.Current.Content)
	tasks := recentPreferenceTasks(sources.History, categories)
	matches := []preferenceContinuation{}
	choices := []string{}
	for _, task := range tasks {
		if recipient != "" && recipient != task.recipient {
			continue
		}
		matches = append(matches, task)
		label := task.object
		if task.recipient != "" {
			label = "给" + task.recipient + "选的" + label
		}
		if label != "" && task.purpose != "" {
			label += "（" + task.purpose + "）"
		}
		if label != "" {
			choices = appendUnique(choices, label)
		}
	}
	if len(matches) == 1 && matches[0].object != "" {
		return matches[0], nil
	}
	if len(tasks) > 0 || recipient != "" {
		if len(choices) < 2 {
			choices = []string{"之前的哪一项"}
		}
		return preferenceContinuation{}, choices
	}
	return preferenceContinuation{}, nil
}

func continuationFromContext(ctx context.Context) preferenceContinuation {
	task, _ := ctx.Value(preferenceContinuationKey{}).(preferenceContinuation)
	return task
}
