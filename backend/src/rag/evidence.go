package rag

import (
	"sort"
	"unicode/utf8"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// EvidenceBudget is scoped to one agent run, shared by repeated tool calls.
// It limits evidence body Unicode characters, not tokens or total model input.
type EvidenceBudget struct {
	MaxChars  int             `json:"max_chars"`
	UsedChars int             `json:"used_chars"`
	Seen      map[string]bool `json:"-"`
}
type EvidenceDecision struct {
	ChunkID       string `json:"chunk_id"`
	Action        string `json:"action"`
	OriginalChars int    `json:"original_chars"`
	SentChars     int    `json:"sent_chars"`
}
type EvidenceReport struct {
	Limited   bool               `json:"limited"`
	MaxChars  int                `json:"max_chars"`
	UsedChars int                `json:"used_chars"`
	Decisions []EvidenceDecision `json:"decisions"`
}

func SelectEvidence(items []domain.Citation, maxChars int, state *EvidenceBudget) ([]domain.Citation, EvidenceReport) {
	if maxChars <= 0 {
		maxChars = 12000
	}
	if state == nil {
		state = &EvidenceBudget{}
	}
	if state.MaxChars == 0 {
		state.MaxChars = maxChars
	}
	if state.Seen == nil {
		state.Seen = map[string]bool{}
	}
	// Store already ranks; sorting also makes independent consumers deterministic.
	items = append([]domain.Citation(nil), items...)
	sort.SliceStable(items, func(i, j int) bool { return items[i].Score > items[j].Score })
	selected := []domain.Citation{}
	report := EvidenceReport{MaxChars: state.MaxChars, Decisions: []EvidenceDecision{}}
	for _, item := range items {
		if item.Content == "" {
			item.Content = item.Snippet
			item.ContentOrigin = "legacy_snippet"
		}
		size := utf8.RuneCountInString(item.Content)
		decision := EvidenceDecision{ChunkID: item.ChunkID, OriginalChars: size}
		if state.Seen[item.ChunkID] {
			decision.Action = "duplicate"
		} else if state.UsedChars+size <= state.MaxChars {
			decision.Action = "included"
		} else if state.UsedChars == 0 && size > state.MaxChars {
			// Keep the best oversized chunk only, with explicit metadata; lower ranks are dropped.
			decision.Action = "cropped_char_limit"
			item.Content = string([]rune(item.Content)[:state.MaxChars])
			item.Truncated = true
		} else {
			decision.Action = "dropped_char_limit"
		}
		if decision.Action == "included" || decision.Action == "cropped_char_limit" {
			item.OriginalChars = size
			decision.SentChars = utf8.RuneCountInString(item.Content)
			state.UsedChars += decision.SentChars
			state.Seen[item.ChunkID] = true
			selected = append(selected, item)
		}
		if decision.Action == "cropped_char_limit" || decision.Action == "dropped_char_limit" {
			report.Limited = true
		}
		report.Decisions = append(report.Decisions, decision)
	}
	report.UsedChars = state.UsedChars
	return selected, report
}
