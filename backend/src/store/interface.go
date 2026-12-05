package store

import (
	"context"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

// Store is the complete backend data access contract. Optional capabilities
// are declared separately so existing Store implementations remain valid.
type Store interface {
	AccountStore
	SessionRunStore
	AgentPromptStore
	ProductCatalogReader
	ProductCatalogAdminStore
	CartOrderStore
	MarketingReviewStore
	KnowledgeStore
	FileStore
}

// AccountStore manages accounts, credentials and auth tokens.
type AccountStore interface {
	GetAccount(ctx context.Context, accountID string) (domain.Account, bool)
	GetAccountByUsername(ctx context.Context, username string) (domain.Account, string, bool)
	GetAccountByToken(ctx context.Context, token string) (domain.Account, bool)
	ListAccounts(ctx context.Context) []domain.Account
	ListAccountsPage(ctx context.Context, page int, pageSize int) ([]domain.Account, int)
	CreateAccount(ctx context.Context, input domain.AccountCreateInput) (domain.Account, error)
	UpdateAccountPasswordHash(ctx context.Context, accountID string, passwordHash string) bool
	UpdateAccountProfile(ctx context.Context, accountID string, displayName string, avatarURL string) (domain.Account, bool)
	UpdateAccountContact(ctx context.Context, accountID string, phone string, email string) (domain.Account, bool)
	UpdateAccountStatus(ctx context.Context, accountID string, status string) (domain.Account, bool)
	CreateAuthToken(ctx context.Context, accountID string) (string, error)
	DeleteAuthToken(ctx context.Context, token string) bool
	DeleteAuthTokensByAccount(ctx context.Context, accountID string) bool
	DeleteAccount(ctx context.Context, accountID string) bool
}

// SessionRunStore persists conversations, agent runs, output and traces.
type SessionRunStore interface {
	ListUserSessions(ctx context.Context, accountID string) []domain.ChatSession
	SearchUserSessions(ctx context.Context, accountID string, keyword string, page int, pageSize int) ([]domain.ChatSession, int)
	CreateSession(ctx context.Context, accountID string, title string) (domain.ChatSession, error)
	GetSession(ctx context.Context, accountID string, sessionID string) (domain.ChatSession, bool)
	GetSessionDetail(ctx context.Context, accountID string, sessionID string) (domain.ChatSessionDetail, bool)
	UpdateSessionSummary(ctx context.Context, accountID string, sessionID string, title string, summary string) (domain.ChatSession, bool)
	PinSession(ctx context.Context, accountID string, sessionID string, pinned bool) (domain.ChatSession, bool)
	DeleteSession(ctx context.Context, accountID string, sessionID string) bool
	CreateUserMessage(ctx context.Context, input domain.UserMessage) (domain.UserMessage, bool, error)
	CreateRun(ctx context.Context, accountID string, sessionID string, messageID string) (domain.AgentRun, bool, error)
	CreateTextRun(ctx context.Context, accountID, sessionID, messageID string) (domain.AgentRun, bool, error)
	CommitRunOutput(ctx context.Context, snapshot domain.AgentRun, events []domain.SSEEvent, terminal bool) error
	ReadRunOutput(ctx context.Context, accountID, runID string, after int64) (domain.RunOutput, error)
	CancelTextRun(ctx context.Context, accountID, runID string) (domain.AgentRun, error)
	MaintainRunOutput(ctx context.Context) error
	UpdateRunStatus(ctx context.Context, accountID string, runID string, status domain.RunStatus) (domain.AgentRun, bool)
	GetAgentRun(ctx context.Context, accountID, runID string) (domain.AgentRun, bool)
	UpdateRunDelivery(ctx context.Context, accountID, runID, delivery string) error
	FinalizeRun(ctx context.Context, accountID string, runID string, status domain.RunStatus, content, blocks, followups, segments string, generation domain.GenerationSummary) (domain.AgentRun, error)
	UpdateRunResult(ctx context.Context, accountID string, runID string, content string, blocksJSON string, followupsJSON string, segmentsJSON string) bool
	ListRecentConversationRecords(ctx context.Context, accountID string, sessionID string, since time.Time, limit int) []domain.ConversationRecord
	IsRunCanceled(ctx context.Context, runID string) bool
	RecordAgentTrace(ctx context.Context, input domain.AgentTraceInput) error
	ListAgentTrace(ctx context.Context, accountID string, runID string) []domain.AgentTraceEvent
	ListAgentTraceByRun(ctx context.Context, runID string) []domain.AgentTraceEvent
	ListRecentAgentRuns(ctx context.Context, limit int) []domain.AgentRun
	ListAgentRunsPage(ctx context.Context, page int, pageSize int) ([]domain.AgentRun, int)
}

// AgentPromptStore manages prompt versions and publication.
type AgentPromptStore interface {
	ListAgentPromptsPage(ctx context.Context, page int, pageSize int) ([]domain.AgentPrompt, int)
	SeedAgentPrompts(ctx context.Context, defaults []domain.AgentPromptInput) error
	GetActiveAgentPrompt(ctx context.Context, promptKey string) (domain.AgentPrompt, bool)
	SaveAgentPromptDraft(ctx context.Context, input domain.AgentPromptInput) (domain.AgentPrompt, error)
	PublishAgentPrompt(ctx context.Context, promptKey string, publishedBy string, publishTarget string) (domain.AgentPrompt, domain.AgentPromptPublishRecord, error)
	ListAgentPromptPublishRecords(ctx context.Context, promptKey string, limit int) []domain.AgentPromptPublishRecord
}

// ProductCatalogReader provides the base catalog, merchant and SKU reads.
type ProductCatalogReader interface {
	SearchProducts(ctx context.Context, query string) []domain.ProductCard
	SearchProductsLimit(ctx context.Context, query string, vectorLimit int) []domain.ProductCard
	ListCategories(ctx context.Context) []domain.Category
	ListMerchants(ctx context.Context) []domain.Merchant
	ListMerchantsPage(ctx context.Context, page int, pageSize int) ([]domain.Merchant, int)
	ListProducts(ctx context.Context, keyword string, categoryID string) []domain.ProductCard
	ListProductsPage(ctx context.Context, keyword string, categoryID string, page int, pageSize int) ([]domain.ProductCard, int)
	GetProduct(ctx context.Context, productID string) (domain.ProductDetail, bool)
	SearchProductsByImageVector(ctx context.Context, vector []float32, limit int) ([]domain.ProductCard, error)
	ListProductSKUs(ctx context.Context, productID string) []domain.ProductSKU
}

// ProductCatalogAdminStore manages catalog and merchant operations.
type ProductCatalogAdminStore interface {
	ListAllMerchantsPage(ctx context.Context, page int, pageSize int) ([]domain.Merchant, int)
	UpdateMerchantStatus(ctx context.Context, merchantID string, status string) (domain.Merchant, bool)
	ListAllProducts(ctx context.Context) []domain.ProductCard
	ListAllProductsPage(ctx context.Context, page int, pageSize int) ([]domain.ProductCard, int)
	CreateProduct(ctx context.Context, input domain.ProductUpsertInput) (domain.ProductDetail, error)
	UpdateProduct(ctx context.Context, productID string, input domain.ProductUpsertInput) (domain.ProductDetail, bool)
	UpdateProductStatus(ctx context.Context, merchantID string, productID string, status string) (domain.ProductDetail, bool)
	ListMerchantProducts(ctx context.Context, merchantID, keyword string) ([]domain.ProductDetail, error)
	UpdateMerchantProduct(ctx context.Context, productID string, input domain.ProductUpsertInput) (domain.ProductDetail, error)
}

// CartOrderStore owns carts, orders, payment and tool operations.
type CartOrderStore interface {
	PlanCartUpdates(ctx context.Context, accountID, runID, cartItemID, mode string) (domain.ToolActionPlan, error)
	PrepareActionOperation(ctx context.Context, accountID, runID, actionRef string, request domain.ToolWriteRequest) (domain.ToolOperation, error)
	PrepareToolOperation(ctx context.Context, accountID, runID, operationID string, request domain.ToolWriteRequest) (domain.ToolOperation, error)
	ExecuteToolOperation(ctx context.Context, operation domain.ToolOperation) (domain.ToolOperationResult, error)
	GetCart(ctx context.Context, accountID string) domain.Cart
	AddCartItem(ctx context.Context, accountID string, productID string, skuID string, quantity int) (domain.Cart, bool)
	UpdateCartItem(ctx context.Context, accountID string, cartItemID string, quantity *int, selected *bool) (domain.Cart, bool)
	DeleteCartItem(ctx context.Context, accountID string, cartItemID string) (domain.Cart, bool)
	PreviewCartDiscount(ctx context.Context, accountID string) domain.DiscountPreview
	CreateOrderFromCart(ctx context.Context, accountID string) ([]domain.Order, bool)
	GetOrder(ctx context.Context, accountID string, orderID string) (domain.Order, bool)
	PayOrder(ctx context.Context, accountID string, orderID string, method string) (domain.Order, domain.Payment, bool)
	CancelOrder(ctx context.Context, accountID string, orderID string, reason string) (domain.Order, bool)
	ConfirmReceipt(ctx context.Context, accountID string, orderID string) (domain.Order, bool)
	ExpirePendingOrders(ctx context.Context) int
	ListUserOrders(ctx context.Context, accountID string) []domain.Order
	ListUserOrdersPage(ctx context.Context, accountID string, page int, pageSize int) ([]domain.Order, int)
	ListMerchantOrders(ctx context.Context, merchantID string) []domain.Order
	ListMerchantOrdersPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.Order, int)
	ListAllOrders(ctx context.Context) []domain.Order
	ListAllOrdersPage(ctx context.Context, page int, pageSize int) ([]domain.Order, int)
	UpdateOrderStatus(ctx context.Context, merchantID string, orderID string, status string) (domain.Order, bool)
}

