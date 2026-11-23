package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func cartSavingsBlocks(observation toolObservation) []domain.AgentBlock {
	savings, _ := observation.Result["savings"].(*domain.CartSavings)
	if savings == nil || savings.Status != "ok" {
		return nil
	}
	blocks := []domain.AgentBlock{}
	if savings.Preview.DiscountAmount != "0.00" && savings.Preview.DiscountAmount != "" {
		data, _ := json.Marshal(savings.Preview)
		var summary map[string]any
		_ = json.Unmarshal(data, &summary)
		blocks = append(blocks, domain.AgentBlock{Type: "discount_preview", Title: "当前优惠试算", Summary: summary, Message: "下单自动使用已领适用券，以结算结果为准"})
	}
	if len(savings.Claimable) > 0 {
		items := []map[string]any{}
		for _, offer := range savings.Claimable {
			item := compactCoupon(offer.Coupon)
			item["claimable"] = true
			item["additional_saving"] = offer.AdditionalSaving
			items = append(items, item)
		}
		blocks = append(blocks, domain.AgentBlock{Type: "coupon_list", Title: "可领取的优惠券", Items: items, Message: "领取后可享优惠，候选券的节省金额不能直接相加"})
	}
	return blocks
}

func emitCartSavingsBlocks(runID string, observation toolObservation, result *reactRunResult, emit func(domain.SSEEvent) error) error {
	for _, block := range cartSavingsBlocks(observation) {
		item := block
		if err := emit(domain.SSEEvent{Type: "block_delta", RunID: runID, Block: &item}); err != nil {
			return err
		}
		result.FinalBlocks = append(result.FinalBlocks, block)
	}
	return nil
}

func cartSavingsMessage(savings *domain.CartSavings) string {
	if savings == nil {
		return ""
	}
	if savings.Status != "ok" {
		return "优惠暂时无法查询，可稍后再试。"
	}
	parts := []string{}
	if savings.Preview.DiscountAmount != "" && savings.Preview.DiscountAmount != "0.00" {
		parts = append(parts, fmt.Sprintf("当前选中商品预计可优惠 ¥%s，下单会自动使用适用的已领券，最终金额以结算结果为准。", savings.Preview.DiscountAmount))
	}
	if len(savings.Claimable) > 0 {
		c := savings.Claimable[0]
		parts = append(parts, fmt.Sprintf("还有可领取的“%s”，领取后当前购物车预计可再省 ¥%s。可前往优惠券页领取，或告诉我帮你领取；尚未自动领券。", c.Coupon.Name, c.AdditionalSaving))
	}
	return strings.Join(parts, " ")
}

func checkoutSavingsMessage(orders []domain.Order) string {
	var total int64
	for _, order := range orders {
		// Amounts here are server-computed decimal cents, never model input.
		var whole, frac int64
		if _, err := fmt.Sscanf(order.DiscountAmount, "%d.%d", &whole, &frac); err == nil {
			total += whole*100 + frac
		}
	}
	if total == 0 {
		return ""
	}
	return fmt.Sprintf("已自动应用适用优惠，合计优惠 ¥%d.%02d；订单和支付金额已按优惠后金额计算。", total/100, total%100)
}
