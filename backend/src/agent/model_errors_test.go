package agent

import (
	"encoding/json"
	"github.com/LYP-leo/xzxg-shop/backend/internal/contexttest"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
	"os"
	"strings"
	"testing"
)

func TestContextDocumentedErrorsAndRedaction(t *testing.T) {
	raw, err := os.ReadFile("testdata/context-error-fixtures.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Source string `json:"source"`
		Cases  []struct {
			Name     string          `json:"name"`
			Status   int             `json:"status"`
			Body     json.RawMessage `json:"body"`
			Category string          `json:"category"`
			Empty    bool            `json:"empty_input"`
			Unknown  bool            `json:"unknown_adapter"`
		} `json:"cases"`
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			report := &modelbudget.Report{PromptChars: 100, Capability: &modelbudget.Capability{ErrorAdapter: "dashscope-v1", ErrorSource: fixture.Source}}
			if tc.Empty {
				report.PromptChars = 0
			}
			if tc.Unknown {
				report.Capability = nil
			}
			classified := classifyUpstreamError(ModelConfig{BaseURL: "http://127.0.0.1:1"}, report, tc.Status, tc.Body, false)
			if classified.Category != tc.Category {
				t.Fatal(classified.Category, tc.Category)
			}
			data, _ := json.Marshal(classified)
			if strings.Contains(string(data), "private") || strings.Contains(classified.Error(), "secret") {
				t.Fatal("raw error leaked", string(data))
			}
			contexttest.Write(t, map[string]any{"validation_kind": "documented_error_contract_synthetic_fixture", "source": fixture.Source, "http_status": tc.Status, "category": classified.Category, "provider_code": classified.ProviderCode, "provider_type": classified.ProviderType, "adapter": classified.Adapter})
		})
	}
}
