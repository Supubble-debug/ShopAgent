package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *MySQLStore) updateCartItemTx(ctx context.Context, tx *sql.Tx, accountID, cartItemID string, quantity *int, selected *bool) (domain.Cart, bool) {
	if (quantity == nil && selected == nil) || (quantity != nil && (*quantity < 1 || int64(*quantity) > 2147483647)) {
		return domain.Cart{}, false
	}
	var currentQuantity int
	var currentSelected bool
	if err := tx.QueryRowContext(ctx, `SELECT quantity,selected FROM cart_items WHERE cart_item_id=? AND account_id=? FOR UPDATE`, cartItemID, accountID).Scan(&currentQuantity, &currentSelected); err != nil {
		return domain.Cart{}, false
	}
	sets := []string{}
	args := []any{}
	if quantity != nil && *quantity != currentQuantity {
		sets = append(sets, "quantity=?")
		args = append(args, *quantity)
	}
	if selected != nil && *selected != currentSelected {
		sets = append(sets, "selected=?")
		args = append(args, *selected)
	}
	// Existence/ownership was established under a row lock. A no-op is success,
	// and does not rely on RowsAffected or manufacture a new updated_at value.
	if len(sets) > 0 {
		sets = append(sets, "updated_at=?")
		args = append(args, time.Now(), cartItemID, accountID)
		if _, err := tx.ExecContext(ctx, `UPDATE cart_items SET `+strings.Join(sets, ",")+` WHERE cart_item_id=? AND account_id=?`, args...); err != nil {
			return domain.Cart{}, false
		}
	}
	cart, err := loadCartWith(ctx, tx, accountID)
	return cart, err == nil
}

func (s *MySQLStore) deleteCartItemTx(ctx context.Context, tx *sql.Tx, accountID, cartItemID string) (domain.Cart, bool) {
	var found string
	if err := tx.QueryRowContext(ctx, `SELECT cart_item_id FROM cart_items WHERE cart_item_id=? AND account_id=? FOR UPDATE`, cartItemID, accountID).Scan(&found); err != nil {
		return domain.Cart{}, false
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM cart_items WHERE cart_item_id=? AND account_id=?`, cartItemID, accountID); err != nil {
		return domain.Cart{}, false
	}
	cart, err := loadCartWith(ctx, tx, accountID)
	return cart, err == nil
}

func (s *MySQLStore) cancelOrderTx(ctx context.Context, tx *sql.Tx, accountID, orderID, reason string) (domain.Order, bool) {
	var status string
	var deadline sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT status,payment_deadline_at FROM orders WHERE order_id=? AND account_id=? FOR UPDATE`, orderID, accountID).Scan(&status, &deadline); err != nil || status != "pending_payment" {
		return domain.Order{}, false
	}
	now := time.Now() // Evaluate deadlines after acquiring the potentially contended lock.
	if deadline.Valid && now.After(deadline.Time) {
		return domain.Order{}, false
	}
	result, err := tx.ExecContext(ctx, `UPDATE orders SET status='canceled',closed_at=?,cancel_reason=?,updated_at=? WHERE order_id=? AND account_id=? AND status='pending_payment'`, now, reason, now, orderID, accountID)
	if err != nil {
		return domain.Order{}, false
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return domain.Order{}, false
	}
	// Stock is restored only after this transaction has claimed the order's
	// pending_payment -> canceled transition. A repeated cancellation sees a
	// non-pending status above (or affected 0 here) and never adds stock again.
	if !s.restoreOrderStockTx(ctx, tx, orderID, now) {
		return domain.Order{}, false
	}
	result, err = tx.ExecContext(ctx, `UPDATE payments SET status='failed',updated_at=? WHERE order_id=? AND account_id=? AND status='pending'`, now, orderID, accountID)
	if err != nil {
		return domain.Order{}, false
	}
	n, err = result.RowsAffected()
	if err != nil || n != 1 {
		return domain.Order{}, false
	}
	order, err := operationOrderWith(ctx, tx, accountID, orderID)
	if err == nil {
		err = releaseOrderCoupons(ctx, tx, accountID, orderID)
	}
	return order, err == nil
}

func (s *MySQLStore) confirmReceiptTx(ctx context.Context, tx *sql.Tx, accountID, orderID string) (domain.Order, bool) {
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT status FROM orders WHERE order_id=? AND account_id=? FOR UPDATE`, orderID, accountID).Scan(&status); err != nil || status != "shipped" {
		return domain.Order{}, false
	}
	now := time.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE orders SET status='completed',completed_at=?,updated_at=? WHERE order_id=? AND account_id=? AND status='shipped'`, now, now, orderID, accountID); err != nil {
		return domain.Order{}, false
	}
	order, err := operationOrderWith(ctx, tx, accountID, orderID)
	return order, err == nil
}

