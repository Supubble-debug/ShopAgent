package store

import (
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestCartSavingsBestAssignmentAndStacking(t *testing.T) {
	now := time.Now()
	items := []domain.CartItem{{MerchantID: "a", Price: "100.00", Quantity: 1, Selected: true}, {MerchantID: "b", Price: "100.00", Quantity: 1, Selected: true}}
	coupon := func(id, scope, merchant, amount string) domain.UserCoupon {
		return domain.UserCoupon{UserCouponID: id, Status: "unused", Coupon: domain.Coupon{Scope: scope, MerchantID: merchant, Type: "fixed_amount", DiscountAmount: amount, Status: "active", StartAt: now.Add(-time.Hour), EndAt: now.Add(time.Hour)}}
	}
	// A greedy platform-first assignment to a loses the merchant coupon's saving.
	plan := calculateCartSavings(items, nil, []domain.UserCoupon{coupon("platform", "platform", "", "30.00"), coupon("merchant", "merchant", "a", "20.00")}, now)
	if plan.Preview.DiscountAmount != "50.00" || plan.Preview.PayAmount != "150.00" || plan.ByMerchant["a"].CouponID != "merchant" || plan.ByMerchant["b"].CouponID != "platform" {
		t.Fatalf("wrong best assignment: %+v", plan)
	}
	promotion := domain.PromotionRule{PromotionID: "exclusive", Scope: "platform", Type: "full_reduction", DiscountAmount: "40.00", Status: "active", StartAt: now.Add(-time.Hour), EndAt: now.Add(time.Hour)}
	plan = calculateCartSavings(items[:1], []domain.PromotionRule{promotion}, []domain.UserCoupon{coupon("c", "platform", "", "30.00")}, now)
	if plan.Preview.DiscountAmount != "40.00" || plan.ByMerchant["a"].CouponID != "" {
		t.Fatalf("exclusive promotion must not stack with coupon: %+v", plan)
	}
	promotion.Stackable = true
	plan = calculateCartSavings(items[:1], []domain.PromotionRule{promotion}, []domain.UserCoupon{coupon("c", "platform", "", "70.00")}, now)
	if plan.Preview.DiscountAmount != "100.00" || plan.Preview.PayAmount != "0.00" {
		t.Fatalf("discount must be capped with matching line amounts: %+v", plan)
	}
	var sum int64
	for _, line := range plan.Preview.Lines {
		sum += moneyCents(line.Amount)
	}
	if sum != 10000 {
		t.Fatalf("lines sum=%d", sum)
	}
}

func TestCartSavingsScopeEligibilityAndExactCents(t *testing.T) {
	now := time.Now()
	items := []domain.CartItem{{MerchantID: "a", ProductID: "p1", CategoryID: "cat1", Price: "0.10", Quantity: 3, Selected: true}, {MerchantID: "a", ProductID: "p2", CategoryID: "cat2", Price: "50.00", Quantity: 1, Selected: false}}
	p := domain.PromotionRule{PromotionID: "p", Scope: "platform", CategoryID: "cat2", Type: "fixed_amount", DiscountAmount: "10.00", Stackable: true, Status: "active", StartAt: now.Add(-time.Hour), EndAt: now.Add(time.Hour)}
	c := domain.UserCoupon{UserCouponID: "c", Status: "unused", Coupon: domain.Coupon{Scope: "merchant", MerchantID: "b", Type: "fixed_amount", DiscountAmount: "10.00", Status: "active", StartAt: now.Add(-time.Hour), EndAt: now.Add(time.Hour)}}
	plan := calculateCartSavings(items, []domain.PromotionRule{p}, []domain.UserCoupon{c}, now)
	if plan.Preview.TotalAmount != "0.30" || plan.Preview.DiscountAmount != "0.00" {
		t.Fatal("wrong scope or cents", plan)
	}
	c.Coupon.Scope = "platform"
	c.Coupon.EndAt = now.Add(-time.Second)
	plan = calculateCartSavings(items, nil, []domain.UserCoupon{c}, now)
	if plan.Preview.DiscountAmount != "0.00" {
		t.Fatal("expired coupon used")
	}
	c.Coupon.EndAt = now.Add(time.Hour)
	c.Status = "used"
	plan = calculateCartSavings(items, nil, []domain.UserCoupon{c}, now)
	if plan.Preview.DiscountAmount != "0.00" {
		t.Fatal("used coupon used twice")
	}
}
