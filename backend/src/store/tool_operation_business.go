package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

type operationReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (s *MySQLStore) addCartItemTx(ctx context.Context, tx *sql.Tx, accountID, productID, skuID string, quantity int) (domain.Cart, bool) {
	if quantity < 1 || int64(quantity) > 2147483647 {
		return domain.Cart{}, false
	}
	// Match the existing GetProduct existence/merchant join without escaping tx.
	var found string
	if err := tx.QueryRowContext(ctx, `SELECT p.product_id FROM products p JOIN merchants m ON m.merchant_id=p.merchant_id WHERE p.product_id=?`, productID).Scan(&found); err != nil {
		return domain.Cart{}, false
	}
	if skuID == "" {
		err := tx.QueryRowContext(ctx, `SELECT sku_id FROM product_skus WHERE product_id=? ORDER BY sku_id LIMIT 1`, productID).Scan(&skuID)
		if err != nil && err != sql.ErrNoRows {
			return domain.Cart{}, false
		}
	}
	now := time.Now()
	_, err := tx.ExecContext(ctx, `INSERT INTO cart_items(cart_item_id,account_id,product_id,sku_id,quantity,selected,created_at,updated_at) VALUES(?,?,?,?,?,TRUE,?,?) ON DUPLICATE KEY UPDATE quantity=quantity+VALUES(quantity),selected=TRUE,updated_at=VALUES(updated_at)`, nextID("cart"), accountID, productID, skuID, quantity, now, now)
	if err != nil {
		return domain.Cart{}, false
	}
	cart, err := loadCartWith(ctx, tx, accountID)
	return cart, err == nil
}

func (s *MySQLStore) payOrderTx(ctx context.Context, tx *sql.Tx, accountID, orderID, method string) (domain.Order, domain.Payment, bool) {
	var amount string
	var deadline sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT pay_amount,payment_deadline_at FROM orders WHERE order_id=? AND account_id=? AND status='pending_payment' FOR UPDATE`, orderID, accountID).Scan(&amount, &deadline)
	if err != nil {
		return domain.Order{}, domain.Payment{}, false
	}
	now := time.Now()
	if deadline.Valid && now.After(deadline.Time) {
		return domain.Order{}, domain.Payment{}, false
	}
	result, err := tx.ExecContext(ctx, `UPDATE orders SET status='pending_ship',paid_at=?,updated_at=? WHERE order_id=? AND account_id=? AND status='pending_payment'`, now, now, orderID, accountID)
	if err != nil {
		return domain.Order{}, domain.Payment{}, false
	}
	n, err := result.RowsAffected()
	if err != nil || n != 1 {
		return domain.Order{}, domain.Payment{}, false
	}
	result, err = tx.ExecContext(ctx, `UPDATE payments SET status='success',method=?,transaction_no=?,paid_at=?,updated_at=? WHERE order_id=? AND account_id=? AND status='pending'`, method, nextID("txn"), now, now, orderID, accountID)
	if err != nil {
		return domain.Order{}, domain.Payment{}, false
	}
	n, err = result.RowsAffected()
	if err != nil || n != 1 {
		return domain.Order{}, domain.Payment{}, false
	}
	order, err := operationOrderWith(ctx, tx, accountID, orderID)
	if err != nil {
		return domain.Order{}, domain.Payment{}, false
	}
	payment, err := operationPaymentWith(ctx, tx, accountID, orderID)
	return order, payment, err == nil
}

// These readers perform no expiry sweep or post-commit query through s.db. Every
// displayed field is read inside the same transaction as the payment mutation.
func operationOrderWith(ctx context.Context, db operationReader, accountID, orderID string) (order domain.Order, err error) {
	var deadline, paid, closed, completed sql.NullTime
	err = db.QueryRowContext(ctx, `SELECT o.order_id,o.order_no,o.account_id,o.merchant_id,m.name,o.status,o.total_amount,o.discount_amount,o.pay_amount,o.payment_deadline_at,o.paid_at,o.closed_at,o.completed_at,o.cancel_reason,o.created_at,o.updated_at FROM orders o JOIN merchants m ON m.merchant_id=o.merchant_id WHERE o.account_id=? AND o.order_id=?`, accountID, orderID).Scan(&order.OrderID, &order.OrderNo, &order.AccountID, &order.MerchantID, &order.MerchantName, &order.Status, &order.TotalAmount, &order.DiscountAmount, &order.PayAmount, &deadline, &paid, &closed, &completed, &order.CancelReason, &order.CreatedAt, &order.UpdatedAt)
	if err != nil {
		return order, err
	}
	order.DiscountLines, err = orderDiscountLines(ctx, db, orderID)
	if err != nil {
		return order, err
	}
	order.PaymentDeadlineAt = deadline.Time
	order.PaidAt = paid.Time
	order.ClosedAt = closed.Time
	order.CompletedAt = completed.Time
	rows, err := db.QueryContext(ctx, `SELECT order_item_id,product_id,sku_id,name,image_url,price,quantity,merchant_id,merchant_name FROM order_items WHERE order_id=? ORDER BY order_item_id`, orderID)
	if err != nil {
		return order, err
	}
	defer rows.Close()
	order.Items = []domain.OrderItem{}
	for rows.Next() {
		var item domain.OrderItem
		if err = rows.Scan(&item.OrderItemID, &item.ProductID, &item.SkuID, &item.Name, &item.ImageURL, &item.Price, &item.Quantity, &item.MerchantID, &item.MerchantName); err != nil {
			return order, err
		}
		order.Items = append(order.Items, item)
	}
	return order, rows.Err()
}
func operationPaymentWith(ctx context.Context, db operationReader, accountID, orderID string) (payment domain.Payment, err error) {
	var paid sql.NullTime
	err = db.QueryRowContext(ctx, `SELECT payment_id,order_id,account_id,amount,status,method,transaction_no,expires_at,paid_at,created_at,updated_at FROM payments WHERE account_id=? AND order_id=? ORDER BY created_at DESC,payment_id DESC LIMIT 1`, accountID, orderID).Scan(&payment.PaymentID, &payment.OrderID, &payment.AccountID, &payment.Amount, &payment.Status, &payment.Method, &payment.TransactionNo, &payment.ExpiresAt, &paid, &payment.CreatedAt, &payment.UpdatedAt)
	payment.PaidAt = paid.Time
	return payment, err
}