func (s *MySQLStore) claimCouponTx(ctx context.Context, tx *sql.Tx, accountID, couponID string) (domain.UserCoupon, bool) {
	var coupon domain.Coupon
	err := tx.QueryRowContext(ctx, `SELECT coupon_id,name,scope,merchant_id,type,threshold_amount,discount_amount,total_count,claimed_count,per_user_limit,start_at,end_at,status,created_at,updated_at FROM coupons WHERE coupon_id=? FOR UPDATE`, couponID).Scan(&coupon.CouponID, &coupon.Name, &coupon.Scope, &coupon.MerchantID, &coupon.Type, &coupon.ThresholdAmount, &coupon.DiscountAmount, &coupon.TotalCount, &coupon.ClaimedCount, &coupon.PerUserLimit, &coupon.StartAt, &coupon.EndAt, &coupon.Status, &coupon.CreatedAt, &coupon.UpdatedAt)
	if err != nil {
		return domain.UserCoupon{}, false
	}
	now := time.Now()
	if coupon.Status != "active" || now.Before(coupon.StartAt) || now.After(coupon.EndAt) || (coupon.TotalCount > 0 && coupon.ClaimedCount >= coupon.TotalCount) {
		return domain.UserCoupon{}, false
	}
	// The operation binding read has already established an RR snapshot. This
	// locking/current read must see claims committed while waiting on coupon's lock.
	rows, err := tx.QueryContext(ctx, `SELECT user_coupon_id FROM user_coupons WHERE account_id=? AND coupon_id=? FOR UPDATE`, accountID, couponID)
	if err != nil {
		return domain.UserCoupon{}, false
	}
	owned := 0
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return domain.UserCoupon{}, false
		}
		owned++
	}
	err = rows.Err()
	rows.Close()
	if err != nil || owned >= coupon.PerUserLimit {
		return domain.UserCoupon{}, false
	}
	userCouponID := nextID("uc")
	if _, err = tx.ExecContext(ctx, `INSERT INTO user_coupons(user_coupon_id,coupon_id,account_id,status,claimed_at) VALUES(?,?,?,'unused',?)`, userCouponID, couponID, accountID, now); err != nil {
		return domain.UserCoupon{}, false
	}
	if _, err = tx.ExecContext(ctx, `UPDATE coupons SET claimed_count=claimed_count+1,updated_at=? WHERE coupon_id=?`, now, couponID); err != nil {
		return domain.UserCoupon{}, false
	}
	item, err := operationUserCouponWith(ctx, tx, accountID, userCouponID)
	return item, err == nil
}

func operationUserCouponWith(ctx context.Context, db operationReader, accountID, id string) (item domain.UserCoupon, err error) {
	var used sql.NullTime
	err = db.QueryRowContext(ctx, `SELECT uc.user_coupon_id,uc.coupon_id,uc.account_id,uc.status,uc.order_id,uc.claimed_at,uc.used_at,c.coupon_id,c.name,c.scope,c.merchant_id,c.type,c.threshold_amount,c.discount_amount,c.total_count,c.claimed_count,c.per_user_limit,c.start_at,c.end_at,c.status,c.created_at,c.updated_at FROM user_coupons uc JOIN coupons c ON c.coupon_id=uc.coupon_id WHERE uc.account_id=? AND uc.user_coupon_id=?`, accountID, id).Scan(&item.UserCouponID, &item.CouponID, &item.AccountID, &item.Status, &item.OrderID, &item.ClaimedAt, &used, &item.Coupon.CouponID, &item.Coupon.Name, &item.Coupon.Scope, &item.Coupon.MerchantID, &item.Coupon.Type, &item.Coupon.ThresholdAmount, &item.Coupon.DiscountAmount, &item.Coupon.TotalCount, &item.Coupon.ClaimedCount, &item.Coupon.PerUserLimit, &item.Coupon.StartAt, &item.Coupon.EndAt, &item.Coupon.Status, &item.Coupon.CreatedAt, &item.Coupon.UpdatedAt)
	item.UsedAt = used.Time
	return item, err
}

func (s *MySQLStore) createProductReviewTx(ctx context.Context, tx *sql.Tx, accountID, orderID, orderItemID string, input domain.ProductReviewInput) (domain.ProductReview, bool) {
	if input.Rating < 1 || input.Rating > 5 || strings.TrimSpace(input.Content) == "" {
		return domain.ProductReview{}, false
	}
	var productID, skuID, status string
	err := tx.QueryRowContext(ctx, `SELECT oi.product_id,oi.sku_id,o.status FROM order_items oi JOIN orders o ON o.order_id=oi.order_id WHERE oi.order_item_id=? AND oi.order_id=? AND o.account_id=? FOR UPDATE`, orderItemID, orderID, accountID).Scan(&productID, &skuID, &status)
	if err != nil || status != "completed" {
		return domain.ProductReview{}, false
	}
	tags, err := json.Marshal(input.Tags)
	if err != nil {
		return domain.ProductReview{}, false
	}
	now := time.Now()
	id := nextID("rev")
	_, err = tx.ExecContext(ctx, `INSERT INTO product_reviews(review_id,order_id,order_item_id,product_id,sku_id,account_id,rating,content,tags_json,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,'visible',?,?)`, id, orderID, orderItemID, productID, skuID, accountID, input.Rating, strings.TrimSpace(input.Content), string(tags), now, now)
	// A different operation hitting the order-item unique key is a business failure,
	// never a replay of somebody else's review.
	if err != nil {
		return domain.ProductReview{}, false
	}
	review, err := operationReviewWith(ctx, tx, accountID, id)
	return review, err == nil
}

func operationReviewWith(ctx context.Context, db operationReader, accountID, id string) (review domain.ProductReview, err error) {
	var tags string
	var replied sql.NullTime
	err = db.QueryRowContext(ctx, `SELECT r.review_id,r.order_id,r.order_item_id,r.product_id,r.sku_id,r.account_id,COALESCE(a.username,''),r.rating,r.content,r.tags_json,r.status,COALESCE(r.merchant_reply,''),r.merchant_replied_at,r.created_at,r.updated_at FROM product_reviews r LEFT JOIN accounts a ON a.account_id=r.account_id WHERE r.account_id=? AND r.review_id=?`, accountID, id).Scan(&review.ReviewID, &review.OrderID, &review.OrderItemID, &review.ProductID, &review.SkuID, &review.AccountID, &review.Username, &review.Rating, &review.Content, &tags, &review.Status, &review.MerchantReply, &replied, &review.CreatedAt, &review.UpdatedAt)
	if err != nil {
		return review, err
	}
	err = json.Unmarshal([]byte(tags), &review.Tags)
	review.MerchantRepliedAt = replied.Time
	return review, err
}
