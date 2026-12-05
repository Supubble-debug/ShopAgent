package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/imagevector"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"github.com/go-sql-driver/mysql"
)

type MySQLStore struct {
	db            *sql.DB
	vector        *rag.Client
	imageEmbedder imagevector.Embedder
	// Unexported deterministic fault seam used by isolated transaction tests only.
	toolOperationHook func(stage string) error
}

func NewMySQLStore(db *sql.DB) *MySQLStore {
	return &MySQLStore{db: db}
}

func OpenMySQL(ctx context.Context, dsn string) (*MySQLStore, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, fmt.Errorf("open mysql: %w", err)
	}
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping mysql: %w", err)
	}
	return NewMySQLStore(db), nil
}

func (s *MySQLStore) Close() error {
	return s.db.Close()
}

func isDuplicateKeyError(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1062
}

func (s *MySQLStore) SetVectorClient(client *rag.Client) {
	s.vector = client
}

func (s *MySQLStore) SetImageEmbedder(embedder imagevector.Embedder) {
	s.imageEmbedder = embedder
}

// Migrate 先执行基础 SQL，再执行兼容迁移。
// 兼容迁移用于老库平滑升级，避免每次加字段都要求手动清库。
func (s *MySQLStore) Migrate(ctx context.Context) error {
	content, err := readMigrationFile()
	if err != nil {
		return err
	}
	for _, stmt := range splitSQLStatements(string(content)) {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("exec migration: %w", err)
		}
	}
	if err := s.ensureAccessSchema(ctx); err != nil {
		return err
	}
	if err := s.MigrateKnowledgeEvidence(ctx); err != nil {
		return err
	}
	if err := s.MigrateProductDocuments(ctx); err != nil {
		return err
	}
	if err := s.MigrateGeneration(ctx); err != nil {
		return err
	}
	if err := s.MigrateRunOutput(ctx); err != nil {
		return err
	}
	if err := s.MigrateStructuredMemory(ctx); err != nil {
		return err
	}
	if err := s.MigrateToolOperations(ctx); err != nil {
		return err
	}
	return s.MigrateOrderDiscounts(ctx)
}

func (s *MySQLStore) BootstrapVectorIndex(ctx context.Context) error {
	if s.vector == nil {
		return nil
	}
	return s.vector.Bootstrap(ctx, s.productVectorRows(ctx), s.knowledgeVectorRows(ctx))
}

func (s *MySQLStore) BootstrapImageVectorIndex(ctx context.Context) error {
	if s.vector == nil {
		return nil
	}
	if s.vector.ImageCollectionReady(ctx) {
		return nil
	}
	return s.vector.BootstrapImages(ctx, s.productImageVectorRows(ctx))
}

func (s *MySQLStore) VectorIndexStatus(ctx context.Context) domain.VectorIndexStatus {
	if s.vector == nil {
		return domain.VectorIndexStatus{Enabled: false, UpdatedAt: time.Now()}
	}
	return s.vector.Status(ctx)
}

