package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
)

type intentToolPolicy struct {
	Tools    []string `json:"tools"`
	Skills   []string `json:"skills"`
	Disabled []string `json:"disabled"`
	Focus    []string `json:"focus"`
}

func (r *Runtime) intentToolPolicyPrompt(ctx context.Context, plan runPlan) string {
	policy := r.policyForPlan(ctx, plan)
	intent := plan.ReferenceIntent()
	var builder strings.Builder
	builder.WriteString("当前子意图工具策略：\n\n")
	builder.WriteString("可用工具：\n")
	writeNamedList(&builder, policy.Tools, toolDescriptions())
	builder.WriteString("\n可用 skill：\n")
	writeNamedList(&builder, policy.Skills, skillDescriptions())
	builder.WriteString("\n禁用能力：\n")
	writePlainList(&builder, policy.Disabled)
	builder.WriteString("\n工具使用侧重：\n")
	writePlainList(&builder, policy.Focus)
	builder.WriteString("\n硬约束：\n")
	builder.WriteString("- 本轮只能调用“可用工具”列表中的工具；禁止调用“禁用能力”中的工具。\n")
	builder.WriteString("- 如果需要的能力不在可用工具或可用 skill 中，输出 final 澄清或说明能力边界，不要绕过策略。\n")
	builder.WriteString("- search_products 返回 relevance_status=weak/no_match 时，不得把候选商品当作推荐或挂品。\n")
	builder.WriteString(fmt.Sprintf("- 当前 route=%s，intent=%s。\n", plan.Route, intent))
	return builder.String()
}

func (r *Runtime) availableToolsPrompt(ctx context.Context, plan runPlan) string {
	policy := r.policyForPlan(ctx, plan)
	return namedListText(policy.Tools, toolDescriptions())
}

func (r *Runtime) availableSkillsPrompt(ctx context.Context, plan runPlan) string {
	policy := r.policyForPlan(ctx, plan)
	return namedListText(policy.Skills, skillDescriptions())
}

