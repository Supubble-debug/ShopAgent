package httpapi

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func (s *Server) handleListAdminAccounts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListAccountsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleUpdateAdminAccount(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	accountID := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/accounts/")
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if !allowedAccountStatus(request.Status) {
		writeError(w, http.StatusBadRequest, "bad_status", "账号状态不合法")
		return
	}
	account, ok := s.store.UpdateAccountStatus(r.Context(), accountID, request.Status)
	if !ok {
		writeError(w, http.StatusNotFound, "account_not_found", "账号不存在")
		return
	}
	writeJSON(w, http.StatusOK, account)
}

func (s *Server) handleListAdminConfigs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	all := s.configs.List(r.Context(), false)
	itemsForPage := make([]domain.AppConfig, 0, len(all))
	for _, item := range all {
		if item.Domain == "prompt" || strings.HasPrefix(item.ConfigKey, "agent.prompt.") {
			continue
		}
		itemsForPage = append(itemsForPage, item)
	}
	items, total := paginateList(itemsForPage, page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleUpdateAdminConfig(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	configKey := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/configs/")
	if configKey == "" || strings.Contains(configKey, "/") {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	var request struct {
		Value       string `json:"value"`
		ValueType   string `json:"value_type"`
		Description string `json:"description"`
		IsSecret    *bool  `json:"is_secret"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	isSecret := strings.Contains(strings.ToLower(configKey), "key") || strings.Contains(strings.ToLower(configKey), "secret")
	if request.IsSecret != nil {
		isSecret = *request.IsSecret
	}
	if isSecret && request.Value == "******" {
		for _, existing := range s.configs.List(r.Context(), true) {
			if existing.ConfigKey == configKey {
				request.Value = existing.ConfigValue
				break
			}
		}
	}
	config, err := s.configs.Upsert(r.Context(), domain.AppConfigInput{
		ConfigKey:   configKey,
		ConfigValue: request.Value,
		ValueType:   request.ValueType,
		Description: request.Description,
		IsSecret:    isSecret,
	})
	if err != nil {
		s.logger.Error("update app config failed", "error", err, "config_key", configKey)
		writeError(w, http.StatusInternalServerError, "update_config_failed", "更新配置失败")
		return
	}
	if config.IsSecret && config.ConfigValue != "" {
		config.ConfigValue = "******"
	}
	writeJSON(w, http.StatusOK, config)
}

func (s *Server) handleListAdminPrompts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListAgentPromptsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, map[string]any{
		"items":           items,
		"page":            page,
		"page_size":       pageSize,
		"total":           total,
		"publish_records": s.store.ListAgentPromptPublishRecords(r.Context(), "", 20),
	})
}

func (s *Server) handleAdminPromptAction(w http.ResponseWriter, r *http.Request) {
	account, ok := s.requireAdmin(w, r)
	if !ok {
		return
	}
	promptKey, publish, ok := splitAdminPromptPath(r.URL.Path)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	if publish {
		s.handlePublishAdminPrompt(w, r, account, promptKey)
		return
	}
	if r.Method != http.MethodPatch {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "请求方法不支持")
		return
	}
	var request struct {
		Title       string `json:"title"`
		Content     string `json:"content"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	prompt, err := s.store.SaveAgentPromptDraft(r.Context(), domain.AgentPromptInput{
		PromptKey:   promptKey,
		Title:       request.Title,
		Content:     request.Content,
		Description: request.Description,
		CreatedBy:   account.AccountID,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "save_prompt_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, prompt)
}

func (s *Server) handlePublishAdminPrompt(w http.ResponseWriter, r *http.Request, account domain.Account, promptKey string) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "请求方法不支持")
		return
	}
	prompt, record, err := s.store.PublishAgentPrompt(r.Context(), promptKey, account.AccountID, "database")
	if err != nil {
		writeError(w, http.StatusBadRequest, "publish_prompt_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"prompt": prompt, "record": record})
}

func (s *Server) handleAdminVectorStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	writeJSON(w, http.StatusOK, s.store.VectorIndexStatus(r.Context()))
}

func (s *Server) handleListAdminAgentRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListAgentRunsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleAdminAgentRunTrace(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	runID, ok := splitAdminRunTracePath(r.URL.Path)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", "接口不存在")
		return
	}
	events := s.store.ListAgentTraceByRun(r.Context(), runID)
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
}

func (s *Server) handleAdminEvalDashboard(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	datasets := listEvalDatasets()
	reports := listEvalReports()
	writeJSON(w, http.StatusOK, map[string]any{
		"tools":    evalToolSuites(datasets, reports),
		"datasets": datasets,
		"reports":  reports,
	})
}

func (s *Server) handleAdminEvalReportDetail(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	reportID := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/evals/reports/")
	reportID = strings.Trim(reportID, "/")
	if reportID == "" || strings.Contains(reportID, "..") {
		writeError(w, http.StatusBadRequest, "bad_report_id", "报告 ID 不合法")
		return
	}
	parts := strings.Split(reportID, "/")
	if len(parts) != 2 {
		writeError(w, http.StatusBadRequest, "bad_report_id", "报告 ID 应为 run/file")
		return
	}
	reportPath := projectPath("quality", "reports", parts[0], parts[1]+".json")
	raw, err := os.ReadFile(reportPath)
	if err != nil {
		writeError(w, http.StatusNotFound, "report_not_found", "测评报告不存在")
		return
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeError(w, http.StatusInternalServerError, "bad_report", "测评报告 JSON 不合法")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":      reportID,
		"path":    filepath.ToSlash(reportPath),
		"summary": evalReportSummary(payload),
		"results": reportResults(payload),
		"raw":     evalReportSummary(payload),
	})
}

type adminEvalDataset struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	CaseCount int       `json:"case_count"`
	UpdatedAt time.Time `json:"updated_at"`
}

