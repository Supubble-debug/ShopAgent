package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestKnowledgeFullEvidenceMySQLToModelObservation(t *testing.T) {
	db := ragtest.Open(t)
	s := store.NewMySQLStore(db)
	ctx := context.Background()
	fact := "整鞋保修两年，鞋带仅保修三个月"
	// First fact starts at Unicode character 400, total exactly 600 characters.
	content := strings.Repeat("外", 399) + fact + strings.Repeat("观", 600-399-len([]rune(fact)))
	document, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", Title: "外观资料", DocType: "manual", Content: content})
	if err != nil {
		t.Fatal(err)
	}
	var saved, preview, docID string
	var index int
	if err := db.QueryRow("SELECT content, snippet, document_id, chunk_index FROM knowledge_chunks WHERE source = ?", document.DocumentID).Scan(&saved, &preview, &docID, &index); err != nil {
		t.Fatal(err)
	}
	if saved != content || strings.Contains(preview, fact) || docID != document.DocumentID || index != 0 {
		t.Fatal("full persistence/preview/association mismatch")
	}
	result, err := s.SearchKnowledgeByPlan(ctx, rag.DefaultRetrievalPlan("鞋带"))
	if err != nil || len(result.Items) != 1 || result.Items[0].Content != content {
		t.Fatalf("keyword recall beyond preview failed: %+v %v", result, err)
	}
	if result.ExecutionStatus != "ok" || result.EvidenceStatus != "unknown" || result.Channels["vector"].Status != "disabled" {
		t.Fatalf("unexpected state: %+v", result)
	}
	r := &Runtime{store: s, configs: configcenter.NewMemoryCenter(nil)}
	budget := &rag.EvidenceBudget{}
	obs := r.toolSearchKnowledgeWithBudget(ctx, json.RawMessage(`{"query":"鞋带"}`), budget)
	actual := observationForModel(obs)
	if !obs.OK || !strings.Contains(actual, fact) || !strings.Contains(actual, `"truncated":false`) {
		t.Fatalf("actual model observation lost evidence: %s", actual)
	}
	t.Logf("fact_start=400 total_chars=600 preview_chars=%d actual_observation=%s", len([]rune(preview)), actual)
	trace := traceMetadata("tools", toolSearchKnowledge, "", "ok", 0, map[string]any{"observation_json": actual, "result": obs.Result, "chunk_ids": obs.ChunkIDs})
	encoded, _ := json.Marshal(trace)
	if !strings.Contains(string(encoded), fact) {
		t.Fatal("trace omitted actual evidence")
	}
	second := r.toolSearchKnowledgeWithBudget(ctx, json.RawMessage(`{"query":"鞋带"}`), budget)
	if len(second.ChunkIDs) != 0 || budget.UsedChars != 600 || !strings.Contains(observationForModel(second), "duplicate") {
		t.Fatal("repeated chunk charged twice")
	}
	// New run, small configurable budget: the actual content and trace metadata agree.
	r.configs = configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.evidence.max_chars", ConfigValue: "450"}})
	cropped := r.toolSearchKnowledge(ctx, json.RawMessage(`{"query":"鞋带"}`))
	croppedText := observationForModel(cropped)
	if !knowledgeEvidenceLimited(cropped) || !strings.Contains(croppedText, `"truncated":true`) || !strings.Contains(croppedText, `"original_chars":600`) || !strings.Contains(croppedText, "cropped_char_limit") || !strings.Contains(croppedText, fact) {
		t.Fatalf("cropped evidence not traceable: %s", croppedText)
	}
	// Healthy empty query result differs from a real SQL query failure.
	empty := r.toolSearchKnowledge(ctx, json.RawMessage(`{"query":"不存在的术语xyz"}`))
	if !empty.OK || empty.Result["evidence_status"] != "no_match" {
		t.Fatalf("healthy empty: %+v", empty)
	}
	if _, err := db.Exec("RENAME TABLE knowledge_chunks TO knowledge_chunks_unavailable"); err != nil {
		t.Fatal(err)
	}
	broken := r.toolSearchKnowledge(ctx, json.RawMessage(`{"query":"鞋带"}`))
	if broken.OK || broken.Result["execution_status"] != "error" || broken.Result["evidence_status"] != "unknown" {
		t.Fatalf("SQL failure swallowed: %+v", broken)
	}
	if strings.Contains(broken.Message, "sql") || strings.Contains(broken.Message, "Table") {
		t.Fatal("technical error exposed")
	}
}

type knowledgeToolStore struct {
	store.Store
	result domain.RetrievalResult
	err    error
}

