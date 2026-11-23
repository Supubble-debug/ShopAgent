package agent

import (
	"context"
	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/store"
	"testing"
)

type activeDocumentPromptStore struct {
	store.Store
	active string
}

func (s activeDocumentPromptStore) GetActiveAgentPrompt(context.Context, string) (domain.AgentPrompt, bool) {
	return domain.AgentPrompt{Content: s.active}, s.active != ""
}
func TestDocumentIntentPolicyAndPromptPrecedence(t *testing.T) {
	ctx := context.Background()
	r := &Runtime{configs: configcenter.NewMemoryCenter(nil), store: activeDocumentPromptStore{active: "published active"}}
	if r.stringConfig(ctx, "agent.prompt.route", "fallback") != "published active" {
		t.Fatal("active DB prompt not loaded")
	}
	r.store = activeDocumentPromptStore{}
	if r.stringConfig(ctx, "agent.prompt.route", "fallback") != "fallback" {
		t.Fatal("fallback incorrect")
	}
	r.store = nil
	p := runPlan{Route: "guide", Intent: normalizeGuideReferenceIntent(runPlan{Intent: "product_deep", Level: "P1"})}
	for _, tool := range []string{toolSearchProducts, toolSearchKnowledge} {
		if !r.toolAllowedForPlan(ctx, p, tool) {
			t.Fatal("document tools unavailable", tool)
		}
	}
	for _, tool := range []string{toolCheckout, toolAddCartItem} {
		if r.toolAllowedForPlan(ctx, p, tool) {
			t.Fatal("document route gained write permissions", tool)
		}
	}
	if r.toolAllowedForPlan(ctx, runPlan{Route: "non_guide", Intent: "unsupported"}, toolSearchKnowledge) {
		t.Fatal("unsupported blanket conversion")
	}
}
