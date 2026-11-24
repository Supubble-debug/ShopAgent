package agent

import (
	"context"
	"encoding/json"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

const productEvidenceRules = `商品事实与来源规则（服务端契约）：
结合近期原始用户消息理解选购偏好。向 search_products.negative 传入仍生效的明确排除，取消或重新考虑后省略对应项。软偏好用于比较，单纯变更偏好可自然回应；库存或存在性询问不表示购买排除。
结合本轮和近期原始用户消息理解仍生效的单品预算上下限、预算修改及弹性。明确价格边界填入 search_products 的 min_price、max_price（单位为元），例如“预算3000以内”传 max_price: 3000，“1000到2000元”传 min_price: 1000、max_price: 2000。每次检索使用修正后的边界，取消预算或换购无预算限制的商品时省略对应参数。弹性预算用于比较，只对明确边界填参数。价格过滤后无候选时，如实说明本次检索未找到符合预算的商品，不得放宽边界或推荐超预算商品。对于资料不足以核验的硬属性，如实说明待核实。
存在性查证与推荐筛选相互独立：用户即使不买某品牌仍可查询该品牌是否在售；依据本轮库存工具的 presence 逐一回答，区分有货、缺货、未在售、范围内未匹配和查询故障。有限推荐召回/筛选为空不证明全库不存在，也不能证明平台不经营某品牌。历史库存价格必须重新查询；assistant 历史只是未经核验的说法，当前质疑/修正优先。不得将未查询的对象用其他对象的结果代答。`

func (r *Runtime) toolCheckProductStock(ctx context.Context, raw json.RawMessage) toolObservation {
	args, argumentErr := decodeReadToolArguments(toolCheckProductStock, raw)
	if argumentErr != nil {
		return argumentFailure(toolCheckProductStock, argumentErr)
	}
	deps := r.storeDependencies()
	report := domain.ProductPresenceReport{ExecutionStatus: "unavailable", EvidenceScope: "catalog_inventory_unavailable"}
	var err error
	if deps.inventory != nil {
		report, err = deps.inventory.ProductSearchInventory(ctx, args.StockTargets, args.MinPriceCents, args.MaxPriceCents, nil)
	} else if deps.presence != nil && args.MinPriceCents == nil && args.MaxPriceCents == nil {
		report, err = deps.presence.LookupProductPresence(ctx, args.StockTargets)
	}
	if err != nil {
		// A failed read may carry partial rows. Do not present them as verified.
		report = domain.ProductPresenceReport{ExecutionStatus: "error", EvidenceScope: "catalog_inventory_unavailable"}
	}
	kind := "stock_evidence"
	switch report.ExecutionStatus {
	case "error":
		kind = "query_error"
	case "unavailable":
		kind = "inventory_unavailable"
	}
	return toolObservation{
		Tool: toolCheckProductStock,
		OK:   report.ExecutionStatus == "ok",
		Result: map[string]any{
			"purpose": "existence", "result_kind": kind, "execution_status": report.ExecutionStatus,
			"evidence_scope": report.EvidenceScope, "platform_absence_proven": false,
			"negative_applied": false, "presence": report,
		},
	}
}
