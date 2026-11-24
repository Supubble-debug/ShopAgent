package store

import (
	"context"
	"database/sql"
	"sort"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *MySQLStore) GetCart(ctx context.Context, accountID string) domain.Cart {
	return s.loadCart(ctx, accountID)
}

func (s *MySQLStore) AddCartItem(ctx context.Context, accountID string, productID string, skuID string, quantity int) (domain.Cart, bool) {
	if quantity <= 0 {
		// HTTP compatibility; Agent has strict validation before binding identity.
		quantity = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Cart{}, false
	}
	defer tx.Rollback()
	cart, ok := s.addCartItemTx(ctx, tx, accountID, productID, skuID, quantity)
	if !ok {
		return domain.Cart{}, false
	}
	cart.Savings = cartSavingsAdvice(ctx, tx, accountID, cart)
	if tx.Commit() != nil {
		return domain.Cart{}, false
	}
	return cart, true
}

func (s *MySQLStore) UpdateCartItem(ctx context.Context, accountID, cartItemID string, quantity *int, selected *bool) (domain.Cart, bool) {
	// Preserve HTTP's legacy empty/nonpositive update behavior. Agent requests are strict.
	if quantity != nil && *quantity <= 0 {
		quantity = nil
	}
	if quantity == nil && selected == nil {
		return s.loadCart(ctx, accountID), true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Cart{}, false
	}
	defer tx.Rollback()
	cart, ok := s.updateCartItemTx(ctx, tx, accountID, cartItemID, quantity, selected)
	if !ok || tx.Commit() != nil {
		return domain.Cart{}, false
	}
	return cart, true
}

func (s *MySQLStore) DeleteCartItem(ctx context.Context, accountID, cartItemID string) (domain.Cart, bool) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Cart{}, false
	}
	defer tx.Rollback()
	cart, ok := s.deleteCartItemTx(ctx, tx, accountID, cartItemID)
	if !ok || tx.Commit() != nil {
		return domain.Cart{}, false
	}
	return cart, true
}

func (s *MySQLStore) CreateOrderFromCart(ctx context.Context, accountID string) ([]domain.Order, bool) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false
	}
	defer tx.Rollback()
	orders, ok := s.createOrderFromCartTx(ctx, tx, accountID)
	if !ok || tx.Commit() != nil {
		return nil, false
	}
	return orders, true
}

