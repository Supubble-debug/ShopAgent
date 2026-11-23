package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/imagevector"
	"github.com/LYP-leo/xzxg-shop/backend/src/memorytext"
	"github.com/LYP-leo/xzxg-shop/backend/src/objectstore"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

const (
	toolSearchProducts  = "search_products"
	toolSearchImage     = "search_image_products"
	toolSearchKnowledge = "search_knowledge"
	toolGetCart         = "get_cart"
	toolAddCartItem     = "add_cart_item"
	toolUpdateCartItem  = "update_cart_item"
	toolDeleteCartItem  = "delete_cart_item"
	toolCheckout        = "checkout"
	toolListOrders      = "list_orders"
	toolGetOrder        = "get_order"
	toolPayOrder        = "pay_order"
	toolCancelOrder     = "cancel_order"
	toolConfirmReceipt  = "confirm_receipt"
	toolPreviewDiscount = "preview_discount"
	toolListCoupons     = "list_coupons"
	toolListUserCoupons = "list_user_coupons"
	toolClaimCoupon     = "claim_coupon"
	toolListPromotions  = "list_promotions"
	toolListReviews     = "list_product_reviews"
	toolCreateReview    = "create_product_review"
)

const (
	relevanceOK      = "ok"
	relevanceWeak    = "weak"
	relevanceNoMatch = "no_match"
)

const toolPlanCartUpdates = "plan_cart_updates"

