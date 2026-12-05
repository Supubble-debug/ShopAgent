package agent

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

// Only the current question, never quoted titles in appended history.
func explicitDocumentTitle(query string) string {
	query = strings.Split(query, "\n\n相关会话记忆：")[0]
	if !strings.Contains(query, "根据") && !strings.Contains(query, "依据") && !strings.Contains(query, "只使用") && !strings.Contains(query, "仅使用") {
		return ""
	}
	matches := regexp.MustCompile(`《([^《》]+)》`).FindAllStringSubmatch(query, -1)
	title := ""
	for _, m := range matches {
		v := strings.TrimSpace(m[1])
		if title != "" && title != v {
			return ""
		}
		title = v
	}
	return title
}
func documentScopedArguments(raw json.RawMessage, title string) (json.RawMessage, *toolArgumentError) {
	validated, err := decodeReadArguments(toolSearchKnowledge, raw, false)
	if err != nil {
		return nil, err
	}
	args := map[string]any{"query": validated.Query, "limit": validated.Limit, "document_title": title}
	if validated.ProductID != "" {
		args["product_id"] = validated.ProductID
	}
	// A model-proposed ID cannot override the user's title. ID-based disambiguation
	// remains possible on the tool API when no single quoted title is enforced.
	delete(args, "document_id")
	if args["query"] == title {
		args["query"] = ""
	}
	b, _ := json.Marshal(args)
	if _, err := decodeReadToolArguments(toolSearchKnowledge, b); err != nil {
		return nil, err
	}
	return b, nil
}

func scopedKnowledgeReadNeeded(plan rag.RetrievalPlan, result domain.RetrievalResult) bool {
	// Layered product lookup has already spent one shared bounded lookup budget.
	// Do not reset it through the old empty-query same-source fallback.
	if result.Coverage != nil {
		return false
	}
	if strings.TrimSpace(plan.Query) == "" || result.ExecutionStatus != "ok" || len(result.Items) != 0 || result.Channels["keyword"].Status != "ok" {
		return false
	}
	// Explicit document constraints take precedence, including failed resolution.
	if plan.DocumentTitle != "" || plan.DocumentID != "" {
		return result.DocumentScope != nil && result.DocumentScope.Status == "resolved" && result.DocumentScope.DocumentID != "" && result.DocumentScope.ReadableChunks > 0
	}
	scope := result.Channels["scope"]
	return plan.ProductID != "" && scope.Status == "ok" && scope.Count > 0
}

func knowledgeRetrievalAttempt(mode string, plan rag.RetrievalPlan, result domain.RetrievalResult) map[string]any {
	ids := []string{}
	for _, item := range result.Items {
		ids = append(ids, item.ChunkID)
	}
	return map[string]any{
		"mode": mode, "query": plan.Query, "product_id": plan.ProductID,
		"document_title": plan.DocumentTitle, "document_id": plan.DocumentID,
		"document_scope": result.DocumentScope, "execution_status": result.ExecutionStatus,
		"evidence_status": result.EvidenceStatus, "channels": result.Channels, "chunk_ids": ids,
	}
}

const knowledgeFinalRules = `资料结果与执行上限规则（服务端契约）：
相关性、来源适用性、覆盖与事实充分性是不同结论。绑定不等于知识完整；发现资料不等于已核实。营销文案、用户评价、同品牌、同商家、相似标题、Pro 等泛词或模型常识均不能证明官方核心数、带宽或同条件跑分。读取 coverage、authority、applicability、fact_sufficiency 及部分读取标记；未核实的来源不能用于确定的官方量化比较。
使用本轮可靠商品 ID，不反复改写全库宽泛关键词。多个商品分别查证，不能把一个商品的结果代答另一个。当前指定文档时不扩大来源。健康空结果、相关资料缺项、关联覆盖不完整和部分降级要正常说明本次能确认的部分及证据缺口，不称“全文没有”或“知识库完全没有”，也不称回答服务故障。真实查询故障如实说明无法查证。
达到读取预算或没有新增相关证据时，必须依据已得到的结果完成说明或请求必要澄清，不再搜索，不编造精确参数。`

