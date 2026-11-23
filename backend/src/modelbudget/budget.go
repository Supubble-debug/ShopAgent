// Package modelbudget observes complete serialized text-generation requests.
// No provider limits are inferred from model names. Policies are operator evidence.
package modelbudget

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

type Limit struct {
	Tokens int    `json:"tokens"` // zero means explicitly no independent limit, only for input
	Source string `json:"source"`
}
type Capability struct {
	Endpoint          string `json:"endpoint"` // exact full chat/completions URL
	Model             string `json:"model"`
	Thinking          bool   `json:"thinking"`
	Window            Limit  `json:"window"`
	Input             Limit  `json:"input"`
	Output            Limit  `json:"output"`
	OutputParameter   string `json:"output_parameter"`
	ParameterSource   string `json:"parameter_source"`
	VerifiedAt        string `json:"verified_at"`
	StreamUsageSource string `json:"stream_usage_source,omitempty"`
	ErrorAdapter      string `json:"error_adapter,omitempty"`
	ErrorSource       string `json:"error_source,omitempty"`
}
type Role struct {
	OutputReserve int `json:"output_reserve"`
	SafetyMargin  int `json:"safety_margin"`
}
type Policy struct {
	Mode               string          `json:"mode"` // observe (default), enforce
	Default            Role            `json:"default"`
	Roles              map[string]Role `json:"roles"`
	Capabilities       []Capability    `json:"capabilities"`
	RequestStreamUsage bool            `json:"request_stream_usage"`
	// ParseError is deliberately not the raw configuration or parser error.
	ParseError string `json:"-"`
}

func Parse(raw string) Policy {
	p := Policy{Mode: "observe", Default: Role{OutputReserve: 4096, SafetyMargin: 1024}}
	if strings.TrimSpace(raw) == "" {
		return p
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		p.ParseError = "invalid_policy_json"
	}
	return p
}

// Counter adapters must include the provider's message template and protocol overhead.
// A tokenizer for content alone must not claim an exact complete-input count.
type Counter interface {
	Count(requestJSON []byte) (Count, error)
}
type Count struct {
	FallbackReason string `json:"fallback_reason,omitempty"`
	Tokens         int    `json:"tokens"`
	Method         string `json:"method"`
	Version        string `json:"version"`
	Source         string `json:"source"`
	Conservative   bool   `json:"conservative_estimate"`
	ExtraMargin    int    `json:"estimator_extra_margin"`
}

// ByteCounter counts serialized UTF-8 bytes (including roles, escaping, request
// fields), adds 25%, plus 32 per message and 64 for hidden chat framing. This
// intentionally overestimates typical byte-BPE text but is NOT a provider proof.
// There is no installed, verified tokenizer for the currently configured aliases.
type ByteCounter struct{ Messages int }

func (c ByteCounter) Count(payload []byte) (Count, error) {
	extra := (len(payload)+3)/4 + 32*c.Messages + 64
	return Count{Tokens: len(payload) + extra, Method: "serialized_utf8_bytes_plus_25pct_and_framing", Version: "1", Source: "backend/src/modelbudget/budget.go", Conservative: true, ExtraMargin: extra}, nil
}

// PreferredCounter falls back if a verified adapter cannot count this request.
type PreferredCounter struct {
	Primary  Counter
	Fallback Counter
}

func (c PreferredCounter) Count(payload []byte) (Count, error) {
	if c.Primary != nil {
		v, e := c.Primary.Count(payload)
		if e == nil && v.Tokens >= 0 && v.Method != "" && v.Version != "" && v.Source != "" {
			return v, nil
		}
	}
	v, e := c.Fallback.Count(payload)
	v.FallbackReason = "tokenizer_adapter_failed"
	return v, e
}

type Usage struct {
	PromptTokens     *int `json:"prompt_tokens"`
	CompletionTokens *int `json:"completion_tokens"`
	TotalTokens      *int `json:"total_tokens"`
}
type Report struct {
	OriginalPromptHash  string        `json:"original_prompt_hash"`
	OriginalPromptChars int           `json:"original_prompt_chars"`
	Temperature         float64       `json:"temperature"`
	LogicalCallID       string        `json:"logical_call_id"`
	Attempt             int           `json:"attempt"`
	RetryCount          int           `json:"retry_count"`
	Context             *ContextTrace `json:"context,omitempty"`
	CallID              string        `json:"call_id"`
	PromptHash          string        `json:"prompt_hash"`
	RequestHash         string        `json:"request_hash"`
	Stream              bool          `json:"stream"`
	ResponseModel       *string       `json:"response_model"`

	OutputParameterApplied string      `json:"output_parameter_applied,omitempty"`
	StreamUsageRequested   bool        `json:"stream_usage_requested"`
	Model                  string      `json:"model"`
	Role                   string      `json:"role"`
	ModelConfigSource      string      `json:"model_config_source"`
	EndpointConfigSource   string      `json:"endpoint_config_source"`
	PolicySource           string      `json:"policy_source"`
	PolicyHash             string      `json:"policy_hash"`
	EndpointID             string      `json:"endpoint_id"`
	Thinking               bool        `json:"thinking"`
	Mode                   string      `json:"mode"`
	Status                 string      `json:"status"` // unvalidated, within_budget_estimate, over_budget
	Reason                 string      `json:"reason"`
	Capability             *Capability `json:"capability"`
	Count                  Count       `json:"count"`
	OutputReserve          int         `json:"output_reserve"`
	SafetyMargin           int         `json:"safety_margin"`
	AvailableInput         *int        `json:"available_input"`
	Utilization            *float64    `json:"utilization"`
	PromptChars            int         `json:"prompt_chars"`
	RequestBytes           int         `json:"request_bytes"`
	Sent                   bool        `json:"sent"`
	Usage                  *Usage      `json:"usage"`
	UsageStatus            string      `json:"usage_status"`
	EstimateError          *int        `json:"estimate_error_tokens"` // estimate - actual
	EstimateErrorRatio     *float64    `json:"estimate_error_ratio"`
}

func Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(h[:])
}
func Evaluate(p Policy, endpoint, model, role string, thinking bool, payload []byte, counter Counter) Report {
	r := Report{Model: model, Role: role, EndpointID: Hash(endpoint), Thinking: thinking, Mode: p.Mode, Status: "unvalidated", Reason: "capability_unknown", UsageStatus: "unavailable", RequestBytes: len(payload)}
	if r.Mode == "" {
		r.Mode = "observe"
	}
	setting := p.Default
	if v, ok := p.Roles[role]; ok {
		setting = v
	}
	r.OutputReserve = setting.OutputReserve
	r.SafetyMargin = setting.SafetyMargin
	count, err := counter.Count(payload)
	if err != nil || count.Tokens < 0 || count.Method == "" || count.Version == "" || count.Source == "" {
		r.Reason = "counter_unavailable"
		return r
	}
	r.Count = count
	if p.ParseError != "" {
		r.Reason = p.ParseError
		return r
	}
	if r.Mode != "observe" && r.Mode != "enforce" {
		r.Reason = "invalid_mode"
		return r
	}
	if setting.OutputReserve <= 0 || setting.SafetyMargin < 0 {
		r.Reason = "invalid_role_budget"
		return r
	}
	matches := 0
	for _, c := range p.Capabilities {
		if c.Endpoint == endpoint && c.Model == model && c.Thinking == thinking {
			v := c
			r.Capability = &v
			matches++
		}
	}
	if matches == 0 {
		return r
	}
	if matches != 1 {
		r.Reason = "ambiguous_capability"
		return r
	}
	c := r.Capability
	if c.Window.Tokens <= 0 || c.Input.Tokens < 0 || c.Output.Tokens <= 0 || c.Window.Source == "" || c.Input.Source == "" || c.Output.Source == "" || c.VerifiedAt == "" {
		r.Reason = "incomplete_capability_evidence"
		return r
	}
	if c.OutputParameter != "max_tokens" && c.OutputParameter != "max_completion_tokens" || c.ParameterSource == "" {
		r.Reason = "output_parameter_unverified"
		return r
	}
	if setting.OutputReserve > c.Output.Tokens {
		r.Status = "over_budget"
		r.Reason = "output_reserve_exceeds_limit"
		return r
	}
	available := c.Window.Tokens - setting.OutputReserve - setting.SafetyMargin
	if c.Input.Tokens > 0 && c.Input.Tokens-setting.SafetyMargin < available {
		available = c.Input.Tokens - setting.SafetyMargin
	}
	if available < 0 {
		available = 0
	}
	r.AvailableInput = &available
	if available > 0 {
		u := float64(count.Tokens) / float64(available)
		r.Utilization = &u
	}
	r.Status = "within_budget_estimate"
	r.Reason = "estimated_input_within_limits"
	if count.Tokens > available {
		r.Status = "over_budget"
		r.Reason = "estimated_input_exceeds_limit"
	}
	return r
}
func (r *Report) SetUsage(u *Usage) {
	if u == nil || (u.PromptTokens == nil && u.CompletionTokens == nil && u.TotalTokens == nil) {
		return
	}
	if r.Usage == nil {
		r.Usage = &Usage{}
	}
	if u.PromptTokens != nil {
		r.Usage.PromptTokens = u.PromptTokens
	}
	if u.CompletionTokens != nil {
		r.Usage.CompletionTokens = u.CompletionTokens
	}
	if u.TotalTokens != nil {
		r.Usage.TotalTokens = u.TotalTokens
	}
	r.UsageStatus = "available"
	if u.PromptTokens != nil {
		e := r.Count.Tokens - *u.PromptTokens
		r.EstimateError = &e
		r.EstimateErrorRatio = nil
		if *u.PromptTokens > 0 {
			f := float64(e) / float64(*u.PromptTokens)
			r.EstimateErrorRatio = &f
		}
	}
}
func (r Report) ValidationError() error {
	if r.Mode == "enforce" && r.Status != "within_budget_estimate" {
		return fmt.Errorf("model_budget_%s: %s", r.Status, r.Reason)
	}
	return nil
}
