package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/imagevector"
	"github.com/LYP-leo/xzxg-shop/backend/src/objectstore"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"github.com/LYP-leo/xzxg-shop/backend/src/retrievalconfig"
)

func (s *Server) handleUploadFile(w http.ResponseWriter, r *http.Request) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	maxBytes := int64FromMap(s.configs.GetMap(r.Context()), "files.max_upload_bytes", 10<<20)
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	if err := r.ParseMultipartForm(maxBytes); err != nil {
		writeError(w, http.StatusBadRequest, "bad_multipart", "文件上传请求不合法或文件过大")
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "empty_file", "缺少 file 字段")
		return
	}
	defer file.Close()

	buffer, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "read_file_failed", "读取文件失败")
		return
	}
	if int64(len(buffer)) > maxBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", "文件超过上传大小限制")
		return
	}
	mimeType := http.DetectContentType(buffer)
	if !strings.HasPrefix(mimeType, "image/") && !strings.HasPrefix(mimeType, "application/pdf") {
		writeError(w, http.StatusBadRequest, "unsupported_file_type", "当前只支持图片和 PDF 文件")
		return
	}

	fileID := "file_" + newRequestID()
	ext := fileExtension(header.Filename, mimeType)
	now := time.Now()
	objectKey := strings.Join([]string{
		"uploads",
		account.AccountID,
		now.Format("2006"),
		now.Format("01"),
		fileID + ext,
	}, "/")
	hash := sha256.Sum256(buffer)
	storage, err := objectstore.NewMinIOFromConfig(s.configs.GetMap(r.Context()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "object_store_unavailable", "对象存储配置不可用")
		return
	}
	startedAt := time.Now()
	if _, err := storage.Put(r.Context(), objectKey, bytes.NewReader(buffer), int64(len(buffer)), mimeType); err != nil {
		s.logger.Warn("upload file to minio failed", "error", err)
		writeError(w, http.StatusBadGateway, "object_store_unavailable", "对象存储不可用")
		return
	}
	fileMeta, err := s.store.CreateStoredFile(r.Context(), domain.StoredFileInput{
		FileID:          fileID,
		AccountID:       account.AccountID,
		ObjectKey:       objectKey,
		URL:             "/api/v1/files/" + fileID,
		MimeType:        mimeType,
		SizeBytes:       int64(len(buffer)),
		ContentHash:     hex.EncodeToString(hash[:]),
		StorageProvider: "minio",
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "save_file_failed", "保存文件元数据失败")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"file":               fileMeta,
		"upload_duration_ms": time.Since(startedAt).Milliseconds(),
	})
}

func (s *Server) handleGetFile(w http.ResponseWriter, r *http.Request) {
	account, ok := accountFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	fileID := strings.TrimPrefix(r.URL.Path, "/api/v1/files/")
	fileID = strings.Trim(fileID, "/")
	if fileID == "" || strings.Contains(fileID, "..") {
		writeError(w, http.StatusBadRequest, "bad_file_id", "文件 ID 不合法")
		return
	}
	fileMeta, ok := s.store.GetStoredFile(r.Context(), fileID)
	if !ok {
		writeError(w, http.StatusNotFound, "file_not_found", "文件不存在")
		return
	}
	if fileMeta.AccountID != "" && fileMeta.AccountID != account.AccountID && account.Role != domain.AccountRoleAdmin {
		writeError(w, http.StatusForbidden, "forbidden", "无权访问该文件")
		return
	}
	storage, err := objectstore.NewMinIOFromConfig(s.configs.GetMap(r.Context()))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "object_store_unavailable", "对象存储配置不可用")
		return
	}
	object, err := storage.Get(r.Context(), fileMeta.ObjectKey)
	if err != nil {
		writeError(w, http.StatusNotFound, "object_not_found", "对象存储文件不存在")
		return
	}
	defer object.Close()
	w.Header().Set("Content-Type", fileMeta.MimeType)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if fileMeta.SizeBytes > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(fileMeta.SizeBytes, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, object)
}

func (s *Server) handleSearchImage(w http.ResponseWriter, r *http.Request) {
	if _, ok := accountFromContext(r.Context()); !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized", "请先登录")
		return
	}
	s.writeImageSearchResult(w, r)
}

