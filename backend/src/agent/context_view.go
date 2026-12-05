package agent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

const observationPrefix = "Observation:\n"
const observationSuffix = "\n\n继续。需要更多信息则继续输出 tool_call 或 skill_call JSON；信息足够则输出 <final>最终回答</final>。"

// The snapshot can only be attached by the server's structured observation builder.
// No reducer parses or guesses business state from concatenated model/user text.
type observationModelView struct {
	originalContent, raw string
	pinned               bool
}

func observationMessage(observation toolObservation) ChatMessage {
	raw := observationForModel(observation)
	content := observationPrefix + raw + observationSuffix
	read := false
	switch observation.Tool {
	case toolSearchProducts, toolCheckProductStock, toolSearchImage, toolSearchKnowledge, toolGetCart, toolListOrders, toolGetOrder, toolPreviewDiscount, toolListCoupons, toolListUserCoupons, toolListPromotions, toolListReviews:
		read = true
	}
	return ChatMessage{Role: "user", Content: content, modelView: &observationModelView{originalContent: content, raw: raw, pinned: !read || !observation.OK || observation.Operation != nil}}
}
func decodeView(raw string) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var out map[string]any
	err := decoder.Decode(&out)
	return out, err
}
func canonicalView(value any) string { b, _ := json.Marshal(value); return string(b) }
func hasContextRef(node any) bool {
	m, ok := node.(map[string]any)
	return ok && m["_context_ref"] != nil
}

type contextReducer struct {
	messages []ChatMessage
	nodes    map[int]map[string]any
	eligible map[int]bool
	indexes  []int
	tried    map[string]bool
}
type contextProposal struct {
	messages          []ChatMessage
	node              map[string]any
	index             int
	strategy, pointer string
}

func newContextReducer(messages []ChatMessage) *contextReducer {
	r := &contextReducer{messages: append([]ChatMessage(nil), messages...), nodes: map[int]map[string]any{}, eligible: map[int]bool{}, tried: map[string]bool{}}
	latest := -1
	for i, m := range messages {
		if m.modelView == nil || m.Role != "user" || m.Content != m.modelView.originalContent {
			continue
		}
		node, err := decodeView(m.modelView.raw)
		if err != nil {
			continue
		}
		r.nodes[i] = node
		r.indexes = append(r.indexes, i)
		r.eligible[i] = !m.modelView.pinned && !containsReservedContextRef(node)
		latest = i
	}
	// The newest structured observation remains verbatim, including its display data.
	r.eligible[latest] = false
	return r
}
func (r *contextReducer) proposal(index int, strategy, pointer string, change func(map[string]any)) contextProposal {
	node, _ := decodeView(canonicalView(r.nodes[index]))
	change(node)
	messages := append([]ChatMessage(nil), r.messages...)
	messages[index].Content = observationPrefix + canonicalView(node) + observationSuffix
	return contextProposal{messages: messages, node: node, index: index, strategy: strategy, pointer: pointer}
}
func (r *contextReducer) accept(p contextProposal) {
	r.messages = p.messages
	r.nodes[p.index] = p.node
}
func (r *contextReducer) first(key string) bool {
	if r.tried[key] {
		return false
	}
	r.tried[key] = true
	return true
}
func resultItems(node map[string]any) []any {
	m, _ := node["result"].(map[string]any)
	if hasContextRef(m) {
		return nil
	}
	a, _ := m["items"].([]any)
	return a
}
func contextReference(index int, pointer string, value any) map[string]any {
	return map[string]any{"_context_ref": map[string]any{"message_index": index, "json_pointer": pointer, "content_sha256": modelbudget.Hash(canonicalView(value))}}
}

// Each proposal changes one proven-redundant field/subtree; even unique timing
// metadata stays, since a later task could ask about it. The caller serializes
// and recounts it, accepts only a smaller request and keeps all original messages.
func (r *contextReducer) next() (contextProposal, bool) {
	for _, i := range r.indexes {
		if !r.eligible[i] {
			continue
		}
		for j, item := range resultItems(r.nodes[i]) {
			m, ok := item.(map[string]any)
			if !ok || hasContextRef(m) {
				continue
			}
			snippet, sok := m["snippet"].(string)
			content, cok := m["content"].(string)
			// Select only an exact derived prefix. All unique/unknown natural language stays.
			if sok && cok && snippet != "" && strings.HasPrefix(content, snippet) && r.first(fmt.Sprintf("snippet/%d/%d", i, j)) {
				return r.proposal(i, "remove_derived_snippet", fmt.Sprintf("/result/items/%d/snippet", j), func(n map[string]any) { a := resultItems(n); m := a[j].(map[string]any); delete(m, "snippet") }), true
			}
		}
	}
	anchors := map[string]int{}
	for _, i := range r.indexes {
		result, ok := r.nodes[i]["result"].(map[string]any)
		if !ok || hasContextRef(result) {
			continue
		}
		key := canonicalView(result)
		if source, found := anchors[key]; found && r.eligible[i] && r.first(fmt.Sprintf("result/%d", i)) {
			return r.proposal(i, "reference_identical_old_result", "/result", func(n map[string]any) { n["result"] = contextReference(source, "/result", result) }), true
		}
		if _, found := anchors[key]; !found {
			anchors[key] = i
		}
	}
	type anchor struct{ message, item int }
	items := map[string]anchor{}
	for _, i := range r.indexes {
		for j, value := range resultItems(r.nodes[i]) {
			m, ok := value.(map[string]any)
			if !ok || hasContextRef(m) {
				continue
			}
			key := canonicalView(m)
			if source, found := items[key]; found && r.eligible[i] && r.first(fmt.Sprintf("item/%d/%d", i, j)) {
				return r.proposal(i, "reference_identical_candidate", fmt.Sprintf("/result/items/%d", j), func(n map[string]any) {
					ref := contextReference(source.message, fmt.Sprintf("/result/items/%d", source.item), m)
					// Keep the occurrence, original array order, ordinals and every identity locally.
					keys := []string{"index", "product_id", "sku_id", "item_id", "order_id", "cart_item_id", "document_id", "chunk_id", "chunk_index"}
					sort.Strings(keys)
					for _, k := range keys {
						if v, ok := m[k]; ok {
							ref[k] = v
						}
					}
					ref["occurrence_index"] = j + 1
					resultItems(n)[j] = ref
				}), true
			}
			if _, found := items[key]; !found {
				items[key] = anchor{i, j}
			}
		}
	}
	return contextProposal{}, false
}

func containsReservedContextRef(value any) bool {
	switch node := value.(type) {
	case map[string]any:
		if _, ok := node["_context_ref"]; ok {
			return true
		}
		for _, v := range node {
			if containsReservedContextRef(v) {
				return true
			}
		}
	case []any:
		for _, v := range node {
			if containsReservedContextRef(v) {
				return true
			}
		}
	}
	return false
}
