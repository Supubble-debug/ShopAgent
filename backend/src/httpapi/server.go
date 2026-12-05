package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/agent"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

type Server struct {
	store               store.Store
	configs             configcenter.Center
	runtime             *agent.Runtime
	logger              *slog.Logger
	outputNotifications runOutputNotifications
}

// NewServer 只装配依赖，不做网络监听，方便测试和命令行入口复用。
func NewServer(store store.Store, configs configcenter.Center, runtime *agent.Runtime, logger *slog.Logger) *Server {
	return &Server{store: store, configs: configs, runtime: runtime, logger: logger}
}

// Routes 集中声明所有 API 路由，并在最后套上跨域、鉴权、限流、日志和请求体限制中间件。
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/v1/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/v1/auth/me", s.handleMe)
	mux.HandleFunc("GET /api/v1/account/profile", s.handleAccountProfile)
	mux.HandleFunc("PATCH /api/v1/account/profile", s.handleAccountProfile)
	mux.HandleFunc("PATCH /api/v1/account/contact", s.handleAccountContact)
	mux.HandleFunc("DELETE /api/v1/account", s.handleDeleteAccount)
	mux.HandleFunc("POST /api/v1/uploads/avatar", s.handleUploadAvatar)
	mux.Handle("GET /api/v1/uploads/avatar/", http.StripPrefix("/api/v1/uploads/avatar/", http.FileServer(http.Dir(avatarUploadRoot()))))
	mux.Handle("GET /api/v1/assets/ecommerce_agent_dataset/", http.StripPrefix("/api/v1/assets/ecommerce_agent_dataset/", http.FileServer(http.Dir(datasetAssetRoot()))))
	mux.HandleFunc("GET /api/v1/categories/tree", s.handleListCategories)
	mux.HandleFunc("GET /api/v1/merchants", s.handleListMerchants)
	mux.HandleFunc("GET /api/v1/products", s.handleListProducts)
	mux.HandleFunc("GET /api/v1/products/", s.handleProductAction)
	mux.HandleFunc("GET /api/v1/promotions", s.handleListPromotions)
	mux.HandleFunc("GET /api/v1/coupons/available", s.handleListCoupons)
	mux.HandleFunc("GET /api/v1/coupons/mine", s.handleListUserCoupons)
	mux.HandleFunc("POST /api/v1/coupons/", s.handleCouponAction)
	mux.HandleFunc("POST /api/v1/files", s.handleUploadFile)
	mux.HandleFunc("GET /api/v1/files/", s.handleGetFile)
	mux.HandleFunc("POST /api/v1/search/image", s.handleSearchImage)
	mux.HandleFunc("GET /api/v1/merchant/products", s.handleMerchantProducts)
	mux.HandleFunc("GET /api/v1/merchant/products/{productID}/documents", s.handleProductDocuments)
	mux.HandleFunc("GET /api/v1/merchant/documents/{documentID}", s.handleMerchantDocument)
	mux.HandleFunc("PATCH /api/v1/merchant/documents/{documentID}/product", s.handleBindDocument)
	mux.HandleFunc("GET /api/v1/admin/documents/{documentID}", s.handleAdminDocument)
	mux.HandleFunc("GET /api/v1/merchant/documents", s.handleListMerchantDocuments)
	mux.HandleFunc("POST /api/v1/merchant/documents", s.handleCreateMerchantDocument)
	mux.HandleFunc("POST /api/v1/merchant/unstructured-ingestions", s.handleCreateMerchantUnstructuredIngestion)
	mux.HandleFunc("GET /api/v1/merchant/orders", s.handleListMerchantOrders)
	mux.HandleFunc("PATCH /api/v1/merchant/orders/", s.handleUpdateMerchantOrder)
	mux.HandleFunc("GET /api/v1/merchant/promotions", s.handleListMerchantPromotions)
	mux.HandleFunc("POST /api/v1/merchant/promotions", s.handleCreateMerchantPromotion)
	mux.HandleFunc("PATCH /api/v1/merchant/promotions/", s.handleUpdateMerchantPromotion)
	mux.HandleFunc("GET /api/v1/merchant/reviews", s.handleListMerchantReviews)
	mux.HandleFunc("POST /api/v1/merchant/reviews/", s.handleMerchantReviewAction)
	mux.HandleFunc("POST /api/v1/merchant/products", s.handleCreateMerchantProduct)
	mux.HandleFunc("PATCH /api/v1/merchant/products/", s.handleUpdateMerchantProduct)
	mux.HandleFunc("DELETE /api/v1/merchant/products/", s.handleDeleteMerchantProduct)
	mux.HandleFunc("GET /api/v1/admin/accounts", s.handleListAdminAccounts)
	mux.HandleFunc("PATCH /api/v1/admin/accounts/", s.handleUpdateAdminAccount)
	mux.HandleFunc("GET /api/v1/admin/configs", s.handleListAdminConfigs)
	mux.HandleFunc("PATCH /api/v1/admin/configs/", s.handleUpdateAdminConfig)
	mux.HandleFunc("GET /api/v1/admin/prompts", s.handleListAdminPrompts)
	mux.HandleFunc("PATCH /api/v1/admin/prompts/", s.handleAdminPromptAction)
	mux.HandleFunc("POST /api/v1/admin/prompts/", s.handleAdminPromptAction)
	mux.HandleFunc("GET /api/v1/admin/vector/status", s.handleAdminVectorStatus)
	mux.HandleFunc("GET /api/v1/admin/evals", s.handleAdminEvalDashboard)
	mux.HandleFunc("GET /api/v1/admin/evals/reports/", s.handleAdminEvalReportDetail)
	mux.HandleFunc("GET /api/v1/admin/agent/runs", s.handleListAdminAgentRuns)
	mux.HandleFunc("GET /api/v1/admin/agent/runs/", s.handleAdminAgentRunTrace)
	mux.HandleFunc("GET /api/v1/admin/documents", s.handleListAdminDocuments)
	mux.HandleFunc("POST /api/v1/admin/unstructured-ingestions", s.handleCreateAdminUnstructuredIngestion)
	mux.HandleFunc("GET /api/v1/admin/orders", s.handleListAdminOrders)
	mux.HandleFunc("PATCH /api/v1/admin/orders/", s.handleUpdateAdminOrder)
	mux.HandleFunc("GET /api/v1/admin/promotions", s.handleListAdminPromotions)
	mux.HandleFunc("POST /api/v1/admin/promotions", s.handleCreateAdminPromotion)
	mux.HandleFunc("PATCH /api/v1/admin/promotions/", s.handleUpdateAdminPromotion)
	mux.HandleFunc("GET /api/v1/admin/reviews", s.handleListAdminReviews)
	mux.HandleFunc("PATCH /api/v1/admin/reviews/", s.handleUpdateAdminReview)
	mux.HandleFunc("GET /api/v1/admin/merchants", s.handleListAdminMerchants)
	mux.HandleFunc("GET /api/v1/admin/products", s.handleListAdminProducts)
	mux.HandleFunc("PATCH /api/v1/admin/products/", s.handleUpdateAdminProduct)
	mux.HandleFunc("PATCH /api/v1/admin/merchants/", s.handleUpdateAdminMerchant)
	mux.HandleFunc("POST /api/v1/eval/intent", s.handleEvalIntent)
	mux.HandleFunc("POST /api/v1/eval/rag", s.handleEvalRAGRecall)
	mux.HandleFunc("POST /api/v1/eval/products", s.handleEvalProductSearch)
	mux.HandleFunc("POST /api/v1/eval/image-search", s.handleEvalImageSearch)
	mux.HandleFunc("GET /api/v1/cart", s.handleGetCart)
	mux.HandleFunc("GET /api/v1/cart/discount-preview", s.handleCartDiscountPreview)
	mux.HandleFunc("POST /api/v1/cart/items", s.handleAddCartItem)
	mux.HandleFunc("PATCH /api/v1/cart/items/", s.handleCartItemAction)
	mux.HandleFunc("DELETE /api/v1/cart/items/", s.handleCartItemAction)
	mux.HandleFunc("GET /api/v1/orders", s.handleListUserOrders)
	mux.HandleFunc("POST /api/v1/orders:checkout", s.handleCheckout)
	mux.HandleFunc("GET /api/v1/orders/", s.handleUserOrderAction)
	mux.HandleFunc("POST /api/v1/orders/", s.handleUserOrderAction)
	mux.HandleFunc("GET /api/v1/speech/realtime", s.handleSpeechRealtime)
	mux.HandleFunc("GET /api/v1/speech/tts/config", s.handleSpeechTTSConfig)
	mux.HandleFunc("POST /api/v1/speech/tts", s.handleSpeechTTS)
	mux.HandleFunc("POST /api/v1/agent/guide-suggestions", s.handleGuideSuggestions)
	mux.HandleFunc("GET /api/v1/agent/sessions", s.handleListAgentSessions)
	mux.HandleFunc("GET /api/v1/agent/sessions/search", s.handleSearchAgentSessions)
	mux.HandleFunc("POST /api/v1/agent/sessions", s.handleCreateAgentSession)
	mux.HandleFunc("GET /api/v1/agent/sessions/", s.handleAgentSessionAction)
	mux.HandleFunc("PATCH /api/v1/agent/sessions/", s.handleAgentSessionAction)
	mux.HandleFunc("POST /api/v1/agent/sessions/", s.handleAgentSessionAction)
	mux.HandleFunc("DELETE /api/v1/agent/sessions/", s.handleAgentSessionAction)
	mux.HandleFunc("GET /api/v1/agent/runs/", s.handleAgentRunTrace)
	mux.HandleFunc("POST /api/v1/agent/runs/", s.handleAgentRunAction)
	return s.withCORS(s.withRequestContext(s.withAccessLog(s.withBodyLimit(s.withAuth(s.withRateLimit(mux))))))
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowedOrigin := s.allowedCORSOrigin(r.Context(), origin)
		if allowedOrigin != "" {
			w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
			w.Header().Set("Vary", "Origin")
		}
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Accept, Authorization")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) allowedCORSOrigin(ctx context.Context, origin string) string {
	allowed := strings.TrimSpace(s.configs.GetMap(ctx)["http.cors.allowed_origins"])
	if allowed == "" {
		allowed = "*"
	}
	if allowed == "*" {
		return "*"
	}
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return ""
	}
	for _, item := range strings.Split(allowed, ",") {
		if strings.TrimSpace(item) == origin {
			return origin
		}
	}
	return ""
}

