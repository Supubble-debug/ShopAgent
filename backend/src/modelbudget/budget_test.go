package modelbudget

import (
	"errors"
	"strings"
	"testing"
)

// All capability limits/counters here are SYNTHETIC; no provider or live model.
func fixturePolicy() Policy {
	return Policy{Mode: "observe", Default: Role{100, 20}, Capabilities: []Capability{{Endpoint: "http://fixture/chat/completions", Model: "fixture", Window: Limit{1000, "synthetic:test/window"}, Input: Limit{700, "synthetic:test/input"}, Output: Limit{200, "synthetic:test/output"}, OutputParameter: "max_tokens", ParameterSource: "synthetic:test/parameter", VerifiedAt: "2026-11-03"}}}
}

type fixtureCount int

func (c fixtureCount) Count([]byte) (Count, error) {
	return Count{Tokens: int(c), Method: "synthetic_fixture_count", Version: "1", Source: "budget_test.go"}, nil
}

type brokenCounter struct{}

func (brokenCounter) Count([]byte) (Count, error) {
	return Count{}, errors.New("private parser failure")
}
func TestBudgetBoundariesAndUnknown(t *testing.T) {
	for _, tc := range []struct {
		name      string
		n         int
		mutate    func(*Policy)
		status    string
		available int
	}{
		{"below", 679, nil, "within_budget_estimate", 680}, {"equal", 680, nil, "within_budget_estimate", 680}, {"above", 681, nil, "over_budget", 680},
		{"window_binds", 880, func(p *Policy) { p.Capabilities[0].Input.Tokens = 0 }, "within_budget_estimate", 880},
		{"unknown_input", 100, func(p *Policy) { p.Capabilities[0].Input.Source = "" }, "unvalidated", -1},
		{"unknown_output", 100, func(p *Policy) { p.Capabilities[0].Output.Source = "" }, "unvalidated", -1},
		{"unknown_window", 100, func(p *Policy) { p.Capabilities[0].Window.Tokens = 0 }, "unvalidated", -1},
		{"unknown_parameter", 100, func(p *Policy) { p.Capabilities[0].ParameterSource = "" }, "unvalidated", -1},
		{"different_endpoint", 100, func(p *Policy) { p.Capabilities[0].Endpoint = "http://other/chat/completions" }, "unvalidated", -1},
		{"different_model", 100, func(p *Policy) { p.Capabilities[0].Model = "other" }, "unvalidated", -1},
		{"different_mode", 100, func(p *Policy) { p.Capabilities[0].Thinking = true }, "unvalidated", -1},
		{"over_output", 100, func(p *Policy) { p.Default.OutputReserve = 201 }, "over_budget", -1},
		{"no_space", 1, func(p *Policy) { p.Default.SafetyMargin = 1000 }, "over_budget", 0},
		{"ambiguous", 100, func(p *Policy) { p.Capabilities = append(p.Capabilities, p.Capabilities[0]) }, "unvalidated", -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := fixturePolicy()
			if tc.mutate != nil {
				tc.mutate(&p)
			}
			r := Evaluate(p, "http://fixture/chat/completions", "fixture", "test", false, nil, fixtureCount(tc.n))
			if r.Status != tc.status {
				t.Fatalf("%+v", r)
			}
			if tc.available < 0 {
				if r.AvailableInput != nil {
					t.Fatal(r)
				}
			} else if r.AvailableInput == nil || *r.AvailableInput != tc.available {
				t.Fatal(r)
			}
			if r.ValidationError() != nil {
				t.Fatal("observe mode blocked")
			}
			r.Mode = "enforce"
			if (r.ValidationError() == nil) != (r.Status == "within_budget_estimate") {
				t.Fatal("enforce validation mismatch")
			}
		})
	}
}
func TestBudgetRoleOverridesAndParse(t *testing.T) {
	p := fixturePolicy()
	p.Roles = map[string]Role{"short": {10, 5}, "long": {200, 30}}
	a := Evaluate(p, "http://fixture/chat/completions", "fixture", "short", false, nil, fixtureCount(1))
	b := Evaluate(p, "http://fixture/chat/completions", "fixture", "long", false, nil, fixtureCount(1))
	if a.OutputReserve != 10 || b.OutputReserve != 200 || *a.AvailableInput != 695 || *b.AvailableInput != 670 {
		t.Fatal(a, b)
	}
	for _, raw := range []string{`{`, `{"mode":"enforce","default":{"output_reserve":"invalid"}}`} {
		r := Evaluate(Parse(raw), "", "", "", false, nil, fixtureCount(1))
		if r.Status != "unvalidated" || r.Reason != "invalid_policy_json" {
			t.Fatal(r)
		}
	}
}
func TestConservativeMultilingualAndFraming(t *testing.T) {
	for name, text := range map[string]string{"chinese": strings.Repeat("不要红色，预算300元。", 40), "english": strings.Repeat("do not buy red items, budget $50. ", 40), "sku": "SKU-AB_9/2026-0123456789", "long_json": `{"observations":[` + strings.Repeat(`{"sku":"p-001","quantity":9},`, 200) + `{}]}`, "system": strings.Repeat("必须保留执行状态\n", 4000)} {
		t.Run(name, func(t *testing.T) {
			payload := []byte(text)
			c, _ := (ByteCounter{Messages: 2}).Count(payload)
			if c.Tokens <= len(payload) || !c.Conservative || c.Version == "" || c.ExtraMargin <= 0 {
				t.Fatal(c)
			}
			more, _ := (ByteCounter{Messages: 4}).Count(payload)
			if more.Tokens != c.Tokens+64 {
				t.Fatal(more, c)
			}
		})
	}
	fallback, _ := (PreferredCounter{Primary: brokenCounter{}, Fallback: ByteCounter{Messages: 1}}).Count([]byte("中文"))
	if !fallback.Conservative || fallback.FallbackReason == "" {
		t.Fatal(fallback)
	}
	preferred, _ := (PreferredCounter{Primary: fixtureCount(17), Fallback: ByteCounter{}}).Count([]byte("中文"))
	if preferred.Tokens != 17 || preferred.Conservative {
		t.Fatal(preferred)
	}
}
func TestUsageMissingPartialAndError(t *testing.T) {
	r := Report{Count: Count{Tokens: 300}, UsageStatus: "unavailable"}
	r.SetUsage(nil)
	r.SetUsage(&Usage{})
	if r.Usage != nil || r.EstimateError != nil || r.UsageStatus != "unavailable" {
		t.Fatal(r)
	}
	zero, actual, completion := 0, 200, 3
	r.SetUsage(&Usage{CompletionTokens: &completion})
	if r.EstimateError != nil || r.Usage.PromptTokens != nil {
		t.Fatal(r)
	}
	r.SetUsage(&Usage{PromptTokens: &actual})
	if *r.EstimateError != 100 || *r.EstimateErrorRatio != .5 {
		t.Fatal(r)
	}
	r.SetUsage(&Usage{PromptTokens: &zero})
	if *r.EstimateError != 300 {
		t.Fatal(r)
	}
}
