package store

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// This fixture was captured using the unmodified phase-2 code before phase-3 work.
// Do not regenerate it from the current encoder: it protects historical hashes.
func TestPhase3Phase2HistoricalRequestsAndSnapshotsMySQL(t *testing.T) {
	s := operationStoreFixture(t)
	ctx := context.Background()
	raw, err := os.ReadFile("testdata/tool_operation_phase2_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var records []struct {
		OperationID string                  `json:"operation_id"`
		Request     domain.ToolWriteRequest `json:"request"`
		Canonical   string                  `json:"canonical_json"`
		Hash        string                  `json:"request_hash"`
		Slot        string                  `json:"intent_slot"`
		Version     int                     `json:"result_version"`
		Snapshot    json.RawMessage         `json:"snapshot"`
	}
	if err = json.Unmarshal(raw, &records); err != nil {
		t.Fatal(err)
	}
	if len(records) != 3 {
		t.Fatal("incomplete historical fixture")
	}
	for _, record := range records {
		t.Run(record.Request.Tool, func(t *testing.T) {
			canonical, slot, err := record.Request.Canonical()
			if err != nil || canonical != record.Canonical || slot != record.Slot || operationHash(canonical) != record.Hash {
				t.Fatalf("historical request/hash changed: %s %s %v", canonical, slot, err)
			}
			if _, err = s.db.Exec(`INSERT INTO agent_tool_operations(account_id,operation_id,run_id,tool,intent_slot,request_hash,request_json) VALUES('acct_user_001',?,'op_run_a',?,?,?,?)`, record.OperationID, record.Request.Tool, record.Slot, record.Hash, record.Canonical); err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec(`INSERT INTO agent_tool_operation_results(account_id,operation_id,result_version,result_json,completed_at) VALUES('acct_user_001',?,?,?,NOW(6))`, record.OperationID, record.Version, string(record.Snapshot)); err != nil {
				t.Fatal(err)
			}
			op, err := NewMySQLStore(s.db).PrepareToolOperation(ctx, "acct_user_001", "op_run_a", "", record.Request)
			if err != nil || op.OperationID != record.OperationID {
				t.Fatal(op, err)
			}
			result, err := NewMySQLStore(s.db).ExecuteToolOperation(ctx, op)
			if err != nil || !result.Replayed {
				t.Fatal(result, err)
			}
			var expected domain.ToolOperationSnapshot
			if err = json.Unmarshal(record.Snapshot, &expected); err != nil {
				t.Fatal(err)
			}
			sameOperationSnapshot(t, expected, result.Snapshot)
			// No cart/order/payment from these old operations exists in this test DB.
			if operationQuantity(t, s) != 0 {
				t.Fatal("historical replay performed a new cart write")
			}
			var count int
			if err = s.db.QueryRow(`SELECT COUNT(*) FROM orders`).Scan(&count); err != nil || count != 0 {
				t.Fatal("historical replay created orders", count, err)
			}
		})
	}
}
