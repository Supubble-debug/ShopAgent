package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

const defaultDashScopeBaseURL = "https://dashscope.aliyuncs.com/compatible-mode/v1"

type ModelConfig struct {
	RequestTimeout time.Duration
	BaseURL        string
	APIKey         string
	SmallModel     string
	LargeModel     string
	EnableThinking bool
	BudgetPolicy   string
	ContextPolicy  string
	// Resolved configuration provenance, carried with the same immutable call snapshot.
	EndpointSource   string
	SmallModelSource string
	LargeModelSource string
	// TokenCounter returns only a verified adapter for this exact endpoint/model/mode.
	TokenCounter func(endpoint, model string, thinking bool) modelbudget.Counter
}

func (c ModelConfig) withDefaults() ModelConfig {
	if c.BaseURL == "" {
		c.BaseURL = defaultDashScopeBaseURL
		c.EndpointSource = "ModelConfig.default_base_url"
	}
	if c.SmallModel == "" {
		c.SmallModel = "qwen3.5-flash"
		c.SmallModelSource = "ModelConfig.default_small_model"
	}
	if c.LargeModel == "" {
		c.LargeModel = "qwen3.8-flash"
		c.LargeModelSource = "ModelConfig.default_large_model"
	}
	if c.EndpointSource == "" {
		c.EndpointSource = "runtime.models.base_url"
	}
	if c.SmallModelSource == "" {
		c.SmallModelSource = "runtime.models.small_model"
	}
	if c.LargeModelSource == "" {
		c.LargeModelSource = "runtime.models.large_model"
	}
	return c
}

type LLMClient struct {
	config ModelConfig
	http   *http.Client
	mu     sync.RWMutex
}

func NewLLMClient(config ModelConfig) *LLMClient {
	config = config.withDefaults()
	return &LLMClient{
		config: config,
		http: &http.Client{
			Timeout: func() time.Duration {
				if config.RequestTimeout > 0 {
					return config.RequestTimeout
				}
				return 45 * time.Second
			}(),
		},
	}
}

func (c *LLMClient) Enabled() bool {
	config := c.Config()
	return strings.TrimSpace(config.APIKey) != ""
}

func (c *LLMClient) SmallModel() string {
	return c.Config().SmallModel
}

func (c *LLMClient) LargeModel() string {
	return c.Config().LargeModel
}

func (c *LLMClient) Config() ModelConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.config
}

func (c *LLMClient) UpdateConfig(config ModelConfig) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.config = config.withDefaults()
}

type ChatMessage struct {
	Role      string                `json:"role"`
	Content   string                `json:"content"`
	modelView *observationModelView // trusted server-only provenance; never serialized
}

func (c *LLMClient) Complete(ctx context.Context, model string, messages []ChatMessage, temperature float64) (string, error) {
	return c.modelCall(ctx, model, messages, temperature, false, nil)
}
func (c *LLMClient) Stream(ctx context.Context, model string, messages []ChatMessage, temperature float64, onDelta func(string) error) error {
	_, err := c.modelCall(ctx, model, messages, temperature, true, onDelta)
	return err
}

type RerankDocument struct {
	ID   string
	Text string
}

type RerankResult struct {
	ID    string
	Index int
	Score float64
}

type RerankConfig struct {
	BaseURL string
	APIKey  string
	Model   string
	TopN    int
}

const productRerankInstruction = "根据用户电商导购需求，对候选商品按直接相关性、品牌/品类/属性约束匹配度排序；明显违背用户需求的商品排到后面。"

func productRerankRequestBody(config RerankConfig, query string, documents []RerankDocument) map[string]any {
	texts := make([]string, 0, len(documents))
	for _, document := range documents {
		texts = append(texts, document.Text)
	}
	topN := config.TopN
	if topN <= 0 || topN > len(documents) {
		topN = len(documents)
	}
	return map[string]any{
		"model": strings.TrimSpace(config.Model),
		"input": map[string]any{
			"query":     strings.TrimSpace(query),
			"documents": texts,
		},
		"parameters": map[string]any{
			"top_n":            topN,
			"return_documents": false,
			"instruct":         productRerankInstruction,
		},
	}
}

func (c *LLMClient) Rerank(ctx context.Context, config RerankConfig, query string, documents []RerankDocument) ([]RerankResult, error) {
	if strings.TrimSpace(config.APIKey) == "" {
		config.APIKey = c.Config().APIKey
	}
	if strings.TrimSpace(config.APIKey) == "" {
		return nil, errors.New("rerank disabled: missing api key")
	}
	if strings.TrimSpace(config.BaseURL) == "" {
		config.BaseURL = "https://dashscope.aliyuncs.com"
	}
	if strings.TrimSpace(config.Model) == "" {
		config.Model = "qwen3-vl-rerank"
	}
	if len(documents) == 0 {
		return nil, nil
	}
	requestBody := productRerankRequestBody(config, query, documents)
	payload, err := json.Marshal(requestBody)
	if err != nil {
		return nil, fmt.Errorf("marshal rerank request: %w", err)
	}
	url := strings.TrimRight(config.BaseURL, "/") + "/api/v1/services/rerank/text-rerank/text-rerank"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, fmt.Errorf("create rerank request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(config.APIKey))
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call rerank: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("read rerank response: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("rerank status %d: %s", response.StatusCode, strings.TrimSpace(string(body)))
	}
	var decoded struct {
		Output struct {
			Results []struct {
				Index          int     `json:"index"`
				RelevanceScore float64 `json:"relevance_score"`
			} `json:"results"`
		} `json:"output"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error,omitempty"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		return nil, fmt.Errorf("decode rerank response: %w", err)
	}
	if decoded.Error != nil && decoded.Error.Message != "" {
		return nil, errors.New(decoded.Error.Message)
	}
	results := make([]RerankResult, 0, len(decoded.Output.Results))
	for _, item := range decoded.Output.Results {
		if item.Index < 0 || item.Index >= len(documents) {
			continue
		}
		results = append(results, RerankResult{
			ID:    documents[item.Index].ID,
			Index: item.Index,
			Score: item.RelevanceScore,
		})
	}
	return results, nil
}

func decodeStreamDelta(data string) (string, error) {
	var decoded struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error,omitempty"`
	}
	if err := json.Unmarshal([]byte(data), &decoded); err != nil {
		return "", &LLMError{Code: "stream_parse_error", Cause: err}
	}
	if decoded.Error != nil && decoded.Error.Message != "" {
		return "", &LLMError{Code: "upstream_stream_error"}
	}
	if len(decoded.Choices) == 0 {
		return "", nil
	}
	if decoded.Choices[0].Delta.Content != "" {
		return decoded.Choices[0].Delta.Content, nil
	}
	return decoded.Choices[0].Message.Content, nil
}

// Safe summary errors never include upstream bodies, URLs or credentials.
type LLMError struct {
	Category     string
	ProviderCode string
	ProviderType string
	Adapter      string
	Source       string
	Code         string
	HTTPStatus   int
	Cause        error
}

func (e *LLMError) Error() string { return fmt.Sprintf("%s (http=%d)", e.Code, e.HTTPStatus) }
func (e *LLMError) Unwrap() error { return e.Cause }

func streamFinishCode(reason string) string {
	switch reason {
	case "length":
		return "upstream_length"
	case "content_filter":
		return "upstream_content_filter"
	default:
		return "upstream_termination"
	}
}