func (s *Server) accountFromRequest(r *http.Request) (domain.Account, bool) {
	if account, ok := accountFromContext(r.Context()); ok {
		return account, true
	}
	token := bearerToken(r)
	if token == "" {
		return domain.Account{}, false
	}
	return s.store.GetAccountByToken(r.Context(), token)
}

func bearerToken(r *http.Request) string {
	header := r.Header.Get("Authorization")
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if token == "" || token == header {
		return ""
	}
	return token
}

func (s *Server) requireUser(w http.ResponseWriter, r *http.Request) (domain.Account, bool) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return domain.Account{}, false
	}
	if account.Role != domain.AccountRoleUser {
		writeError(w, http.StatusForbidden, "forbidden", "当前账号不是用户端账号")
		return domain.Account{}, false
	}
	return account, true
}

func (s *Server) requireMerchant(w http.ResponseWriter, r *http.Request) (domain.Account, bool) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return domain.Account{}, false
	}
	if account.Role != domain.AccountRoleMerchant || account.MerchantID == "" {
		writeError(w, http.StatusForbidden, "forbidden", "当前账号不是商家")
		return domain.Account{}, false
	}
	return account, true
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) (domain.Account, bool) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return domain.Account{}, false
	}
	if account.Role != domain.AccountRoleAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "当前账号不是管理员")
		return domain.Account{}, false
	}
	return account, true
}