func (s knowledgeToolStore) SearchKnowledgeByPlan(context.Context, rag.RetrievalPlan) (domain.RetrievalResult, error) {
	return s.result, s.err
}

func TestKnowledgeToolStatesWithoutExternalServices(t *testing.T) {
	for _, status := range []string{"ok", "degraded", "error"} {
		t.Run(status, func(t *testing.T) {
			result := domain.RetrievalResult{ExecutionStatus: status, EvidenceStatus: "unknown", Channels: map[string]domain.RetrievalChannel{"keyword": {Status: "ok"}, "vector": {Status: "disabled"}}, Items: []domain.Citation{{ChunkID: "ck1", Snippet: "外观", Content: strings.Repeat("外", 399) + "整鞋保修两年，鞋带仅保修三个月", ContentOrigin: "document"}}}
			var failure error
			if status == "error" {
				failure = errors.New("sql private detail")
				result.Items = nil
			}
			r := &Runtime{store: knowledgeToolStore{result: result, err: failure}, configs: configcenter.NewMemoryCenter(nil)}
			observation := r.toolSearchKnowledge(context.Background(), json.RawMessage(`{"query":"鞋带"}`))
			actual := observationForModel(observation)
			if observation.OK != (status != "error") || observation.Result["execution_status"] != status || observation.Result["evidence_status"] != "unknown" || toolTraceStatus(observation) != status {
				t.Fatalf("%s", actual)
			}
			if strings.Contains(actual, "private detail") {
				t.Fatal("raw error exposed")
			}
			if status != "error" && !strings.Contains(actual, "整鞋保修两年，鞋带仅保修三个月") {
				t.Fatal("model observation lost later facts")
			}
		})
	}
	r := &Runtime{store: knowledgeToolStore{result: domain.RetrievalResult{ExecutionStatus: "ok", EvidenceStatus: "no_match", Items: []domain.Citation{}}}, configs: configcenter.NewMemoryCenter(nil)}
	observation := r.toolSearchKnowledge(context.Background(), json.RawMessage(`{"query":"不存在"}`))
	if !observation.OK || observation.Result["evidence_status"] != "no_match" {
		t.Fatalf("%+v", observation)
	}
}

// Manual acceptance diagnostic: same tool/observation/trace path, isolated store fixture.
func TestKnowledgeToolBudgetTraceSnapshot(t *testing.T) {
	fact := "整鞋保修两年，鞋带仅保修三个月"
	content := strings.Repeat("外", 399) + fact + strings.Repeat("观", 600-399-len([]rune(fact)))
	r := &Runtime{store: knowledgeToolStore{result: domain.RetrievalResult{ExecutionStatus: "ok", EvidenceStatus: "unknown", Items: []domain.Citation{
		{ChunkID: "budget_fixture_1", Content: content, Snippet: strings.Repeat("外", 160), ContentOrigin: "document", Score: 1},
		{ChunkID: "budget_fixture_1", Content: content, Snippet: strings.Repeat("外", 160), ContentOrigin: "document", Score: 1},
	}}}, configs: configcenter.NewMemoryCenter([]domain.AppConfig{{ConfigKey: "retrieval.evidence.max_chars", ConfigValue: "300"}})}
	budget := &rag.EvidenceBudget{}
	observation := r.toolSearchKnowledgeWithBudget(context.Background(), json.RawMessage(`{"query":"鞋带"}`), budget)
	if !observation.OK || !knowledgeEvidenceLimited(observation) || budget.UsedChars != 300 || len(observation.ChunkIDs) != 1 {
		t.Fatalf("budget contract failed: %+v", observation)
	}
	actual := observationForModel(observation)
	if !strings.Contains(actual, `"original_chars":600`) || !strings.Contains(actual, "cropped_char_limit") || !strings.Contains(actual, "duplicate") || strings.Contains(actual, "鞋带仅保修三个月") {
		t.Fatal("cropped evidence metadata inconsistent")
	}
	snapshot := traceMetadata("tools", toolSearchKnowledge, "", "ok", 0, map[string]any{"scope": "isolated tool test; no live model call", "observation_json": actual, "result": observation.Result, "chunk_ids": observation.ChunkIDs, "result_truncated": knowledgeEvidenceLimited(observation)})
	encoded, _ := json.Marshal(snapshot)
	t.Logf("budget_trace=%s", encoded)
	repeated := r.toolSearchKnowledgeWithBudget(context.Background(), json.RawMessage(`{"query":"鞋带"}`), budget)
	if len(repeated.ChunkIDs) != 0 || budget.UsedChars != 300 {
		t.Fatal("repeated hit charged twice")
	}
}
