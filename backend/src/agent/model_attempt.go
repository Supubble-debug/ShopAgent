package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
	"io"
	"net/http"
	"strings"
)

func completeModelAttempt(ctx context.Context, client *http.Client, config ModelConfig, payload []byte, budget *modelbudget.Report) (string, error) {
	url := strings.TrimRight(config.BaseURL, "/") + "/chat/completions"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return "", &LLMError{Code: "upstream_request_invalid", Category: "request_invalid"}
	}
	request.Header.Set("Authorization", "Bearer "+config.APIKey)
	request.Header.Set("Content-Type", "application/json")

	budget.Sent = true
	response, err := client.Do(request)
	if err != nil {
		return "", classifyTransportError(err)
	}
	defer response.Body.Close()

	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return "", classifyTransportError(err)
	}
	observeModelResponseMetadata(budget, body)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return "", classifyUpstreamError(config, budget, response.StatusCode, body, false)
	}

	var decoded struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error,omitempty"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return "", &LLMError{Code: "upstream_response_invalid", Category: "protocol_error"}
	}
	observeModelResponseMetadata(budget, body)
	if decoded.Error != nil && decoded.Error.Message != "" {
		return "", classifyUpstreamError(config, budget, response.StatusCode, body, true)
	}
	if len(decoded.Choices) == 0 {
		return "", errors.New("llm response has no choices")
	}
	content := strings.TrimSpace(decoded.Choices[0].Message.Content)
	if content == "" {
		return "", errors.New("llm response is empty")
	}
	return content, nil
}

func streamModelAttempt(ctx context.Context, client *http.Client, config ModelConfig, payload []byte, budget *modelbudget.Report, onDelta func(string) error) error {
	url := strings.TrimRight(config.BaseURL, "/") + "/chat/completions"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return &LLMError{Code: "upstream_request_invalid", Category: "request_invalid"}
	}
	request.Header.Set("Authorization", "Bearer "+config.APIKey)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "text/event-stream")

	budget.Sent = true
	response, err := client.Do(request)
	if err != nil {
		return classifyTransportError(err)
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 64<<10))
		observeModelResponseMetadata(budget, body)
		return classifyUpstreamError(config, budget, response.StatusCode, body, false)
	}

	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 2<<20)
	finished := false
	finishReason := ""
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			if finishReason != "" && !finished {
				return &LLMError{Code: streamFinishCode(finishReason)}
			}
			return nil
		}
		var terminal struct {
			Choices []struct {
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
		}
		observeModelResponseMetadata(budget, []byte(data))
		if upstream := streamError(config, budget, []byte(data)); upstream != nil {
			return upstream
		}
		if json.Unmarshal([]byte(data), &terminal) == nil && len(terminal.Choices) > 0 && terminal.Choices[0].FinishReason != nil {
			finishReason = *terminal.Choices[0].FinishReason
			finished = finishReason == "stop" || finishReason == "tool_calls"
		}
		delta, err := decodeStreamDelta(data)
		if err != nil {
			return err
		}
		if delta == "" {
			continue
		}
		if err := onDelta(delta); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return &LLMError{Code: "request_canceled", Cause: err}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return &LLMError{Code: "upstream_timeout", Cause: err}
		}
		return &LLMError{Code: "stream_read_error", Cause: err}
	}
	if !finished {
		if finishReason != "" {
			return &LLMError{Code: streamFinishCode(finishReason)}
		}
		return &LLMError{Code: "premature_eof"}
	}
	return nil
}
