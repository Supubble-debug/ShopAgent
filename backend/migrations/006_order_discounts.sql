-- Immutable pricing breakdown; coupon ownership is reserved in the checkout transaction.
CREATE TABLE IF NOT EXISTS order_discount_lines (
  order_id VARCHAR(64) NOT NULL,
  line_no INT NOT NULL,
  type VARCHAR(32) NOT NULL,
  source_id VARCHAR(64) NOT NULL,
  name VARCHAR(128) NOT NULL,
  amount DECIMAL(10,2) NOT NULL,
  PRIMARY KEY (order_id, line_no)
) ENGINE=InnoDB;
