package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// All writes are synthetic rows in an automatically created rag_phase1_test_*
// database, dropped by ragtest. No cart/order/payment method is invoked.
func TestProductPreferenceSourcesCatalogAndFilteringMySQL(t *testing.T) {
	_, st, r, session := inquiryFixture(t)
	previous, _ := inquiryRun(t, st, session, "推荐苹果MacBook笔记本")
	blocks := []domain.AgentBlock{}
	for _, id := range []string{"p_inquiry_air", "p_inquiry_pro"} {
		p, ok := st.GetProduct(t.Context(), id)
		if !ok {
			t.Fatal("missing isolated catalog object")
		}
		card := p.ProductCard
		blocks = append(blocks, domain.AgentBlock{Type: "product_card", Product: &card})
	}
	raw, _ := json.Marshal(blocks)
	if !st.UpdateRunResult(t.Context(), previous.AccountID, previous.RunID, "上一轮推荐", string(raw), `[]`, `[]`) {
		t.Fatal("fixture recommendation")
	}
	st.UpdateRunStatus(t.Context(), previous.AccountID, previous.RunID, domain.RunStatusCompleted)
	run, _ := inquiryRun(t, st, session, "air就算了")
	// The store fallback reads current user identity plus historical typed product
	// references. No withProductUserSources test shortcut is used here.
	r.baseConfig.Models = ModelConfig{APIKey: "offline-only", BaseURL: "http://model.invalid", SmallModel: "test-model", LargeModel: "test-model"}
	r.llm = NewLLMClient(r.baseConfig.Models)
	calls := 0
	preferenceModel(t, r, "exclude", "air", nil, &calls)
	ctx := withProductPreferenceState(t.Context(), run)
	for _, negative := range []string{`,"negative":{"terms":["Air"]}`, ``} {
		observation := r.toolSearchProducts(ctx, run, json.RawMessage(`{"query":"MacBook","llm_filter_enabled":false,"rerank_model_enabled":false`+negative+`}`))
		if !observation.OK || containsString(observation.ProductIDs, "p_inquiry_air") || !containsString(observation.ProductIDs, "p_inquiry_pro") || !containsString(observation.DroppedProductIDs, "p_inquiry_air") {
			t.Fatal(observationForModel(observation))
		}
	}
	if calls != 1 {
		t.Fatal("retry re-confirmed or lost constraint", calls)
	}
	// Same account, different session: persisted originals cannot be substituted.
	other, err := st.CreateSession(t.Context(), run.AccountID, "isolated different scope")
	if err != nil {
		t.Fatal(err)
	}
	forged := run
	forged.SessionID = other.SessionID
	sources, err := r.productUserSources(context.Background(), forged)
	if err == nil || !strings.Contains(err.Error(), "identity mismatch") {
		t.Fatalf("cross-session source accepted: %+v %v", sources, err)
	}
	// Another account cannot fetch this run's original message at all.
	forged = run
	forged.AccountID = "other_account"
	if _, err = r.productUserSources(context.Background(), forged); err == nil {
		t.Fatal("cross-account source accepted")
	}
}