type adminEvalReport struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	Dataset     string    `json:"dataset"`
	Path        string    `json:"path"`
	GeneratedAt time.Time `json:"generated_at"`
	Total       int       `json:"total"`
	Evaluated   int       `json:"evaluated"`
	Hits        int       `json:"hits"`
	PassRate    float64   `json:"pass_rate"`
}

type adminEvalToolSuite struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Scope          string `json:"scope"`
	DatasetID      string `json:"dataset_id"`
	LatestReportID string `json:"latest_report_id"`
	Command        string `json:"command"`
}

func listEvalDatasets() []adminEvalDataset {
	root := projectPath("quality", "data", "eval")
	entries, err := os.ReadDir(root)
	if err != nil {
		return []adminEvalDataset{}
	}
	items := make([]adminEvalDataset, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(root, entry.Name())
		info, _ := entry.Info()
		id := strings.TrimSuffix(entry.Name(), ".jsonl")
		items = append(items, adminEvalDataset{
			ID:        id,
			Type:      evalTypeFromDataset(id),
			Name:      evalDatasetName(id),
			Path:      filepath.ToSlash(path),
			CaseCount: countJSONLLines(path),
			UpdatedAt: fileModTime(info),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items
}

func listEvalReports() []adminEvalReport {
	root := projectPath("quality", "reports")
	entries, err := os.ReadDir(root)
	if err != nil {
		return []adminEvalReport{}
	}
	items := make([]adminEvalReport, 0)
	for _, runDir := range entries {
		if !runDir.IsDir() {
			continue
		}
		reportDir := filepath.Join(root, runDir.Name())
		files, err := os.ReadDir(reportDir)
		if err != nil {
			continue
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") {
				continue
			}
			path := filepath.Join(reportDir, file.Name())
			if report, ok := readEvalReport(path, runDir.Name()); ok {
				items = append(items, report)
			}
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].GeneratedAt.After(items[j].GeneratedAt) })
	if len(items) > 50 {
		items = items[:50]
	}
	return items
}

func readEvalReport(path string, runID string) (adminEvalReport, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return adminEvalReport{}, false
	}
	var payload struct {
		Type              string  `json:"type"`
		Dataset           string  `json:"dataset"`
		GeneratedAt       string  `json:"generated_at"`
		TotalCases        int     `json:"total_cases"`
		Total             int     `json:"total"`
		Evaluated         int     `json:"evaluated"`
		Hits              int     `json:"hits"`
		RecallCaseHitRate float64 `json:"recall_case_hit_rate"`
		HitRateAtK        float64 `json:"hit_rate_at_k"`
		Accuracy          float64 `json:"accuracy"`
		PassRate          float64 `json:"pass_rate"`
		Variants          []struct {
			Variant    string  `json:"variant"`
			Total      int     `json:"total"`
			Hits       int     `json:"hits"`
			HitRateAtK float64 `json:"hit_rate_at_k"`
			MRR        float64 `json:"mrr"`
		} `json:"variants"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return adminEvalReport{}, false
	}
	generatedAt, _ := time.Parse(time.RFC3339, payload.GeneratedAt)
	passRate := payload.PassRate
	if passRate == 0 {
		passRate = payload.Accuracy
	}
	if passRate == 0 {
		passRate = payload.RecallCaseHitRate
	}
	if passRate == 0 {
		passRate = payload.HitRateAtK
	}
	total := payload.Total
	if total == 0 {
		total = payload.TotalCases
	}
	evaluated := payload.Evaluated
	hits := payload.Hits
	if len(payload.Variants) > 0 {
		best := payload.Variants[0]
		for _, variant := range payload.Variants[1:] {
			if variant.HitRateAtK > best.HitRateAtK || (variant.HitRateAtK == best.HitRateAtK && variant.MRR > best.MRR) {
				best = variant
			}
		}
		if total == 0 {
			total = best.Total
		}
		evaluated = best.Total
		hits = best.Hits
		passRate = best.HitRateAtK
	}
	return adminEvalReport{
		ID:          runID + "/" + strings.TrimSuffix(filepath.Base(path), ".json"),
		Type:        payload.Type,
		Dataset:     payload.Dataset,
		Path:        filepath.ToSlash(path),
		GeneratedAt: generatedAt,
		Total:       total,
		Evaluated:   evaluated,
		Hits:        hits,
		PassRate:    passRate,
	}, true
}

func evalReportSummary(payload map[string]any) map[string]any {
	summary := map[string]any{
		"type":                                payload["type"],
		"dataset":                             payload["dataset"],
		"generated_at":                        payload["generated_at"],
		"total":                               firstAny(payload["total"], payload["total_cases"]),
		"evaluated":                           payload["evaluated"],
		"hits":                                payload["hits"],
		"correct":                             payload["correct"],
		"accuracy":                            payload["accuracy"],
		"hit_rate_at_k":                       payload["hit_rate_at_k"],
		"mrr":                                 payload["mrr"],
		"by_query_type":                       payload["by_query_type"],
		"by_group":                            payload["by_group"],
		"by_case_type":                        payload["by_case_type"],
		"latency_ms":                          payload["latency_ms"],
		"image_total_duration_ms_p95":         payload["image_total_duration_ms_p95"],
		"image_download_duration_ms_p95":      payload["image_download_duration_ms_p95"],
		"image_embedding_duration_ms_p95":     payload["image_embedding_duration_ms_p95"],
		"image_vector_search_duration_ms_p95": payload["image_vector_search_duration_ms_p95"],
		"image_rerank_duration_ms_p95":        payload["image_rerank_duration_ms_p95"],
		"pass_rate":                           firstNumber(payload["pass_rate"], payload["accuracy"], payload["hit_rate_at_k"], payload["recall_case_hit_rate"]),
	}
	variants := evalReportVariants(payload)
	if len(variants) > 0 {
		summary["variants"] = variants
		if best := bestEvalVariant(variants); best != nil {
			summary["evaluated"] = best["total"]
			summary["hits"] = best["hits"]
			summary["hit_rate_at_k"] = best["hit_rate_at_k"]
			summary["mrr"] = best["mrr"]
			summary["pass_rate"] = firstNumber(best["hit_rate_at_k"])
			summary["by_query_type"] = best["by_query_type"]
		}
	}
	return summary
}

func firstAny(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func evalReportVariants(payload map[string]any) []map[string]any {
	rawVariants, ok := payload["variants"].([]any)
	if !ok {
		return nil
	}
	variants := make([]map[string]any, 0, len(rawVariants))
	for _, raw := range rawVariants {
		variant, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		variants = append(variants, variant)
	}
	return variants
}

func bestEvalVariant(variants []map[string]any) map[string]any {
	if len(variants) == 0 {
		return nil
	}
	best := variants[0]
	for _, variant := range variants[1:] {
		if firstNumber(variant["hit_rate_at_k"]) > firstNumber(best["hit_rate_at_k"]) ||
			(firstNumber(variant["hit_rate_at_k"]) == firstNumber(best["hit_rate_at_k"]) && firstNumber(variant["mrr"]) > firstNumber(best["mrr"])) {
			best = variant
		}
	}
	return best
}

func reportResults(payload map[string]any) []any {
	results, ok := payload["results"].([]any)
	if ok {
		return results
	}
	if best := bestEvalVariant(evalReportVariants(payload)); best != nil {
		if results, ok := best["results"].([]any); ok {
			return results
		}
	}
	return nil
}

func firstNumber(values ...any) float64 {
	for _, value := range values {
		if number, ok := value.(float64); ok && number != 0 {
			return number
		}
	}
	return 0
}

func evalToolSuites(datasets []adminEvalDataset, reports []adminEvalReport) []adminEvalToolSuite {
	suites := []adminEvalToolSuite{
		{ID: "rag_retriever_eval", Name: "RAG 检索召回", Scope: "tool", DatasetID: "rag_recall_cases", Command: "node quality/evals/run_rag_recall_eval.mjs quality/data/eval/rag_recall_cases.jsonl"},
		{ID: "product_search_eval", Name: "商品召回重排", Scope: "tool", DatasetID: "rag_recall_cases", Command: "node quality/evals/run_product_search_eval.mjs quality/data/eval/rag_recall_cases.jsonl"},
		{ID: "image_search_eval", Name: "图片搜索", Scope: "tool", DatasetID: "image_search_cases", Command: "node quality/evals/run_image_search_eval.mjs quality/data/eval/image_search_cases.jsonl"},
		{ID: "intent", Name: "意图识别", Scope: "tool", DatasetID: "intent_cases", Command: "node quality/evals/run_intent_eval.mjs quality/data/eval/intent_cases.jsonl"},
		{ID: "non_guide_intent", Name: "非导购服务域识别", Scope: "tool", DatasetID: "non_guide_intent_cases", Command: "node quality/evals/run_intent_eval.mjs quality/data/eval/non_guide_intent_cases.jsonl"},
		{ID: "agent_e2e", Name: "导购 Agent 端到端", Scope: "agent", DatasetID: "agent_e2e_queries", Command: "node quality/evals/run_agent_e2e.mjs quality/data/eval/agent_e2e_queries.jsonl"},
		{ID: "agent_no_inventory", Name: "Agent 无库存误挂品", Scope: "agent", DatasetID: "agent_no_inventory_cases", Command: "node quality/evals/run_agent_e2e.mjs quality/data/eval/agent_no_inventory_cases.jsonl"},
	}
	datasetSet := make(map[string]bool, len(datasets))
	for _, item := range datasets {
		datasetSet[item.ID] = true
	}
	for i := range suites {
		if !datasetSet[suites[i].DatasetID] {
			suites[i].DatasetID = ""
		}
		for _, report := range reports {
			if report.Type == suites[i].ID || strings.Contains(report.Type, suites[i].ID) || sameEvalFamily(report.Type, suites[i].ID) {
				suites[i].LatestReportID = report.ID
				break
			}
		}
	}
	return suites
}

func sameEvalFamily(reportType string, suiteID string) bool {
	if strings.HasPrefix(reportType, "rag_") && strings.HasPrefix(suiteID, "rag_") {
		return true
	}
	if strings.HasPrefix(reportType, "intent") && strings.HasPrefix(suiteID, "intent") {
		return true
	}
	if strings.HasPrefix(reportType, "image_search") && strings.HasPrefix(suiteID, "image_search") {
		return true
	}
	return false
}

func evalTypeFromDataset(id string) string {
	switch {
	case strings.Contains(id, "no_inventory"):
		return "agent_no_inventory"
	case strings.Contains(id, "rag"):
		return "rag_recall"
	case strings.Contains(id, "intent"):
		return "intent"
	case strings.Contains(id, "image_search"):
		return "image_search_eval"
	case strings.Contains(id, "agent"):
		return "agent_e2e"
	default:
		return "custom"
	}
}

func evalDatasetName(id string) string {
	switch id {
	case "rag_recall_cases":
		return "RAG 召回测试集"
	case "intent_cases":
		return "意图识别测试集"
	case "image_search_cases":
		return "图片搜索测试集"
	case "agent_e2e_queries":
		return "Agent 端到端测试集"
	case "agent_no_inventory_cases":
		return "Agent 无库存误挂品测试集"
	default:
		return id
	}
}

func projectPath(parts ...string) string {
	path := filepath.Join(parts...)
	if _, err := os.Stat(path); err == nil {
		return path
	}
	current, err := os.Getwd()
	if err != nil {
		return filepath.Join(append([]string{".."}, parts...)...)
	}
	for {
		candidate := filepath.Join(append([]string{current}, parts...)...)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}
	return filepath.Join(append([]string{".."}, parts...)...)
}

func countJSONLLines(path string) int {
	file, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer file.Close()
	count := 0
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			count++
		}
	}
	return count
}

func fileModTime(info os.FileInfo) time.Time {
	if info == nil {
		return time.Time{}
	}
	return info.ModTime()
}

func (s *Server) handleListAdminDocuments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListAllDocumentsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleListAdminOrders(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListAllOrdersPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleUpdateAdminOrder(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	orderID := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/orders/")
	orderID = strings.Trim(orderID, "/")
	if orderID == "" {
		writeError(w, http.StatusBadRequest, "empty_order_id", "订单 ID 不能为空")
		return
	}
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if !allowedOrderStatus(request.Status) {
		writeError(w, http.StatusBadRequest, "bad_status", "订单状态不合法")
		return
	}
	order, ok := s.store.UpdateOrderStatus(r.Context(), "", orderID, request.Status)
	if !ok {
		writeError(w, http.StatusConflict, "order_status_update_failed", "订单不存在或当前状态不允许更新")
		return
	}
	writeJSON(w, http.StatusOK, order)
}

func (s *Server) handleListAdminPromotions(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListPromotionsPage(r.Context(), "", page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleCreateAdminPromotion(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	var request domain.PromotionRuleInput
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	promotion, err := s.store.CreatePromotion(r.Context(), request)
	if err != nil {
		writeError(w, http.StatusBadRequest, "create_promotion_failed", "创建促销失败")
		return
	}
	writeJSON(w, http.StatusOK, promotion)
}

func (s *Server) handleUpdateAdminPromotion(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	promotionID := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/promotions/")
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if !allowedEnabledStatus(request.Status) {
		writeError(w, http.StatusBadRequest, "bad_status", "促销状态不合法")
		return
	}
	promotion, ok := s.store.UpdatePromotionStatus(r.Context(), promotionID, "", request.Status)
	if !ok {
		writeError(w, http.StatusNotFound, "promotion_not_found", "促销不存在")
		return
	}
	writeJSON(w, http.StatusOK, promotion)
}

func (s *Server) handleListAdminReviews(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListAllReviewsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleUpdateAdminReview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	reviewID := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/reviews/")
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if request.Status != "visible" && request.Status != "hidden" && request.Status != "deleted" {
		writeError(w, http.StatusBadRequest, "bad_status", "评价状态不合法")
		return
	}
	review, ok := s.store.UpdateReviewStatus(r.Context(), reviewID, request.Status)
	if !ok {
		writeError(w, http.StatusNotFound, "review_not_found", "评价不存在")
		return
	}
	writeJSON(w, http.StatusOK, review)
}

func (s *Server) handleListAdminProducts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page := readPositiveIntQuery(r, "page", 1, 1, 100000)
	pageSize := readPositiveIntQuery(r, "page_size", 10, 1, 100)
	items, total := s.store.ListAllProductsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleListAdminMerchants(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	page, pageSize := readPagination(r)
	items, total := s.store.ListAllMerchantsPage(r.Context(), page, pageSize)
	writeJSON(w, http.StatusOK, pagedPayload(items, page, pageSize, total))
}

func (s *Server) handleUpdateAdminProduct(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	productID := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/products/")
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if !allowedProductStatus(request.Status) {
		writeError(w, http.StatusBadRequest, "bad_status", "商品状态不合法")
		return
	}
	product, ok := s.store.UpdateProductStatus(r.Context(), "", productID, request.Status)
	if !ok {
		writeError(w, http.StatusNotFound, "product_not_found", "商品不存在")
		return
	}
	writeJSON(w, http.StatusOK, product)
}

func (s *Server) handleUpdateAdminMerchant(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAdmin(w, r); !ok {
		return
	}
	merchantID := strings.TrimPrefix(r.URL.Path, "/api/v1/admin/merchants/")
	var request struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "请求 JSON 不合法")
		return
	}
	if !allowedMerchantStatus(request.Status) {
		writeError(w, http.StatusBadRequest, "bad_status", "商家状态不合法")
		return
	}
	merchant, ok := s.store.UpdateMerchantStatus(r.Context(), merchantID, request.Status)
	if !ok {
		writeError(w, http.StatusNotFound, "merchant_not_found", "商家不存在")
		return
	}
	writeJSON(w, http.StatusOK, merchant)
}

func splitAdminRunTracePath(path string) (string, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/admin/agent/runs/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] != "trace" {
		return "", false
	}
	return parts[0], true
}

func splitAdminPromptPath(path string) (string, bool, bool) {
	rest := strings.TrimPrefix(path, "/api/v1/admin/prompts/")
	parts := strings.Split(rest, "/")
	if len(parts) == 1 && parts[0] != "" {
		key, err := url.PathUnescape(parts[0])
		return key, false, err == nil
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] == "publish" {
		key, err := url.PathUnescape(parts[0])
		return key, true, err == nil
	}
	return "", false, false
}