type reactAction struct {
	ActionRef string          `json:"action_ref,omitempty"`
	Type      string          `json:"type"`
	Tool      string          `json:"tool,omitempty"`
	Skill     string          `json:"skill,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Text      string          `json:"text,omitempty"`
	Blocks    []reactBlock    `json:"blocks,omitempty"`
}

type reactBlock struct {
	Type       string   `json:"type"`
	ProductIDs []string `json:"product_ids,omitempty"`
	ChunkIDs   []string `json:"chunk_ids,omitempty"`
}

type toolObservation struct {
	Tool                string                 `json:"tool"`
	OK                  bool                   `json:"ok"`
	Message             string                 `json:"message,omitempty"`
	Error               *toolArgumentError     `json:"error,omitempty"`
	Operation           *toolOperationMetadata `json:"operation,omitempty"`
	Result              map[string]any         `json:"result,omitempty"`
	ProductIDs          []string               `json:"product_ids,omitempty"`
	CandidateProductIDs []string               `json:"candidate_product_ids,omitempty"`
	DroppedProductIDs   []string               `json:"dropped_product_ids,omitempty"`
	ChunkIDs            []string               `json:"chunk_ids,omitempty"`
	RelevanceStatus     string                 `json:"relevance_status,omitempty"`
	RelevanceReason     string                 `json:"relevance_reason,omitempty"`
	Blocks              []domain.AgentBlock    `json:"blocks,omitempty"`
	Cart                *domain.Cart           `json:"-"`
	Orders              []domain.Order         `json:"-"`
	recommendations     []domain.ProductCard
	excludedProducts    []excludedProduct
	DurationMS          int64 `json:"duration_ms"`
}

type toolExecutionContext struct {
	// Server-only retry metadata; never populated from model/business arguments.
	OperationID          string
	ActionRef            string
	ExpectedAddQuantity  *int
	TrustedDocumentTitle string
	KnowledgeBudget      *rag.EvidenceBudget
	AllowedAddProductIDs map[string]bool
	Attachments          []domain.Attachment
}

type imageToolSource struct {
	FileID    string
	ObjectKey string
	ImageURL  string
}

var productIDPattern = regexp.MustCompile(`\bp_[A-Za-z0-9_]+\b`)

type productSearchArguments struct {
	Brands     []string `json:"brands,omitempty"`
	Terms      []string `json:"terms,omitempty"`
	Categories []string `json:"categories,omitempty"`
}

type productSearchStructuredArguments struct {
	Constraints productSearchArguments `json:"constraints,omitempty"`
	Negative    productSearchArguments `json:"negative,omitempty"`
}

type ProductSearchEvalRequest struct {
	Query              string                 `json:"query"`
	Limit              int                    `json:"limit,omitempty"`
	Constraints        productSearchArguments `json:"constraints,omitempty"`
	Negative           productSearchArguments `json:"negative,omitempty"`
	RerankModelEnabled *bool                  `json:"rerank_model_enabled,omitempty"`
	LLMFilterEnabled   *bool                  `json:"llm_filter_enabled,omitempty"`
}

type ProductSearchEvalResult struct {
	OK                  bool               `json:"ok"`
	Error               *toolArgumentError `json:"error,omitempty"`
	Message             string             `json:"message,omitempty"`
	Query               string             `json:"query"`
	ProductIDs          []string           `json:"product_ids"`
	CandidateProductIDs []string           `json:"candidate_product_ids"`
	DroppedProductIDs   []string           `json:"dropped_product_ids"`
	RelevanceStatus     string             `json:"relevance_status"`
	RelevanceReason     string             `json:"relevance_reason"`
	DurationMS          int64              `json:"duration_ms"`
	Items               []any              `json:"items"`
	Rerank              any                `json:"rerank,omitempty"`
}

func (r *Runtime) EvaluateProductSearch(ctx context.Context, run domain.AgentRun, request ProductSearchEvalRequest) ProductSearchEvalResult {
	payload, err := json.Marshal(request)
	if err != nil {
		return ProductSearchEvalResult{Error: &toolArgumentError{Code: "invalid_json", Field: "$", Reason: "内部评测参数无法编码"}}
	}
	return r.EvaluateProductSearchArguments(ctx, run, payload)
}

// Raw callers retain presence/type information; an explicit 0 cannot disappear
// via the typed internal request's omitempty default.
func (r *Runtime) EvaluateProductSearchArguments(ctx context.Context, run domain.AgentRun, raw json.RawMessage) ProductSearchEvalResult {
	startedAt := time.Now()
	args, argumentErr := decodeReadToolArguments(toolSearchProducts, raw)
	var observation toolObservation
	if argumentErr != nil {
		observation = argumentFailure(toolSearchProducts, argumentErr)
	} else {
		observation = r.toolSearchProducts(ctx, run, raw)
	}
	items := []any{}
	if rawItems, ok := observation.Result["items"].([]map[string]any); ok {
		for _, item := range rawItems {
			items = append(items, item)
		}
	}
	rerank := observation.Result["rerank"]
	duration := observation.DurationMS
	if duration <= 0 {
		duration = time.Since(startedAt).Milliseconds()
	}
	return ProductSearchEvalResult{
		OK: observation.OK, Error: observation.Error, Message: observation.Message,
		Query:               args.Query,
		ProductIDs:          observation.ProductIDs,
		CandidateProductIDs: observation.CandidateProductIDs,
		DroppedProductIDs:   observation.DroppedProductIDs,
		RelevanceStatus:     observation.RelevanceStatus,
		RelevanceReason:     observation.RelevanceReason,
		DurationMS:          duration,
		Items:               items,
		Rerank:              rerank,
	}
}

func productIDSetFromText(text string) map[string]bool {
	ids := make(map[string]bool)
	for _, id := range productIDPattern.FindAllString(text, -1) {
		ids[id] = true
	}
	return ids
}

func productIDsFromText(text string) []string {
	seen := make(map[string]bool)
	ids := make([]string, 0)
	for _, id := range productIDPattern.FindAllString(text, -1) {
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

func addProductIDsToSet(set map[string]bool, ids ...string) {
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" {
			set[id] = true
		}
	}
}

func (r *Runtime) executeTool(ctx context.Context, run domain.AgentRun, call reactAction, execCtx toolExecutionContext) toolObservation {
	ctx = context.WithValue(ctx, toolOperationContextKey{}, toolOperationScope{AccountID: run.AccountID, RunID: run.RunID, OperationID: execCtx.OperationID, ActionRef: call.ActionRef, ExpectedAddQuantity: execCtx.ExpectedAddQuantity})
	if execCtx.ActionRef != "" {
		scope := ctx.Value(toolOperationContextKey{}).(toolOperationScope)
		scope.ActionRef = execCtx.ActionRef
		ctx = context.WithValue(ctx, toolOperationContextKey{}, scope)
	}
	startedAt := time.Now()
	tool := strings.TrimSpace(call.Tool)
	observation := toolObservation{Tool: tool, OK: false}
	defer func() {
		observation.DurationMS = time.Since(startedAt).Milliseconds()
	}()

	if tool == "" {
		observation.Message = "工具名称为空"
		return observation
	}
	if r.store.IsRunCanceled(ctx, run.RunID) {
		observation.Message = "运行已取消"
		return observation
	}

	switch tool {
	case toolPlanCartUpdates:
		observation = r.toolPlanCartUpdates(ctx, run.AccountID, call.Arguments)
	case toolSearchProducts:
		observation = r.toolSearchProducts(ctx, run, call.Arguments)
	case toolSearchImage:
		observation = r.toolSearchImageProducts(ctx, run, call.Arguments, execCtx.Attachments)
	case toolSearchKnowledge:
		raw := call.Arguments
		if execCtx.TrustedDocumentTitle != "" {
			var err *toolArgumentError
			raw, err = documentScopedArguments(raw, execCtx.TrustedDocumentTitle)
			if err != nil {
				observation = argumentFailure(toolSearchKnowledge, err)
				break
			}
		}
		observation = r.toolSearchKnowledgeWithBudget(ctx, raw, execCtx.KnowledgeBudget)
	case toolGetCart:
		observation = r.toolGetCart(ctx, run.AccountID, call.Arguments)
	case toolAddCartItem:
		observation = r.toolAddCartItem(ctx, run.AccountID, call.Arguments, execCtx.AllowedAddProductIDs)
	case toolUpdateCartItem:
		observation = r.toolUpdateCartItem(ctx, run.AccountID, call.Arguments)
	case toolDeleteCartItem:
		observation = r.toolDeleteCartItem(ctx, run.AccountID, call.Arguments)
	case toolCheckout:
		observation = r.toolCheckout(ctx, run.AccountID, call.Arguments)
	case toolListOrders:
		observation = r.toolListOrders(ctx, run.AccountID, call.Arguments)
	case toolGetOrder:
		observation = r.toolGetOrder(ctx, run.AccountID, call.Arguments)
	case toolPayOrder:
		observation = r.toolPayOrder(ctx, run.AccountID, call.Arguments)
	case toolCancelOrder:
		observation = r.toolCancelOrder(ctx, run.AccountID, call.Arguments)
	case toolConfirmReceipt:
		observation = r.toolConfirmReceipt(ctx, run.AccountID, call.Arguments)
	case toolPreviewDiscount:
		observation = r.toolPreviewDiscount(ctx, run.AccountID, call.Arguments)
	case toolListCoupons:
		observation = r.toolListCoupons(ctx, run.AccountID, call.Arguments)
	case toolListUserCoupons:
		observation = r.toolListUserCoupons(ctx, run.AccountID, call.Arguments)
	case toolClaimCoupon:
		observation = r.toolClaimCoupon(ctx, run.AccountID, call.Arguments)
	case toolListPromotions:
		observation = r.toolListPromotions(ctx, call.Arguments)
	case toolListReviews:
		observation = r.toolListProductReviews(ctx, call.Arguments)
	case toolCreateReview:
		observation = r.toolCreateProductReview(ctx, run.AccountID, call.Arguments)
	default:
		observation.Message = "未知工具：" + tool
	}
	observation.Tool = tool
	observation.DurationMS = time.Since(startedAt).Milliseconds()
	return observation
}

func (r *Runtime) toolSearchImageProducts(ctx context.Context, run domain.AgentRun, raw json.RawMessage, attachments []domain.Attachment) toolObservation {
	args, argumentErr := decodeReadToolArguments(toolSearchImage, raw)
	if argumentErr != nil {
		return argumentFailure(toolSearchImage, argumentErr)
	}
	sources := []imageToolSource{}
	for _, attachment := range attachments {
		if attachment.Type != "image" {
			continue
		}
		fileID := strings.TrimSpace(attachment.FileID)
		if fileID == "" {
			fileID = strings.TrimSpace(attachment.AttachmentID)
		}
		sources = append(sources, imageToolSource{FileID: fileID, ObjectKey: strings.TrimSpace(attachment.ObjectKey), ImageURL: strings.TrimSpace(attachment.URL)})
	}
	args, argumentErr = resolveReadImageSource(args, sources)
	if argumentErr != nil {
		return argumentFailure(toolSearchImage, argumentErr)
	}
	limit := args.Limit

	embeddingStartedAt := time.Now()
	vector, err := r.imageVectorFromToolArgs(ctx, args.FileID, args.ObjectKey, args.ImageURL)
	embeddingMS := time.Since(embeddingStartedAt).Milliseconds()
	if err != nil {
		return toolObservation{
			Tool:            toolSearchImage,
			Message:         "图片向量生成失败",
			RelevanceStatus: relevanceNoMatch,
			RelevanceReason: err.Error(),
			Result: map[string]any{
				"embedding_ms": embeddingMS,
				"source":       map[string]any{"file_id": args.FileID, "object_key": args.ObjectKey, "image_url": args.ImageURL},
			},
		}
	}

	searchStartedAt := time.Now()
	products, searchErr := r.store.SearchProductsByImageVector(ctx, vector, limit)
	searchMS := time.Since(searchStartedAt).Milliseconds()
	if searchErr != nil {
		return toolObservation{
			Tool:            toolSearchImage,
			Message:         "图片向量库检索失败",
			RelevanceStatus: relevanceNoMatch,
			RelevanceReason: searchErr.Error(),
			Result: map[string]any{
				"embedding_ms": embeddingMS,
				"search_ms":    searchMS,
				"source":       map[string]any{"file_id": args.FileID, "object_key": args.ObjectKey, "image_url": args.ImageURL},
			},
		}
	}
	items := make([]map[string]any, 0, len(products))
	productIDs := make([]string, 0, len(products))
	for _, product := range products {
		productIDs = append(productIDs, product.ProductID)
		items = append(items, map[string]any{
			"product_id":       product.ProductID,
			"sku_id":           product.SkuID,
			"name":             product.Name,
			"brand":            product.Brand,
			"price":            product.Price,
			"image_url":        product.ImageURL,
			"stock_status":     product.StockStatus,
			"merchant_name":    product.MerchantName,
			"selling_points":   product.SellingPoints,
			"recommend_reason": truncateRunes(product.RecommendReason, 180),
		})
	}
	status := relevanceOK
	reason := "图片向量检索命中相似商品"
	message := fmt.Sprintf("根据图片检索到 %d 个相似商品", len(items))
	if len(items) == 0 {
		status = relevanceNoMatch
		reason = "图片向量库没有命中相似商品"
		message = "没有检索到相似商品"
	}
	return toolObservation{
		Tool:            toolSearchImage,
		OK:              true,
		Message:         message,
		Result:          map[string]any{"items": items, "embedding_ms": embeddingMS, "search_ms": searchMS, "source": map[string]any{"file_id": args.FileID, "object_key": args.ObjectKey, "image_url": args.ImageURL}},
		ProductIDs:      productIDs,
		RelevanceStatus: status,
		RelevanceReason: reason,
	}
}

func (r *Runtime) imageVectorFromToolArgs(ctx context.Context, fileID string, objectKey string, imageURL string) ([]float32, error) {
	var embedder imagevector.Embedder
	if r.imageTools != nil {
		embedder = r.imageTools.Embedder
	}
	if embedder == nil {
		embedder = imagevector.NewEmbedderFromMap(r.configs.GetMap(ctx), "")
	}
	if fileID != "" {
		fileMeta, ok := r.store.GetStoredFile(ctx, fileID)
		if !ok {
			return nil, errors.New("file not found")
		}
		objectKey = fileMeta.ObjectKey
	}
	if objectKey != "" {
		readObject := func(ctx context.Context, key string) (io.ReadCloser, error) {
			storage, err := objectstore.NewMinIOFromConfig(r.configs.GetMap(ctx))
			if err != nil {
				return nil, err
			}
			return storage.Get(ctx, key)
		}
		if r.imageTools != nil && r.imageTools.ReadObject != nil {
			readObject = r.imageTools.ReadObject
		}
		object, err := readObject(ctx, objectKey)
		if err != nil {
			return nil, err
		}
		defer object.Close()
		return embedder.EmbedReader(ctx, object)
	}
	return embedder.EmbedSource(ctx, imageURL)
}

func firstImageAttachment(attachments []domain.Attachment) *imageToolSource {
	for _, attachment := range attachments {
		if attachment.Type != "image" {
			continue
		}
		fileID := strings.TrimSpace(attachment.FileID)
		if fileID == "" {
			fileID = strings.TrimSpace(attachment.AttachmentID)
		}
		source := imageToolSource{
			FileID:    fileID,
			ObjectKey: strings.TrimSpace(attachment.ObjectKey),
			ImageURL:  strings.TrimSpace(attachment.URL),
		}
		normalizeImageToolSource(&source.FileID, &source.ObjectKey, &source.ImageURL)
		if source.FileID != "" || source.ObjectKey != "" || source.ImageURL != "" {
			return &source
		}
	}
	return nil
}

func normalizeImageToolSource(fileID *string, objectKey *string, imageURL *string) {
	*fileID = strings.TrimSpace(*fileID)
	*objectKey = strings.TrimSpace(*objectKey)
	*imageURL = strings.TrimSpace(*imageURL)
	if *fileID != "" || *imageURL == "" {
		return
	}
	if parsed := fileIDFromAPIFileURL(*imageURL); parsed != "" {
		*fileID = parsed
		*imageURL = ""
	}
}

func fileIDFromAPIFileURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if parsed.IsAbs() && ((parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "") {
		return ""
	}
	const marker = "/api/v1/files/"
	index := strings.Index(parsed.Path, marker)
	if index < 0 {
		return ""
	}
	rest := parsed.Path[index+len(marker):]
	if cut := strings.IndexAny(rest, "?#/"); cut >= 0 {
		rest = rest[:cut]
	}
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "file_") {
		return rest
	}
	return ""
}

func (r *Runtime) toolSearchProducts(ctx context.Context, run domain.AgentRun, raw json.RawMessage) (observation toolObservation) {
	// 工具参数校验先于商品检索。
	ctx = withPreferenceState(ctx)
	args, err := decodeReadToolArguments(toolSearchProducts, raw)
	if err != nil {
		return argumentFailure(toolSearchProducts, err)
	}
	categories := r.productCategoryTree(ctx)
	sources, exclusions, negative := r.productNegative(ctx, run, categories)
	targets := productInquiryTargets(sources.Current.Content)
	query, selection, querySelectionErr := selectProductSearchQuery(ctx, run, sources.Current, categories, targets, args.Query)
	var categoryScope productCategoryScope
	searchStatus := "not_executed"
	if selection.UserScope != "" {
		defer func() {
			attachRecommendationSearch(&observation, selection, categoryScope, searchStatus)
		}()
	}
	if querySelectionErr != nil {
		return argumentFailure(toolSearchProducts, querySelectionErr)
	}
	args.Query = query
	// 先召回，再按当前原文执行库存查证；defer 保留各返回路径的库存证据。
	products, queryErr := r.recallProductSearch(ctx, args.Query)
	searchStatus = "ok"
	if queryErr != nil && len(products) == 0 {
		searchStatus = "error"
		return productQueryFailure("recommendation", "query_error")
	}
	if queryErr != nil {
		searchStatus = "degraded"
	}
	if selection.UserScope != "" {
		categoryScope = recommendationCategoryScope(categories, selection.QueryCategory).productCategoryScope
	} else {
		categoryScope = productCategoryScopeForQuery(categories, args.Query)
	}
	currentPrice := productBudgetFromText(sources.Current.Content, sources.Current.MessageID)
	if len(targets) > 0 {
		stockProducts, report, err := r.applyProductSearchInventory(ctx, targets, currentPrice, products)
		if err != nil {
			return productQueryFailure("existence", "query_error")
		}
		products = stockProducts
		defer func() {
			observation.Result["inquiry_category_only"] = len(targets) == 1 && categoryScopeMatchesInquiry(categoryScope, targets[0])
			attachProductInventory(&observation, report, exclusions, currentPrice)
		}()
	}

	candidateProductIDs := productCardIDs(products)
	overrides, namedMatches := productSelectionOverrides(sources, products, exclusions, categories)
	namedDropped := []string{}
	if len(overrides) != 0 {
		ids := productCardIDs(namedMatches)
		for _, p := range products {
			if !containsString(ids, p.ProductID) {
				namedDropped = append(namedDropped, p.ProductID)
			}
		}
		products = namedMatches
	}
	// 需求继承、更正、撤销和长输入预算重试。
	structured := normalizeProductSearchArguments(args.Constraints, negative)
	ctx = withRerankWork(ctx, run, r.rerankExtractionValues(ctx))
	request := productSearchRequest{run: run, args: args, userScope: selection.UserScope, sources: sources, categories: categories, exclusions: exclusions}
	demand := r.resolveProductSearchDemand(ctx, request, products, structured, overrides, categoryScope, currentPrice, targets)
	resolved, structured, requirements := demand.resolved, demand.structured, demand.input
	execution := productConstraintExecution(sources, resolved, structured, exclusions)
	unverified := unverifiedProductRequirements(sources, resolved)
	defer func() { observation.excludedProducts = demand.dropped.excluded }()
	effectiveIDs := []string{}
	for _, e := range exclusions {
		effectiveIDs = appendUnique(effectiveIDs, e.ProductIDs...)
	}
	diagnostics := map[string]any{"purpose": "recommendation", "requested_negative": args.Negative, "negative": structured.Negative, "negative_sources": exclusions, "constraint_status": "validated", "negative_applied": len(demand.dropped.negative) > 0, "effective_excluded_product_ids": effectiveIDs,
		"recall_count": len(products), "evidence_scope": "bounded_recommendation_recall", "platform_absence_proven": false, "execution_status": searchStatus}
	diagnostics["requirements"] = requirements.traceValue()
	diagnostics["constraint_execution"] = execution
	diagnostics["purchase_preference_overrides"] = overrides
	diagnostics["named_selection_dropped_product_ids"] = namedDropped
	if queryErr != nil {
		diagnostics["query_error"] = "recall_channel_unavailable"
	}
	// 按品牌/商品排除、品类、价格的原顺序过滤，空结果可提前返回。
	products, dropped, early := filterProductSearchCandidates(products, categoryScope, demand, candidateProductIDs, diagnostics, execution)
	if early != nil {
		return *early
	}
	// 重排及其备用路径之后，进行相关性判断和最终价格复核。
	rerank := r.rerankProductsForSearch(ctx, requirements, products, structured, args.RerankModelEnabled)
	rerankPayload := r.productSearchRerankDiagnostics(ctx, request, rerank, demand, execution, candidateProductIDs, dropped.negative)
	relevanceStructured := structured
	relevanceStructured.Negative = productSearchArguments{}
	relevance := r.classifyProductSearchRelevanceWithRun(ctx, run, args.Query, rerank.Products, relevanceStructured, args.LLMFilterEnabled)
	relevance.CandidateProductIDs = candidateProductIDs
	relevance.DroppedProductIDs = appendUnique(relevance.DroppedProductIDs, namedDropped...)
	relevance.DroppedProductIDs = appendUnique(relevance.DroppedProductIDs, appendUnique(appendUnique(append([]string{}, dropped.negative...), dropped.category...), dropped.price...)...)
	return r.finishProductSearch(request, demand, unverified, diagnostics, rerankPayload, execution, relevance, dropped.negative, dropped.price)
}

func (r *Runtime) toolSearchKnowledge(ctx context.Context, raw json.RawMessage) toolObservation {
	return r.toolSearchKnowledgeWithBudget(ctx, raw, nil)
}

func (r *Runtime) toolSearchKnowledgeWithBudget(ctx context.Context, raw json.RawMessage, budget *rag.EvidenceBudget) toolObservation {
	args, argumentErr := decodeReadToolArguments(toolSearchKnowledge, raw)
	if argumentErr != nil {
		return argumentFailure(toolSearchKnowledge, argumentErr)
	}
	plan := r.retrievalPlan(ctx, args.Query)
	plan.DocumentTitle = strings.TrimSpace(args.DocumentTitle)
	plan.DocumentID = strings.TrimSpace(args.DocumentID)
	plan.ProductID = strings.TrimSpace(args.ProductID)
	plan.Rerank.TopK = args.Limit
	retrieval, err := r.store.SearchKnowledgeByPlan(ctx, plan)
	attempts := []map[string]any{knowledgeRetrievalAttempt("requested_query", plan, retrieval)}
	// A lexical miss is not proof that a known source lacks the requested fact.
	// Read a bounded set of that same validated source's chunks once; never widen
	// a title/product scope, change ranking limits, or recover a technical error.
	if err == nil && scopedKnowledgeReadNeeded(plan, retrieval) {
		scoped := plan
		scoped.Query = ""
		retrieval, err = r.store.SearchKnowledgeByPlan(ctx, scoped)
		attempts = append(attempts, knowledgeRetrievalAttempt("bounded_scope_read", scoped, retrieval))
	}
	if err != nil {
		retrieval.ExecutionStatus = "error"
		retrieval.EvidenceStatus = "unknown"
	}
	citations, report := rag.SelectEvidence(retrieval.Items, plan.EvidenceMaxChars, budget)
	items := make([]map[string]any, 0, len(citations))
	ids := []string{}
	for _, item := range citations {
		ids = append(ids, item.ChunkID)
		items = append(items, map[string]any{
			"chunk_id": item.ChunkID, "title": item.Title, "snippet": item.Snippet, "source": item.Source,
			"content": item.Content, "content_origin": item.ContentOrigin, "document_id": item.DocumentID,
			"chunk_index": item.ChunkIndex, "truncated": item.Truncated, "original_chars": item.OriginalChars,
			"evidence_path": item.EvidencePath, "applicability": item.Applicability, "evidence_kind": item.EvidenceKind, "authority": item.Authority,
		})
	}
	message := fmt.Sprintf("检索到 %d 个资料片段；证据充分性尚未判断", len(items))
	if len(attempts) > 1 {
		message += "；原关键词无匹配，已在相同来源范围内补读有限片段，不代表已读全文或已找到所问事实"
	}
	if len(items) == 0 {
		message = "本次未取得新的可用资料证据；不等于资料不存在或全文未记载，不能据此断言未收录"
	}
	if retrieval.ExecutionStatus == "degraded" {
		message = "资料检索部分降级，请仅依据可用证据，缺失信息暂无法确认"
	}
	if err != nil || retrieval.ExecutionStatus == "error" {
		message = "资料检索暂时异常，暂无法确认相关信息"
	}
	if retrieval.DocumentScope != nil && retrieval.DocumentScope.Status != "resolved" {
		message = "指定文档未取得可读证据；依据 document_scope 区分未找到、同名歧义（需澄清）、范围冲突或无片段，不得换其他来源作答"
	}
	return toolObservation{Tool: toolSearchKnowledge, OK: err == nil && retrieval.ExecutionStatus != "error", Message: message,
		ChunkIDs: ids, Result: map[string]any{"items": items, "execution_status": retrieval.ExecutionStatus,
			"retrieval_attempts": attempts, "coverage": retrieval.Coverage,
			"fact_sufficiency": "unverified", "claim_boundary": "相关性/绑定/营销/评价均不证明官方参数或同条件跑分；仅陈述本次能确认的部分，缺项说明未取得足够证据，不称全文未记载或知识库完全没有",
			"document_evidence_partial": retrieval.DocumentScope != nil && (report.Limited || len(citations) < retrieval.DocumentScope.ReadableChunks), "document_scope": retrieval.DocumentScope, "product_id": plan.ProductID, "evidence_status": retrieval.EvidenceStatus, "channels": retrieval.Channels, "evidence_budget": report,
			"limits": map[string]int{"top_k": plan.Rerank.TopK, "keyword_top_n": plan.Recall.Keyword.TopN, "vector_top_n": plan.Recall.Vector.TopN}}}
}

func (r *Runtime) toolGetCart(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	if _, err := decodeReadToolArguments(toolGetCart, raw); err != nil {
		return argumentFailure(toolGetCart, err)
	}
	cart := r.store.GetCart(ctx, accountID)
	return toolObservation{
		Tool:    toolGetCart,
		OK:      true,
		Message: fmt.Sprintf("购物车当前有 %d 件商品，选中 %d 件", len(cart.Items), cart.Summary.SelectedCount),
		Result:  map[string]any{"cart": compactCart(cart)},
		Cart:    &cart,
	}
}

func (r *Runtime) toolAddCartItem(ctx context.Context, accountID string, raw json.RawMessage, allowedProductIDs map[string]bool) toolObservation {
	args, err := decodeWriteToolArguments(toolAddCartItem, raw)
	if err != nil {
		return argumentFailure(toolAddCartItem, err)
	}
	if scope, ok := ctx.Value(toolOperationContextKey{}).(toolOperationScope); ok && scope.AccountID == accountID && scope.ExpectedAddQuantity != nil && *args.Quantity != *scope.ExpectedAddQuantity {
		return argumentFailure(toolAddCartItem, &toolArgumentError{Code: "quantity_mismatch", Field: "quantity", Reason: fmt.Sprintf("本轮用户明确要求新增 %d 件，请按该数量重新调用；这是新增件数，不是购物车最终总数", *scope.ExpectedAddQuantity)})
	}
	if !allowedProductIDs[args.ProductID] {
		return toolObservation{Tool: toolAddCartItem, Message: "当前轮没有明确可加购的商品 ID；禁止根据购物车内容、列表位置或猜测的 product_id 加购，请先让用户明确要加购哪个商品"}
	}
	return r.executeCoreWrite(ctx, accountID, toolAddCartItem, args)
}

func (r *Runtime) toolUpdateCartItem(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolUpdateCartItem, raw)
	if err != nil {
		return argumentFailure(toolUpdateCartItem, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolUpdateCartItem, args)
}

func (r *Runtime) toolDeleteCartItem(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolDeleteCartItem, raw)
	if err != nil {
		return argumentFailure(toolDeleteCartItem, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolDeleteCartItem, args)
}

func (r *Runtime) toolCheckout(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolCheckout, raw)
	if err != nil {
		return argumentFailure(toolCheckout, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolCheckout, args)
}

func (r *Runtime) toolListOrders(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListOrders, raw)
	if err != nil {
		return argumentFailure(toolListOrders, err)
	}
	status := args.Status
	limit := args.Limit
	orders := filterOrdersByStatus(r.store.ListUserOrders(ctx, accountID), status)
	if len(orders) > limit {
		orders = orders[:limit]
	}
	return toolObservation{
		Tool:    toolListOrders,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 个订单", len(orders)),
		Result:  map[string]any{"items": compactOrders(orders), "status": status},
		Orders:  orders,
	}
}

func (r *Runtime) toolGetOrder(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolGetOrder, raw)
	if err != nil {
		return argumentFailure(toolGetOrder, err)
	}
	order, ok := r.store.GetOrder(ctx, accountID, args.OrderID)
	if !ok {
		return toolObservation{Tool: toolGetOrder, Message: "订单不存在或不属于当前用户"}
	}
	return toolObservation{
		Tool:    toolGetOrder,
		OK:      true,
		Message: "已查询到订单",
		Result:  map[string]any{"order": compactOrder(order)},
		Orders:  []domain.Order{order},
	}
}

func (r *Runtime) toolPayOrder(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolPayOrder, raw)
	if err != nil {
		return argumentFailure(toolPayOrder, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolPayOrder, args)
}

func (r *Runtime) toolCancelOrder(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolCancelOrder, raw)
	if err != nil {
		return argumentFailure(toolCancelOrder, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolCancelOrder, args)
}

func (r *Runtime) toolConfirmReceipt(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolConfirmReceipt, raw)
	if err != nil {
		return argumentFailure(toolConfirmReceipt, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolConfirmReceipt, args)
}

func (r *Runtime) toolPreviewDiscount(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	if _, err := decodeReadToolArguments(toolPreviewDiscount, raw); err != nil {
		return argumentFailure(toolPreviewDiscount, err)
	}
	preview := r.store.PreviewCartDiscount(ctx, accountID)
	if preview.Status == "unavailable" {
		return toolObservation{Tool: toolPreviewDiscount, Message: "优惠暂时无法查询，请稍后重试", Result: map[string]any{"execution_status": "error"}}
	}
	return toolObservation{
		Tool:    toolPreviewDiscount,
		OK:      true,
		Message: fmt.Sprintf("当前可优惠 %s，应付 %s", preview.DiscountAmount, preview.PayAmount),
		Result:  map[string]any{"discount": preview},
	}
}

func (r *Runtime) toolListCoupons(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListCoupons, raw)
	if err != nil {
		return argumentFailure(toolListCoupons, err)
	}
	limit := args.Limit
	coupons := r.store.ListCoupons(ctx, accountID)
	if len(coupons) > limit {
		coupons = coupons[:limit]
	}
	return toolObservation{
		Tool:    toolListCoupons,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 张可领取优惠券", len(coupons)),
		Result:  map[string]any{"items": compactCoupons(coupons)},
	}
}

func (r *Runtime) toolListUserCoupons(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListUserCoupons, raw)
	if err != nil {
		return argumentFailure(toolListUserCoupons, err)
	}
	status := args.Status
	limit := args.Limit
	coupons := filterUserCouponsByStatus(r.store.ListUserCoupons(ctx, accountID), status)
	if len(coupons) > limit {
		coupons = coupons[:limit]
	}
	return toolObservation{
		Tool:    toolListUserCoupons,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 张我的优惠券", len(coupons)),
		Result:  map[string]any{"items": compactUserCoupons(coupons), "status": status},
	}
}

func (r *Runtime) toolClaimCoupon(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolClaimCoupon, raw)
	if err != nil {
		return argumentFailure(toolClaimCoupon, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolClaimCoupon, args)
}

func (r *Runtime) toolListPromotions(ctx context.Context, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListPromotions, raw)
	if err != nil {
		return argumentFailure(toolListPromotions, err)
	}
	limit := args.Limit
	promotions := r.store.ListPromotions(ctx, strings.TrimSpace(args.MerchantID))
	if len(promotions) > limit {
		promotions = promotions[:limit]
	}
	return toolObservation{
		Tool:    toolListPromotions,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 个促销活动", len(promotions)),
		Result:  map[string]any{"items": compactPromotions(promotions)},
	}
}

func (r *Runtime) toolListProductReviews(ctx context.Context, raw json.RawMessage) toolObservation {
	args, err := decodeReadToolArguments(toolListReviews, raw)
	if err != nil {
		return argumentFailure(toolListReviews, err)
	}
	limit := args.Limit
	reviews := r.store.ListProductReviews(ctx, args.ProductID)
	if len(reviews) > limit {
		reviews = reviews[:limit]
	}
	return toolObservation{
		Tool:    toolListReviews,
		OK:      true,
		Message: fmt.Sprintf("查询到 %d 条可见评价", len(reviews)),
		Result:  map[string]any{"items": compactReviews(reviews), "summary": reviewSummary(reviews)},
	}
}

func (r *Runtime) toolCreateProductReview(ctx context.Context, accountID string, raw json.RawMessage) toolObservation {
	args, err := decodeWriteToolArguments(toolCreateReview, raw)
	if err != nil {
		return argumentFailure(toolCreateReview, err)
	}
	return r.executeCoreWrite(ctx, accountID, toolCreateReview, args)
}

func parseReactAction(content string) (reactAction, error) {
	var action reactAction
	if err := json.Unmarshal([]byte(extractJSONObject(content)), &action); err != nil {
		return action, err
	}
	action.Type = strings.TrimSpace(action.Type)
	action.Tool = strings.TrimSpace(action.Tool)
	action.Skill = strings.TrimSpace(action.Skill)
	switch action.Type {
	case "tool_call", "skill_call", "final":
		return action, nil
	default:
		return action, errors.New("unknown action type: " + action.Type)
	}
}

func observationForModel(observation toolObservation) string {
	payload := map[string]any{
		"tool":                  observation.Tool,
		"ok":                    observation.OK,
		"message":               observation.Message,
		"error":                 observation.Error,
		"operation":             observation.Operation,
		"result":                observation.Result,
		"duration_ms":           observation.DurationMS,
		"relevance_status":      observation.RelevanceStatus,
		"relevance_reason":      observation.RelevanceReason,
		"product_ids":           observation.ProductIDs,
		"candidate_product_ids": observation.CandidateProductIDs,
		"dropped_product_ids":   observation.DroppedProductIDs,
		"blocks":                observation.Blocks,
	}
	bytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Sprintf(`{"tool":%q,"ok":false,"message":"observation marshal failed"}`, observation.Tool)
	}
	return string(bytes)
}

func compactCart(cart domain.Cart) map[string]any {
	items := make([]map[string]any, 0, len(cart.Items))
	for i, item := range cart.Items {
		items = append(items, map[string]any{
			"index":        i + 1,
			"cart_item_id": item.CartItemID,
			"product_id":   item.ProductID,
			"sku_id":       item.SkuID,
			"name":         item.Name,
			"price":        item.Price,
			"quantity":     item.Quantity,
			"selected":     item.Selected,
			"merchant_id":  item.MerchantID,
		})
	}
	return map[string]any{
		"items":   items,
		"summary": cart.Summary,
	}
}

func compactOrders(orders []domain.Order) []map[string]any {
	items := make([]map[string]any, 0, len(orders))
	for _, order := range orders {
		items = append(items, compactOrder(order))
	}
	return items
}

func compactOrder(order domain.Order) map[string]any {
	result := map[string]any{
		"order_id":            order.OrderID,
		"order_no":            order.OrderNo,
		"merchant_id":         order.MerchantID,
		"merchant_name":       order.MerchantName,
		"status":              order.Status,
		"total_amount":        order.TotalAmount,
		"discount_amount":     order.DiscountAmount,
		"pay_amount":          order.PayAmount,
		"payment_deadline_at": order.PaymentDeadlineAt,
		"paid_at":             order.PaidAt,
		"closed_at":           order.ClosedAt,
		"completed_at":        order.CompletedAt,
		"cancel_reason":       order.CancelReason,
		"created_at":          order.CreatedAt,
		"item_count":          len(order.Items),
		"items":               compactOrderItems(order.Items),
	}
	if len(order.DiscountLines) > 0 {
		result["discount_lines"] = order.DiscountLines
	}
	return result
}

func compactOrderItems(items []domain.OrderItem) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		out = append(out, map[string]any{
			"order_item_id": item.OrderItemID,
			"product_id":    item.ProductID,
			"sku_id":        item.SkuID,
			"name":          item.Name,
			"price":         item.Price,
			"quantity":      item.Quantity,
			"merchant_id":   item.MerchantID,
		})
	}
	return out
}

func compactPayment(payment domain.Payment) map[string]any {
	return map[string]any{
		"payment_id":     payment.PaymentID,
		"order_id":       payment.OrderID,
		"amount":         payment.Amount,
		"status":         payment.Status,
		"method":         payment.Method,
		"transaction_no": payment.TransactionNo,
		"paid_at":        payment.PaidAt,
	}
}

func compactCoupons(coupons []domain.Coupon) []map[string]any {
	out := make([]map[string]any, 0, len(coupons))
	for _, coupon := range coupons {
		out = append(out, compactCoupon(coupon))
	}
	return out
}

func compactCoupon(coupon domain.Coupon) map[string]any {
	return map[string]any{
		"coupon_id":        coupon.CouponID,
		"name":             coupon.Name,
		"scope":            coupon.Scope,
		"merchant_id":      coupon.MerchantID,
		"type":             coupon.Type,
		"threshold_amount": coupon.ThresholdAmount,
		"discount_amount":  coupon.DiscountAmount,
		"claimed_count":    coupon.ClaimedCount,
		"total_count":      coupon.TotalCount,
		"per_user_limit":   coupon.PerUserLimit,
		"start_at":         coupon.StartAt,
		"end_at":           coupon.EndAt,
		"status":           coupon.Status,
	}
}

func compactUserCoupons(coupons []domain.UserCoupon) []map[string]any {
	out := make([]map[string]any, 0, len(coupons))
	for _, coupon := range coupons {
		out = append(out, compactUserCoupon(coupon))
	}
	return out
}

func compactUserCoupon(coupon domain.UserCoupon) map[string]any {
	return map[string]any{
		"user_coupon_id": coupon.UserCouponID,
		"coupon_id":      coupon.CouponID,
		"status":         coupon.Status,
		"order_id":       coupon.OrderID,
		"claimed_at":     coupon.ClaimedAt,
		"used_at":        coupon.UsedAt,
		"coupon":         compactCoupon(coupon.Coupon),
	}
}

func compactPromotions(promotions []domain.PromotionRule) []map[string]any {
	out := make([]map[string]any, 0, len(promotions))
	for _, promotion := range promotions {
		out = append(out, map[string]any{
			"promotion_id":     promotion.PromotionID,
			"name":             promotion.Name,
			"scope":            promotion.Scope,
			"merchant_id":      promotion.MerchantID,
			"product_id":       promotion.ProductID,
			"category_id":      promotion.CategoryID,
			"type":             promotion.Type,
			"threshold_amount": promotion.ThresholdAmount,
			"discount_amount":  promotion.DiscountAmount,
			"discount_rate":    promotion.DiscountRate,
			"stackable":        promotion.Stackable,
			"start_at":         promotion.StartAt,
			"end_at":           promotion.EndAt,
			"status":           promotion.Status,
		})
	}
	return out
}

func compactReviews(reviews []domain.ProductReview) []map[string]any {
	out := make([]map[string]any, 0, len(reviews))
	for _, review := range reviews {
		out = append(out, compactReview(review))
	}
	return out
}

func compactReview(review domain.ProductReview) map[string]any {
	return map[string]any{
		"review_id":           review.ReviewID,
		"order_id":            review.OrderID,
		"order_item_id":       review.OrderItemID,
		"product_id":          review.ProductID,
		"sku_id":              review.SkuID,
		"username":            review.Username,
		"rating":              review.Rating,
		"content":             truncateRunes(review.Content, 260),
		"tags":                review.Tags,
		"status":              review.Status,
		"merchant_reply":      truncateRunes(review.MerchantReply, 220),
		"merchant_replied_at": review.MerchantRepliedAt,
		"created_at":          review.CreatedAt,
	}
}

func reviewSummary(reviews []domain.ProductReview) map[string]any {
	if len(reviews) == 0 {
		return map[string]any{"count": 0, "average_rating": 0}
	}
	total := 0
	tagCounts := map[string]int{}
	for _, review := range reviews {
		total += review.Rating
		for _, tag := range review.Tags {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				tagCounts[tag]++
			}
		}
	}
	tags := make([]string, 0, len(tagCounts))
	for tag := range tagCounts {
		tags = append(tags, tag)
	}
	sort.Slice(tags, func(i, j int) bool {
		if tagCounts[tags[i]] == tagCounts[tags[j]] {
			return tags[i] < tags[j]
		}
		return tagCounts[tags[i]] > tagCounts[tags[j]]
	})
	if len(tags) > 5 {
		tags = tags[:5]
	}
	return map[string]any{
		"count":          len(reviews),
		"average_rating": float64(total) / float64(len(reviews)),
		"top_tags":       tags,
	}
}

func filterOrdersByStatus(orders []domain.Order, status string) []domain.Order {
	if status == "" {
		return orders
	}
	out := make([]domain.Order, 0, len(orders))
	for _, order := range orders {
		if order.Status == status {
			out = append(out, order)
		}
	}
	return out
}

func filterUserCouponsByStatus(coupons []domain.UserCoupon, status string) []domain.UserCoupon {
	if status == "" {
		return coupons
	}
	out := make([]domain.UserCoupon, 0, len(coupons))
	for _, coupon := range coupons {
		if coupon.Status == status {
			out = append(out, coupon)
		}
	}
	return out
}

func truncateRunes(text string, limit int) string {
	return memorytext.Truncate(text, limit)
}

type productRelevanceResult struct {
	Status              string
	Reason              string
	AllowedProducts     []domain.ProductCard
	AllowedProductIDs   []string
	CandidateProductIDs []string
	DroppedProductIDs   []string
}

func (r *Runtime) classifyProductSearchRelevance(ctx context.Context, query string, products []domain.ProductCard) productRelevanceResult {
	return r.classifyProductSearchRelevanceWithRun(ctx, domain.AgentRun{}, query, products, productSearchStructuredArguments{}, nil)
}

func (r *Runtime) classifyProductSearchRelevanceWithRun(ctx context.Context, run domain.AgentRun, query string, products []domain.ProductCard, structured productSearchStructuredArguments, llmEnabledOverride *bool) productRelevanceResult {
	result := productRelevanceResult{
		Status:              relevanceNoMatch,
		Reason:              "没有召回到商品",
		CandidateProductIDs: productCardIDs(products),
	}
	if len(products) == 0 {
		return result
	}
	products, negativeDropped := filterProductsByStructuredNegative(products, structured.Negative)
	if len(products) == 0 {
		return productRelevanceResult{
			Status:              relevanceWeak,
			Reason:              "候选商品全部命中用户否定约束",
			CandidateProductIDs: result.CandidateProductIDs,
			DroppedProductIDs:   negativeDropped,
		}
	}

	values := r.configs.GetMap(ctx)
	llmFilterEnabled := boolFromMap(values, "retrieval.product.llm_filter.enabled", true)
	if llmEnabledOverride != nil {
		llmFilterEnabled = *llmEnabledOverride
	}
	if r.llm != nil && r.llm.Enabled() && llmFilterEnabled {
		if llmResult, ok := r.classifyProductSearchRelevanceByLLM(ctx, run, query, products, structured); ok {
			llmResult.CandidateProductIDs = result.CandidateProductIDs
			llmResult.DroppedProductIDs = appendUnique(llmResult.DroppedProductIDs, negativeDropped...)
			return llmResult
		}
	}
	guardEnabled := boolFromMap(values, "retrieval.product.lexical_guard.enabled", false)
	minEvidence := intFromMap(values, "retrieval.product.lexical_guard.min_evidence_count", 1)
	minRatio := floatFromMap(values, "retrieval.product.lexical_guard.min_match_ratio", 0.35)
	terms := productRelevanceTerms(query, values["retrieval.rerank.generic_terms"])
	if len(terms) == 0 || !guardEnabled {
		allowed := limitProductCards(products, intFromMap(values, "retrieval.product.ok.max_results", len(products)))
		return productRelevanceResult{
			Status:              relevanceOK,
			Reason:              "未启用词面保护或 query 缺少有效词面证据，保留原始检索结果",
			AllowedProducts:     allowed,
			AllowedProductIDs:   productCardIDs(allowed),
			CandidateProductIDs: result.CandidateProductIDs,
			DroppedProductIDs:   negativeDropped,
		}
	}

	type scoredProduct struct {
		product domain.ProductCard
		score   int
		ratio   float64
	}
	scored := make([]scoredProduct, 0, len(products))
	for _, product := range products {
		score := productEvidenceCount(productSearchText(product), terms)
		ratio := 0.0
		if len(terms) > 0 {
			ratio = float64(score) / float64(len(terms))
		}
		scored = append(scored, scoredProduct{product: product, score: score, ratio: ratio})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score == scored[j].score {
			if scored[i].ratio == scored[j].ratio {
				return scored[i].product.ProductID < scored[j].product.ProductID
			}
			return scored[i].ratio > scored[j].ratio
		}
		return scored[i].score > scored[j].score
	})

	allowed := make([]domain.ProductCard, 0, len(scored))
	dropped := make([]string, 0, len(scored))
	for _, item := range scored {
		allowedByEvidence := item.score >= minEvidence && (item.ratio >= minRatio || (len(terms) <= 3 && item.score >= 1) || item.score >= 2)
		if allowedByEvidence {
			allowed = append(allowed, item.product)
			continue
		}
		dropped = append(dropped, item.product.ProductID)
	}

	if len(allowed) == 0 {
		return productRelevanceResult{
			Status:              relevanceWeak,
			Reason:              fmt.Sprintf("召回到 %d 个候选，但没有商品达到词面证据要求；有效词：%s", len(products), strings.Join(terms, ",")),
			CandidateProductIDs: result.CandidateProductIDs,
			DroppedProductIDs:   appendUnique(dropped, negativeDropped...),
		}
	}
	allowed = limitProductCards(allowed, intFromMap(values, "retrieval.product.ok.max_results", len(allowed)))
	status := relevanceOK
	reason := fmt.Sprintf("有 %d 个商品达到词面证据要求", len(allowed))
	if len(dropped) > 0 {
		reason += fmt.Sprintf("，剔除 %d 个弱相关候选", len(dropped))
	}
	return productRelevanceResult{
		Status:              status,
		Reason:              reason,
		AllowedProducts:     allowed,
		AllowedProductIDs:   productCardIDs(allowed),
		CandidateProductIDs: result.CandidateProductIDs,
		DroppedProductIDs:   appendUnique(dropped, negativeDropped...),
	}
}

type productRelevanceLLMOutput struct {
	RelevantProductIDs []string `json:"relevant_product_ids"`
	Reason             string   `json:"reason"`
}

func (r *Runtime) classifyProductSearchRelevanceByLLM(ctx context.Context, run domain.AgentRun, query string, products []domain.ProductCard, structured productSearchStructuredArguments) (productRelevanceResult, bool) {
	limit := r.intConfig(ctx, "retrieval.product.llm_filter.max_candidates", 10)
	if limit <= 0 {
		limit = 10
	}
	candidates := products
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
	messages := []ChatMessage{
		{Role: "system", Content: productRelevanceLLMSystemPrompt()},
		{Role: "user", Content: productRelevanceLLMUserPrompt(query, candidates, structured)},
	}
	startedAt := time.Now()
	temperature := 0.0
	model := r.modelForRole(ctx, modelRoleProductFilter, r.llm.SmallModel())
	content, err := r.completeForRole(ctx, run, modelRoleProductFilter, model, messages, temperature)
	if strings.TrimSpace(run.RunID) != "" {
		extra := map[string]any{"candidate_count": len(candidates)}
		if err == nil {
			extra["raw_length"] = len([]rune(content))
			extra["raw_output"] = content
		}
		r.traceLLM(ctx, run, "tools.search_products.filter", model, startedAt, err, llmPromptMetadata(messages, temperature, extra))
	}
	if err != nil {
		r.logger.Warn("product relevance llm fallback", "run_id", run.RunID, "error", err)
		return productRelevanceResult{}, false
	}
	var parsed productRelevanceLLMOutput
	if err := json.Unmarshal([]byte(extractJSONObject(content)), &parsed); err != nil {
		r.logger.Warn("product relevance llm json fallback", "run_id", run.RunID, "error", err, "content", content)
		return productRelevanceResult{}, false
	}
	candidateByID := make(map[string]domain.ProductCard, len(candidates))
	for _, product := range candidates {
		candidateByID[product.ProductID] = product
	}
	seen := map[string]bool{}
	allowed := make([]domain.ProductCard, 0, len(candidates))
	for _, id := range parsed.RelevantProductIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		product, ok := candidateByID[id]
		if !ok {
			continue
		}
		seen[id] = true
		allowed = append(allowed, product)
	}
	dropped := make([]string, 0, len(candidates)-len(allowed))
	for _, product := range candidates {
		if !seen[product.ProductID] {
			dropped = append(dropped, product.ProductID)
		}
	}
	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		reason = "小模型完成商品相关性过滤"
	}
	if len(allowed) == 0 {
		return productRelevanceResult{
			Status:              relevanceWeak,
			Reason:              reason,
			CandidateProductIDs: productCardIDs(candidates),
			DroppedProductIDs:   dropped,
		}, true
	}
	return productRelevanceResult{
		Status:              relevanceOK,
		Reason:              reason,
		AllowedProducts:     allowed,
		AllowedProductIDs:   productCardIDs(allowed),
		CandidateProductIDs: productCardIDs(candidates),
		DroppedProductIDs:   dropped,
	}, true
}

func productRelevanceLLMSystemPrompt() string {
	return `你是电商商品检索相关性过滤器。你会收到用户检索词和候选商品，只判断候选商品是否可以作为当前检索词的直接推荐结果。

判断规则：
1. 只保留与用户品类、品牌、型号、场景或属性直接相关的商品。
2. 宽泛品类词可以匹配其合理子类，例如“化妆品”可以保留护肤、彩妆、香水等；“手机数码”可以保留手机、耳机、充电配件等。
3. 如果用户同时给出硬约束，例如品牌、预算、材质、适用对象，候选商品必须不明显违背这些约束。
4. negative 是用户明确不要的品牌、词或类目，是硬约束；命中 negative 的商品必须剔除，不能出现在 relevant_product_ids。
5. 不要因为商品标题没有逐字出现所有检索词就剔除，只要类目/标签/卖点语义匹配即可保留。
6. 输出只能使用候选里的 product_id，不能编造。

只输出 JSON：
{"relevant_product_ids":["商品ID"],"reason":"中文，80字以内，说明保留/剔除依据"}`
}

func productRelevanceLLMUserPrompt(query string, products []domain.ProductCard, structured productSearchStructuredArguments) string {
	var b strings.Builder
	b.WriteString("用户检索词：")
	b.WriteString(strings.TrimSpace(query))
	if !emptyProductSearchArguments(structured.Constraints) || !emptyProductSearchArguments(structured.Negative) {
		raw, _ := json.Marshal(structured)
		b.WriteString("\n结构化约束：")
		b.Write(raw)
	}
	b.WriteString("\n\n候选商品：\n")
	for i, product := range products {
		b.WriteString(fmt.Sprintf("%d. product_id=%s\n", i+1, product.ProductID))
		b.WriteString("名称：")
		b.WriteString(product.Name)
		b.WriteString("\n品牌：")
		b.WriteString(product.Brand)
		b.WriteString("\n类目ID：")
		b.WriteString(product.CategoryID)
		if len(product.Tags) > 0 {
			b.WriteString("\n标签：")
			b.WriteString(strings.Join(product.Tags, "、"))
		}
		if len(product.SellingPoints) > 0 {
			b.WriteString("\n卖点：")
			b.WriteString(strings.Join(product.SellingPoints, "、"))
		}
		if strings.TrimSpace(product.RecommendReason) != "" {
			b.WriteString("\n说明：")
			b.WriteString(truncateRunes(product.RecommendReason, 120))
		}
		b.WriteString("\n\n")
	}
	return b.String()
}

func normalizeProductSearchArguments(constraints productSearchArguments, negative productSearchArguments) productSearchStructuredArguments {
	return productSearchStructuredArguments{
		Constraints: normalizeProductSearchArgument(constraints),
		Negative:    normalizeProductSearchArgument(negative),
	}
}

func normalizeProductSearchArgument(input productSearchArguments) productSearchArguments {
	return productSearchArguments{
		Brands:     uniqueNonEmpty(input.Brands),
		Terms:      uniqueNonEmpty(input.Terms),
		Categories: uniqueNonEmpty(input.Categories),
	}
}

func emptyProductSearchArguments(input productSearchArguments) bool {
	return len(input.Brands) == 0 && len(input.Terms) == 0 && len(input.Categories) == 0
}

type productRerankResult struct {
	Products           []domain.ProductCard
	Scores             []productRerankScore
	Enabled            bool
	Provider           string
	Model              string
	Fallback           bool
	Error              string
	InputBudgetStatus  string
	ModelCallAttempted bool
	ModelCallSucceeded bool
	Evidence           []rerankProductEvidence
	RequestBudget      map[string]any
}

type productRerankScore struct {
	ProductID string
	Score     float64
	Reasons   []string
	Index     int
}

func (r *Runtime) rerankProductsForSearch(ctx context.Context, input productRerankInput, products []domain.ProductCard, structured productSearchStructuredArguments, modelEnabledOverride *bool) productRerankResult {
	result := productRerankResult{Products: products, InputBudgetStatus: "not_attempted"}
	if len(products) == 0 {
		return result
	}
	if r.configs == nil {
		return result
	}
	values := r.configs.GetMap(ctx)
	if !boolFromMap(values, "retrieval.product.rerank.enabled", true) {
		return result
	}
	rerankErr := ""
	modelEnabled := boolFromMap(values, "retrieval.product.rerank.model_enabled", true)
	if modelEnabledOverride != nil {
		modelEnabled = *modelEnabledOverride
	}
	if modelEnabled && r.llm != nil {
		modelResult, err := r.rerankProductsByModel(ctx, input.Query, products, values)
		if err == nil {
			return modelResult
		}
		result.RequestBudget = modelResult.RequestBudget
		result.Evidence = modelResult.Evidence
		result.InputBudgetStatus = modelResult.InputBudgetStatus
		result.ModelCallAttempted = modelResult.ModelCallAttempted
		rerankErr = err.Error()
		result.Error = rerankErr
		if r.logger != nil {
			r.logger.Warn("product rerank model fallback", "error", err)
		}
		if !boolFromMap(values, "retrieval.product.rerank.fallback_rule_enabled", true) {
			return result
		}
	}
	ruleResult := r.rerankProductsByRule(input.RecallQuery, products, structured, values)
	ruleResult.RequestBudget = result.RequestBudget
	ruleResult.Evidence = result.Evidence
	ruleResult.InputBudgetStatus = result.InputBudgetStatus
	ruleResult.ModelCallAttempted = result.ModelCallAttempted
	result = ruleResult
	if rerankErr != "" {
		result.Error = rerankErr
		result.Fallback = true
	}
	return result
}

func (r *Runtime) rerankProductsByModel(ctx context.Context, query string, products []domain.ProductCard, values map[string]string) (productRerankResult, error) {
	maxCandidates := intFromMap(values, "retrieval.product.rerank.max_candidates", len(products))
	if maxCandidates <= 0 || maxCandidates > len(products) {
		maxCandidates = len(products)
	}
	candidates := products
	if len(candidates) > maxCandidates {
		candidates = candidates[:maxCandidates]
	}

	config := RerankConfig{
		BaseURL: strings.TrimSpace(values["retrieval.product.rerank.base_url"]),
		APIKey:  firstNonEmpty(values["retrieval.product.rerank.api_key"], values["ai.qwen.api_key"], values["ai.api_key"]),
		Model:   firstNonEmpty(values["retrieval.product.rerank.model"], "qwen3-vl-rerank"),
		TopN:    maxCandidates,
	}
	documents, evidence, prepErr := r.prepareRerankDocuments(ctx, config.Model, query, candidates)
	budgetStatus, err := productRerankBudget(config.Model, query, documents)
	result := productRerankResult{Products: products, InputBudgetStatus: budgetStatus, Evidence: evidence, RequestBudget: productRerankBudgetDiagnostics(config.Model, query, documents)}
	if prepErr != nil {
		return result, prepErr
	}
	if err != nil {
		return result, err
	}
	if err := r.verifyRerankRequestBudget(config, query, documents, result.RequestBudget); err != nil {
		result.InputBudgetStatus = "verified_adapter_limit_exceeded"
		return result, err
	}
	result.ModelCallAttempted = true
	results, err := r.llm.Rerank(ctx, config, query, documents)
	if err != nil {
		return result, err
	}
	if len(results) == 0 {
		return result, errors.New("rerank returned no valid results")
	}
	byID := make(map[string]domain.ProductCard, len(candidates))
	for _, product := range candidates {
		byID[product.ProductID] = product
	}
	seen := map[string]bool{}
	out := make([]domain.ProductCard, 0, len(results))
	scores := make([]productRerankScore, 0, len(results))
	for index, item := range results {
		product, ok := byID[item.ID]
		if !ok || seen[item.ID] {
			continue
		}
		seen[item.ID] = true
		out = append(out, product)
		scores = append(scores, productRerankScore{
			ProductID: item.ID,
			Score:     item.Score,
			Reasons:   []string{"qwen3_vl_rerank"},
			Index:     index,
		})
	}
	for _, product := range candidates {
		if seen[product.ProductID] {
			continue
		}
		out = append(out, product)
		scores = append(scores, productRerankScore{
			ProductID: product.ProductID,
			Score:     0,
			Reasons:   []string{"rerank_not_returned"},
			Index:     len(scores),
		})
	}
	out = filterProductsByModelRerankScore(out, scores, values)
	return productRerankResult{
		Products:           out,
		Scores:             scores,
		Enabled:            true,
		Provider:           "dashscope",
		Model:              config.Model,
		InputBudgetStatus:  budgetStatus,
		ModelCallAttempted: true,
		ModelCallSucceeded: true,
		Evidence:           evidence,
		RequestBudget:      result.RequestBudget,
	}, nil
}

func filterProductsByModelRerankScore(products []domain.ProductCard, scores []productRerankScore, values map[string]string) []domain.ProductCard {
	if len(products) == 0 || len(scores) == 0 {
		return products
	}
	minScore := floatFromMap(values, "retrieval.product.rerank.model_min_score", 0.50)
	maxDelta := floatFromMap(values, "retrieval.product.rerank.model_max_score_delta", 0.12)
	topScore := scores[0].Score
	threshold := minScore
	if maxDelta > 0 && topScore-maxDelta > threshold {
		threshold = topScore - maxDelta
	}
	allowed := make(map[string]bool, len(scores))
	for _, score := range scores {
		if score.Score >= threshold {
			allowed[score.ProductID] = true
		}
	}
	filtered := make([]domain.ProductCard, 0, len(products))
	for _, product := range products {
		if allowed[product.ProductID] {
			filtered = append(filtered, product)
		}
	}
	return filtered
}

func (r *Runtime) rerankProductsByRule(query string, products []domain.ProductCard, structured productSearchStructuredArguments, values map[string]string) productRerankResult {
	result := productRerankResult{Products: products, Enabled: true, Provider: "rule"}
	type scoredProduct struct {
		product domain.ProductCard
		score   productRerankScore
		index   int
	}
	genericTerms := values["retrieval.rerank.generic_terms"]
	terms := productRelevanceTerms(query, genericTerms)
	weights := productRerankWeights{
		QueryTerm:   floatFromMap(values, "retrieval.product.rerank.weight.query_term", 6),
		Constraint:  floatFromMap(values, "retrieval.product.rerank.weight.constraint", 12),
		Brand:       floatFromMap(values, "retrieval.product.rerank.weight.brand", 18),
		Category:    floatFromMap(values, "retrieval.product.rerank.weight.category", 10),
		QueryPhrase: floatFromMap(values, "retrieval.product.rerank.weight.query_phrase", 2),
	}
	scored := make([]scoredProduct, 0, len(products))
	for index, product := range products {
		score := scoreProductForRerank(query, terms, product, structured.Constraints, weights, index)
		scored = append(scored, scoredProduct{product: product, score: score, index: index})
	}
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score.Score == scored[j].score.Score {
			return scored[i].index < scored[j].index
		}
		return scored[i].score.Score > scored[j].score.Score
	})
	maxCandidates := intFromMap(values, "retrieval.product.rerank.max_candidates", len(scored))
	if maxCandidates <= 0 || maxCandidates > len(scored) {
		maxCandidates = len(scored)
	}
	out := make([]domain.ProductCard, 0, len(scored))
	scores := make([]productRerankScore, 0, len(scored))
	for i, item := range scored {
		item.score.Index = i
		scores = append(scores, item.score)
		if i >= maxCandidates {
			continue
		}
		out = append(out, item.product)
	}
	result.Products = out
	result.Scores = scores
	result.Enabled = true
	return result
}

type productRerankWeights struct {
	QueryTerm   float64
	Constraint  float64
	Brand       float64
	Category    float64
	QueryPhrase float64
}

func scoreProductForRerank(query string, queryTerms []string, product domain.ProductCard, constraints productSearchArguments, weights productRerankWeights, index int) productRerankScore {
	text := strings.ToLower(productSearchText(product))
	name := strings.ToLower(product.Name)
	brand := strings.ToLower(product.Brand)
	category := strings.ToLower(product.CategoryID)
	score := 0.0
	reasons := make([]string, 0, 6)
	for _, term := range queryTerms {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.QueryTerm
		reasons = append(reasons, "query_term:"+term)
		if strings.Contains(name, term) {
			score += weights.QueryTerm * 0.5
			reasons = append(reasons, "title:"+term)
		}
	}
	for _, term := range constraints.Brands {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.Constraint
		reasons = append(reasons, "constraint:"+term)
		if strings.Contains(brand, term) {
			score += weights.Brand
			reasons = append(reasons, "brand:"+term)
		}
	}
	for _, term := range constraints.Categories {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.Constraint + weights.Category
		reasons = append(reasons, "category:"+term)
		if strings.Contains(category, term) {
			score += weights.Category
		}
	}
	for _, term := range constraints.Terms {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || !strings.Contains(text, term) {
			continue
		}
		score += weights.Constraint
		reasons = append(reasons, "constraint:"+term)
	}
	query = strings.TrimSpace(strings.ToLower(query))
	if query != "" && strings.Contains(text, query) {
		score += weights.QueryPhrase
		reasons = append(reasons, "query_phrase")
	}
	if len(reasons) == 0 {
		reasons = append(reasons, "original_order")
	}
	return productRerankScore{ProductID: product.ProductID, Score: score, Reasons: reasons, Index: index}
}

func productRerankDocument(product domain.ProductCard) string {
	parts := []string{
		"product_id: " + product.ProductID,
		"name: " + product.Name,
		"brand: " + product.Brand,
		"price: " + product.Price,
		"category_id: " + product.CategoryID,
		"merchant: " + product.MerchantName,
		"stock_status: " + product.StockStatus,
		"merchant_id: " + product.MerchantID,
		"risk_notes: " + strings.Join(product.RiskNotes, "；"),
	}
	if len(product.Tags) > 0 {
		parts = append(parts, "tags: "+strings.Join(product.Tags, "、"))
	}
	if len(product.SellingPoints) > 0 {
		parts = append(parts, "selling_points: "+strings.Join(product.SellingPoints, "、"))
	}
	if strings.TrimSpace(product.RecommendReason) != "" {
		parts = append(parts, "recommend_reason: "+product.RecommendReason)
	}
	return strings.Join(parts, "\n")
}

func rerankQuery(query string, structured productSearchStructuredArguments) string {
	parts := []string{"召回关键词（无可信原文的兼容输入）：" + strings.TrimSpace(query)}
	if !emptyProductSearchArguments(structured.Constraints) {
		raw, _ := json.Marshal(structured.Constraints)
		parts = append(parts, "正向约束："+string(raw))
	}
	if !emptyProductSearchArguments(structured.Negative) {
		raw, _ := json.Marshal(structured.Negative)
		parts = append(parts, "负向约束："+string(raw))
	}
	return strings.Join(parts, "\n")
}

func filterProductsByStructuredNegative(products []domain.ProductCard, negative productSearchArguments) ([]domain.ProductCard, []string) {
	if len(products) == 0 || emptyProductSearchArguments(negative) {
		return products, nil
	}
	terms := append(append([]string{}, negative.Brands...), append(negative.Terms, negative.Categories...)...)
	allowed := make([]domain.ProductCard, 0, len(products))
	dropped := make([]string, 0)
	for _, product := range products {
		text := strings.ToLower(productSearchText(product))
		blocked := false
		for _, term := range terms {
			if strings.TrimSpace(term) != "" && exactPreferenceTerm(text, term) {
				blocked = true
				break
			}
		}
		if blocked {
			dropped = append(dropped, product.ProductID)
			continue
		}
		allowed = append(allowed, product)
	}
	return allowed, dropped
}

func productRelevanceTerms(query string, genericConfig string) []string {
	lower := strings.ToLower(query)
	generic := map[string]bool{
		"推荐": true, "怎么选": true, "好用": true, "商品": true, "产品": true, "一下": true, "几个": true, "一款": true, "适合": true,
	}
	for _, term := range strings.FieldsFunc(genericConfig, func(r rune) bool {
		return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n' || r == ' '
	}) {
		term = strings.TrimSpace(strings.ToLower(term))
		if term != "" {
			generic[term] = true
		}
	}
	out := make([]string, 0)
	seen := map[string]bool{}
	fieldTerms := strings.Fields(lower)
	for _, term := range fieldTerms {
		fieldTerms = append(fieldTerms, stripProductGenericAffix(term, generic)...)
	}
	for _, term := range append(fieldTerms, rag.QueryTerms(query)...) {
		term = strings.TrimSpace(strings.ToLower(term))
		if term == "" || seen[term] || generic[term] {
			continue
		}
		if strings.HasSuffix(term, "推") && strings.Contains(lower, term+"荐") {
			continue
		}
		containsGeneric := false
		for item := range generic {
			if item != "" && strings.Contains(term, item) {
				containsGeneric = true
				break
			}
		}
		if containsGeneric && len([]rune(term)) > 2 {
			continue
		}
		seen[term] = true
		out = append(out, term)
	}
	return removeCoveredProductRelevanceTerms(out, generic)
}

func stripProductGenericAffix(term string, generic map[string]bool) []string {
	out := make([]string, 0, 2)
	for item := range generic {
		if item == "" {
			continue
		}
		if strings.HasSuffix(term, item) {
			value := strings.TrimSpace(strings.TrimSuffix(term, item))
			if value != "" {
				out = append(out, value)
			}
		}
		if strings.HasPrefix(term, item) {
			value := strings.TrimSpace(strings.TrimPrefix(term, item))
			if value != "" {
				out = append(out, value)
			}
		}
	}
	return out
}

func removeCoveredProductRelevanceTerms(terms []string, generic map[string]bool) []string {
	if len(terms) <= 1 {
		return terms
	}
	out := make([]string, 0, len(terms))
	for _, term := range terms {
		covered := false
		termRunes := len([]rune(term))
		for _, other := range terms {
			if term == other {
				continue
			}
			if containsProductGenericTerm(other, generic) {
				continue
			}
			if termRunes < len([]rune(other)) && strings.Contains(other, term) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, term)
		}
	}
	return out
}

func containsProductGenericTerm(term string, generic map[string]bool) bool {
	for item := range generic {
		if item != "" && strings.Contains(term, item) {
			return true
		}
	}
	return false
}

func productEvidenceCount(text string, terms []string) int {
	text = strings.ToLower(text)
	count := 0
	for _, term := range terms {
		if strings.Contains(text, strings.ToLower(term)) {
			count++
		}
	}
	return count
}

func productSearchText(product domain.ProductCard) string {
	parts := []string{
		product.ProductID,
		product.Name,
		product.Brand,
		product.CategoryID,
		product.MerchantName,
		product.RecommendReason,
	}
	parts = append(parts, product.Tags...)
	parts = append(parts, product.SellingPoints...)
	parts = append(parts, product.RiskNotes...)
	return strings.ToLower(strings.Join(parts, "\n"))
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func productCardIDs(products []domain.ProductCard) []string {
	ids := make([]string, 0, len(products))
	for _, product := range products {
		if strings.TrimSpace(product.ProductID) != "" {
			ids = append(ids, product.ProductID)
		}
	}
	return ids
}

func traceRerankScores(scores []productRerankScore, limit int) []map[string]any {
	if limit <= 0 || limit > len(scores) {
		limit = len(scores)
	}
	out := make([]map[string]any, 0, limit)
	for _, score := range scores[:limit] {
		out = append(out, map[string]any{
			"product_id": score.ProductID,
			"score":      score.Score,
			"reasons":    score.Reasons,
			"rank":       score.Index + 1,
		})
	}
	return out
}

func limitProductCards(products []domain.ProductCard, limit int) []domain.ProductCard {
	if limit <= 0 || limit >= len(products) {
		return products
	}
	return products[:limit]
}

func productSearchMessage(status string, count int) string {
	switch status {
	case relevanceOK:
		return fmt.Sprintf("检索到 %d 个相关商品", count)
	case relevanceWeak:
		return "检索到弱相关候选，但没有达到可推荐要求"
	case relevanceNoMatch:
		return "没有检索到匹配商品"
	default:
		return fmt.Sprintf("检索到 %d 个商品", count)
	}
}

func boolFromMap(values map[string]string, key string, fallback bool) bool {
	if value, ok := values[key]; ok {
		return parseBool(value, fallback)
	}
	return fallback
}

func intFromMap(values map[string]string, key string, fallback int) int {
	value := strings.TrimSpace(values[key])
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func floatFromMap(values map[string]string, key string, fallback float64) float64 {
	value := strings.TrimSpace(values[key])
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}

func rawArgs(values map[string]any) json.RawMessage {
	bytes, _ := json.Marshal(values)
	return bytes
}

func parseQuantityArgument(value any, fallback int) int {
	switch typed := value.(type) {
	case float64:
		if typed > 0 {
			return int(typed)
		}
	case int:
		if typed > 0 {
			return typed
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil && parsed > 0 {
			return parsed
		}
	}
	return fallback
}

func knowledgeEvidenceLimited(observation toolObservation) bool {
	report, ok := observation.Result["evidence_budget"].(rag.EvidenceReport)
	return ok && report.Limited
}

func toolTraceStatus(observation toolObservation) string {
	if status, ok := observation.Result["execution_status"].(string); observation.Tool == toolSearchKnowledge && ok {
		return status
	}
	return traceStatus(observation.OK)
}
