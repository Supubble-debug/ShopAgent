package store

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Read typed evidence, not prose inferred from an assistant's final answer.
// The bounded historical trace is expressly never current inventory evidence.
func (s *MySQLStore) conversationToolEvidence(ctx context.Context, records []domain.ConversationRecord) {
	if len(records) == 0 {
		return
	}
	ids := make([]any, 0, len(records)+1)
	ids = append(ids, records[0].AccountID)
	byRun := map[string]int{}
	for i, item := range records {
		ids = append(ids, item.RunID)
		byRun[item.RunID] = i
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(records)), ",")
	rows, err := s.db.QueryContext(ctx, `SELECT trace_event_id,run_id,event_type,status,metadata_json FROM agent_trace_events WHERE account_id=? AND run_id IN (`+placeholders+`) AND ((stage='tools' AND event_type IN ('search_products','search_image_products','check_product_stock')) OR (stage='product.preference' AND event_type='user_edit')) ORDER BY created_at,trace_event_id LIMIT 120`, ids...)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var event, run, tool, status, raw string
		if rows.Scan(&event, &run, &tool, &status, &raw) != nil {
			return
		}
		if tool == "user_edit" {
			var edit struct {
				Ambiguous bool `json:"ambiguous"`
			}
			if json.Unmarshal([]byte(raw), &edit) == nil && status == "ok" {
				records[byRun[run]].PreferenceEditPending = edit.Ambiguous
			}
			continue
		}
		var meta struct {
			Trigger           string   `json:"trigger"`
			ProductIDs        []string `json:"product_ids"`
			CandidateIDs      []string `json:"candidate_product_ids"`
			DroppedIDs        []string `json:"dropped_product_ids"`
			InquiryDisplayIDs []string `json:"inquiry_display_ids"`
			Observation       struct {
				ProductIDs   []string `json:"product_ids"`
				CandidateIDs []string `json:"candidate_product_ids"`
				DroppedIDs   []string `json:"dropped_product_ids"`
				Result       struct {
					Presence domain.ProductPresenceReport `json:"presence"`
				} `json:"result"`
			} `json:"observation"`
		}
		if json.Unmarshal([]byte(raw), &meta) != nil {
			continue
		}
		if len(meta.ProductIDs) == 0 {
			meta.ProductIDs = meta.Observation.ProductIDs
		}
		if len(meta.CandidateIDs) == 0 {
			meta.CandidateIDs = meta.Observation.CandidateIDs
		}
		if len(meta.DroppedIDs) == 0 {
			meta.DroppedIDs = meta.Observation.DroppedIDs
		}
		stockInquiry := tool == "check_product_stock" || meta.Trigger == "current_user_inventory_inquiry"
		if tool == "check_product_stock" {
			meta.ProductIDs, meta.CandidateIDs, meta.DroppedIDs = nil, nil, nil
			meta.InquiryDisplayIDs = stockReferenceIDs(meta.Observation.Result.Presence)
		}
		i := byRun[run]
		records[i].ToolEvidence = append(records[i].ToolEvidence, domain.ConversationToolEvidence{EventID: event, RunID: run, Speaker: "tool", Tool: tool, Status: status, ProductIDs: meta.ProductIDs, CandidateIDs: meta.CandidateIDs, DroppedIDs: meta.DroppedIDs, Historical: true, ValidForCurrentInventory: false, StockInquiry: stockInquiry, InquiryDisplayIDs: meta.InquiryDisplayIDs})
	}
}

// Stock IDs can disambiguate a later explicit purchase preference. They remain
// separate from recommendation and write-authorization IDs.
func stockReferenceIDs(report domain.ProductPresenceReport) []string {
	if report.ExecutionStatus != "ok" {
		return nil
	}
	var ids []string
	for _, target := range report.Targets {
		if target.Truncated {
			return nil
		}
		for _, item := range target.Items {
			ids = append(ids, item.ProductID)
		}
	}
	return ids
}