// MarketingReviewStore manages promotions, coupons and product reviews.
type MarketingReviewStore interface {
	ListPromotions(ctx context.Context, merchantID string) []domain.PromotionRule
	ListPromotionsPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.PromotionRule, int)
	CreatePromotion(ctx context.Context, input domain.PromotionRuleInput) (domain.PromotionRule, error)
	UpdatePromotionStatus(ctx context.Context, promotionID string, merchantID string, status string) (domain.PromotionRule, bool)
	ListCoupons(ctx context.Context, accountID string) []domain.Coupon
	ListCouponsPage(ctx context.Context, accountID string, page int, pageSize int) ([]domain.Coupon, int)
	ListUserCoupons(ctx context.Context, accountID string) []domain.UserCoupon
	ListUserCouponsPage(ctx context.Context, accountID string, page int, pageSize int) ([]domain.UserCoupon, int)
	ClaimCoupon(ctx context.Context, accountID string, couponID string) (domain.UserCoupon, bool)
	ListProductReviews(ctx context.Context, productID string) []domain.ProductReview
	ListProductReviewsPage(ctx context.Context, productID string, page int, pageSize int) ([]domain.ProductReview, int)
	CreateProductReview(ctx context.Context, accountID string, orderID string, orderItemID string, input domain.ProductReviewInput) (domain.ProductReview, bool)
	ListMerchantReviews(ctx context.Context, merchantID string) []domain.ProductReview
	ListMerchantReviewsPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.ProductReview, int)
	ReplyReview(ctx context.Context, merchantID string, reviewID string, reply string) (domain.ProductReview, bool)
	ListAllReviews(ctx context.Context) []domain.ProductReview
	ListAllReviewsPage(ctx context.Context, page int, pageSize int) ([]domain.ProductReview, int)
	UpdateReviewStatus(ctx context.Context, reviewID string, status string) (domain.ProductReview, bool)
}

