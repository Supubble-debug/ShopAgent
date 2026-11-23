package agent

import (
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

func scopedKnowledgeReadNeeded(plan rag.RetrievalPlan, result domain.RetrievalResult) bool {
	// Layered product lookup has already spent one shared bounded lookup budget.
	// Do not reset it through the old empty-query same-source fallback.
	if result.Coverage != nil {
		return false
	}
	if strings.TrimSpace(plan.Query) == "" || result.ExecutionStatus != "ok" || len(result.Items) != 0 || result.Channels["keyword"].Status != "ok" {
		return false
	}
	// Explicit document constraints take precedence, including failed resolution.
	if plan.DocumentTitle != "" || plan.DocumentID != "" {
		return result.DocumentScope != nil && result.DocumentScope.Status == "resolved" && result.DocumentScope.DocumentID != "" && result.DocumentScope.ReadableChunks > 0
	}
	scope := result.Channels["scope"]
	return plan.ProductID != "" && scope.Status == "ok" && scope.Count > 0
}

func knowledgeRetrievalAttempt(mode string, plan rag.RetrievalPlan, result domain.RetrievalResult) map[string]any {
	ids := []string{}
	for _, item := range result.Items {
		ids = append(ids, item.ChunkID)
	}
	return map[string]any{
		"mode": mode, "query": plan.Query, "product_id": plan.ProductID,
		"document_title": plan.DocumentTitle, "document_id": plan.DocumentID,
		"document_scope": result.DocumentScope, "execution_status": result.ExecutionStatus,
		"evidence_status": result.EvidenceStatus, "channels": result.Channels, "chunk_ids": ids,
	}
}
