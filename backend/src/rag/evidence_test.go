package rag

import (
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestEvidenceBudgetPrioritizesRelevantAndDeduplicates(t *testing.T) {
	state := &EvidenceBudget{}
	items := []domain.Citation{
		{ChunkID: "low", Content: strings.Repeat("低", 80), Score: .2},
		{ChunkID: "best", Content: strings.Repeat("好", 80), Score: 1},
		{ChunkID: "best", Content: strings.Repeat("好", 80), Score: 1},
	}
	selected, report := SelectEvidence(items, 100, state)
	if len(selected) != 1 || selected[0].ChunkID != "best" || report.UsedChars != 80 {
		t.Fatalf("%+v %+v", selected, report)
	}
	if report.Decisions[1].Action != "duplicate" || report.Decisions[2].Action != "dropped_char_limit" {
		t.Fatalf("%+v", report)
	}
	again, _ := SelectEvidence(items, 100, state)
	if len(again) != 0 || state.UsedChars != 80 {
		t.Fatal("run-level repeated hits consume budget")
	}
}
func TestEvidenceBudgetOversizedChunkAndLegacy(t *testing.T) {
	selected, report := SelectEvidence([]domain.Citation{{ChunkID: "a", Content: strings.Repeat("保", 600)}}, 300, nil)
	if len(selected) != 1 || len([]rune(selected[0].Content)) != 300 || !selected[0].Truncated || selected[0].OriginalChars != 600 || report.Decisions[0].Action != "cropped_char_limit" {
		t.Fatalf("%+v %+v", selected, report)
	}
	selected, _ = SelectEvidence([]domain.Citation{{ChunkID: "old", Snippet: "旧预览"}}, 300, nil)
	if selected[0].ContentOrigin != "legacy_snippet" || selected[0].Content != "旧预览" {
		t.Fatal("legacy text misrepresented")
	}
}
func TestRankUsesFullContent(t *testing.T) {
	plan := DefaultRetrievalPlan("鞋带")
	candidates := []Candidate{{ChunkID: "a", Snippet: "外观", Content: "外观"}, {ChunkID: "b", Snippet: "外观", Content: strings.Repeat("外", 399) + "整鞋保修两年，鞋带仅保修三个月"}}
	got := RankCandidates(plan, candidates)
	if got[0].ChunkID != "b" || got[0].Score <= got[1].Score {
		t.Fatal("ranking ignored full evidence")
	}
}
