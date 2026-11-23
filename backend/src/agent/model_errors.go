package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"

	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

const dashscopeErrorSource = "https://help.aliyun.com/en/model-studio/error-code-start"

var dashscopeInputRange = regexp.MustCompile(`^Range of input length should be \[1, [1-9][0-9]*\]\.?$`)
var dashscopeTotalInput = regexp.MustCompile(`^Total message token length exceed model limit \([1-9][0-9]* tokens\)\.?$`)

func classifyTransportError(err error) *LLMError {
	e := &LLMError{Code: "upstream_request_failed", Category: "network_error", Cause: err}
	if errors.Is(err, context.Canceled) {
		e.Code = "request_canceled"
		e.Category = "canceled"
	} else if errors.Is(err, context.DeadlineExceeded) {
		e.Code = "upstream_timeout"
		e.Category = "timeout"
	}
	return e
}
func errorAdapter(config ModelConfig, report *modelbudget.Report) (string, string) {
	if report.Capability != nil && report.Capability.ErrorAdapter == "dashscope-v1" && report.Capability.ErrorSource != "" {
		return "dashscope-v1", dashscopeErrorSource
	}
	u, err := url.Parse(config.BaseURL)
	if err == nil && (u.Hostname() == "dashscope.aliyuncs.com" || u.Hostname() == "dashscope-intl.aliyuncs.com") {
		return "dashscope-v1", dashscopeErrorSource
	}
	return "", ""
}

// Whitelist necessary codes/types. Unknown raw strings and messages never leave
// this parser, including request URLs, authentication headers and private bodies.
func safeProviderCode(value string) string {
	switch value {
	case "InvalidParameter", "InternalError.Algo.InvalidParameter", "invalid_request_error", "invalid_parameter_error", "context_length_exceeded", "Throttling.RateQuota", "Throttling.AllocationQuota", "Throttling.BurstRate", "invalid_api_key", "insufficient_quota", "limit_requests":
		return value
	}
	if value != "" {
		return "unrecognized"
	}
	return ""
}
func classifyUpstreamError(config ModelConfig, report *modelbudget.Report, status int, body []byte, inBand bool) *LLMError {
	var envelope struct {
		Code    string `json:"code"`
		Type    string `json:"type"`
		Message string `json:"message"`
		Error   *struct {
			Code    string `json:"code"`
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &envelope)
	code, kind, message := envelope.Code, envelope.Type, envelope.Message
	if envelope.Error != nil {
		code, kind, message = envelope.Error.Code, envelope.Error.Type, envelope.Error.Message
	}
	adapter, source := errorAdapter(config, report)
	e := &LLMError{Code: "upstream_http_error", Category: "http_error", HTTPStatus: status, ProviderCode: safeProviderCode(code), ProviderType: safeProviderCode(kind), Adapter: adapter, Source: source}
	if inBand {
		e.Code = "upstream_stream_error"
		e.Category = "upstream_error"
	}
	switch status {
	case 401, 403:
		e.Code = "upstream_auth_error"
		e.Category = "authentication"
		return e
	case 429:
		e.Code = "upstream_rate_limit"
		e.Category = "rate_limit"
		return e
	}
	// Documented input-length messages with explicit provider parameter codes only.
	// Range of max_tokens, generic 400s and output finish_reason=length do not match.
	if (status == 400 || inBand) && adapter == "dashscope-v1" && report.PromptChars > 0 && (code == "InvalidParameter" || code == "InternalError.Algo.InvalidParameter") && (dashscopeInputRange.MatchString(message) || dashscopeTotalInput.MatchString(message)) {
		e.Code = "upstream_context_length_exceeded"
		e.Category = "input_context_exceeded"
	}
	return e
}
func streamError(config ModelConfig, report *modelbudget.Report, body []byte) *LLMError {
	var envelope struct {
		Error json.RawMessage `json:"error"`
		Code  string          `json:"code"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return nil
	}
	if (len(envelope.Error) > 0 && string(envelope.Error) != "null") || envelope.Code != "" {
		return classifyUpstreamError(config, report, 200, body, true)
	}
	return nil
}