// The caller owns the transaction, including stock, cart deletion and result persistence.
func (s *MySQLStore) createOrderFromCartTx(ctx context.Context, tx *sql.Tx, accountID string) ([]domain.Order, bool) {
	selected, ok := s.lockSelectedCartItems(ctx, tx, accountID)
	if !ok || len(selected) == 0 {
		return nil, false
	}
	if !validPricingItems(selected) {
		return nil, false
	}
	promotions, ownedCoupons, _, err := readSavingsInputs(ctx, tx, accountID, true)
	if err != nil {
		return nil, false
	}
	pricing := calculateCartSavings(selected, promotions, ownedCoupons, time.Now())
	for _, item := range selected {
		if !s.reserveOrderStock(ctx, tx, item.ProductID, item.SkuID, item.Quantity) {
			return nil, false
		}
	}

	// 一个购物车可能包含多个商家的商品，按商家拆单，便于后续商家侧发货和售后。
	byMerchant := make(map[string][]domain.CartItem)
	for _, item := range selected {
		byMerchant[item.MerchantID] = append(byMerchant[item.MerchantID], item)
	}

	orders := make([]domain.Order, 0, len(byMerchant))
	merchantIDs := make([]string, 0, len(byMerchant))
	for id := range byMerchant {
		merchantIDs = append(merchantIDs, id)
	}
	sort.Strings(merchantIDs)
	for _, merchantID := range merchantIDs {
		items := byMerchant[merchantID]
		orderID := nextID("ord")
		plan := pricing.ByMerchant[merchantID]
		merchantName := items[0].MerchantName
		amount := centsString(plan.Total)
		discount := centsString(plan.Discount)
		payable := centsString(plan.Total - plan.Discount)
		createdAt := time.Now()
		orderNo := nextOrderNo(createdAt)
		deadline := createdAt.Add(30 * time.Minute)
		// 订单初始状态固定为待支付，同时写入支付截止时间，超时任务会自动关单。
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO orders (
				order_id, order_no, account_id, merchant_id, status, total_amount, discount_amount, pay_amount,
				payment_deadline_at, created_at, updated_at
			)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, orderID, orderNo, accountID, merchantID, "pending_payment", amount, discount, payable, deadline, createdAt, createdAt); err != nil {
			return nil, false
		}
		// 当前支付仍是内部模拟支付；保留 payments 表是为了让真实支付网关后续能无缝接入。
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO payments (payment_id, order_id, account_id, amount, status, method, expires_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, nextID("pay"), orderID, accountID, payable, "pending", "mock", deadline, createdAt, createdAt); err != nil {
			return nil, false
		}
		orderItems := make([]domain.OrderItem, 0, len(items))
		for _, item := range items {
			orderItem := domain.OrderItem{
				OrderItemID:  nextID("ord_item"),
				ProductID:    item.ProductID,
				SkuID:        item.SkuID,
				Name:         item.Name,
				ImageURL:     item.ImageURL,
				Price:        item.Price,
				Quantity:     item.Quantity,
				MerchantID:   item.MerchantID,
				MerchantName: item.MerchantName,
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO order_items (order_item_id, order_id, product_id, sku_id, name, image_url, price, quantity, merchant_id, merchant_name, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			`, orderItem.OrderItemID, orderID, orderItem.ProductID, orderItem.SkuID, orderItem.Name, orderItem.ImageURL, orderItem.Price, orderItem.Quantity, orderItem.MerchantID, orderItem.MerchantName, createdAt); err != nil {
				return nil, false
			}
			orderItems = append(orderItems, orderItem)
		}
		for index, line := range plan.Lines {
			if _, err := tx.ExecContext(ctx, `INSERT INTO order_discount_lines(order_id,line_no,type,source_id,name,amount) VALUES(?,?,?,?,?,?)`, orderID, index, line.Type, line.ID, line.Name, line.Amount); err != nil {
				return nil, false
			}
		}
		if plan.CouponID != "" {
			result, err := tx.ExecContext(ctx, `UPDATE user_coupons SET status='used',order_id=?,used_at=? WHERE user_coupon_id=? AND account_id=? AND status='unused'`, orderID, createdAt, plan.CouponID, accountID)
			if err != nil {
				return nil, false
			}
			count, err := result.RowsAffected()
			if err != nil || count != 1 {
				return nil, false
			}
		}
		orders = append(orders, domain.Order{
			OrderID:           orderID,
			OrderNo:           orderNo,
			AccountID:         accountID,
			MerchantID:        merchantID,
			MerchantName:      merchantName,
			Status:            "pending_payment",
			TotalAmount:       amount,
			DiscountAmount:    discount,
			DiscountLines:     plan.Lines,
			PayAmount:         payable,
			PaymentDeadlineAt: deadline,
			Items:             orderItems,
			CreatedAt:         createdAt,
			UpdatedAt:         createdAt,
		})
	}
	// 订单创建成功后清空已结算项，避免用户重复提交同一批购物车商品。
	if _, err := tx.ExecContext(ctx, `DELETE FROM cart_items WHERE account_id = ? AND selected = TRUE`, accountID); err != nil {
		return nil, false
	}
	return orders, true
}

func (s *MySQLStore) lockSelectedCartItems(ctx context.Context, tx *sql.Tx, accountID string) ([]domain.CartItem, bool) {
	rows, err := tx.QueryContext(ctx, `
		SELECT
			ci.cart_item_id,
			ci.product_id,
			ci.sku_id,
			ci.quantity,
			ci.selected,
			p.name,
			p.image_url,
			COALESCE(ps.price, p.price) AS price,
			p.stock_status,
			p.merchant_id,
			m.name AS merchant_name, p.category_id
		FROM cart_items ci
		JOIN products p ON p.product_id = ci.product_id AND p.status = 'active'
		JOIN merchants m ON m.merchant_id = p.merchant_id
		LEFT JOIN product_skus ps ON ps.product_id = p.product_id AND ps.sku_id = ci.sku_id
		WHERE ci.account_id = ? AND ci.selected = TRUE
		ORDER BY ci.created_at, ci.cart_item_id
		FOR UPDATE
	`, accountID)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	items := make([]domain.CartItem, 0)
	for rows.Next() {
		var item domain.CartItem
		if err := rows.Scan(
			&item.CartItemID,
			&item.ProductID,
			&item.SkuID,
			&item.Quantity,
			&item.Selected,
			&item.Name,
			&item.ImageURL,
			&item.Price,
			&item.StockStatus,
			&item.MerchantID,
			&item.MerchantName, &item.CategoryID,
		); err != nil {
			return nil, false
		}
		if item.Quantity <= 0 {
			return nil, false
		}
		items = append(items, item)
	}
	return items, rows.Err() == nil
}

func (s *MySQLStore) reserveOrderStock(ctx context.Context, tx *sql.Tx, productID string, skuID string, quantity int) bool {
	if quantity <= 0 {
		return false
	}
	now := time.Now()
	if skuID != "" {
		result, err := tx.ExecContext(ctx, `
			UPDATE product_skus
			SET stock_quantity = stock_quantity - ?,
				stock_status = CASE WHEN stock_quantity <= 0 THEN 'out_of_stock' ELSE stock_status END,
				updated_at = ?
			WHERE product_id = ? AND sku_id = ? AND stock_quantity >= ?
		`, quantity, now, productID, skuID, quantity)
		if err != nil {
			return false
		}
		affected, err := result.RowsAffected()
		if err != nil || affected == 0 {
			return false
		}
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE products
		SET stock_quantity = stock_quantity - ?,
			stock_status = CASE WHEN stock_quantity <= 0 THEN 'out_of_stock' ELSE stock_status END,
			updated_at = ?
		WHERE product_id = ? AND stock_quantity >= ?
	`, quantity, now, productID, quantity)
	if err != nil {
		return false
	}
	affected, err := result.RowsAffected()
	return err == nil && affected > 0
}

// restoreOrderStockTx returns the stock reserved by a checkout for one order.
// Callers must have already won the order's pending_payment -> canceled/closed
// transition in the same transaction; this function itself does not check or
// change order status, so it must never be called from a retry path that did
// not observe RowsAffected()==1 for that transition.
func (s *MySQLStore) restoreOrderStockTx(ctx context.Context, tx *sql.Tx, orderID string, now time.Time) bool {
	rows, err := tx.QueryContext(ctx, `
		SELECT product_id, sku_id, quantity
		FROM order_items
		WHERE order_id = ?
		ORDER BY product_id, sku_id
	`, orderID)
	if err != nil {
		return false
	}
	type orderStock struct {
		productID string
		skuID     string
		quantity  int
	}
	items := []orderStock{}
	for rows.Next() {
		var item orderStock
		if err := rows.Scan(&item.productID, &item.skuID, &item.quantity); err != nil {
			rows.Close()
			return false
		}
		items = append(items, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false
	}
	for _, item := range items {
		if item.quantity <= 0 {
			continue
		}
		if item.skuID != "" {
			if _, err := tx.ExecContext(ctx, `
				UPDATE product_skus
				SET stock_quantity = stock_quantity + ?,
					stock_status = CASE WHEN stock_quantity > 0 AND stock_status = 'out_of_stock' THEN 'in_stock' ELSE stock_status END,
					updated_at = ?
				WHERE product_id = ? AND sku_id = ?
			`, item.quantity, now, item.productID, item.skuID); err != nil {
				return false
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE products
			SET stock_quantity = stock_quantity + ?,
				stock_status = CASE WHEN stock_quantity > 0 AND stock_status = 'out_of_stock' THEN 'in_stock' ELSE stock_status END,
				updated_at = ?
			WHERE product_id = ?
		`, item.quantity, now, item.productID); err != nil {
			return false
		}
	}
	return true
}

func (s *MySQLStore) ListUserOrders(ctx context.Context, accountID string) []domain.Order {
	// 查询订单前先收敛超时待支付订单，保证列表看到的是最新业务状态。
	s.ExpirePendingOrders(ctx)
	return s.listOrders(ctx, "WHERE o.account_id = ?", accountID)
}

func (s *MySQLStore) ListUserOrdersPage(ctx context.Context, accountID string, page int, pageSize int) ([]domain.Order, int) {
	s.ExpirePendingOrders(ctx)
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRowsWhere(ctx, "orders", "account_id = ?", accountID)
	items := s.listOrdersWithLimit(ctx, "WHERE o.account_id = ?", pageSize, pageOffset(page, pageSize), accountID)
	return items, total
}

func (s *MySQLStore) ListMerchantOrders(ctx context.Context, merchantID string) []domain.Order {
	s.ExpirePendingOrders(ctx)
	return s.listOrders(ctx, "WHERE o.merchant_id = ?", merchantID)
}

func (s *MySQLStore) ListMerchantOrdersPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.Order, int) {
	s.ExpirePendingOrders(ctx)
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRowsWhere(ctx, "orders", "merchant_id = ?", merchantID)
	items := s.listOrdersWithLimit(ctx, "WHERE o.merchant_id = ?", pageSize, pageOffset(page, pageSize), merchantID)
	return items, total
}

func (s *MySQLStore) ListAllOrders(ctx context.Context) []domain.Order {
	s.ExpirePendingOrders(ctx)
	return s.listOrders(ctx, "")
}

func (s *MySQLStore) ListAllOrdersPage(ctx context.Context, page int, pageSize int) ([]domain.Order, int) {
	s.ExpirePendingOrders(ctx)
	page, pageSize = normalizePage(page, pageSize)
	total := s.countRows(ctx, "orders")
	items := s.listOrdersWithLimit(ctx, "", pageSize, pageOffset(page, pageSize))
	return items, total
}

func (s *MySQLStore) GetOrder(ctx context.Context, accountID string, orderID string) (domain.Order, bool) {
	s.ExpirePendingOrders(ctx)
	orders := s.listOrders(ctx, "WHERE o.order_id = ? AND o.account_id = ?", orderID, accountID)
	if len(orders) == 0 {
		return domain.Order{}, false
	}
	return orders[0], true
}

func (s *MySQLStore) PayOrder(ctx context.Context, accountID string, orderID string, method string) (domain.Order, domain.Payment, bool) {
	s.ExpirePendingOrders(ctx) // Retain the existing HTTP expiry behavior.
	method = strings.TrimSpace(method)
	if method == "" {
		method = "mock_balance"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, domain.Payment{}, false
	}
	defer tx.Rollback()
	order, payment, ok := s.payOrderTx(ctx, tx, accountID, orderID, method)
	if !ok || tx.Commit() != nil {
		return domain.Order{}, domain.Payment{}, false
	}
	return order, payment, true
}

func (s *MySQLStore) CancelOrder(ctx context.Context, accountID, orderID, reason string) (domain.Order, bool) {
	s.ExpirePendingOrders(ctx)
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "用户取消"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, false
	}
	defer tx.Rollback()
	order, ok := s.cancelOrderTx(ctx, tx, accountID, orderID, truncateRunes(reason, 256))
	if !ok || tx.Commit() != nil {
		return domain.Order{}, false
	}
	return order, true
}

func (s *MySQLStore) ConfirmReceipt(ctx context.Context, accountID, orderID string) (domain.Order, bool) {
	s.ExpirePendingOrders(ctx)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.Order{}, false
	}
	defer tx.Rollback()
	order, ok := s.confirmReceiptTx(ctx, tx, accountID, orderID)
	if !ok || tx.Commit() != nil {
		return domain.Order{}, false
	}
	return order, true
}

func (s *MySQLStore) ExpirePendingOrders(ctx context.Context) int {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0
	}
	defer tx.Rollback()
	now := time.Now()
	rows, err := tx.QueryContext(ctx, `SELECT order_id,account_id FROM orders WHERE status='pending_payment' AND payment_deadline_at IS NOT NULL AND payment_deadline_at < ? ORDER BY order_id FOR UPDATE`, now)
	if err != nil {
		return 0
	}
	type expiredOrder struct{ id, account string }
	expired := []expiredOrder{}
	for rows.Next() {
		var o expiredOrder
		if err = rows.Scan(&o.id, &o.account); err != nil {
			break
		}
		expired = append(expired, o)
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return 0
	}
	closed := 0
	for _, o := range expired {
		result, err := tx.ExecContext(ctx, `UPDATE orders SET status='closed_timeout',closed_at=?,cancel_reason='支付超时自动关闭',updated_at=? WHERE order_id=? AND status='pending_payment'`, now, now, o.id)
		if err != nil {
			return 0
		}
		affected, err := result.RowsAffected()
		if err != nil {
			return 0
		}
		if affected != 1 {
			// Another transaction already closed this order; do not restore its
			// stock a second time.
			continue
		}
		// The status condition plus RowsAffected()==1 makes the stock restore
		// exactly-once even if expiry is triggered repeatedly or concurrently.
		if !s.restoreOrderStockTx(ctx, tx, o.id, now) {
			return 0
		}
		if _, err = tx.ExecContext(ctx, `UPDATE payments SET status='expired',updated_at=? WHERE order_id=? AND status='pending'`, now, o.id); err != nil {
			return 0
		}
		if err = releaseOrderCoupons(ctx, tx, o.account, o.id); err != nil {
			return 0
		}
		closed++
	}
	if tx.Commit() != nil {
		return 0
	}
	return closed
}

func (s *MySQLStore) UpdateOrderStatus(ctx context.Context, merchantID string, orderID string, status string) (domain.Order, bool) {
	s.ExpirePendingOrders(ctx)
	now := time.Now()
	// 商家侧目前支持待发货/已发货之间的流转；管理员可传空 merchantID 跨商家操作。
	sets := `status = ?, updated_at = ?`
	args := []any{status, now}
	if status == "completed" {
		sets += `, completed_at = ?`
		args = append(args, now)
	}
	query := `UPDATE orders SET ` + sets + ` WHERE order_id = ?`
	args = append(args, orderID)
	if merchantID != "" {
		query += ` AND merchant_id = ?`
		args = append(args, merchantID)
	}
	query += ` AND status IN ('pending_ship', 'shipped')`
	result, err := s.db.ExecContext(ctx, query, args...)
	if err != nil {
		return domain.Order{}, false
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return domain.Order{}, false
	}
	orders := s.listOrders(ctx, "WHERE o.order_id = ?", orderID)
	if len(orders) == 0 {
		return domain.Order{}, false
	}
	return orders[0], true
}

func (s *MySQLStore) PreviewCartDiscount(ctx context.Context, accountID string) domain.DiscountPreview {
	cart, err := loadCartWith(ctx, s.db, accountID)
	if err != nil {
		return domain.DiscountPreview{Status: "unavailable"}
	}
	if !validPricingItems(cart.Items) {
		return domain.DiscountPreview{Status: "unavailable"}
	}
	promotions, owned, _, err := readSavingsInputs(ctx, s.db, accountID, false)
	if err != nil {
		return domain.DiscountPreview{TotalAmount: cart.Summary.TotalAmount, PayAmount: cart.Summary.TotalAmount, DiscountAmount: "0.00", Lines: []domain.DiscountLine{}, Status: "unavailable"}
	}
	preview := calculateCartSavings(cart.Items, promotions, owned, time.Now()).Preview
	preview.Status = "ok"
	return preview
}

func (s *MySQLStore) loadCart(ctx context.Context, accountID string) domain.Cart {
	cart, _ := loadCartWith(ctx, s.db, accountID)
	return cart
}

func loadCartWith(ctx context.Context, db operationReader, accountID string) (domain.Cart, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT c.cart_item_id, c.product_id, c.sku_id, p.name, p.image_url,
			COALESCE(ps.price, p.price), c.quantity, c.selected,
			COALESCE(ps.stock_status, p.stock_status), p.merchant_id, m.name, p.category_id
		FROM cart_items c
		JOIN products p ON p.product_id = c.product_id
		JOIN merchants m ON m.merchant_id = p.merchant_id
		LEFT JOIN product_skus ps ON ps.sku_id = c.sku_id
		WHERE c.account_id = ?
		ORDER BY c.created_at, c.cart_item_id
	`, accountID)
	if err != nil {
		return domain.Cart{}, err
	}
	defer rows.Close()

	items := make([]domain.CartItem, 0)
	for rows.Next() {
		var item domain.CartItem
		if err := rows.Scan(
			&item.CartItemID,
			&item.ProductID,
			&item.SkuID,
			&item.Name,
			&item.ImageURL,
			&item.Price,
			&item.Quantity,
			&item.Selected,
			&item.StockStatus,
			&item.MerchantID,
			&item.MerchantName, &item.CategoryID,
		); err != nil {
			return domain.Cart{}, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return domain.Cart{}, err
	}
	return buildCart(items), nil
}

func (s *MySQLStore) listOrders(ctx context.Context, where string, args ...any) []domain.Order {
	return s.listOrdersQuery(ctx, where, "", args...)
}

func (s *MySQLStore) listOrdersWithLimit(ctx context.Context, where string, limit int, offset int, args ...any) []domain.Order {
	return s.listOrdersQuery(ctx, where, " LIMIT ? OFFSET ?", append(args, limit, offset)...)
}

func (s *MySQLStore) listOrdersQuery(ctx context.Context, where string, suffix string, args ...any) []domain.Order {
	query := `
		SELECT
			o.order_id, o.order_no, o.account_id, o.merchant_id, m.name, o.status,
			o.total_amount, o.discount_amount, o.pay_amount, o.payment_deadline_at,
			o.paid_at, o.closed_at, o.completed_at, o.cancel_reason, o.created_at, o.updated_at
		FROM orders o
		JOIN merchants m ON m.merchant_id = o.merchant_id
	`
	if where != "" {
		query += " " + where
	}
	query += " ORDER BY o.created_at DESC, o.order_id DESC"
	query += suffix
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()

	orders := make([]domain.Order, 0)
	for rows.Next() {
		var order domain.Order
		var deadline sql.NullTime
		var paidAt sql.NullTime
		var closedAt sql.NullTime
		var completedAt sql.NullTime
		if err := rows.Scan(
			&order.OrderID,
			&order.OrderNo,
			&order.AccountID,
			&order.MerchantID,
			&order.MerchantName,
			&order.Status,
			&order.TotalAmount,
			&order.DiscountAmount,
			&order.PayAmount,
			&deadline,
			&paidAt,
			&closedAt,
			&completedAt,
			&order.CancelReason,
			&order.CreatedAt,
			&order.UpdatedAt,
		); err != nil {
			return nil
		}
		if deadline.Valid {
			order.PaymentDeadlineAt = deadline.Time
		}
		if paidAt.Valid {
			order.PaidAt = paidAt.Time
		}
		if closedAt.Valid {
			order.ClosedAt = closedAt.Time
		}
		if completedAt.Valid {
			order.CompletedAt = completedAt.Time
		}
		order.DiscountLines, err = orderDiscountLines(ctx, s.db, order.OrderID)
		if err != nil {
			return nil
		}
		order.Items = s.listOrderItems(ctx, order.OrderID)
		orders = append(orders, order)
	}
	return orders
}

func (s *MySQLStore) getLatestPayment(ctx context.Context, accountID string, orderID string) (domain.Payment, bool) {
	var payment domain.Payment
	var paidAt sql.NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT payment_id, order_id, account_id, amount, status, method, transaction_no, expires_at, paid_at, created_at, updated_at
		FROM payments
		WHERE account_id = ? AND order_id = ?
		ORDER BY created_at DESC, payment_id DESC
		LIMIT 1
	`, accountID, orderID).Scan(
		&payment.PaymentID,
		&payment.OrderID,
		&payment.AccountID,
		&payment.Amount,
		&payment.Status,
		&payment.Method,
		&payment.TransactionNo,
		&payment.ExpiresAt,
		&paidAt,
		&payment.CreatedAt,
		&payment.UpdatedAt,
	)
	if err != nil {
		return domain.Payment{}, false
	}
	if paidAt.Valid {
		payment.PaidAt = paidAt.Time
	}
	return payment, true
}

func (s *MySQLStore) listOrderItems(ctx context.Context, orderID string) []domain.OrderItem {
	rows, err := s.db.QueryContext(ctx, `
		SELECT order_item_id, product_id, sku_id, name, image_url, price, quantity, merchant_id, merchant_name
		FROM order_items
		WHERE order_id = ?
		ORDER BY order_item_id
	`, orderID)
	if err != nil {
		return nil
	}
	defer rows.Close()

	items := make([]domain.OrderItem, 0)
	for rows.Next() {
		var item domain.OrderItem
		if err := rows.Scan(&item.OrderItemID, &item.ProductID, &item.SkuID, &item.Name, &item.ImageURL, &item.Price, &item.Quantity, &item.MerchantID, &item.MerchantName); err != nil {
			return nil
		}
		items = append(items, item)
	}
	return items
}

func nextOrderNo(now time.Time) string {
	return "NO" + now.Format("20060102150405") + strings.TrimPrefix(nextID(""), "_")
}
