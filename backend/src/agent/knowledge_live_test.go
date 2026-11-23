package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

// Explicit opt-in only: ordinary regression tests never spend provider credits.
// This tests generation with actual tool evidence, independently of planner/tool selection.
func TestKnowledgeLiveGeneration(t *testing.T) {
	if os.Getenv("SHOPAGENT_RAG_LIVE") != "1" {
		t.Skip("explicit SHOPAGENT_RAG_LIVE=1 required for a paid provider call")
	}
	db := ragtest.Open(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s := store.NewMySQLStore(db)
	configs := configcenter.NewNacosCenter(env("NACOS_ADDR", "http://127.0.0.1:8848"), env("NACOS_NAMESPACE", ""), env("NACOS_GROUP", "XZXG_SHOP"), env("NACOS_DATA_ID", "xzxg-shop-app-config.json"), nil)
	r := NewRuntime(s, configs, slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeConfigFromEnv())
	r.refreshDynamicConfig(ctx)
	if !r.llm.Enabled() {
		t.Fatal("real model is not enabled or its key was not loaded")
	}
	fact := "整鞋保修两年，鞋带仅保修三个月"
	content := strings.Repeat("外", 399) + fact + strings.Repeat("观", 600-399-len([]rune(fact)))
	_, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "保修验收资料", DocType: "manual", Content: content})
	if err != nil {
		t.Fatal("isolated fixture persistence failed")
	}
	observation := r.toolSearchKnowledge(ctx, json.RawMessage(`{"query":"鞋带"}`))
	actual := observationForModel(observation)
	if !observation.OK || !strings.Contains(actual, fact) {
		t.Fatal("actual tool evidence missing warranty facts")
	}
	query := "资料中的整鞋和鞋带分别保修多久？请分别说明适用对象和限制，并引用 chunk_id。"
	messages := []ChatMessage{
		{Role: "system", Content: "你是商品资料问答助手。只根据工具结果中的 content 原文回答，snippet 只是界面预览。未知信息不能编造。保留原文中的条件与例外，并引用资料 chunk_id。"},
		{Role: "user", Content: query},
		{Role: "user", Content: "Observation:\n" + actual},
	}
	model := r.answerModelForPlan(ctx, runPlan{Route: "non_guide", Intent: "after_sales_service"})
	started := time.Now()
	answer, callErr := r.llm.Complete(ctx, model, messages, 0)
	baseURL, _ := url.Parse(r.llm.Config().BaseURL)
	passed := callErr == nil && strings.Contains(answer, "整鞋") && strings.Contains(answer, "鞋带") &&
		(strings.Contains(answer, "两年") || strings.Contains(answer, "2年") || strings.Contains(answer, "2 年")) &&
		(strings.Contains(answer, "三个月") || strings.Contains(answer, "3个月") || strings.Contains(answer, "3 个月"))
	referenced := false
	for _, id := range observation.ChunkIDs {
		if strings.Contains(answer, id) {
			referenced = true
		}
	}
	report := map[string]any{
		"verification": "real_generation_with_isolated_mysql_and_actual_tool_observation",
		"verified_at":  time.Now().UTC().Format(time.RFC3339), "model": model, "provider_host": baseURL.Hostname(),
		"duration_ms": time.Since(started).Milliseconds(), "query": query, "actual_model_messages": messages,
		"retrieval_observation": observation, "answer": answer, "facts_check_passed": passed, "chunk_reference_present": referenced,
		"evidence_fact_start_character": 400, "content_chars": 600,
		"scope": "Actual tool evidence -> real provider Complete; does not test automatic planner/tool choice or full SSE runtime",
	}
	if callErr != nil {
		code := "provider_call_failed"
		if status := regexp.MustCompile(`llm status ([0-9]{3})`).FindStringSubmatch(callErr.Error()); len(status) > 1 {
			code = "provider_http_" + status[1]
		}
		report["error_code"] = code
	}
	if path := os.Getenv("SHOPAGENT_RAG_LIVE_REPORT"); path != "" {
		payload, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(path, append(payload, '\n'), 0600); err != nil {
			t.Fatal("write sanitized live report failed")
		}
	}
	if callErr != nil {
		t.Fatalf("real provider call failed: %v", report["error_code"])
	}
	t.Logf("model=%s duration_ms=%d facts_check_passed=%v chunk_reference_present=%v answer=%s", model, time.Since(started).Milliseconds(), passed, referenced, answer)
	if !passed || !referenced {
		t.Fatal("generation did not preserve both warranty terms and chunk reference; inspect sanitized report")
	}
}