// ensureAccessSchema 补齐历史版本缺少的字段、索引和种子数据。
// 这里保留幂等写法，保证本地 Docker 重启或线上滚动发布时重复执行也安全。
func (s *MySQLStore) ensureAccessSchema(ctx context.Context) error {
	columns := []struct {
		table string
		name  string
		ddl   string
	}{
		{"cart_items", "account_id", "ALTER TABLE cart_items ADD COLUMN account_id VARCHAR(64) NOT NULL DEFAULT '' AFTER cart_item_id"},
		{"chat_sessions", "account_id", "ALTER TABLE chat_sessions ADD COLUMN account_id VARCHAR(64) NOT NULL DEFAULT '' AFTER session_id"},
		{"chat_sessions", "summary", "ALTER TABLE chat_sessions ADD COLUMN summary TEXT AFTER title"},
		{"chat_sessions", "message_count", "ALTER TABLE chat_sessions ADD COLUMN message_count INT NOT NULL DEFAULT 0 AFTER summary"},
		{"chat_sessions", "last_message_at", "ALTER TABLE chat_sessions ADD COLUMN last_message_at DATETIME NULL AFTER message_count"},
		{"chat_sessions", "pinned_at", "ALTER TABLE chat_sessions ADD COLUMN pinned_at DATETIME NULL AFTER last_message_at"},
		{"chat_sessions", "deleted_at", "ALTER TABLE chat_sessions ADD COLUMN deleted_at DATETIME NULL AFTER pinned_at"},
		{"chat_sessions", "updated_at", "ALTER TABLE chat_sessions ADD COLUMN updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP AFTER created_at"},
		{"user_messages", "account_id", "ALTER TABLE user_messages ADD COLUMN account_id VARCHAR(64) NOT NULL DEFAULT '' AFTER session_id"},
		{"agent_runs", "account_id", "ALTER TABLE agent_runs ADD COLUMN account_id VARCHAR(64) NOT NULL DEFAULT '' AFTER message_id"},
		{"agent_runs", "content", "ALTER TABLE agent_runs ADD COLUMN content TEXT AFTER trace_id"},
		{"agent_runs", "blocks_json", "ALTER TABLE agent_runs ADD COLUMN blocks_json JSON NULL AFTER content"},
		{"agent_runs", "followups_json", "ALTER TABLE agent_runs ADD COLUMN followups_json JSON NULL AFTER blocks_json"},
		{"agent_runs", "segments_json", "ALTER TABLE agent_runs ADD COLUMN segments_json JSON NULL AFTER followups_json"},
		{"orders", "order_no", "ALTER TABLE orders ADD COLUMN order_no VARCHAR(64) NOT NULL DEFAULT '' AFTER order_id"},
		{"orders", "discount_amount", "ALTER TABLE orders ADD COLUMN discount_amount DECIMAL(10, 2) NOT NULL DEFAULT 0.00 AFTER total_amount"},
		{"orders", "pay_amount", "ALTER TABLE orders ADD COLUMN pay_amount DECIMAL(10, 2) NOT NULL DEFAULT 0.00 AFTER discount_amount"},
		{"orders", "payment_deadline_at", "ALTER TABLE orders ADD COLUMN payment_deadline_at DATETIME NULL AFTER pay_amount"},
		{"orders", "paid_at", "ALTER TABLE orders ADD COLUMN paid_at DATETIME NULL AFTER payment_deadline_at"},
		{"orders", "closed_at", "ALTER TABLE orders ADD COLUMN closed_at DATETIME NULL AFTER paid_at"},
		{"orders", "completed_at", "ALTER TABLE orders ADD COLUMN completed_at DATETIME NULL AFTER closed_at"},
		{"orders", "cancel_reason", "ALTER TABLE orders ADD COLUMN cancel_reason VARCHAR(256) NOT NULL DEFAULT '' AFTER completed_at"},
		{"accounts", "avatar_url", "ALTER TABLE accounts ADD COLUMN avatar_url VARCHAR(512) NOT NULL DEFAULT '' AFTER display_name"},
		{"accounts", "phone", "ALTER TABLE accounts ADD COLUMN phone VARCHAR(32) NOT NULL DEFAULT '' AFTER avatar_url"},
		{"accounts", "email", "ALTER TABLE accounts ADD COLUMN email VARCHAR(128) NOT NULL DEFAULT '' AFTER phone"},
		{"accounts", "deleted_at", "ALTER TABLE accounts ADD COLUMN deleted_at DATETIME NULL AFTER status"},
		{"knowledge_documents", "source_url", "ALTER TABLE knowledge_documents ADD COLUMN source_url VARCHAR(1024) NOT NULL DEFAULT '' AFTER chunk_count"},
		{"knowledge_documents", "content_hash", "ALTER TABLE knowledge_documents ADD COLUMN content_hash VARCHAR(64) NOT NULL DEFAULT '' AFTER source_url"},
		{"knowledge_documents", "metadata_json", "ALTER TABLE knowledge_documents ADD COLUMN metadata_json JSON NULL AFTER content_hash"},
	}
	for _, column := range columns {
		exists, err := s.columnExists(ctx, column.table, column.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := s.db.ExecContext(ctx, column.ddl); err != nil {
				return fmt.Errorf("add column %s.%s: %w", column.table, column.name, err)
			}
		}
	}

	// 早期版本没有 account_id 和订单支付字段，这里统一回填到可用状态。
	updates := []string{
		"UPDATE cart_items SET account_id = 'acct_user_001' WHERE account_id = ''",
		"UPDATE chat_sessions SET account_id = 'acct_user_001' WHERE account_id = ''",
		"UPDATE user_messages SET account_id = 'acct_user_001' WHERE account_id = ''",
		"UPDATE user_messages SET client_message_id = CONCAT('server_', message_id) WHERE client_message_id = ''",
		"UPDATE agent_runs SET account_id = 'acct_user_001' WHERE account_id = ''",
		"UPDATE chat_sessions cs SET message_count = (SELECT COUNT(*) FROM user_messages um WHERE um.session_id = cs.session_id), last_message_at = COALESCE((SELECT MAX(um.created_at) FROM user_messages um WHERE um.session_id = cs.session_id), cs.created_at) WHERE message_count = 0",
		"UPDATE orders SET order_no = order_id WHERE order_no = ''",
		"UPDATE orders SET pay_amount = total_amount WHERE pay_amount = 0 AND discount_amount = 0",
		"UPDATE orders SET status = 'pending_ship', paid_at = COALESCE(paid_at, created_at) WHERE status = 'pending_ship'",
		"UPDATE products SET recommend_reason = '抓拍和对焦能力适合日常拍照，价格为 2999 元。', risk_notes_json = JSON_ARRAY(), not_suitable_for_json = JSON_ARRAY() WHERE product_id = 'p_001'",
		"UPDATE products SET recommend_reason = '影像和续航配置更高，价格为 3499 元。', risk_notes_json = JSON_ARRAY(), not_suitable_for_json = JSON_ARRAY() WHERE product_id = 'p_002'",
	}
	for _, stmt := range updates {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("backfill access column: %w", err)
		}
	}

	if err := s.repairDuplicateUserMessageIdempotencyKeys(ctx); err != nil {
		return err
	}

	// 旧购物车唯一索引没有 account_id，会导致多用户加同一商品冲突，必须移除。
	if exists, err := s.indexExists(ctx, "cart_items", "uk_cart_product_sku"); err != nil {
		return err
	} else if exists {
		if _, err := s.db.ExecContext(ctx, "ALTER TABLE cart_items DROP INDEX uk_cart_product_sku"); err != nil {
			return fmt.Errorf("drop legacy cart unique index: %w", err)
		}
	}

	if err := s.ensureCommerceV3Tables(ctx); err != nil {
		return err
	}

	indexes := []struct {
		table string
		name  string
		ddl   string
	}{
		{"cart_items", "idx_cart_items_account_id", "CREATE INDEX idx_cart_items_account_id ON cart_items (account_id)"},
		{"cart_items", "uk_cart_account_product_sku", "CREATE UNIQUE INDEX uk_cart_account_product_sku ON cart_items (account_id, product_id, sku_id)"},
		{"chat_sessions", "idx_chat_sessions_account_id", "CREATE INDEX idx_chat_sessions_account_id ON chat_sessions (account_id)"},
		{"user_messages", "idx_user_messages_account_id", "CREATE INDEX idx_user_messages_account_id ON user_messages (account_id)"},
		{"user_messages", "uk_user_messages_client_message", "CREATE UNIQUE INDEX uk_user_messages_client_message ON user_messages (account_id, session_id, client_message_id)"},
		{"agent_runs", "idx_agent_runs_account_id", "CREATE INDEX idx_agent_runs_account_id ON agent_runs (account_id)"},
		{"agent_runs", "uk_agent_runs_message", "CREATE UNIQUE INDEX uk_agent_runs_message ON agent_runs (account_id, message_id)"},
		{"orders", "uk_orders_order_no", "CREATE UNIQUE INDEX uk_orders_order_no ON orders (order_no)"},
		{"orders", "idx_orders_payment_deadline_at", "CREATE INDEX idx_orders_payment_deadline_at ON orders (payment_deadline_at)"},
		{"accounts", "idx_accounts_status", "CREATE INDEX idx_accounts_status ON accounts (status)"},
		{"knowledge_documents", "idx_knowledge_documents_content_hash", "CREATE INDEX idx_knowledge_documents_content_hash ON knowledge_documents (content_hash)"},
	}
	for _, index := range indexes {
		exists, err := s.indexExists(ctx, index.table, index.name)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := s.db.ExecContext(ctx, index.ddl); err != nil {
				return fmt.Errorf("create index %s.%s: %w", index.table, index.name, err)
			}
		}
	}
	return nil
}

