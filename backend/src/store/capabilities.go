package store

import (
	"context"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// ProductSearchCheckedReader distinguishes backend failures from empty recall.
type ProductSearchCheckedReader interface {
	SearchProductsChecked(ctx context.Context, query string, vectorLimit int) ([]domain.ProductCard, error)
}

type ProductCategoryTreeReader interface {
	ProductCategoryTreeForRelevance(ctx context.Context) []domain.Category
}

// ProductInventoryReader checks stock in the current price and recall scope.
type ProductInventoryReader interface {
	ProductSearchInventory(ctx context.Context, targets []string, minCents, maxCents *int64, recalled []string) (domain.ProductPresenceReport, error)
}

// ProductPresenceReader provides the stock lookup supported by legacy stores.
type ProductPresenceReader interface {
	LookupProductPresence(ctx context.Context, targets []string) (domain.ProductPresenceReport, error)
}

type ProductBrandLabelReader interface {
	ProductBrandLabels(ctx context.Context, values []string) ([]string, error)
}

type ProductRerankDetailReader interface {
	ProductDetailsForRerank(ctx context.Context, productIDs []string) ([]domain.ProductDetail, error)
}

type ProductUserSourceReader interface {
	ProductUserSources(ctx context.Context, accountID, runID string, since time.Time, limit int) (domain.ProductUserSources, error)
}

type CartCatalogReader interface {
	LookupCartProducts(ctx context.Context, anchor string) ([]domain.ProductCard, bool, error)
}

type CartProductReader interface {
	GetCartProduct(ctx context.Context, productID string) (domain.ProductDetail, []domain.ProductSKU, bool, error)
}

type RunExecutionGuard interface {
	CheckRunExecution(ctx context.Context, accountID, runID string) error
}

type RunExecutionDeadlineReader interface {
	RunExecutionDeadline(ctx context.Context, accountID, runID string) (time.Time, error)
}

// StructuredMemoryStore supports source-backed memory reads and leased updates.
type StructuredMemoryStore interface {
	AcquireStructuredMemory(ctx context.Context, accountID, sessionID, token string) (int64, error)
	ReleaseStructuredMemory(ctx context.Context, accountID, sessionID, token string)
	NextStructuredMemorySource(ctx context.Context, accountID, sessionID string, since time.Time, turns int) (domain.StructuredMemorySource, bool, error)
	ListStructuredMemories(ctx context.Context, accountID, sessionID string, after int64, limit int) ([]domain.StructuredMemory, error)
	StructuredMemoryUpdateContext(ctx context.Context, accountID, sessionID, text string) ([]domain.StructuredMemory, error)
	StructuredMemoryVersion(ctx context.Context, accountID, sessionID string) (int64, error)
	StructuredMemorySource(ctx context.Context, accountID, sessionID, runID string) (domain.ConversationRecord, error)
	SaveStructuredMemory(ctx context.Context, accountID, sessionID, token string, expected int64, memory domain.StructuredMemory) error
}

var (
	_ ProductSearchCheckedReader = (*MySQLStore)(nil)
	_ ProductCategoryTreeReader  = (*MySQLStore)(nil)
	_ ProductInventoryReader     = (*MySQLStore)(nil)
	_ ProductPresenceReader      = (*MySQLStore)(nil)
	_ ProductBrandLabelReader    = (*MySQLStore)(nil)
	_ ProductRerankDetailReader  = (*MySQLStore)(nil)
	_ ProductUserSourceReader    = (*MySQLStore)(nil)
	_ CartCatalogReader          = (*MySQLStore)(nil)
	_ CartProductReader          = (*MySQLStore)(nil)
	_ RunExecutionGuard          = (*MySQLStore)(nil)
	_ RunExecutionDeadlineReader = (*MySQLStore)(nil)
	_ StructuredMemoryStore      = (*MySQLStore)(nil)
)
