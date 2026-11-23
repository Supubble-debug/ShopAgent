package store

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Anchored, finite grammar, deliberately not fuzzy intent recognition. No model
// supplied text/offset can authorize a new action. Input comes from user_messages.
var cartActionSentence = regexp.MustCompile(`^把([^，,。！？；;\n]{1,128}?)数量改成\s*([0-9]{1,10})\s*(?:件)?\s*[，,]\s*(?:并(选中|取消选中)它|再改成\s*([0-9]{1,10})\s*(?:件)?)\s*[。.]?$`)

type compiledCartActions struct {
	target   string
	requests []domain.ToolWriteRequest
}

func compileCartActions(text, cartID, mode string) (compiledCartActions, error) {
	fail := func() (compiledCartActions, error) {
		return compiledCartActions{}, operationError("", "action_clarification_required", "无法确定多动作授权：请明确单个购物车目标、数量和先后顺序；不要换动作 ID 重试")
	}
	if len([]rune(text)) > 512 {
		return fail()
	}
	m := cartActionSentence.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return fail()
	}
	// Product names are data, not control words: 苹果 contains 果 and 不锈钢
	// contains 不. The anchored sentence grammar validates the action; the
	// caller separately binds this whole target to one item in the user's cart.
	target := strings.TrimSpace(m[1])
	if target == "" {
		return fail()
	}
	number := func(s string) (int, bool) { n, e := strconv.ParseInt(s, 10, 32); return int(n), e == nil && n > 0 }
	n, ok := number(m[2])
	if !ok {
		return fail()
	}
	a := domain.ToolWriteRequest{Tool: "update_cart_item", CartItemID: cartID, UpdateQuantity: &n}
	out := compiledCartActions{target: target}
	if m[3] != "" {
		selected := m[3] == "选中"
		if mode == "merged" {
			a.Selected = &selected
			out.requests = []domain.ToolWriteRequest{a}
		} else {
			out.requests = []domain.ToolWriteRequest{a, {Tool: "update_cart_item", CartItemID: cartID, Selected: &selected}}
		}
	} else {
		if mode != "sequential" {
			return compiledCartActions{}, operationError("", "action_plan_conflict", "连续数量修改必须使用 sequential 计划")
		}
		next, ok := number(m[4])
		if !ok {
			return fail()
		}
		out.requests = []domain.ToolWriteRequest{a, {Tool: "update_cart_item", CartItemID: cartID, UpdateQuantity: &next}}
	}
	if mode != "merged" && mode != "sequential" {
		return fail()
	}
	return out, nil
}

// Unsupported compound/conditional instructions fail closed before a fresh write.
// This is a conservative ambiguity guard, not a semantic intent classifier.
func ambiguousCartInstruction(text string) bool {
	for _, marker := range []string{"如果", "要是", "否则", "然后", "随后", "再改", "并选", "并取消", "先改", "，", ",", "；", ";"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}