func (s *MySQLStore) repairDuplicateUserMessageIdempotencyKeys(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE user_messages um
		JOIN (
			SELECT message_id
			FROM (
				SELECT
					message_id,
					ROW_NUMBER() OVER (
						PARTITION BY account_id, session_id, client_message_id
						ORDER BY created_at, message_id
					) AS rn
				FROM user_messages
				WHERE client_message_id <> ''
			) ranked
			WHERE rn > 1
		) dup ON dup.message_id = um.message_id
		SET um.client_message_id = CONCAT(um.client_message_id, '_dup_', um.message_id)
	`)
	if err != nil {
		return fmt.Errorf("repair duplicate user message idempotency keys: %w", err)
	}
	return nil
}

// ensureCommerceV3Tables 创建优惠、券、评价等 v3 业务表，并插入演示数据。
func (s *MySQLStore) ensureCommerceV3Tables(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS promotion_rules (
			promotion_id VARCHAR(64) PRIMARY KEY,
			name VARCHAR(128) NOT NULL,
			scope VARCHAR(32) NOT NULL,
			merchant_id VARCHAR(64) NOT NULL DEFAULT '',
			product_id VARCHAR(64) NOT NULL DEFAULT '',
			category_id VARCHAR(64) NOT NULL DEFAULT '',
			type VARCHAR(32) NOT NULL,
			threshold_amount DECIMAL(10, 2) NOT NULL DEFAULT 0.00,
			discount_amount DECIMAL(10, 2) NOT NULL DEFAULT 0.00,
			discount_rate DECIMAL(5, 4) NOT NULL DEFAULT 0.0000,
			stackable BOOLEAN NOT NULL DEFAULT TRUE,
			start_at DATETIME NOT NULL,
			end_at DATETIME NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'active',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			INDEX idx_promotion_rules_scope (scope),
			INDEX idx_promotion_rules_merchant_id (merchant_id),
			INDEX idx_promotion_rules_status (status),
			INDEX idx_promotion_rules_time (start_at, end_at)
		)`,
		`CREATE TABLE IF NOT EXISTS coupons (
			coupon_id VARCHAR(64) PRIMARY KEY,
			name VARCHAR(128) NOT NULL,
			scope VARCHAR(32) NOT NULL,
			merchant_id VARCHAR(64) NOT NULL DEFAULT '',
			type VARCHAR(32) NOT NULL,
			threshold_amount DECIMAL(10, 2) NOT NULL DEFAULT 0.00,
			discount_amount DECIMAL(10, 2) NOT NULL DEFAULT 0.00,
			total_count INT NOT NULL DEFAULT 0,
			claimed_count INT NOT NULL DEFAULT 0,
			per_user_limit INT NOT NULL DEFAULT 1,
			start_at DATETIME NOT NULL,
			end_at DATETIME NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'active',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			INDEX idx_coupons_scope (scope),
			INDEX idx_coupons_merchant_id (merchant_id),
			INDEX idx_coupons_status (status),
			INDEX idx_coupons_time (start_at, end_at)
		)`,
		`CREATE TABLE IF NOT EXISTS user_coupons (
			user_coupon_id VARCHAR(64) PRIMARY KEY,
			coupon_id VARCHAR(64) NOT NULL,
			account_id VARCHAR(64) NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'unused',
			order_id VARCHAR(64) NOT NULL DEFAULT '',
			claimed_at DATETIME NOT NULL,
			used_at DATETIME NULL,
			INDEX idx_user_coupons_account_id (account_id),
			INDEX idx_user_coupons_coupon_id (coupon_id),
			INDEX idx_user_coupons_status (status)
		)`,
		`CREATE TABLE IF NOT EXISTS product_reviews (
			review_id VARCHAR(64) PRIMARY KEY,
			order_id VARCHAR(64) NOT NULL,
			order_item_id VARCHAR(64) NOT NULL,
			product_id VARCHAR(64) NOT NULL,
			sku_id VARCHAR(64) NOT NULL DEFAULT '',
			account_id VARCHAR(64) NOT NULL,
			rating INT NOT NULL,
			content TEXT NOT NULL,
			tags_json JSON NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'visible',
			merchant_reply TEXT,
			merchant_replied_at DATETIME NULL,
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP,
			UNIQUE KEY uk_product_reviews_order_item (order_item_id),
			INDEX idx_product_reviews_product_id (product_id),
			INDEX idx_product_reviews_account_id (account_id),
			INDEX idx_product_reviews_status (status)
		)`,
		`CREATE TABLE IF NOT EXISTS stored_files (
			file_id VARCHAR(64) PRIMARY KEY,
			account_id VARCHAR(64) NOT NULL DEFAULT '',
			object_key VARCHAR(512) NOT NULL,
			url VARCHAR(512) NOT NULL,
			mime_type VARCHAR(128) NOT NULL,
			size_bytes BIGINT NOT NULL DEFAULT 0,
			content_hash VARCHAR(128) NOT NULL,
			storage_provider VARCHAR(32) NOT NULL DEFAULT 'minio',
			source_url VARCHAR(1024) NOT NULL DEFAULT '',
			created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			UNIQUE KEY uk_stored_files_object_key (object_key),
			INDEX idx_stored_files_account_id (account_id),
			INDEX idx_stored_files_content_hash (content_hash)
		)`,
		`INSERT IGNORE INTO promotion_rules (
			promotion_id, name, scope, merchant_id, type, threshold_amount, discount_amount, discount_rate, stackable, start_at, end_at, status
		) VALUES
		('promo_platform_001', '平台满 300 减 30', 'platform', '', 'full_reduction', 300.00, 30.00, 0.0000, TRUE, '2026-01-01 00:00:00', '2026-12-31 23:59:59', 'active'),
		('promo_m_001_001', '小猪数码满 1000 减 80', 'merchant', 'm_001', 'full_reduction', 1000.00, 80.00, 0.0000, TRUE, '2026-01-01 00:00:00', '2026-12-31 23:59:59', 'active')`,
		`INSERT IGNORE INTO coupons (
			coupon_id, name, scope, merchant_id, type, threshold_amount, discount_amount, total_count, claimed_count, per_user_limit, start_at, end_at, status
		) VALUES
		('coupon_platform_001', '平台新人满 200 减 20', 'platform', '', 'fixed_amount', 200.00, 20.00, 10000, 0, 1, '2026-01-01 00:00:00', '2026-12-31 23:59:59', 'active'),
		('coupon_m_001_001', '小猪数码满 500 减 50', 'merchant', 'm_001', 'fixed_amount', 500.00, 50.00, 10000, 0, 1, '2026-01-01 00:00:00', '2026-12-31 23:59:59', 'active')`,
	}
	for _, stmt := range statements {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("ensure commerce v3 table: %w", err)
		}
	}
	return nil
}