func (r *Runtime) toolFocusPrompt(ctx context.Context, plan runPlan) string {
	policy := r.policyForPlan(ctx, plan)
	lines := append([]string{}, policy.Focus...)
	if containsString(policy.Tools, toolSearchProducts) {
		lines = append(lines,
			"商品推荐、商品对比和推荐价格使用 search_products；用户明确指定资料查证时可直接 search_knowledge。",
			"结合多轮原始用户消息，只把当前仍生效的明确排除放入 negative。取消或改口后省略该项；软偏好结合对话用于比较。命中排除条件的具体商品由服务端在回答末尾统一说明，无需在正文重复列举。单品预算的明确边界通过 min_price / max_price 硬过滤；整套预算按组合与实际标价说明。",
			"调用 search_products 时，query 优先使用品牌/产品线/核心品类/明确型号，保持短而稳定；写代码、做演示、办公、通勤、送礼等使用场景不要塞进首次检索 query。",
		)
		if managesRecommendationSearch(plan) {
			lines = append(lines,
				"普通品类推荐的首搜和补搜都用用户范围内有依据的检索词。价格边界和排除分别使用对应参数，query 保留明确型号、尺码等有效检索条件。候选足够时直接推荐并给出有商品事实支持的理由。正常查空、候选偏少或品类单一时，可在本轮上限内换一个同范围的词。",
				"根据 recommendation_search.executed_query、execution_status 和 returned_catalog_categories 说明实际搜索及返回品类。品类覆盖只描述本轮候选，不能推断未查品类无货或已经搜遍。宽泛需求只覆盖一部分时，可先给合适候选，再问是否想看其他品类；用户已指定清楚的品类时，无需再次追问品类。",
				"execution_status=error 是查询失败，degraded 是部分渠道不可用，not_executed 表示这次未执行。查询故障不能按正常查空处理。有前次查到的合适商品时继续给出有据的推荐，服务端会附上查询故障提示。",
			)
		}
	}
	if containsString(policy.Tools, toolSearchImage) {
		lines = append(lines, "用户上传图片、拍照找货、图片找同款、识图时，优先调用 search_image_products；不要声称 VLM 未配置。")
	}
	if containsString(policy.Tools, toolSearchKnowledge) {
		lines = append(lines, "资料查证时必须取得本轮 search_knowledge 证据；search_products 仅提供商品信息，找到商品不等于已读资料。当前明确指定资料名时可直接独立知识查询，不必先搜商品；明确商品已获得可靠 product_id 时使用该 ID 限定关联资料，不猜 ID、不以标题相似冒充关联。不带商品范围时必须核对命中文档是否对应当前指定对象，排除其他商品专属资料，不能把独立资料当作所有商品规则。价格、库存已由业务接口提供时不要求查知识。健康无匹配或缺少事实应说明无法确认/请求补充，工具执行异常说明暂时无法查询，不称业务不支持；不得编造。历史回答复用不是本轮新检索，当前明确新对象优先于历史。")
	}
	if containsString(policy.Tools, toolAddCartItem) {
		lines = append(lines, "只有本轮用户明确要求加购时才调用 add_cart_item。浏览、对比、询问、假设或提及历史操作时不要写购物车。加购目标使用本轮用户明确提供的 product_id、近期真实展示的商品卡或本轮相关搜索结果；按卡片所在轮次及 position 理解指代。商品、规格或数量有歧义时先用 search_products 核实或请用户简短确认。quantity 是本次新增件数；用户明确说了数量时必须填写，不能使用购物车总数。")
		lines = append(lines, "加购成功的 observation.savings 已自动查询当前购物车适用优惠。必须向用户说明可领取的优惠券及领取后预计额外节省金额；已领券在下单时自动择优使用。未领券只提醒，不擅自领取；多张候选券的预计额外节省不能相加。优惠查询不可用时如实说明，不影响已成功的加购。")
	}
	if containsString(policy.Tools, toolUpdateCartItem) || containsString(policy.Tools, toolDeleteCartItem) {
		lines = append(lines, "修改或删除购物车前必须有 cart_item_id；如果用户按序号描述，先调用 get_cart。可合并更新优先一次 quantity+selected；同目标独立动作先调用 plan_cart_updates(mode=sequential)，只引用返回的 action_ref。tool_call 顶层可带 action_ref，arguments 仍仅含业务字段。按 depends_on 执行；重复提议沿用原引用；conflict 不可改参或自造 ID；uncertain 先恢复原动作，clarification_required 应 final 请求用户澄清。")
	}
	if containsString(policy.Tools, toolCheckout) {
		lines = append(lines, "只有本轮用户明确要求结算或提交订单时才调用 checkout。仅询问金额、流程或提及历史结算时只读或回答。checkout 前先调用 get_cart，确认选中项；以工具的实际结果确认是否下单。")
	}
	lines = append(lines,
		"本轮只能调用“可用工具”列表中的工具；禁止调用未列出的工具。",
		"如果需要的能力不在可用工具或可用 skill 中，输出 final 澄清或说明能力边界。",
	)
	return plainListText(uniqueNonEmpty(lines))
}

func (r *Runtime) finalOutputRulesPrompt(ctx context.Context, plan runPlan) string {
	rules := stripNonGuideFinalOutputRules(r.stringConfig(ctx, "agent.prompt.final_output_rules", configcenter.DefaultFinalOutputRulesPrompt))
	if plan.Route == "non_guide" {
		nonGuideRules := strings.TrimSpace(r.stringConfig(ctx, "agent.prompt.non_guide_final_output_rules", configcenter.DefaultNonGuideFinalOutputRulesPrompt))
		if nonGuideRules != "" {
			rules = strings.TrimSpace(rules + "\n" + nonGuideRules)
		}
	}
	policy := r.policyForPlan(ctx, plan)
	extras := make([]string, 0, 2)
	if containsString(policy.Tools, toolSearchKnowledge) {
		extras = append(extras, "search_knowledge 返回的资料片段只能作为依据引用，不要编造未出现在工具结果中的内容。")
	}
	if containsString(policy.Tools, toolSearchProducts) {
		extras = append(extras, "商品检索结果如果没有可靠命中，不得把候选商品当作推荐或挂品；说明本次实际检索中未找到合适结果，不推断未查品类或全库库存。")
	}
	if containsString(policy.Tools, toolSearchImage) {
		extras = append(extras, "图片检索结果只能说明“相似商品/同款候选”，不要声称已经识别出图片中真实品牌或型号；没有命中时请提示用户补充文字线索。")
	}
	if len(extras) > 0 {
		rules = strings.TrimSpace(rules + "\n" + plainListText(extras))
	}
	return rules
}

