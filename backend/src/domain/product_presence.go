package domain

import "time"

// User facts never come from assistant text or a generated memory summary.
type ProductUserSources struct {
	Current UserMessage          `json:"current"`
	History []ConversationRecord `json:"history"`
}
type ProductPresenceItem struct {
	ProductID         string `json:"product_id"`
	SkuID             string `json:"sku_id"`
	Name              string `json:"name"`
	Brand             string `json:"brand"`
	Price             string `json:"price"`
	ProductStatus     string `json:"product_status"`
	MerchantStatus    string `json:"merchant_status"`
	StockStatus       string `json:"stock_status"`
	StockQuantity     int    `json:"stock_quantity"`
	SKUCount          int    `json:"sku_count"`
	AvailableSKUCount int    `json:"available_sku_count"`
	Availability      string `json:"availability"`
}
type ProductPresenceTarget struct {
	Target    string                `json:"target"`
	State     string                `json:"state"`
	Items     []ProductPresenceItem `json:"items"`
	Truncated bool                  `json:"truncated"`
}
type ProductPresenceReport struct {
	Targets               []ProductPresenceTarget `json:"targets"`
	CheckedAt             time.Time               `json:"checked_at"`
	ExecutionStatus       string                  `json:"execution_status"`
	EvidenceScope         string                  `json:"evidence_scope"`
	PlatformAbsenceProven bool                    `json:"platform_absence_proven"`
	AvailableRecallIDs    []string                `json:"-"`
}
type ConversationToolEvidence struct {
	EventID                  string   `json:"source_event_id"`
	RunID                    string   `json:"source_run_id"`
	Speaker                  string   `json:"speaker"`
	Tool                     string   `json:"tool"`
	Status                   string   `json:"status"`
	ProductIDs               []string `json:"product_ids"`
	CandidateIDs             []string `json:"candidate_ids"`
	DroppedIDs               []string `json:"dropped_ids"`
	Historical               bool     `json:"historical"`
	ValidForCurrentInventory bool     `json:"valid_for_current_inventory"`
	StockInquiry             bool     `json:"-"`
	InquiryDisplayIDs        []string `json:"-"`
}