func emptyJSON(value string) string {
	if strings.TrimSpace(value) == "" {
		return "[]"
	}
	return value
}

func normalizePage(page int, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 10
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}

func pageOffset(page int, pageSize int) int {
	return (page - 1) * pageSize
}

func emptyFallback(value string, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func paginateSlice[T any](items []T, page int, pageSize int) []T {
	page, pageSize = normalizePage(page, pageSize)
	start := pageOffset(page, pageSize)
	if start >= len(items) {
		return []T{}
	}
	end := start + pageSize
	if end > len(items) {
		end = len(items)
	}
	return items[start:end]
}

func (s *MySQLStore) countRows(ctx context.Context, table string) int {
	total := 0
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&total); err != nil {
		return 0
	}
	return total
}

func (s *MySQLStore) countRowsWhere(ctx context.Context, table string, where string, args ...any) int {
	total := 0
	query := "SELECT COUNT(*) FROM " + table
	if strings.TrimSpace(where) != "" {
		query += " WHERE " + where
	}
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&total); err != nil {
		return 0
	}
	return total
}

func parseAmount(input string) (float64, error) {
	var value float64
	_, err := fmt.Sscanf(input, "%f", &value)
	return value, err
}

func parseFloat(input string) float64 {
	value, _ := parseAmount(input)
	return value
}