type readConvergence struct {
	seen         map[string]toolObservation
	fingerprints map[string]map[string]bool
	stalls       map[string]int
}

func newReadConvergence() *readConvergence {
	return &readConvergence{seen: map[string]toolObservation{}, fingerprints: map[string]map[string]bool{}, stalls: map[string]int{}}
}
func lookupKey(call reactAction) (exact, target string) {
	if call.Tool != toolSearchKnowledge && call.Tool != toolSearchProducts && call.Tool != toolCheckProductStock {
		return "", ""
	}
	args, err := decodeReadToolArguments(call.Tool, call.Arguments)
	if err != nil {
		return "", ""
	}
	if call.Tool == toolCheckProductStock {
		sort.Strings(args.StockTargets)
		raw, _ := json.Marshal(args)
		key := call.Tool + ":" + string(raw)
		return key, key
	}
	raw, _ := json.Marshal(args)
	exact = call.Tool + ":" + string(raw)
	target = call.Tool + ":" + args.ProductID + ":" + args.DocumentID + ":" + args.DocumentTitle
	if args.ProductID == "" && args.DocumentID == "" && args.DocumentTitle == "" {
		ids := rag.IdentityAnchors(args.Query)
		sort.Strings(ids)
		target += ":" + strings.Join(ids, ",")
	}
	return
}
func (c *readConvergence) duplicate(call reactAction) (toolObservation, bool) {
	key, _ := lookupKey(call)
	v, ok := c.seen[key]
	return v, key != "" && ok
}
func (c *readConvergence) observe(call reactAction, obs toolObservation) bool {
	exact, target := lookupKey(call)
	if exact == "" {
		return false
	}
	c.seen[exact] = obs
	if c.fingerprints[target] == nil {
		c.fingerprints[target] = map[string]bool{}
	}
	// Count source identities/body, not timing/rerank display noise or final prose.
	keys := []string{}
	for _, id := range obs.ProductIDs {
		keys = append(keys, "product:"+id)
	}
	if items, ok := obs.Result["items"].([]map[string]any); ok {
		for _, item := range items {
			if id, ok := item["chunk_id"].(string); ok {
				body, _ := item["content"].(string)
				keys = append(keys, fmt.Sprintf("chunk:%s:%x", id, sha256.Sum256([]byte(body))))
			}
		}
	}
	added := 0
	for _, key := range keys {
		if !c.fingerprints[target][key] {
			c.fingerprints[target][key] = true
			added++
		}
	}
	if added == 0 {
		c.stalls[target]++
	} else {
		c.stalls[target] = 0
	}
	// Two different targets each get their own budget. A repeated empty global
	// query cannot consume all turns merely by paraphrasing its generic keywords.
	return c.stalls[target] >= 2
}
func knowledgeAnswerQuality(observations []toolObservation) string {
	found, partial, technical := false, false, false
	for _, obs := range observations {
		if obs.Tool != toolSearchKnowledge {
			continue
		}
		found = true
		if !obs.OK || obs.Result["execution_status"] == "error" {
			technical = true
		}
		if obs.Result["evidence_status"] == "no_match" {
			partial = true
		}
	}
	if technical {
		return "evidence_query_failed"
	}
	if partial {
		return "insufficient_evidence"
	}
	if found {
		return "evidence_unverified"
	}
	return "unknown"
}
func finalizationInstruction(reason string) ChatMessage {
	return ChatMessage{Role: "user", Content: "本轮只读查询已收敛，原因=" + reason + "。现在是唯一预留的最终成文机会，禁止再输出工具/skill调用。最后一次 observation 已完整提供，请仅输出 <final>...</final>：按当前证据说明能确认的部分、未取得的事实或必要澄清。不要把资料不足称为回答服务异常，也不要伪造参数；已执行的业务动作不得重做。"}
}
func applyFinalQuality(result *reactRunResult) {
	if result.Generation != nil {
		result.Generation.AnswerQuality = knowledgeAnswerQuality(result.Observations)
	}
}
