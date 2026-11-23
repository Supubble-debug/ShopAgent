package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StructuredMemory is a source locator, never authority to execute a business
// action or proof of current catalog/order state. IDs are distinct from run IDs.
type StructuredMemory struct {
	ID              string                 `json:"memory_id"`
	Sequence        int64                  `json:"sequence"`
	SchemaVersion   int                    `json:"schema_version"`
	Version         int64                  `json:"version"`
	SourceRunID     string                 `json:"source_run_id"`
	SourceMessageID string                 `json:"source_message_id"`
	OccurredAt      time.Time              `json:"occurred_at"`
	UpdatedAt       time.Time              `json:"updated_at"`
	Start           int                    `json:"coverage_start"`
	End             int                    `json:"coverage_end"`
	SourceHash      string                 `json:"source_hash"`
	Items           []StructuredMemoryItem `json:"items"`
	// Ordered exactly as in the original run; never renumber across runs.
	ProductIDs   []string                   `json:"ordered_product_ids,omitempty"`
	Products     []ProductCard              `json:"ordered_products,omitempty"`
	ToolEvidence []ConversationToolEvidence `json:"historical_tool_evidence,omitempty"`
}

type StructuredMemoryItem struct {
	ID             string   `json:"item_id"`
	Kind           string   `json:"kind"` // constraint, goal, open_question, pending_action, historical_claim
	Speaker        string   `json:"speaker"`
	Quote          string   `json:"quote"` // exact contiguous original text; no generated fact value
	Scope          string   `json:"scope"` // originating user message ID for this task
	Target         string   `json:"target"`
	Key            string   `json:"key"`
	Operation      string   `json:"operation"` // assert, correct, revoke
	Relation       string   `json:"relation"`  // new, supplement, correct, revoke, different_scope, uncertain
	Status         string   `json:"status"`    // active, superseded, revoked, uncertain
	Supersedes     []string `json:"supersedes,omitempty"`
	SupersededBy   []string `json:"superseded_by,omitempty"`
	RelatedItemIDs []string `json:"related_item_ids,omitempty"`
	RelatedBy      []string `json:"related_by,omitempty"` // derived source-context reverse links
}

// A durable per-source offset avoids a timestamp high-water mark skipping late
// completed runs. Offsets cover user text followed by assistant text in runes.
type StructuredMemorySource struct {
	Record ConversationRecord
	Offset int
}

func StructuredSourceHash(r ConversationRecord) string {
	raw, _ := json.Marshal([]any{r.AccountID, r.SessionID, r.RunID, r.MessageID, r.UserQuery, r.FinalAnswer, r.ProductIDs, r.ProductRefs, r.CreatedAt.UTC(), r.SourceMessageAt.UTC()})
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:])
}

func StructuredMemoryID(r ConversationRecord, offset int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%s/%d", r.AccountID, r.SessionID, r.RunID, offset)))
	return "mem_" + hex.EncodeToString(h[:24])
}

func StructuredSourceLength(r ConversationRecord) int {
	return len([]rune(r.UserQuery)) + len([]rune(r.FinalAnswer))
}

func StructuredSourceOccurredAt(r ConversationRecord) time.Time {
	if !r.SourceMessageAt.IsZero() {
		return r.SourceMessageAt
	}
	return r.CreatedAt
}

// The existing message reader orders by created_at,message_id. Within a split
// original message, source offsets provide the remaining order.
func StructuredMemoryBefore(a, b StructuredMemory) bool {
	if !a.OccurredAt.Equal(b.OccurredAt) {
		return a.OccurredAt.Before(b.OccurredAt)
	}
	if a.SourceMessageID != b.SourceMessageID {
		return a.SourceMessageID < b.SourceMessageID
	}
	return a.Start < b.Start
}

// Split at speaker boundaries as well as the size limit. A quote can never
// straddle user and assistant text or be relabelled as the other speaker.
func StructuredSourceChunk(r ConversationRecord, offset, size int) (string, string, int) {
	u, a := []rune(r.UserQuery), []rune(r.FinalAnswer)
	speaker, text, start := "user", u, offset
	if offset >= len(u) {
		speaker, text, start = "assistant", a, offset-len(u)
	}
	if start < 0 || start >= len(text) || size <= 0 {
		return speaker, "", offset
	}
	end := start + size
	if end > len(text) {
		end = len(text)
	}
	return speaker, string(text[start:end]), offset + end - start
}