func truncateRunes(input string, limit int) string {
	runes := []rune(strings.TrimSpace(input))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit])
}

func parseAPITime(input string, fallback time.Time) time.Time {
	input = strings.TrimSpace(input)
	if input == "" {
		return fallback
	}
	if value, err := time.Parse(time.RFC3339, input); err == nil {
		return value
	}
	if value, err := time.ParseInLocation("2006-01-02 15:04:05", input, time.Local); err == nil {
		return value
	}
	if value, err := time.ParseInLocation("2006-01-02", input, time.Local); err == nil {
		return value
	}
	return fallback
}

func uniqueTerms(input []string, limit int) []string {
	seen := make(map[string]bool)
	terms := make([]string, 0, limit)
	for _, term := range input {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || seen[term] {
			continue
		}
		seen[term] = true
		terms = append(terms, term)
		if len(terms) == limit {
			break
		}
	}
	return terms
}

func containsAny(text string, terms ...string) bool {
	for _, term := range terms {
		if strings.Contains(text, strings.ToLower(term)) {
			return true
		}
	}
	return false
}

func hitIDs(hits []rag.SearchHit) []string {
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		if strings.TrimSpace(hit.ID) != "" {
			ids = append(ids, hit.ID)
		}
	}
	return ids
}

func mergeProductCards(primary []domain.ProductCard, extra []domain.ProductCard) []domain.ProductCard {
	seen := make(map[string]bool, len(primary)+len(extra))
	out := make([]domain.ProductCard, 0, len(primary)+len(extra))
	for _, item := range append(primary, extra...) {
		if item.ProductID == "" || seen[item.ProductID] {
			continue
		}
		seen[item.ProductID] = true
		out = append(out, item)
	}
	return out
}

