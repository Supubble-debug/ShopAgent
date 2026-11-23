package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
)

func TestKnowledgeCoverageFinalOpportunity(t *testing.T) {
	spy := newReadToolSpy()
	r := readRuntime(spy)
	r.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
	calls := 0
	var finalInput string
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		calls++
		var v struct {
			Messages []ChatMessage `json:"messages"`
		}
		json.NewDecoder(req.Body).Decode(&v)
		if calls <= maxReactSteps {
			return readModelResponse(fmt.Sprintf(`{"type":"tool_call","tool":"search_knowledge","arguments":{"query":"范围%d","product_id":"p_target_%d"}}`, calls, calls)), nil
		}
		b, _ := json.Marshal(v.Messages)
		finalInput = string(b)
		return readModelResponse("<final>已保留已知事实，当前资料不足以量化比较。</final>"), nil
	})
	result, err := r.runReactAgent(context.Background(), domain.AgentRun{RunID: "test", AccountID: "a"}, readToolPlan(toolSearchProducts), "比较两个芯片的量化差异", nil, func(domain.SSEEvent) error { return nil })
	if err != nil || calls != maxReactSteps+1 || result.Generation.GenerationStatus != "success" || strings.Contains(result.LastText, safeGenerationFallback) {
		t.Fatalf("calls=%d result=%+v error=%v", calls, result, err)
	}
	if !strings.Contains(finalInput, "p_target_6") {
		t.Fatal("last tool observation never reached final model", finalInput)
	}
}

func TestKnowledgeCoverageLayeredBudgetDoesNotRestart(t *testing.T) {
	plan := rag.DefaultRetrievalPlan("新表述")
	plan.ProductID = "p_scoped"
	result := domain.RetrievalResult{ExecutionStatus: "ok", EvidenceStatus: "no_match", Coverage: &domain.KnowledgeCoverage{Partial: true, Queries: 6, MaxQueries: 6}, Channels: map[string]domain.RetrievalChannel{"keyword": {Status: "ok"}, "scope": {Status: "ok", Count: 1}}}
	if scopedKnowledgeReadNeeded(plan, result) {
		t.Fatal("layered lookup budget would be silently reset by legacy fallback")
	}
}
