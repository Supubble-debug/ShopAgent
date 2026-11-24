// Package generationmock is used only by isolated tests and the standalone demo.
// It is not registered by cmd/api and accepts no fault switches from chat requests.
package generationmock

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

func Handler(scenario string) http.Handler {
	var calls atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream   bool   `json:"stream"`
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			if scenario == "aux_failure" && req.Model == "test-followups" {
				w.WriteHeader(503)
				return
			}
			content := `{"route":"guide","level":"P1","intent":"product_deep","secondary_level":"None"}`
			if scenario == "cart_add" || scenario == "cart_clarification" {
				content = `{"route":"non_guide","intent":"cart_service"}`
			}
			if req.Model == "test-followups" {
				content = `["继续查看？"]`
			}
			if req.Model == "test-summary" {
				content = "理解当前资料问题"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
			return
		}
		n := calls.Add(1)
		if scenario == "timeout" {
			<-r.Context().Done()
			return
		}
		if scenario == "upstream_http" {
			w.WriteHeader(503)
			fmt.Fprint(w, "private upstream response must not appear")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if scenario == "read_error" {
			w.Header().Set("Content-Length", "99999")
		}
		delta := func(text string) {
			b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": text}}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
			w.(http.Flusher).Flush()
		}
		done := func() { fmt.Fprint(w, "data: [DONE]\n\n"); w.(http.Flusher).Flush() }
		switch scenario {
		case "cart_add":
			last := ""
			if len(req.Messages) > 0 {
				last = req.Messages[len(req.Messages)-1].Content
			}
			if !strings.HasPrefix(last, "Observation:\n") {
				delta(`{"type":"tool_call","tool":"add_cart_item","arguments":{"product_id":"p_mouse_001","quantity":1}}`)
			} else if strings.Contains(last, `"ok":true`) {
				delta("<final>已加入购物车。</final>")
			} else {
				delta("<final>本次未能加入购物车。</final>")
			}
			done()
		case "cart_clarification":
			delta("<final>请确认要加入购物车的商品。</final>")
			done()
		case "protocol_error":
			delta("不符合协议的输出")
			done()
		case "recovery":
			if n == 1 {
				delta("不符合协议的输出")
				done()
			} else {
				delta("<final>协议纠偏后完整回答。</final>")
				done()
			}
		case "empty":
			done()
		case "filtered_empty":
			delta("<final><item>not_allowed</item></final>")
			done()
		case "step_limit":
			delta(`{"type":"tool_call","tool":"search_knowledge","arguments":{"query":"fixture"}}`)
			done()
		case "read_error", "premature_eof":
			delta("<final>这是已经生成的一段正文，必须被保存，不能在中断后丢弃，也不能混入新的完整兜底回答。")
		case "unclosed_final":
			delta("<final>这是未闭合但已经发出的正文，需要保留。")
			done()
		case "cancel", "disconnect":
			delta("<final>已经输出的部分正文，需要保留并记录中断原因。")
			time.Sleep(300 * time.Millisecond)
			delta("后续正文。</final>")
			done()
		case "no_answer":
			delta("<final>当前取得的资料证据未记载电池容量，无法确认。</final>")
			done()
		case "finish_only":
			delta("<final>只有finish_reason也正常完成。</final>")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		default:
			delta("<final>这是正常完整回答，事实需由人工核对。</final>")
			done()
		}
	})
}
