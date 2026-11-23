package agent

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

// SYNTHETIC constraints, provenance and action identities. Not real-user failures.
func contextFixtureMessages() []ChatMessage {
	content := strings.Repeat("完整中文资料 English SKU-A_001;", 160) + "尾部独有要求：预算300，不要红色，动作尚未完成。"
	items := []map[string]any{}
	for _, id := range []string{"p_second", "p_first", "p_second"} {
		items = append(items, map[string]any{"product_id": id, "sku_id": "sku_" + id, "content": content, "snippet": string([]rune(content)[:1200]), "unknown_natural_language": "最新更正：不要红色，第二件保留原始推荐轮次", "original_turn": 3})
	}
	observation := toolObservation{Tool: toolSearchKnowledge, OK: true, Message: "不可删除的自然语言提示", DurationMS: 55, ProductIDs: []string{"p_second", "p_first", "p_second"}, Result: map[string]any{"items": items, "execution_status": "ok", "evidence_status": "unassessed"}}
	write := toolObservation{Tool: toolAddCartItem, OK: true, Message: "加购已经提交，不能重复执行", Operation: &toolOperationMetadata{RunID: "run_original", ActionRef: "action_original", OperationID: "operation_original", DependsOn: "action_previous", RequestJSON: `{"product_id":"p_second","quantity":2}`, State: "executed"}, Result: map[string]any{"cart": map[string]any{"items": []map[string]any{{"product_id": "p_second", "sku_id": "sku_second", "quantity": 2}}, "state": "committed"}}}
	return []ChatMessage{{Role: "system", Content: "系统规则、工具协议必须完整保留"}, {Role: "user", Content: strings.Repeat("当前完整需求。", 30) + "最新修正：预算300，不要红色，第二个商品，尚未完成。"}, {Role: "assistant", Content: `{"type":"tool_call","tool":"search_knowledge","arguments":{"query":"fixture"}}`}, observationMessage(observation), {Role: "assistant", Content: `{"type":"tool_call","tool":"search_knowledge","arguments":{"query":"fixture repeated"}}`}, observationMessage(observation), {Role: "assistant", Content: `{"type":"tool_call","action_ref":"action_original","tool":"add_cart_item","arguments":{"product_id":"p_second","quantity":2}}`}, observationMessage(write)}
}
func expandContextNode(t *testing.T, value any, nodes map[int]map[string]any, depth int) any {
	t.Helper()
	if depth > 32 {
		t.Fatal("reference cycle")
	}
	switch node := value.(type) {
	case map[string]any:
		if raw, ok := node["_context_ref"].(map[string]any); ok {
			index, err := strconv.Atoi(fmt.Sprint(raw["message_index"]))
			if err != nil {
				t.Fatal(err)
			}
			var target any = nodes[index]
			for _, part := range strings.Split(strings.TrimPrefix(raw["json_pointer"].(string), "/"), "/") {
				switch typed := target.(type) {
				case map[string]any:
					target = typed[part]
				case []any:
					i, e := strconv.Atoi(part)
					if e != nil || i >= len(typed) {
						t.Fatal(part)
					}
					target = typed[i]
				default:
					t.Fatal("dangling reference", index, part)
				}
			}
			expanded := expandContextNode(t, target, nodes, depth+1)
			if modelbudget.Hash(canonicalView(expanded)) != raw["content_sha256"] {
				t.Fatal("reference hash mismatch")
			}
			return expanded
		}
		out := map[string]any{}
		for k, v := range node {
			out[k] = expandContextNode(t, v, nodes, depth+1)
		}
		return out
	case []any:
		out := []any{}
		for _, v := range node {
			out = append(out, expandContextNode(t, v, nodes, depth+1))
		}
		return out
	default:
		return value
	}
}
func TestContextViewLosslessReductionAndPinnedState(t *testing.T) {
	original := contextFixtureMessages()
	before, _ := json.Marshal(original)
	reducer := newContextReducer(original)
	strategies := map[string]int{}
	for steps := 0; steps < 128; steps++ {
		p, ok := reducer.next()
		if !ok {
			break
		}
		if len(canonicalView(p.messages)) < len(canonicalView(reducer.messages)) {
			reducer.accept(p)
			strategies[p.strategy]++
		}
	}
	after, _ := json.Marshal(reducer.messages)
	if len(after) >= len(before) || strategies["reference_identical_old_result"] == 0 || strategies["reference_identical_candidate"] == 0 || strategies["remove_derived_snippet"] == 0 {
		t.Fatal(len(before), len(after), strategies)
	}
	for _, i := range []int{0, 1, 2, 4, 6, 7} {
		if original[i].Content != reducer.messages[i].Content {
			t.Fatal("protected message changed", i)
		}
	}
	nodes := map[int]map[string]any{}
	for i, m := range reducer.messages {
		if m.modelView != nil {
			node, err := decodeView(strings.TrimSuffix(strings.TrimPrefix(m.Content, observationPrefix), observationSuffix))
			if err != nil {
				t.Fatal(err)
			}
			nodes[i] = node
		}
	}
	for _, i := range []int{3, 5} {
		expanded := expandContextNode(t, nodes[i]["result"], nodes, 0)
		want, _ := decodeView(original[i].modelView.raw)
		// The only removed values are exact snippets derived from full content.
		for _, raw := range resultItems(want) {
			delete(raw.(map[string]any), "snippet")
		}
		if !reflect.DeepEqual(expanded, want["result"]) {
			t.Fatalf("unique facts/order lost at %d", i)
		}
	}
	unchanged, _ := json.Marshal(original)
	if string(unchanged) != string(before) {
		t.Fatal("mutated original observation/messages")
	}
}
func TestContextViewNeverGuessesConcatenatedState(t *testing.T) {
	messages := contextFixtureMessages()
	for i := range messages {
		messages[i].modelView = nil
	}
	reducer := newContextReducer(messages)
	if _, ok := reducer.next(); ok {
		t.Fatal("parsed untrusted concatenated text")
	}
	messages = contextFixtureMessages()
	messages[3].Content += "修正：不能删尾部"
	messages[5].modelView = nil
	reducer = newContextReducer(messages)
	if _, ok := reducer.next(); ok {
		t.Fatal("changed content provenance accepted")
	}
}