// KnowledgeStore provides retrieval and knowledge document management.
type KnowledgeStore interface {
	VectorIndexStatus(ctx context.Context) domain.VectorIndexStatus
	SearchKnowledge(ctx context.Context, query string) (domain.RetrievalResult, error)
	SearchKnowledgeByPlan(ctx context.Context, plan rag.RetrievalPlan) (domain.RetrievalResult, error)
	ListMerchantDocuments(ctx context.Context, merchantID string) []domain.KnowledgeDocument
	ListMerchantDocumentsPage(ctx context.Context, merchantID string, page int, pageSize int) ([]domain.KnowledgeDocument, int)
	ListAllDocuments(ctx context.Context) []domain.KnowledgeDocument
	ListAllDocumentsPage(ctx context.Context, page int, pageSize int) ([]domain.KnowledgeDocument, int)
	MerchantDocuments(ctx context.Context, merchantID, productID string) ([]domain.KnowledgeDocument, error)
	MerchantDocument(ctx context.Context, merchantID, documentID string) (domain.KnowledgeDocument, error)
	BindDocument(ctx context.Context, merchantID, documentID, productID string, expected *string) (domain.KnowledgeDocument, error)
	CreateMerchantDocument(ctx context.Context, input domain.KnowledgeDocumentInput) (domain.KnowledgeDocument, error)
}

// FileStore stores and retrieves file metadata.
type FileStore interface {
	CreateStoredFile(ctx context.Context, input domain.StoredFileInput) (domain.StoredFile, error)
	GetStoredFile(ctx context.Context, fileID string) (domain.StoredFile, bool)
}

var _ Store = (*MySQLStore)(nil)