func ValidateStructuredMemory(m StructuredMemory, r ConversationRecord, prior []StructuredMemory) error {
	if m.SchemaVersion != 1 || m.ID != StructuredMemoryID(r, m.Start) || m.SourceHash != StructuredSourceHash(r) || m.SourceRunID != r.RunID || m.SourceMessageID != r.MessageID || !m.OccurredAt.Equal(StructuredSourceOccurredAt(r)) || m.Start < 0 || m.End <= m.Start || m.End > StructuredSourceLength(r) || len(m.Items) > 16 {
		return errors.New("invalid_memory_source_or_coverage")
	}
	speaker, chunk, end := StructuredSourceChunk(r, m.Start, m.End-m.Start)
	if end != m.End {
		return errors.New("memory_crosses_speaker_boundary")
	}
	oldItems := map[string]StructuredMemoryItem{}
	oldSources := map[string]StructuredMemory{}
	for _, p := range prior {
		for _, i := range p.Items {
			oldItems[i.ID] = i
			oldSources[i.ID] = p
		}
	}
	for n, i := range m.Items {
		if i.ID != fmt.Sprintf("%s_%d", m.ID, n) || i.Speaker != speaker || strings.TrimSpace(i.Quote) == "" || !strings.Contains(chunk, i.Quote) || len([]rune(i.Quote)) > 800 || len(i.Scope) > 64 || len([]rune(i.Target)) > 128 || len(i.Key) > 64 || len(i.Supersedes) > 8 || len(i.RelatedItemIDs) > 8 {
			return errors.New("invalid_memory_quote")
		}
		switch i.Kind {
		case "constraint", "goal", "open_question", "pending_action", "historical_claim":
		default:
			return errors.New("invalid_memory_kind")
		}
		if i.Speaker != "user" && (i.Kind != "historical_claim" || i.Operation != "assert" || len(i.Supersedes) > 0) {
			return errors.New("assistant_is_not_user_requirement")
		}
		if i.Operation != "assert" && i.Operation != "correct" && i.Operation != "revoke" {
			return errors.New("invalid_memory_operation")
		}
		switch i.Relation {
		case "new", "supplement", "different_scope":
			if i.Operation != "assert" {
				return errors.New("invalid_memory_relation")
			}
		case "correct", "revoke":
			if i.Operation != i.Relation {
				return errors.New("invalid_memory_relation")
			}
		case "uncertain":
			if len(i.Supersedes) > 0 {
				return errors.New("uncertain_cannot_replace")
			}
		default:
			return errors.New("invalid_memory_relation")
		}
		if i.Status != "active" && i.Status != "uncertain" || len(i.SupersededBy)+len(i.RelatedBy) > 0 {
			return errors.New("invalid_initial_memory_status")
		}
		if i.Relation == "uncertain" && i.Status != "uncertain" {
			return errors.New("uncertain_memory_must_be_flagged")
		}
		if i.Operation == "assert" && len(i.Supersedes) > 0 {
			return errors.New("assert_cannot_replace")
		}
		if len(i.Supersedes) > 0 && (!strings.Contains(i.Quote, "改") && !strings.Contains(i.Quote, "取消") && !strings.Contains(i.Quote, "不再") && !strings.Contains(i.Quote, "撤销") && !strings.Contains(i.Quote, "恢复") && !strings.Contains(i.Quote, "原来") && !strings.Contains(strings.ToLower(i.Quote), "instead") && !strings.Contains(strings.ToLower(i.Quote), "cancel")) {
			return errors.New("correction_not_explicit")
		}
		scopeOK := i.Scope == r.MessageID
		for _, p := range prior {
			for _, old := range p.Items {
				if old.Speaker == "user" && old.Scope == i.Scope {
					scopeOK = true
				}
			}
		}
		if i.Speaker == "user" && (!scopeOK || i.Scope == "" || i.Target == "" || i.Key == "") {
			return errors.New("invalid_memory_task_scope")
		}

		for _, id := range append(append([]string{}, i.Supersedes...), i.RelatedItemIDs...) {
			old, ok := oldItems[id]
			if !ok || old.Speaker != "user" || old.Scope != i.Scope || old.Target != i.Target || old.Key != i.Key || !StructuredMemoryBefore(oldSources[id], m) {
				return errors.New("invalid_memory_supersession")
			}
		}
	}
	return nil
}