func (s *Server) handleEvalImageSearch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	s.writeImageSearchResult(w, r)
}

func (s *Server) writeImageSearchResult(w http.ResponseWriter, r *http.Request) {
	startedAt := time.Now()
	var request struct {
		FileID    string `json:"file_id"`
		ObjectKey string `json:"object_key"`
		ImageURL  string `json:"image_url"`
		TopK      int    `json:"top_k"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	request.FileID = strings.TrimSpace(request.FileID)
	request.ObjectKey = strings.TrimSpace(request.ObjectKey)
	request.ImageURL = strings.TrimSpace(request.ImageURL)
	if request.FileID == "" {
		if fileID := fileIDFromAPIFileURL(request.ImageURL); fileID != "" {
			request.FileID = fileID
			request.ImageURL = ""
		}
	}
	downloadStartedAt := time.Now()
	downloadMS := int64(0)
	if request.FileID != "" {
		fileMeta, ok := s.store.GetStoredFile(r.Context(), request.FileID)
		if !ok {
			writeError(w, http.StatusNotFound, "file_not_found", "文件不存在")
			return
		}
		request.ObjectKey = fileMeta.ObjectKey
		storage, err := objectstore.NewMinIOFromConfig(s.configs.GetMap(r.Context()))
		if err != nil {
			writeError(w, http.StatusInternalServerError, "object_store_unavailable", "对象存储配置不可用")
			return
		}
		object, err := storage.Get(r.Context(), fileMeta.ObjectKey)
		if err != nil {
			writeError(w, http.StatusNotFound, "object_not_found", "对象存储文件不存在")
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(object, 1<<20))
		_ = object.Close()
		downloadMS = time.Since(downloadStartedAt).Milliseconds()
	} else if strings.TrimSpace(request.ObjectKey) != "" {
		downloadMS = time.Since(downloadStartedAt).Milliseconds()
	} else if strings.TrimSpace(request.ImageURL) != "" {
		downloadMS = time.Since(downloadStartedAt).Milliseconds()
	} else {
		writeError(w, http.StatusBadRequest, "empty_image", "file_id、object_key 或 image_url 至少传一个")
		return
	}

	embeddingStartedAt := time.Now()
	vector, err := s.imageVectorFromSearchRequest(r.Context(), request.FileID, request.ObjectKey, request.ImageURL)
	embeddingMS := time.Since(embeddingStartedAt).Milliseconds()
	if err != nil {
		writeError(w, http.StatusBadRequest, "image_embedding_failed", "图片解析失败")
		return
	}
	searchStartedAt := time.Now()
	items, searchErr := s.store.SearchProductsByImageVector(r.Context(), vector, request.TopK)
	vectorSearchMS := time.Since(searchStartedAt).Milliseconds()
	status := "matched"
	matchStatus := "ok"
	if searchErr != nil {
		status = "no_match"
		matchStatus = "image_vector_index_unavailable"
		items = []domain.ProductCard{}
	}
	if len(items) == 0 {
		status = "no_match"
		if matchStatus == "ok" {
			matchStatus = "no_vector_hit"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"relevance_status": status,
		"match_status":     matchStatus,
		"items":            items,
		"durations": map[string]int64{
			"total_ms":         time.Since(startedAt).Milliseconds(),
			"download_ms":      downloadMS,
			"embedding_ms":     embeddingMS,
			"vector_search_ms": vectorSearchMS,
			"rerank_ms":        0,
		},
	})
}

func (s *Server) imageVectorFromSearchRequest(ctx context.Context, fileID string, objectKey string, imageURL string) ([]float32, error) {
	fileID = strings.TrimSpace(fileID)
	objectKey = strings.TrimSpace(objectKey)
	imageURL = strings.TrimSpace(imageURL)
	if fileID == "" {
		if parsed := fileIDFromAPIFileURL(imageURL); parsed != "" {
			fileID = parsed
			imageURL = ""
		}
	}
	embedder := imagevector.NewEmbedderFromMap(s.configs.GetMap(ctx), "")
	if fileID != "" {
		fileMeta, ok := s.store.GetStoredFile(ctx, fileID)
		if !ok {
			return nil, errText("file not found")
		}
		objectKey = fileMeta.ObjectKey
	}
	if objectKey != "" {
		storage, err := objectstore.NewMinIOFromConfig(s.configs.GetMap(ctx))
		if err != nil {
			return nil, err
		}
		object, err := storage.Get(ctx, objectKey)
		if err != nil {
			return nil, err
		}
		defer object.Close()
		return embedder.EmbedReader(ctx, object)
	}
	return embedder.EmbedSource(ctx, imageURL)
}

func fileIDFromAPIFileURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	const marker = "/api/v1/files/"
	index := strings.Index(raw, marker)
	if index < 0 {
		return ""
	}
	rest := raw[index+len(marker):]
	if cut := strings.IndexAny(rest, "?#/"); cut >= 0 {
		rest = rest[:cut]
	}
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "file_") {
		return rest
	}
	return ""
}

func (s *Server) handleEvalIntent(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var request struct {
		Query string `json:"query"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	query := strings.TrimSpace(request.Query)
	if query == "" {
		writeError(w, http.StatusBadRequest, "empty_query", "query 不能为空")
		return
	}
	plan := s.runtime.ClassifyPlan(r.Context(), query)
	writeJSON(w, http.StatusOK, map[string]string{
		"query":           query,
		"route":           plan.Route,
		"intent":          plan.ReferenceIntent(),
		"level":           plan.Level,
		"secondary_level": plan.SecondaryLevel,
	})
}

func (s *Server) handleEvalRAGRecall(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var request struct {
		DocumentTitle string `json:"document_title"`
		DocumentID    string `json:"document_id"`
		ProductID     string `json:"product_id"`
		Keyword       string `json:"keyword"`
		Query         string `json:"query"`
		TopK          int    `json:"top_k"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	keyword := strings.TrimSpace(request.Keyword)
	if keyword == "" {
		keyword = strings.TrimSpace(request.Query)
	}
	if keyword == "" && request.DocumentTitle == "" && request.DocumentID == "" {
		writeError(w, http.StatusBadRequest, "empty_keyword", "keyword 不能为空")
		return
	}
	topK := request.TopK
	if topK <= 0 || topK > 20 {
		topK = 5
	}
	plan := s.retrievalPlan(r.Context(), keyword)
	plan.Rerank.TopK = topK
	plan.DocumentTitle = request.DocumentTitle
	plan.DocumentID = request.DocumentID
	plan.ProductID = strings.TrimSpace(request.ProductID)
	retrieval, err := s.store.SearchKnowledgeByPlan(r.Context(), plan)
	if err != nil {
		retrieval.ExecutionStatus = "error"
		retrieval.EvidenceStatus = "unknown"
	}
	items, budget := rag.SelectEvidence(retrieval.Items, plan.EvidenceMaxChars, nil)
	writeJSON(w, http.StatusOK, map[string]any{
		"document_scope": retrieval.DocumentScope, "keyword": keyword, "product_id": plan.ProductID,
		"items": items, "execution_status": retrieval.ExecutionStatus, "evidence_status": retrieval.EvidenceStatus, "channels": retrieval.Channels, "evidence_budget": budget,
	})
}

func (s *Server) handleEvalProductSearch(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	run := domain.AgentRun{AccountID: account.AccountID}
	result := s.runtime.EvaluateProductSearchArguments(r.Context(), run, json.RawMessage(raw))
	if result.Error != nil {
		writeJSON(w, http.StatusBadRequest, result)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) retrievalPlan(ctx context.Context, query string) rag.RetrievalPlan {
	plan := rag.DefaultRetrievalPlan(query)
	retrievalconfig.Apply(&plan, s.configs.GetMap(ctx))
	return plan
}

func datasetAssetRoot() string {
	if root := os.Getenv("ECOMMERCE_DATASET_ROOT"); root != "" {
		return root
	}
	return filepath.Clean(filepath.Join("..", "quality", "data", "ecommerce_agent_dataset"))
}

func int64FromMap(values map[string]string, key string, fallback int64) int64 {
	value := strings.TrimSpace(values[key])
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func fileExtension(filename string, mimeType string) string {
	if ext := strings.ToLower(filepath.Ext(filename)); ext != "" && len(ext) <= 12 {
		return ext
	}
	exts, err := mime.ExtensionsByType(mimeType)
	if err == nil && len(exts) > 0 {
		return exts[0]
	}
	return ".bin"
}