type errText string

func (e errText) Error() string {
	return string(e)
}

func allowedOrderStatus(status string) bool {
	switch status {
	case "pending_ship", "shipped", "completed", "canceled", "refund_requested", "refunded":
		return true
	default:
		return false
	}
}

func allowedEnabledStatus(status string) bool {
	return status == domain.ProductStatusActive || status == domain.ProductStatusInactive
}

func allowedAccountStatus(status string) bool {
	switch status {
	case domain.AccountStatusActive, domain.AccountStatusInactive, domain.AccountStatusRisk:
		return true
	default:
		return false
	}
}

func allowedProductStatus(status string) bool {
	switch status {
	case domain.ProductStatusActive, domain.ProductStatusInactive, domain.ProductStatusDeleted, domain.ProductStatusRisk:
		return true
	default:
		return false
	}
}

func allowedMerchantStatus(status string) bool {
	switch status {
	case domain.MerchantStatusActive, domain.MerchantStatusInactive, domain.MerchantStatusRisk:
		return true
	default:
		return false
	}
}

func readPositiveIntQuery(r *http.Request, key string, fallback int, min int, max int) int {
	value := strings.TrimSpace(r.URL.Query().Get(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	if parsed < min {
		return min
	}
	if parsed > max {
		return max
	}
	return parsed
}

func readPagination(r *http.Request) (int, int) {
	page := readPositiveIntQuery(r, "page", 1, 1, 100000)
	pageSize := readPositiveIntQuery(r, "page_size", 10, 1, 100)
	return page, pageSize
}

func pagedPayload[T any](items []T, page int, pageSize int, total int) map[string]any {
	return map[string]any{
		"items":     items,
		"page":      page,
		"page_size": pageSize,
		"total":     total,
	}
}

func paginateList[T any](items []T, page int, pageSize int) ([]T, int) {
	total := len(items)
	start := (page - 1) * pageSize
	if start >= total {
		return []T{}, total
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return items[start:end], total
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code string, message string) {
	requestID := w.Header().Get("X-Request-ID")
	writeJSON(w, status, map[string]string{"code": code, "message": message, "request_id": requestID})
}

func writeMessageIdentityError(w http.ResponseWriter, e *domain.MessageIdentityError) {
	status := http.StatusBadRequest
	if e.Code == "client_message_conflict" {
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]any{"code": e.Code, "message": e.Reason, "error": map[string]string{"code": e.Code, "field": "client_message_id", "reason": e.Reason}})
}
