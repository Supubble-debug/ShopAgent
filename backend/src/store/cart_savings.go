package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/migrations"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// All pricing uses integer cents. Unknown/invalid stored amounts never create a discount.
func moneyCents(raw string) int64 {
	p := strings.Split(strings.TrimSpace(raw), ".")
	if len(p) > 2 || len(p) == 0 {
		return 0
	}
	n, err := strconv.ParseInt(p[0], 10, 64)
	if err != nil || n < 0 || n > 9999999999 {
		return 0
	}
	frac := "00"
	if len(p) == 2 {
		if len(p[1]) > 2 {
			return 0
		}
		frac = p[1] + strings.Repeat("0", 2-len(p[1]))
	}
	f, err := strconv.ParseInt(frac, 10, 64)
	if err != nil || f < 0 || f > 99 {
		return 0
	}
	return n*100 + f
}
func centsString(n int64) string { return fmt.Sprintf("%d.%02d", n/100, n%100) }
func minCents(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
func activeDiscount(status string, start, end, now time.Time) bool {
	return status == "active" && !now.Before(start) && !now.After(end)
}
func priceReduction(base int64, kind, threshold, amount, rate string) int64 {
	if base <= 0 || base < moneyCents(threshold) {
		return 0
	}
	if kind == "percentage" {
		r, err := strconv.ParseFloat(rate, 64)
		if err != nil || !(r > 0 && r < 1) {
			return 0
		}
		// Stored rates are DECIMAL(5,4); convert to integer basis points first.
		return minCents(base, (base*int64(r*10000+0.5)+5000)/10000)
	}
	if kind != "fixed" && kind != "fixed_amount" && kind != "full_reduction" {
		return 0
	}
	return minCents(base, moneyCents(amount))
}

type merchantSavings struct {
	Total, Discount int64
	CouponID        string
	Lines           []domain.DiscountLine
}
type cartSavingsPlan struct {
	Preview    domain.DiscountPreview
	ByMerchant map[string]merchantSavings
}

func validPricingItems(items []domain.CartItem) bool {
	const maxOrderCents int64 = 9999999999 // orders DECIMAL(10,2)
	totals := map[string]int64{}
	for _, item := range items {
		if !item.Selected {
			continue
		}
		price := moneyCents(item.Price)
		if item.Quantity <= 0 || price > maxOrderCents/int64(item.Quantity) {
			return false
		}
		amount := price * int64(item.Quantity)
		if totals[item.MerchantID] > maxOrderCents-amount {
			return false
		}
		totals[item.MerchantID] += amount
	}
	return true
}

// A checkout is split by merchant. A suborder uses at most one owned coupon;
// a platform coupon can serve any eligible suborder but is consumed only once.
// Stackable promotions may combine with that coupon; exclusive promotions compete.
func calculateCartSavings(items []domain.CartItem, promotions []domain.PromotionRule, coupons []domain.UserCoupon, now time.Time) cartSavingsPlan {
	groups := map[string][]domain.CartItem{}
	for _, item := range items {
		if item.Selected {
			groups[item.MerchantID] = append(groups[item.MerchantID], item)
		}
	}
	merchants := make([]string, 0, len(groups))
	for id := range groups {
		merchants = append(merchants, id)
	}
	sort.Strings(merchants)
	promotions = append([]domain.PromotionRule(nil), promotions...)
	sort.Slice(promotions, func(i, j int) bool { return promotions[i].PromotionID < promotions[j].PromotionID })
	eligible := []domain.UserCoupon{}
	for _, c := range coupons {
		if c.Status == "unused" && activeDiscount(c.Coupon.Status, c.Coupon.StartAt, c.Coupon.EndAt, now) {
			eligible = append(eligible, c)
		}
	}
	sort.Slice(eligible, func(i, j int) bool { return eligible[i].UserCouponID < eligible[j].UserCouponID })
	baseline := make([]merchantSavings, len(merchants))
	combos := make([][]merchantSavings, len(merchants))
	weights := make([][]int64, len(merchants))
	for i, merchant := range merchants {
		var total int64
		for _, item := range groups[merchant] {
			total += moneyCents(item.Price) * int64(item.Quantity)
		}
		stack := merchantSavings{Total: total}
		exclusive := merchantSavings{Total: total}
		for _, p := range promotions {
			if !activeDiscount(p.Status, p.StartAt, p.EndAt, now) || (p.Scope != "platform" && p.Scope != "merchant") || (p.Scope == "merchant" && p.MerchantID != merchant) {
				continue
			}
			var base int64
			for _, item := range groups[merchant] {
				if (p.ProductID == "" || p.ProductID == item.ProductID) && (p.CategoryID == "" || p.CategoryID == item.CategoryID) {
					base += moneyCents(item.Price) * int64(item.Quantity)
				}
			}
			amount := priceReduction(base, p.Type, p.ThresholdAmount, p.DiscountAmount, p.DiscountRate)
			if amount <= 0 {
				continue
			}
			line := domain.DiscountLine{Type: "promotion", ID: p.PromotionID, Name: p.Name, Amount: centsString(amount)}
			if p.Stackable {
				amount = minCents(amount, total-stack.Discount)
				if amount > 0 {
					line.Amount = centsString(amount)
					stack.Discount += amount
					stack.Lines = append(stack.Lines, line)
				}
			} else if amount > exclusive.Discount {
				exclusive.Discount = amount
				exclusive.Lines = []domain.DiscountLine{line}
			}
		}
		baseline[i] = stack
		if exclusive.Discount > stack.Discount {
			baseline[i] = exclusive
		}
		combos[i] = make([]merchantSavings, len(eligible))
		weights[i] = make([]int64, len(eligible)+len(merchants))
		for j, c := range eligible {
			p := c.Coupon
			if (p.Scope != "platform" && p.Scope != "merchant") || (p.Scope == "merchant" && p.MerchantID != merchant) {
				continue
			}
			amount := minCents(priceReduction(total, p.Type, p.ThresholdAmount, p.DiscountAmount, "0"), total-stack.Discount)
			if amount <= 0 || stack.Discount+amount <= baseline[i].Discount {
				continue
			}
			combo := stack
			combo.CouponID = c.UserCouponID
			combo.Discount += amount
			combo.Lines = append(append([]domain.DiscountLine(nil), stack.Lines...), domain.DiscountLine{Type: "coupon", ID: c.UserCouponID, Name: p.Name, Amount: centsString(amount)})
			combos[i][j] = combo
			weights[i][j] = combo.Discount - baseline[i].Discount
		}
	}
	assignment := maxSavingsAssignment(weights)
	result := cartSavingsPlan{ByMerchant: map[string]merchantSavings{}}
	result.Preview.Lines = []domain.DiscountLine{}
	var total, discount int64
	for i, merchant := range merchants {
		plan := baseline[i]
		if j := assignment[i]; j < len(eligible) && weights[i][j] > 0 {
			plan = combos[i][j]
		}
		result.ByMerchant[merchant] = plan
		total += plan.Total
		discount += plan.Discount
		result.Preview.Lines = append(result.Preview.Lines, plan.Lines...)
	}
	result.Preview.TotalAmount = centsString(total)
	result.Preview.DiscountAmount = centsString(discount)
	result.Preview.PayAmount = centsString(total - discount)
	return result
}

// Hungarian assignment, with a private zero-weight dummy column for every order.
// This avoids greedy platform-coupon allocation stealing a merchant-only saving.
func maxSavingsAssignment(w [][]int64) []int {
	n := len(w)
	if n == 0 {
		return nil
	}
	m := len(w[0])
	u := make([]int64, n+1)
	v := make([]int64, m+1)
	p := make([]int, m+1)
	way := make([]int, m+1)
	for i := 1; i <= n; i++ {
		p[0] = i
		j0 := 0
		mins := make([]int64, m+1)
		used := make([]bool, m+1)
		for j := 1; j <= m; j++ {
			mins[j] = 1 << 60
		}
		for {
			used[j0] = true
			i0 := p[j0]
			delta := int64(1 << 60)
			j1 := 0
			for j := 1; j <= m; j++ {
				if used[j] {
					continue
				}
				cur := -w[i0-1][j-1] - u[i0] - v[j]
				if cur < mins[j] {
					mins[j] = cur
					way[j] = j0
				}
				if mins[j] < delta {
					delta = mins[j]
					j1 = j
				}
			}
			for j := 0; j <= m; j++ {
				if used[j] {
					u[p[j]] += delta
					v[j] -= delta
				} else {
					mins[j] -= delta
				}
			}
			j0 = j1
			if p[j0] == 0 {
				break
			}
		}
		for {
			j1 := way[j0]
			p[j0] = p[j1]
			j0 = j1
			if j0 == 0 {
				break
			}
		}
	}
	result := make([]int, n)
	for j := 1; j <= m; j++ {
		if p[j] > 0 {
			result[p[j]-1] = j - 1
		}
	}
	return result
}

func readSavingsInputs(ctx context.Context, db operationReader, account string, lock bool) ([]domain.PromotionRule, []domain.UserCoupon, []domain.Coupon, error) {
	// Lock coupon definitions before owned coupons, matching claimCouponTx's order.
	suffix := ""
	if lock {
		suffix = " FOR SHARE"
	}
	rows, err := db.QueryContext(ctx, `SELECT coupon_id,name,scope,merchant_id,type,threshold_amount,discount_amount,total_count,claimed_count,per_user_limit,start_at,end_at,status FROM coupons ORDER BY coupon_id`+suffix)
	if err != nil {
		return nil, nil, nil, err
	}
	definitions := []domain.Coupon{}
	byID := map[string]domain.Coupon{}
	for rows.Next() {
		var c domain.Coupon
		if err = rows.Scan(&c.CouponID, &c.Name, &c.Scope, &c.MerchantID, &c.Type, &c.ThresholdAmount, &c.DiscountAmount, &c.TotalCount, &c.ClaimedCount, &c.PerUserLimit, &c.StartAt, &c.EndAt, &c.Status); err != nil {
			break
		}
		definitions = append(definitions, c)
		byID[c.CouponID] = c
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, nil, nil, err
	}
	ownedSuffix := ""
	if lock {
		ownedSuffix = " FOR UPDATE"
	}
	rows, err = db.QueryContext(ctx, `SELECT user_coupon_id,coupon_id,status FROM user_coupons WHERE account_id=? ORDER BY user_coupon_id`+ownedSuffix, account)
	if err != nil {
		return nil, nil, nil, err
	}
	owned := []domain.UserCoupon{}
	for rows.Next() {
		var c domain.UserCoupon
		if err = rows.Scan(&c.UserCouponID, &c.CouponID, &c.Status); err != nil {
			break
		}
		c.Coupon = byID[c.CouponID]
		owned = append(owned, c)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, nil, nil, err
	}
	rows, err = db.QueryContext(ctx, `SELECT promotion_id,name,scope,merchant_id,product_id,category_id,type,threshold_amount,discount_amount,discount_rate,stackable,start_at,end_at,status FROM promotion_rules ORDER BY promotion_id`+suffix)
	if err != nil {
		return nil, nil, nil, err
	}
	promotions := []domain.PromotionRule{}
	for rows.Next() {
		var p domain.PromotionRule
		if err = rows.Scan(&p.PromotionID, &p.Name, &p.Scope, &p.MerchantID, &p.ProductID, &p.CategoryID, &p.Type, &p.ThresholdAmount, &p.DiscountAmount, &p.DiscountRate, &p.Stackable, &p.StartAt, &p.EndAt, &p.Status); err != nil {
			break
		}
		promotions = append(promotions, p)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	return promotions, owned, definitions, err
}

func cartSavingsAdvice(ctx context.Context, db operationReader, account string, cart domain.Cart) *domain.CartSavings {
	if !validPricingItems(cart.Items) {
		return &domain.CartSavings{Status: "unavailable", Message: "商品金额超出结算范围"}
	}
	promotions, owned, available, err := readSavingsInputs(ctx, db, account, false)
	if err != nil {
		return &domain.CartSavings{Status: "unavailable", Message: "优惠暂时无法查询，加购结果不受影响"}
	}
	now := time.Now()
	base := calculateCartSavings(cart.Items, promotions, owned, now)
	result := &domain.CartSavings{Status: "ok", Preview: base.Preview, Claimable: []domain.CouponOffer{}}
	counts := map[string]int{}
	for _, c := range owned {
		counts[c.CouponID]++
	}
	for _, c := range available {
		if !activeDiscount(c.Status, c.StartAt, c.EndAt, now) || (c.TotalCount > 0 && c.ClaimedCount >= c.TotalCount) || counts[c.CouponID] >= c.PerUserLimit {
			continue
		}
		trial := append(append([]domain.UserCoupon(nil), owned...), domain.UserCoupon{UserCouponID: "offer:" + c.CouponID, Status: "unused", Coupon: c})
		plan := calculateCartSavings(cart.Items, promotions, trial, now)
		gain := moneyCents(plan.Preview.DiscountAmount) - moneyCents(base.Preview.DiscountAmount)
		if gain > 0 {
			result.Claimable = append(result.Claimable, domain.CouponOffer{Coupon: c, AdditionalSaving: centsString(gain)})
		}
	}
	sort.SliceStable(result.Claimable, func(i, j int) bool {
		a, b := moneyCents(result.Claimable[i].AdditionalSaving), moneyCents(result.Claimable[j].AdditionalSaving)
		if a != b {
			return a > b
		}
		return result.Claimable[i].Coupon.CouponID < result.Claimable[j].Coupon.CouponID
	})
	return result
}

func releaseOrderCoupons(ctx context.Context, tx *sql.Tx, account, order string) error {
	_, err := tx.ExecContext(ctx, `UPDATE user_coupons SET status='unused',order_id='',used_at=NULL WHERE account_id=? AND order_id=? AND status='used'`, account, order)
	return err
}

func (s *MySQLStore) MigrateOrderDiscounts(ctx context.Context) error {
	for _, stmt := range splitSQLStatements(migrations.OrderDiscounts) {
		if strings.TrimSpace(stmt) != "" {
			if _, err := s.db.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	return nil
}

func orderDiscountLines(ctx context.Context, db operationReader, order string) ([]domain.DiscountLine, error) {
	rows, err := db.QueryContext(ctx, `SELECT type,source_id,name,amount FROM order_discount_lines WHERE order_id=? ORDER BY line_no`, order)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	lines := []domain.DiscountLine{}
	for rows.Next() {
		var l domain.DiscountLine
		if err = rows.Scan(&l.Type, &l.ID, &l.Name, &l.Amount); err != nil {
			return nil, err
		}
		lines = append(lines, l)
	}
	return lines, rows.Err()
}