func stripNonGuideFinalOutputRules(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	skip := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "- 非导购服务结果") {
			skip = true
			continue
		}
		if strings.HasPrefix(trimmed, "- 结构化标签中的数据必须来自") {
			continue
		}
		if skip {
			if strings.HasPrefix(trimmed, "- ") && !strings.HasPrefix(trimmed, "- <") {
				skip = false
			} else {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func (r *Runtime) toolAllowedForPlan(ctx context.Context, plan runPlan, tool string) bool {
	tool = strings.TrimSpace(tool)
	if tool == "" {
		return false
	}
	policy := r.policyForPlan(ctx, plan)
	if len(policy.Tools) == 0 {
		return false
	}
	for _, item := range policy.Tools {
		if item == tool {
			return true
		}
	}
	return false
}

func (r *Runtime) skillAllowedForPlan(ctx context.Context, plan runPlan, skill string) bool {
	skill = strings.TrimSpace(skill)
	if skill == "" {
		return false
	}
	policy := r.policyForPlan(ctx, plan)
	if len(policy.Skills) == 0 {
		return false
	}
	for _, item := range policy.Skills {
		if item == skill {
			return true
		}
	}
	return false
}

func (r *Runtime) policyForPlan(ctx context.Context, plan runPlan) intentToolPolicy {
	policies := parseIntentToolPolicies(r.stringConfig(ctx, "agent.prompt.intent_tool_policy", configcenter.DefaultIntentToolPolicyPrompt))
	keys := []string{plan.ReferenceIntent()}
	if plan.Route == "non_guide" {
		keys = appendUnique(keys, normalizeNonGuideIntent(plan.Intent, "non_guide"))
	}
	keys = appendUnique(keys, plan.Route)
	if plan.Route == "guide" {
		keys = append(keys, "category_shop_no_brand")
	}
	keys = append(keys, "non_guide")
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if policy, ok := policies[key]; ok {
			policy = stockToolPolicy(normalizeIntentToolPolicy(policy), plan)
			if plan.Route == "non_guide" && normalizeNonGuideIntent(plan.Intent, "non_guide") == "cart_service" &&
				slices.Contains(policy.Tools, toolAddCartItem) && !slices.Contains(policy.Disabled, toolAddCartItem) {
				// Older published policies predate product lookup inside the cart flow.
				policy.Tools = appendUnique(policy.Tools, toolSearchProducts)
				policy.Disabled = slices.DeleteFunc(policy.Disabled, func(tool string) bool { return tool == toolSearchProducts })
				sort.Strings(policy.Tools)
			}
			return policy
		}
	}
	return stockToolPolicy(intentToolPolicy{Tools: []string{toolSearchProducts, toolSearchKnowledge}}, plan)
}

func stockToolPolicy(policy intentToolPolicy, plan runPlan) intentToolPolicy {
	if plan.Route != "guide" || isToolIntent(plan.Intent) || containsString(policy.Disabled, toolCheckProductStock) {
		policy.Tools = slices.DeleteFunc(policy.Tools, func(tool string) bool { return tool == toolCheckProductStock })
	} else if containsString(policy.Tools, toolSearchProducts) && !containsString(policy.Disabled, toolSearchProducts) {
		// Guide policies saved before this tool existed can use it as well.
		policy.Tools = appendUnique(policy.Tools, toolCheckProductStock)
		sort.Strings(policy.Tools)
	}
	return policy
}

func parseIntentToolPolicies(raw string) map[string]intentToolPolicy {
	var policies map[string]intentToolPolicy
	if err := json.Unmarshal([]byte(raw), &policies); err == nil && len(policies) > 0 {
		return policies
	}
	var fallback map[string]intentToolPolicy
	_ = json.Unmarshal([]byte(configcenter.DefaultIntentToolPolicyPrompt), &fallback)
	return fallback
}

func normalizeIntentToolPolicy(policy intentToolPolicy) intentToolPolicy {
	policy.Tools = uniqueNonEmpty(policy.Tools)
	if containsString(policy.Tools, toolUpdateCartItem) && !containsString(policy.Disabled, toolPlanCartUpdates) {
		policy.Tools = appendUnique(policy.Tools, toolPlanCartUpdates)
	}
	policy.Skills = uniqueNonEmpty(policy.Skills)
	policy.Disabled = uniqueNonEmpty(policy.Disabled)
	policy.Focus = uniqueNonEmpty(policy.Focus)
	sort.Strings(policy.Tools)
	sort.Strings(policy.Skills)
	sort.Strings(policy.Disabled)
	return policy
}

func writeNamedList(builder *strings.Builder, items []string, descriptions map[string]string) {
	if len(items) == 0 {
		builder.WriteString("- 无\n")
		return
	}
	for _, item := range items {
		if description := strings.TrimSpace(descriptions[item]); description != "" {
			builder.WriteString(fmt.Sprintf("- %s：%s\n", item, description))
			continue
		}
		builder.WriteString(fmt.Sprintf("- %s\n", item))
	}
}

func namedListText(items []string, descriptions map[string]string) string {
	var builder strings.Builder
	writeNamedList(&builder, items, descriptions)
	return strings.TrimSpace(builder.String())
}

func writePlainList(builder *strings.Builder, items []string) {
	if len(items) == 0 {
		builder.WriteString("- 无\n")
		return
	}
	for _, item := range items {
		builder.WriteString(fmt.Sprintf("- %s\n", item))
	}
}

func plainListText(items []string) string {
	var builder strings.Builder
	writePlainList(&builder, items)
	return strings.TrimSpace(builder.String())
}

func uniqueNonEmpty(items []string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func toolDescriptions() map[string]string {
	descriptions := map[string]string{
		toolPlanCartUpdates: `分配/恢复本 Run 不可变购物车动作计划，只允许服务端从持久化用户消息核验的单目标明确数量/选中更新或明确连续数量修改。参数 {"cart_item_id":"ID","mode":"merged"}，mode 可选 merged（新计划默认，优先合并可合并更新）/sequential（独立动作按依赖顺序）；省略 mode 时若已有计划则原样恢复。拒绝 null、未知/重复字段。返回服务端 action_ref，执行时放 tool_call 顶层，禁止放 arguments。请求不明确须 final 请求澄清，不得伪造引用或新计划。`,

		toolSearchProducts:    `搜索当前商品库，用于查找可推荐商品、价格、卖点和风险；只允许推荐 relevance_status=ok 的商品。参数 {"query":"正向商品关键词，2-4个词，不要包含否定词","limit":5,"constraints":{"brands":[],"terms":[],"categories":[]},"negative":{"brands":[],"terms":[],"categories":[],"features":[]}}。用户说“不要/不买/排除/非 某品牌或属性”时，query 只放正向需求，把被排除项放到 negative。明确的单品价格边界使用可选 min_price / max_price（元）。`,
		toolCheckProductStock: `只读核对商品、型号或品牌库存。参数 {"targets":["MacBook Pro"]}；只在用户明确限定价格时可加 min_price_cents/max_price_cents（人民币分）。`,
		toolSearchImage:       `按图片向量检索相似商品，用于拍照找货、图片找同款、识图搜商品。参数 {"file_id":"上传文件ID，可为空","object_key":"MinIO对象key，可为空","image_url":"外部 http(s) 图片URL，可为空","limit":5}；如果本轮用户已上传图片，优先只传 {"limit":5}，或传 file_id；合法 API 文件 URL 可兼容归一化为 file_id。`,
		toolSearchKnowledge:   `搜索知识库资料，用于查找选购依据、场景清单、平台规则、材料解释和售后边界。参数 {"query":"需要查证的问题","limit":3,"product_id":"可选的明确商品ID","document_title":"可选的准确文档标题","document_id":"可选的已确认文档ID"}。指定文档标题先定位，唯一匹配才查询其片段；歧义需用户澄清、未找到不回退全库。query可为空，但必须提供可靠商品或文档范围，按既有TopK和预算读取该范围部分证据；非空query做关键词搜索。同一可靠范围内关键词正常零命中时，工具会补读一次有限片段，retrieval_attempts保留两次实际查询，不放宽来源。关键词零命中不代表资料不存在，补读片段也不代表事实充分或已读全文。与product_id同时给出取交集。传 product_id 时仅查询该商品明确关联的资料，未绑定资料不属于该范围；不传时保留独立资料查询。`,
		toolGetCart:           `读取当前用户购物车，用于确认 cart_item_id、选中状态和数量。参数 {}。`,
		toolAddCartItem:       `加入购物车；product_id 必填非空字符串，最多64字符。参数 {"product_id":"商品ID","sku_id":"SKU ID","quantity":1}。sku_id 可选字符串，最多64字符，缺失默认空字符串以选择默认SKU；quantity 可选整数1..2147483647，仅缺失默认1，显式0或负数拒绝。`,
		toolUpdateCartItem:    `修改购物车项数量或选中状态；cart_item_id 必填非空字符串，最多64字符。参数 {"cart_item_id":"购物车项ID","quantity":2,"selected":true}。quantity 可选整数1..2147483647；selected 可选boolean；两者至少提供一个，selected=false 是有效更新，无默认更新字段。`,
		toolDeleteCartItem:    `删除购物车项；cart_item_id 必填非空字符串，最多64字符。参数 {"cart_item_id":"购物车项ID"}。`,
		toolCheckout:          `基于当前选中购物车项创建待支付订单。无参数，只接受 {} 或省略 arguments；不接受 null 或任何字段。`,
		toolListOrders:        `查询当前用户订单列表，用于订单、物流、售后前置定位。参数 {"status":"可选订单状态","limit":5}。`,
		toolGetOrder:          `查询当前用户单个订单详情。参数 {"order_id":"订单ID"}；用户未提供订单ID时先调用 list_orders。`,
		toolPayOrder:          `支付待支付订单，推进本地虚拟支付状态。参数 {"order_id":"订单ID","method":"mock_balance"}；order_id 必填非空字符串，最多64字符。method 可选字符串，仅缺失默认 mock_balance；只允许规范值 mock_balance 和旧值 mock（自动归一化为 mock_balance），空字符串拒绝，大小写敏感。`,
		toolCancelOrder:       `取消当前用户待支付订单。参数 {"order_id":"订单ID","reason":"取消原因"}；order_id 必填非空字符串，最多64字符；reason 可选字符串1..256字符，仅缺失默认“用户取消”，显式空白或超长拒绝。`,
		toolConfirmReceipt:    `确认当前用户已发货订单收货。参数 {"order_id":"订单ID"}；order_id 必填非空字符串，最多64字符。`,
		toolPreviewDiscount:   `读取当前购物车优惠试算结果。参数 {}。`,
		toolListCoupons:       `查询当前用户可领取优惠券。参数 {"limit":5}。`,
		toolListUserCoupons:   `查询当前用户已领取优惠券。参数 {"status":"可选状态","limit":5}。`,
		toolClaimCoupon:       `领取优惠券。参数 {"coupon_id":"优惠券ID"}；coupon_id 必填非空字符串，最多64字符。`,
		toolListPromotions:    `查询平台或商家促销活动。参数 {"merchant_id":"可选商家ID","limit":5}。`,
		toolListReviews:       `查询商品可见评价并返回评分摘要。参数 {"product_id":"商品ID","limit":5}；必须明确 product_id。`,
		toolCreateReview:      `对已完成订单项发布评价。参数 {"order_id":"订单ID","order_item_id":"订单项ID","rating":5,"content":"评价内容","tags":[]}；order_id、order_item_id 必填非空字符串，分别最多64字符；rating 必填整数1..5；content 必填非空字符串，最多65535 UTF-8字节；tags 可选字符串数组，仅缺失默认[]，最多20项，每项1..64字符。`,
	}
	for tool := range writeToolFields {
		descriptions[tool] += ` 参数必须为JSON对象；拒绝未知字段、重复字段、显式null和类型错误。字符串去除首尾空白后校验长度；整数不接受字符串、小数或指数形式。失败返回 error.code、error.field、error.reason，按错误修正后再调用。`
	}
	for tool := range writeToolFields {
		descriptions[tool] += ` 服务端管理 operation_id，不要在 arguments 或协议中生成/传入此字段。同一Run内同一工具/业务目标的重复提议视为重试，返回首次成功快照；不得用重复提议表示再次执行。同一目标改变参数会返回 operation_conflict；参数校验失败尚未绑定身份时可修正重试。新的“再加一件”须来自新的用户消息/Run；同轮多件请首次明确 quantity。observation.operation 表示 executed/replayed/waiting/uncertain/conflict 等状态；waiting或uncertain时只能原操作重试，不能改参数、换目标或声称已成功。`
	}
	descriptions[toolUpdateCartItem] += ` quantity/selected 保留字段存在性：省略与显式提供不同；同轮同购物车项首次合法请求绑定后，补字段或改值均冲突，不存在隐式修订操作。`
	descriptions[toolClaimCoupon] += ` 新用户消息/Run 可再次提出领取，仍须遵守库存及 per_user_limit；不同Run不按相同参数永久去重。`
	descriptions[toolCreateReview] += ` 新操作仍遵守订单项唯一约束，不能把另一操作已有的评价当成本次成功。`
	readContracts := map[string]string{
		toolSearchProducts:    `query必填非空字符串，最多1024字符；limit整数1..10，仅缺失默认5。constraints 接受 brands/terms/categories 数组；negative 另接受 features。每类最多20项，元素非空字符串，品牌最多64字符，词、类目和特征最多128字符；空对象、空数组有效。min_price / max_price 可选，接受能精确换算为整数分的非负 JSON 数字，下限不能超过上限。rerank_model_enabled/llm_filter_enabled可选boolean，false有效，缺失沿用配置。`,
		toolCheckProductStock: `targets必填，1..4 个非空字符串，每项最多128字、8个词。min_price_cents/max_price_cents是可选的非负整数，价格下限不能超过上限。`,
		toolSearchImage:       `limit整数1..10，仅缺失默认5。file_id/object_key/image_url可选字符串，最多64/512/2048字符，允许空字符串。URL只接受带host的http(s)或合法API文件路径；归一化后file_id优先于object_key，后者优先于外部URL。全部显式字段通过校验且来源为空后才使用图片附件；不能用附件掩盖非法字段。可省略arguments或用{}走附件回退。`,
		toolSearchKnowledge:   `query可缺失或为空，最多1024字符；document_title最多256字符；document_id/product_id最多64字符，允许空字符串。query和三种范围至少一个非空；limit整数1..8，仅缺失默认3。必须提供arguments对象，可信标题覆盖前也先校验原始参数，不会洗掉重复字段或类型错误。`,
		toolGetCart:           `无参数，仅接受省略arguments或{}。`,
		toolListOrders:        `status可省略或传空字符串表示不筛选；可查询状态为pending_payment、pending_ship、shipped、completed、canceled、closed_timeout、refund_requested、refunded。limit整数1..10，仅缺失默认5；可省略arguments或用{}。`,
		toolGetOrder:          `order_id必填非空字符串，最多64字符；arguments必须为对象。`,
		toolPreviewDiscount:   `无参数，仅接受省略arguments或{}。`,
		toolListCoupons:       `limit整数1..20，仅缺失默认5；可省略arguments或用{}。`,
		toolListUserCoupons:   `status可省略或传空字符串表示不筛选；仅允许unused、used、expired，按持久化状态精确筛选，不根据有效期自动改写状态。limit整数1..20，仅缺失默认5；可省略arguments或用{}。`,
		toolListPromotions:    `merchant_id可选字符串，最多64字符，缺失/空字符串不筛选；limit整数1..20，仅缺失默认5；可省略arguments或用{}。`,
		toolListReviews:       `product_id必填非空字符串，最多64字符；limit整数1..20，仅缺失默认5；arguments必须为对象。`,
	}
	for tool, contract := range readContracts {
		descriptions[tool] += " " + contract + ` 所有参数必须符合严格JSON契约：拒绝null、未知/重复字段（含嵌套）、错类型、0/负数/超限limit；整数不接受字符串、小数或指数。字符串去首尾空白后校验。失败返回error.code、error.field、error.reason，按可定位字段路径修正后重试，不能把参数错误当成健康空结果。`
	}
	return descriptions
}

func skillDescriptions() map[string]string {
	return map[string]string{
		"navigate_cart":     "返回前端跳转购物车的 action。",
		"navigate_orders":   "返回前端跳转订单页的 action。",
		"navigate_products": "返回前端跳转商品列表页的 action。",
		"coupon_help":       "说明优惠券入口、领取方式和使用边界。",
		"order_help":        "说明订单、物流、支付状态入口和需要的信息。",
		"after_sales_help":  "说明退换货、售后规则和下一步入口。",
	}
}
