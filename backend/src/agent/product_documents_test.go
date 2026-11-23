package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
)

func TestKnowledgeToolExplicitProductScopeMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := store.NewMySQLStore(db)
	ctx := context.Background()
	for _, id := range []string{"tool_a", "tool_b"} {
		if _, err := s.CreateProduct(ctx, domain.ProductUpsertInput{ProductID: id, MerchantID: "m_001", Name: id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, x := range []struct{ id, text string }{{"tool_a", "整鞋保修两年，鞋带仅保修三个月。"}, {"tool_b", "整鞋保修九年，鞋带仅保修六个月。"}, {"", "独立资料：整鞋保修十年。"}} {
		if _, err := s.CreateMerchantDocument(ctx, domain.KnowledgeDocumentInput{MerchantID: "m_001", ProductID: x.id, Title: x.id + "说明", Content: x.text}); err != nil {
			t.Fatal(err)
		}
	}
	r := &Runtime{store: s, configs: configcenter.NewMemoryCenter(nil)}
	obs := r.toolSearchKnowledge(ctx, json.RawMessage(`{"query":"整鞋保修","product_id":"tool_a","limit":3}`))
	actual := observationForModel(obs)
	if !obs.OK || !strings.Contains(actual, "鞋带仅保修三个月") || strings.Contains(actual, "九年") || strings.Contains(actual, "十年") || !strings.Contains(actual, `"product_id":"tool_a"`) {
		t.Fatal(actual)
	}
	t.Log("explicit product scope actual model observation: " + actual)
}
