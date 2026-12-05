package modelbudget

import "testing"

func TestContextPolicyOptInAndBounds(t *testing.T) {
	p := ParseContext("")
	if p.ReduceEnabled || p.RecoverEnabled || p.Invalid != "" || p.MaxRetries != 1 {
		t.Fatal(p)
	}
	for _, raw := range []string{`{"max_retries":3}`, `{"max_retries":0}`, `{"trigger_ratio":1.1}`, `{"trigger_ratio":0}`, `{"target_ratio":0.9}`, `{"recovery_ratio":1}`, `{"max_reduction_steps":257}`, `{"max_call_ms":-1}`, `{`} {
		if p := ParseContext(raw); p.Invalid == "" {
			t.Fatal("unsafe settings accepted", raw)
		}
	}
	for _, raw := range []string{`{"reduce_enabled":true}`, `{"recover_enabled":true,"max_retries":2}`, `{"reduce_enabled":true,"recover_enabled":true,"trigger_ratio":0.9,"target_ratio":0.8}`} {
		if p := ParseContext(raw); p.Invalid != "" {
			t.Fatal(raw, p)
		}
	}
}
