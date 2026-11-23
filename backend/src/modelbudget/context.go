package modelbudget

import (
	"encoding/json"
	"math"
	"strings"
)

// ContextPolicy is independent from budget observation/enforcement. All mutations
// and provider-error recovery require explicit opt-in AND verified capabilities.
type ContextPolicy struct {
	ReduceEnabled     bool    `json:"reduce_enabled"`
	RecoverEnabled    bool    `json:"recover_enabled"`
	TriggerRatio      float64 `json:"trigger_ratio"`
	TargetRatio       float64 `json:"target_ratio"`
	RecoveryRatio     float64 `json:"recovery_ratio"`
	MaxRetries        int     `json:"max_retries"`
	MaxReductionSteps int     `json:"max_reduction_steps"`
	MaxCallMS         int     `json:"max_call_ms"` // zero: inherit original client/Run deadline
	Invalid           string  `json:"-"`
}

func ParseContext(raw string) ContextPolicy {
	p := ContextPolicy{TriggerRatio: .8, TargetRatio: .7, RecoveryRatio: .75, MaxRetries: 1, MaxReductionSteps: 128}
	if strings.TrimSpace(raw) != "" {
		if json.Unmarshal([]byte(raw), &p) != nil {
			p.Invalid = "invalid_context_policy_json"
			return p
		}
	}
	if p.TriggerRatio <= 0 || p.TriggerRatio > 1 || p.TargetRatio <= 0 || p.TargetRatio > p.TriggerRatio || math.IsNaN(p.TriggerRatio) || math.IsNaN(p.TargetRatio) || p.RecoveryRatio <= 0 || p.RecoveryRatio >= 1 || p.MaxRetries < 1 || p.MaxRetries > 2 || p.MaxReductionSteps < 1 || p.MaxReductionSteps > 256 || p.MaxCallMS < 0 {
		p.Invalid = "invalid_context_policy_settings"
	}
	return p
}

type Reduction struct {
	Strategy     string `json:"strategy"`
	MessageIndex int    `json:"message_index"`
	JSONPointer  string `json:"json_pointer"`
	BeforeTokens int    `json:"before_estimated_input_tokens"`
	AfterTokens  int    `json:"after_estimated_input_tokens"`
	BeforeBytes  int    `json:"before_request_bytes"`
	AfterBytes   int    `json:"after_request_bytes"`
	BeforeHash   string `json:"before_request_hash"`
	AfterHash    string `json:"after_request_hash"`
}
type ContextTrace struct {
	HTTPStatus        int         `json:"http_status,omitempty"`
	PolicySource      string      `json:"policy_source"`
	PolicyHash        string      `json:"policy_hash"`
	ReduceEnabled     bool        `json:"reduce_enabled"`
	RecoverEnabled    bool        `json:"recover_enabled"`
	Trigger           string      `json:"trigger"`
	Decision          string      `json:"decision"`
	TriggerRatio      float64     `json:"trigger_ratio"`
	TargetRatio       float64     `json:"target_ratio"`
	Changes           []Reduction `json:"changes"`
	ErrorCategory     string      `json:"error_category,omitempty"`
	ProviderCode      string      `json:"provider_code,omitempty"`
	ProviderType      string      `json:"provider_type,omitempty"`
	ErrorAdapter      string      `json:"error_adapter,omitempty"`
	ErrorSource       string      `json:"error_source,omitempty"`
	ContentDelivered  bool        `json:"content_delivered"`
	AttemptDurationMS int64       `json:"attempt_duration_ms"`
	LogicalElapsedMS  int64       `json:"logical_elapsed_ms"`
}
