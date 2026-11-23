package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

const excludedProductsNoticeHeading = "以下商品因您的选购条件未列入主推："

// stripExcludedProductsNotice removes the generated trailing section at its
// heading. An inline mention of the heading is part of the original prose.
func stripExcludedProductsNotice(text string) string {
	heading := excludedProductsNoticeHeading + "\n"
	if strings.HasPrefix(text, heading) {
		return ""
	}
	if body, _, found := strings.Cut(text, "\n"+heading); found {
		return strings.TrimRight(body, "\r\n")
	}
	return text
}

// guardPreferenceAnswer appends the catalog items filtered during this turn to
// the same two answer channels that carried the model's prose.
func (r *Runtime) guardPreferenceAnswer(ctx context.Context, run domain.AgentRun, result *reactRunResult, emit func(domain.SSEEvent) error) error {
	var excluded []excludedProduct
	indices := map[string]int{}
	for _, obs := range result.Observations {
		for _, product := range obs.excludedProducts {
			if containsString(result.ProductIDs, product.ID) {
				continue
			}
			if i, ok := indices[product.ID]; ok {
				excluded[i].Reasons = appendUnique(excluded[i].Reasons, product.Reasons...)
				continue
			}
			indices[product.ID] = len(excluded)
			excluded = append(excluded, product)
		}
	}
	if len(excluded) == 0 || stripExcludedProductsNotice(result.LastText) != result.LastText {
		return nil
	}

	var suffix strings.Builder
	suffix.WriteString("\n\n" + excludedProductsNoticeHeading + "\n")
	const maxShown = 5
	shown := min(len(excluded), maxShown)
	for _, product := range excluded[:shown] {
		fmt.Fprintf(&suffix, "- %s，标价 ¥%s（%s）\n", product.Name, product.Price, strings.Join(product.Reasons, "；"))
	}
	if hidden := len(excluded) - shown; hidden > 0 {
		fmt.Fprintf(&suffix, "（其余 %d 款略，共 %d 款）\n", hidden, len(excluded))
	}
	suffix.WriteString("如果想重新考虑其中一款，可以直接告诉我商品名称。")
	// Runtime uses the delivered text if publishing the suffix is interrupted.
	if err := r.emitPreferenceAnswer(ctx, run, suffix.String(), emit); err != nil {
		result.LastText = ""
		return err
	}
	result.LastText += suffix.String()
	return nil
}

func (r *Runtime) emitPreferenceAnswer(ctx context.Context, run domain.AgentRun, text string, emit func(domain.SSEEvent) error) error {
	for _, delta := range splitText(text, 24) {
		if err := ctx.Err(); err != nil {
			return err
		}
		if r.store != nil && r.store.IsRunCanceled(ctx, run.RunID) {
			return context.Canceled
		}
		if err := emit(domain.SSEEvent{Type: "content_delta", RunID: run.RunID, Part: &domain.AgentBlock{Type: "text", Content: delta}}); err != nil {
			return err
		}
		if err := emit(domain.SSEEvent{Type: "text_delta", RunID: run.RunID, Delta: delta}); err != nil {
			return err
		}
	}
	return nil
}
