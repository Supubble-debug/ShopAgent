package agent

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/configcenter"
	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Explicit opt-in only. Real provider + fixed synthetic catalog isolates the
// effect of demand text from stock drift, main-agent tool choices, and sampling.
// Neither business data nor configuration is written by this test.
func TestProductRequirementLiveRankingComparison(t *testing.T) {
	if os.Getenv("SHOPAGENT_REQUIREMENTS_LIVE") != "1" {
		t.Skip("explicit live-provider opt-in required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Second)
	defer cancel()
	rc := RuntimeConfigFromEnv()
	center := configcenter.NewNacosCenter("http://127.0.0.1:8848", "", "XZXG_SHOP", "xzxg-shop-app-config.json", configcenter.DefaultConfigs(rc.Models.APIKey))
	values := center.GetMap(ctx)
	s := newReadToolSpy()
	s.products = []domain.ProductCard{
		{ProductID: "p_race", Name: "轻便透气运动鞋 碳板竞速款", Price: "999.00", CategoryID: "shoes", Tags: []string{"轻便", "透气", "竞速"}, SellingPoints: []string{"网面鞋面", "单只180g", "碳板推进，专为比赛", "黑色"}},
		{ProductID: "p_commute", Name: "日常通勤步行鞋", Price: "399.00", CategoryID: "shoes", Tags: []string{"夏季", "通勤", "轻便", "透气"}, SellingPoints: []string{"单只220g", "网面透气", "适合每天一万步的步行", "外观简洁", "白色"}},
		{ProductID: "p_black", Name: "运动休闲鞋", Price: "499.00", CategoryID: "shoes", SellingPoints: []string{"黑色", "简洁外观", "单只260g", "透气网面"}},
		{ProductID: "p_winter", Name: "冬季保暖运动鞋", Price: "299.00", CategoryID: "shoes", SellingPoints: []string{"加绒高帮", "单只450g", "黑色", "保暖"}},
	}
	r := NewRuntime(s, center, slog.New(slog.NewTextHandler(io.Discard, nil)), rc)
	r.refreshDynamicConfig(ctx)
	if !r.llm.Enabled() {
		t.Fatal("live model unavailable")
	}
	config := RerankConfig{BaseURL: values["retrieval.product.rerank.base_url"], APIKey: firstNonEmpty(values["retrieval.product.rerank.api_key"], values["ai.qwen.api_key"], values["ai.api_key"]), Model: firstNonEmpty(values["retrieval.product.rerank.model"], "qwen3-vl-rerank"), TopN: len(s.products)}
	docs := []RerankDocument{}
	for _, p := range s.products {
		docs = append(docs, RerankDocument{ID: p.ProductID, Text: productRerankDocument(p)})
	}
	records := []map[string]any{}
	for _, tt := range []struct {
		id, current string
		history     []domain.ConversationRecord
		constraints []string
	}{
		{id: "inherited_requirements", current: "换一款，其他要求不变。", history: []domain.ConversationRecord{{MessageID: "old", UserQuery: "找一双运动鞋，预算500元以内，夏天通勤，每天步行一万步，外观简洁，轻便透气。"}}, constraints: []string{"轻便", "透气"}},
		{id: "stale_conditions", current: "鞋的预算改成800元以内，颜色改成白色，夏天通勤穿。", history: []domain.ConversationRecord{{MessageID: "old", UserQuery: "推荐一双运动鞋，预算500元以内，偏好黑色。"}}, constraints: []string{"黑色", "500以内", "白色"}},
		{id: "hard_price", current: "帮我找一双运动鞋，预算500元以内，夏天通勤，每天步行一万步，轻便透气、外观简洁。", constraints: []string{"轻便", "透气"}},
	} {
		t.Run(tt.id, func(t *testing.T) {
			run := domain.AgentRun{AccountID: "live_fixture", SessionID: "live_fixture", RunID: "fixture_" + tt.id, MessageID: "current"}
			callCtx := withProductUserSources(ctx, run, domain.UserMessage{MessageID: run.MessageID, Content: tt.current}, tt.history)
			sources, err := r.productUserSources(callCtx, run)
			if err != nil {
				t.Fatal(err)
			}
			structured := productSearchStructuredArguments{Constraints: productSearchArguments{Terms: tt.constraints}}
			baseline := newProductRerankInput(run, sources, "运动鞋", structured)
			before, err := r.llm.Rerank(ctx, config, baseline.Query, docs)
			if err != nil || len(before) == 0 {
				t.Fatal("baseline provider failed", err)
			}
			resolved := r.resolveProductRequirements(callCtx, run, sources, "运动鞋", nil, nil)
			if len(tt.history) > 0 && resolved.Status != "resolved" {
				t.Fatal("history projection failed", resolved.Status)
			}
			clean, removed := resolved.groundConstraints(tt.current, structured.Constraints)
			structured.Constraints = clean
			afterInput := newProductRerankInput(run, sources, "运动鞋", structured).withResolvedRequirements(resolved, removed, structured)
			// Same documents: measures ranking separately from hard filtering.
			after, err := r.llm.Rerank(ctx, config, afterInput.Query, docs)
			if err != nil || len(after) == 0 {
				t.Fatal("repaired provider failed", err)
			}
			allowed, dropped := filterProductsByPrice(s.products, resolved.Budget)
			allowedIDs := productCardIDs(allowed)
			filteredRanking := []RerankResult{}
			for _, rank := range after {
				if containsString(allowedIDs, rank.ID) {
					filteredRanking = append(filteredRanking, rank)
				}
			}
			row := map[string]any{"case": tt.id, "catalog_kind": "fixed_synthetic_not_business_inventory", "provider_model": config.Model, "baseline_query": baseline.Query, "repaired_query": afterInput.Query, "projection": resolved, "removed_constraints": removed, "baseline_ranking": before, "repaired_ranking_same_documents": after, "hard_filtered_product_ids": dropped, "repaired_ranking_after_hard_filter": filteredRanking, "documents": docs}
			records = append(records, row)
			t.Logf("%s before_top=%s after_top=%s hard_dropped=%v", tt.id, before[0].ID, after[0].ID, dropped)
			if tt.id == "stale_conditions" && (strings.Contains(afterInput.Query, "500") || strings.Contains(afterInput.Query, "黑色")) {
				t.Error("stale condition survived")
			}
			if tt.id == "inherited_requirements" && (!strings.Contains(afterInput.Query, "一万步") || !strings.Contains(afterInput.Query, "夏天通勤") || resolved.Budget == nil) {
				t.Error("inherited demand missing")
			}
			if resolved.Budget == nil || !containsString(dropped, "p_race") {
				t.Error("expected hard budget exclusion")
			}
		})
	}
	if out := os.Getenv("SHOPAGENT_REQUIREMENTS_LIVE_OUT"); out != "" {
		if err := os.MkdirAll(out, 0700); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.MarshalIndent(records, "", "  ")
		if err := os.WriteFile(filepath.Join(out, "live-ranking-comparison.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
}
