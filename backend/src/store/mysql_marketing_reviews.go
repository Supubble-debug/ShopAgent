package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *MySQLStore) ListPromotions(ctx context.Context, merchantID string) []domain.PromotionRule {
	return s.queryPromotions(ctx, merchantID, 0, 0)
}

func (s *MySQLStore) ListPromotionsPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.PromotionRule, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRows(ctx, "promotion_rules")
	if merchantID != "" {
		total = s.countRowsWhere(ctx, "promotion_rules", "merchant_id = ?", merchantID)
	}
	return s.queryPromotions(ctx, merchantID, pageSize, pageOffset(page, pageSize)), total
}

func (s *MySQLStore) queryPromotions(ctx context.Context, merchantID string, limit int, offset int) []domain.PromotionRule {
	query := `
		SELECT promotion_id, name, scope, merchant_id, product_id, category_id, type, threshold_amount,
			discount_amount, discount_rate, stackable, start_at, end_at, status, created_at, updated_at
		FROM promotion_rules
	`
	args := []any{}
	if merchantID != "" {
		query += ` WHERE merchant_id = ?`
		args = append(args, merchantID)
	}
	query += ` ORDER BY created_at DESC, promotion_id DESC`
	if limit > 0 {
		query += ` LIMIT ? OFFSET ?`
		args = append(args, limit, offset)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	items := make([]domain.PromotionRule, 0)
	for rows.Next() {
		var item domain.PromotionRule
		if err := rows.Scan(
			&item.PromotionID, &item.Name, &item.Scope, &item.MerchantID, &item.ProductID, &item.CategoryID, &item.Type,
			&item.ThresholdAmount, &item.DiscountAmount, &item.DiscountRate, &item.Stackable, &item.StartAt, &item.EndAt,
			&item.Status, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) CreatePromotion(ctx context.Context, input domain.PromotionRuleInput) (domain.PromotionRule, error) {
	now := time.Now()
	startAt := parseAPITime(input.StartAt, now)
	endAt := parseAPITime(input.EndAt, now.Add(30*24*time.Hour))
	if input.Scope == "" {
		input.Scope = "platform"
	}
	if input.Type == "" {
		input.Type = "full_reduction"
	}
	if input.Status == "" {
		input.Status = "active"
	}
	if input.ThresholdAmount == "" {
		input.ThresholdAmount = "0.00"
	}
	if input.DiscountAmount == "" {
		input.DiscountAmount = "0.00"
	}
	if input.DiscountRate == "" {
		input.DiscountRate = "0.0000"
	}
	item := domain.PromotionRule{
		PromotionID:     nextID("promo"),
		Name:            strings.TrimSpace(input.Name),
		Scope:           strings.TrimSpace(input.Scope),
		MerchantID:      strings.TrimSpace(input.MerchantID),
		ProductID:       strings.TrimSpace(input.ProductID),
		CategoryID:      strings.TrimSpace(input.CategoryID),
		Type:            strings.TrimSpace(input.Type),
		ThresholdAmount: input.ThresholdAmount,
		DiscountAmount:  input.DiscountAmount,
		DiscountRate:    input.DiscountRate,
		Stackable:       input.Stackable,
		StartAt:         startAt,
		EndAt:           endAt,
		Status:          input.Status,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if item.Name == "" {
		return domain.PromotionRule{}, errors.New("empty promotion name")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO promotion_rules (
			promotion_id, name, scope, merchant_id, product_id, category_id, type, threshold_amount,
			discount_amount, discount_rate, stackable, start_at, end_at, status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, item.PromotionID, item.Name, item.Scope, item.MerchantID, item.ProductID, item.CategoryID, item.Type,
		item.ThresholdAmount, item.DiscountAmount, item.DiscountRate, item.Stackable, item.StartAt, item.EndAt,
		item.Status, item.CreatedAt, item.UpdatedAt)
	if err != nil {
		return domain.PromotionRule{}, err
	}
	return item, nil
}

func (s *MySQLStore) UpdatePromotionStatus(ctx context.Context, promotionID string, merchantID string, status string) (domain.PromotionRule, bool) {
	args := []any{status, time.Now(), promotionID}
	query := `UPDATE promotion_rules SET status = ?, updated_at = ? WHERE promotion_id = ?`
	if merchantID != "" {
		query += ` AND merchant_id = ?`
		args = append(args, merchantID)
	}
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return domain.PromotionRule{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.PromotionRule{}, false
	}
	items := s.ListPromotions(ctx, merchantID)
	for _, item := range items {
		if item.PromotionID == promotionID {
			return item, true
		}
	}
	return domain.PromotionRule{}, false
}

func (s *MySQLStore) ListCoupons(ctx context.Context, accountID string) []domain.Coupon {
	now := time.Now()
	rows, err := s.db.QueryContext(ctx, `
		SELECT coupon_id, name, scope, merchant_id, type, threshold_amount, discount_amount, total_count,
			claimed_count, per_user_limit, start_at, end_at, status, created_at, updated_at
		FROM coupons
		WHERE status = 'active' AND start_at <= ? AND end_at >= ?
		ORDER BY created_at DESC, coupon_id DESC
	`, now, now)
	if err != nil {
		return nil
	}
	defer rows.Close()
	items := make([]domain.Coupon, 0)
	for rows.Next() {
		var item domain.Coupon
		if err := rows.Scan(&item.CouponID, &item.Name, &item.Scope, &item.MerchantID, &item.Type, &item.ThresholdAmount,
			&item.DiscountAmount, &item.TotalCount, &item.ClaimedCount, &item.PerUserLimit, &item.StartAt, &item.EndAt,
			&item.Status, &item.CreatedAt, &item.UpdatedAt); err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) ListCouponsPage(ctx context.Context, accountID string, page int, pageSize int) ([]domain.Coupon, int) {
	items := s.ListCoupons(ctx, accountID)
	total := len(items)
	return paginateSlice(items, page, pageSize), total
}

func (s *MySQLStore) ListUserCoupons(ctx context.Context, accountID string) []domain.UserCoupon {
	rows, err := s.db.QueryContext(ctx, `
		SELECT uc.user_coupon_id, uc.coupon_id, uc.account_id, uc.status, uc.order_id, uc.claimed_at, uc.used_at,
			c.coupon_id, c.name, c.scope, c.merchant_id, c.type, c.threshold_amount, c.discount_amount,
			c.total_count, c.claimed_count, c.per_user_limit, c.start_at, c.end_at, c.status, c.created_at, c.updated_at
		FROM user_coupons uc
		JOIN coupons c ON c.coupon_id = uc.coupon_id
		WHERE uc.account_id = ?
		ORDER BY uc.claimed_at DESC, uc.user_coupon_id DESC
	`, accountID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	items := make([]domain.UserCoupon, 0)
	for rows.Next() {
		var item domain.UserCoupon
		var usedAt sql.NullTime
		if err := rows.Scan(&item.UserCouponID, &item.CouponID, &item.AccountID, &item.Status, &item.OrderID, &item.ClaimedAt, &usedAt,
			&item.Coupon.CouponID, &item.Coupon.Name, &item.Coupon.Scope, &item.Coupon.MerchantID, &item.Coupon.Type,
			&item.Coupon.ThresholdAmount, &item.Coupon.DiscountAmount, &item.Coupon.TotalCount, &item.Coupon.ClaimedCount,
			&item.Coupon.PerUserLimit, &item.Coupon.StartAt, &item.Coupon.EndAt, &item.Coupon.Status,
			&item.Coupon.CreatedAt, &item.Coupon.UpdatedAt); err != nil {
			return nil
		}
		if usedAt.Valid {
			item.UsedAt = usedAt.Time
		}
		items = append(items, item)
	}
	return items
}

func (s *MySQLStore) ListUserCouponsPage(ctx context.Context, accountID string, page int, pageSize int) ([]domain.UserCoupon, int) {
	items := s.ListUserCoupons(ctx, accountID)
	total := len(items)
	return paginateSlice(items, page, pageSize), total
}

func (s *MySQLStore) ClaimCoupon(ctx context.Context, accountID, couponID string) (domain.UserCoupon, bool) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.UserCoupon{}, false
	}
	defer tx.Rollback()
	coupon, ok := s.claimCouponTx(ctx, tx, accountID, couponID)
	if !ok || tx.Commit() != nil {
		return domain.UserCoupon{}, false
	}
	return coupon, true
}

func (s *MySQLStore) ListProductReviews(ctx context.Context, productID string) []domain.ProductReview {
	return s.listReviews(ctx, "WHERE r.product_id = ? AND r.status = 'visible'", productID)
}

func (s *MySQLStore) ListProductReviewsPage(ctx context.Context, productID string, page int, pageSize int) ([]domain.ProductReview, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRowsWhere(ctx, "product_reviews", "product_id = ? AND status = 'visible'", productID)
	return s.listReviewsWithLimit(ctx, "WHERE r.product_id = ? AND r.status = 'visible'", pageSize, pageOffset(page, pageSize), productID), total
}

func (s *MySQLStore) CreateProductReview(ctx context.Context, accountID, orderID, orderItemID string, input domain.ProductReviewInput) (domain.ProductReview, bool) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.ProductReview{}, false
	}
	defer tx.Rollback()
	review, ok := s.createProductReviewTx(ctx, tx, accountID, orderID, orderItemID, input)
	if !ok || tx.Commit() != nil {
		return domain.ProductReview{}, false
	}
	return review, true
}

func (s *MySQLStore) ListMerchantReviews(ctx context.Context, merchantID string) []domain.ProductReview {
	return s.listReviews(ctx, "JOIN products p ON p.product_id = r.product_id WHERE p.merchant_id = ?", merchantID)
}

func (s *MySQLStore) ListMerchantReviewsPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.ProductReview, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := 0
	_ = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM product_reviews r
		JOIN products p ON p.product_id = r.product_id
		WHERE p.merchant_id = ?
	`, merchantID).Scan(&total)
	return s.listReviewsWithLimit(ctx, "JOIN products p ON p.product_id = r.product_id WHERE p.merchant_id = ?", pageSize, pageOffset(page, pageSize), merchantID), total
}

func (s *MySQLStore) ReplyReview(ctx context.Context, merchantID string, reviewID string, reply string) (domain.ProductReview, bool) {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return domain.ProductReview{}, false
	}
	now := time.Now()
	// 回复时通过 products 关联校验商家归属，防止商家回复其他店铺的评价。
	result, err := s.db.ExecContext(ctx, `
		UPDATE product_reviews r
		JOIN products p ON p.product_id = r.product_id
		SET r.merchant_reply = ?, r.merchant_replied_at = ?, r.updated_at = ?
		WHERE r.review_id = ? AND p.merchant_id = ?
	`, truncateRunes(reply, 1000), now, now, reviewID, merchantID)
	if err != nil {
		return domain.ProductReview{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.ProductReview{}, false
	}
	reviews := s.listReviews(ctx, "JOIN products p ON p.product_id = r.product_id WHERE r.review_id = ? AND p.merchant_id = ?", reviewID, merchantID)
	if len(reviews) == 0 {
		return domain.ProductReview{}, false
	}
	return reviews[0], true
}

func (s *MySQLStore) ListAllReviews(ctx context.Context) []domain.ProductReview {
	return s.listReviews(ctx, "")
}

func (s *MySQLStore) ListAllReviewsPage(ctx context.Context, page int, pageSize int) ([]domain.ProductReview, int) {
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRows(ctx, "product_reviews")
	return s.listReviewsWithLimit(ctx, "", pageSize, pageOffset(page, pageSize)), total
}

func (s *MySQLStore) UpdateReviewStatus(ctx context.Context, reviewID string, status string) (domain.ProductReview, bool) {
	now := time.Now()
	result, err := s.db.ExecContext(ctx, `UPDATE product_reviews SET status = ?, updated_at = ? WHERE review_id = ?`, status, now, reviewID)
	if err != nil {
		return domain.ProductReview{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.ProductReview{}, false
	}
	reviews := s.listReviews(ctx, "WHERE r.review_id = ?", reviewID)
	if len(reviews) == 0 {
		return domain.ProductReview{}, false
	}
	return reviews[0], true
}

func (s *MySQLStore) listReviews(ctx context.Context, where string, args ...any) []domain.ProductReview {
	return s.listReviewsQuery(ctx, where, "", args...)
}

func (s *MySQLStore) listReviewsWithLimit(ctx context.Context, where string, limit int, offset int, args ...any) []domain.ProductReview {
	return s.listReviewsQuery(ctx, where, " LIMIT ? OFFSET ?", append(args, limit, offset)...)
}

func (s *MySQLStore) listReviewsQuery(ctx context.Context, where string, suffix string, args ...any) []domain.ProductReview {
	// 评价查询统一走这个方法，保证用户昵称、标签 JSON、商家回复时间等字段解析一致。
	query := `
		SELECT r.review_id, r.order_id, r.order_item_id, r.product_id, r.sku_id, r.account_id,
			COALESCE(a.username, ''), r.rating, r.content, r.tags_json, r.status, COALESCE(r.merchant_reply, ''),
			r.merchant_replied_at, r.created_at, r.updated_at
		FROM product_reviews r
		LEFT JOIN accounts a ON a.account_id = r.account_id
	`
	if where != "" {
		query += " " + where
	}
	query += " ORDER BY r.created_at DESC, r.review_id DESC"
	query += suffix
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	items := make([]domain.ProductReview, 0)
	for rows.Next() {
		var item domain.ProductReview
		var tagsJSON string
		var repliedAt sql.NullTime
		if err := rows.Scan(
			&item.ReviewID, &item.OrderID, &item.OrderItemID, &item.ProductID, &item.SkuID, &item.AccountID,
			&item.Username, &item.Rating, &item.Content, &tagsJSON, &item.Status, &item.MerchantReply,
			&repliedAt, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil
		}
		_ = json.Unmarshal([]byte(tagsJSON), &item.Tags)
		if repliedAt.Valid {
			item.MerchantRepliedAt = repliedAt.Time
		}
		items = append(items, item)
	}
	return items
}

func discountAmountFor(base float64, discountType string, threshold string, fixedAmount string, rate string) float64 {
	thresholdValue, _ := parseAmount(threshold)
	if thresholdValue > 0 && base < thresholdValue {
		return 0
	}
	switch discountType {
	case "percentage":
		rateValue, _ := parseAmount(rate)
		if rateValue <= 0 || rateValue >= 1 {
			return 0
		}
		return base * rateValue
	default:
		amount, _ := parseAmount(fixedAmount)
		if amount < 0 {
			return 0
		}
		if amount > base {
			return base
		}
		return amount
	}
}