func mergeCandidates(primary []rag.Candidate, extra []rag.Candidate) []rag.Candidate {
	seen := make(map[string]bool, len(primary)+len(extra))
	out := make([]rag.Candidate, 0, len(primary)+len(extra))
	for _, item := range append(primary, extra...) {
		if item.ChunkID == "" || seen[item.ChunkID] {
			continue
		}
		seen[item.ChunkID] = true
		out = append(out, item)
	}
	return out
}

func citationsToCandidates(items []domain.Citation) []rag.Candidate {
	out := make([]rag.Candidate, 0, len(items))
	for _, item := range items {
		out = append(out, rag.Candidate{
			ChunkID: item.ChunkID,
			Title:   item.Title,
			Snippet: item.Snippet,
			Content: item.Content, ContentOrigin: item.ContentOrigin, DocumentID: item.DocumentID, ChunkIndex: item.ChunkIndex,
			Source: item.Source,
		})
	}
	return out
}

func decodeJSON(input string, output any) {
	if input == "" {
		return
	}
	_ = json.Unmarshal([]byte(input), output)
}

func (s *MySQLStore) columnExists(ctx context.Context, table string, column string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM information_schema.COLUMNS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND COLUMN_NAME = ?
	`, table, column).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("check column exists: %w", err)
	}
	return count > 0, nil
}

func (s *MySQLStore) indexExists(ctx context.Context, table string, index string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ? AND INDEX_NAME = ?
	`, table, index).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("check index exists: %w", err)
	}
	return count > 0, nil
}

func mustJSON(input any) string {
	payload, err := json.Marshal(input)
	if err != nil {
		return "null"
	}
	return string(payload)
}

// SQL NULL means preserve on update and default to [] on insert. JSON [] is
// deliberately distinct and must reach the database as an explicit clear.
func optionalProductArrayJSON[T any](input *[]T) any {
	if input == nil {
		return nil
	}
	return mustJSON(*input)
}

func nextID(prefix string) string {
	return fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
}

func newAuthToken() (string, error) {
	var bytes [32]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		return "", fmt.Errorf("generate auth token: %w", err)
	}
	return "tok_" + base64.RawURLEncoding.EncodeToString(bytes[:]), nil
}

func authTokenHash(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

func contentHash(content string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(content)))
	return hex.EncodeToString(sum[:])
}

func readMigrationFile() ([]byte, error) {
	paths := []string{
		filepath.Join("migrations", "001_mysql_schema.sql"),
		filepath.Join("backend", "migrations", "001_mysql_schema.sql"),
	}
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err == nil {
			return content, nil
		}
	}
	return nil, errors.New("migration file not found")
}

func splitSQLStatements(input string) []string {
	lines := make([]string, 0)
	for _, line := range strings.Split(input, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") || trimmed == "" {
			continue
		}
		lines = append(lines, line)
	}
	return strings.Split(strings.Join(lines, "\n"), ";")
}
