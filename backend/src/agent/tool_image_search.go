package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/imagevector"
	"github.com/LYP-leo/xzxg-shop/backend/src/objectstore"
)

// Optional internal dependency seams. Production defaults remain the existing
// embedder/MinIO implementations; tests use in-memory objects and fake vectors.
type imageToolDependencies struct {
	Embedder   imagevector.Embedder
	ReadObject func(context.Context, string) (io.ReadCloser, error)
}

type imageToolSource struct {
	FileID    string
	ObjectKey string
	ImageURL  string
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
	products, searchErr := r.storeDependencies().catalog.SearchProductsByImageVector(ctx, vector, limit)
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
