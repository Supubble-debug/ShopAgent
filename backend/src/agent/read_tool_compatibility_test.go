package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func TestReadToolsImageSourcesAndNoDependencyFallback(t *testing.T) {
	for _, tc := range []struct {
		name, raw, file, key, url string
		attachments               []domain.Attachment
	}{
		{"file_priority", `{"file_id":"file_direct","object_key":"shadow","image_url":"https://images.invalid/x"}`, "file_direct", "stored/file_direct", "", nil},
		{"object_priority", `{"object_key":"chosen","image_url":"https://images.invalid/x"}`, "", "chosen", "", nil},
		{"url", `{"image_url":"https://images.invalid/x"}`, "", "", "https://images.invalid/x", nil},
		{"query_is_not_api_path", `{"image_url":"https://images.invalid/x?ref=/api/v1/files/file_wrong"}`, "", "", "https://images.invalid/x?ref=/api/v1/files/file_wrong", nil},
		{"relative_api", `{"image_url":"/api/v1/files/file_api?download=1"}`, "file_api", "stored/file_api", "", nil},
		{"absolute_api", `{"image_url":"https://shop.invalid/api/v1/files/file_api"}`, "file_api", "stored/file_api", "", nil},
		{"api_before_object", `{"object_key":"shadow","image_url":"/api/v1/files/file_api"}`, "file_api", "stored/file_api", "", nil},
		{"attachment_id", `{}`, "file_alias", "stored/file_alias", "", []domain.Attachment{{Type: "image", AttachmentID: "file_alias"}}},
		{"missing_args", ``, "file_att", "stored/file_att", "", []domain.Attachment{{Type: "image", FileID: "file_att"}}},
		{"attachment_url", `{"limit":10}`, "file_url", "stored/file_url", "", []domain.Attachment{{Type: "image", URL: "/api/v1/files/file_url"}}},
		{"attachment_object", `{}`, "", "objects/attachment", "", []domain.Attachment{{Type: "image", ObjectKey: "objects/attachment"}}},
		{"attachment_external", `{}`, "", "", "https://images.invalid/attachment", []domain.Attachment{{Type: "image", URL: "https://images.invalid/attachment"}}},
		{"first_usable_image", `{"file_id":"","object_key":"","image_url":""}`, "file_real", "stored/file_real", "", []domain.Attachment{{Type: "text", FileID: "ignored"}, {Type: "image", URL: " "}, {Type: "image", FileID: "file_real"}, {Type: "image", FileID: "file_later"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newReadToolSpy()
			r := readImageRuntime(s)
			obs := r.toolSearchImageProducts(context.Background(), domain.AgentRun{}, json.RawMessage(tc.raw), tc.attachments)
			if !obs.OK || s.calls[toolSearchImage] != 1 {
				t.Fatal(observationForModel(obs), s.calls)
			}
			expectedLimit := 5
			if strings.Contains(tc.raw, `"limit":10`) {
				expectedLimit = 10
			}
			if s.imageLimit != expectedLimit {
				t.Fatal("image limit/default changed", s.imageLimit, expectedLimit)
			}
			if s.fileID != tc.file || s.searchQuery != tc.key+tc.url {
				t.Fatalf("source got file=%s selected=%s", s.fileID, s.searchQuery)
			}
			if tc.key != "" && (s.calls["ReadObject"] != 1 || s.calls["EmbedReader"] != 1 || s.calls["EmbedSource"] != 0) {
				t.Fatal(s.calls)
			}
			if tc.url != "" && (s.calls["ReadObject"] != 0 || s.calls["EmbedSource"] != 1) {
				t.Fatal(s.calls)
			}
		})
	}
	for _, tc := range []struct{ raw, code, field string }{
		{`{"file_id":null}`, "null_not_allowed", "file_id"}, {`{"file_id":"file_ok","object_key":1}`, "invalid_type", "object_key"},
		{`{"file_id":"file_ok","image_url":"ftp://bad.invalid/x"}`, "invalid_value", "image_url"},
		{`{"image_url":"local/file.png"}`, "invalid_value", "image_url"}, {`{"image_url":"https:///missing-host"}`, "invalid_value", "image_url"},
		{`{"image_url":"garbage/api/v1/files/file_bad"}`, "invalid_value", "image_url"},
		{`{"image_url":"/api/v1/files/not_a_file"}`, "invalid_value", "image_url"},
		{`{"limit":0}`, "invalid_value", "limit"}, {`[]`, "expected_object", "$"},
	} {
		s := newReadToolSpy()
		r := readImageRuntime(s)
		obs := r.toolSearchImageProducts(context.Background(), domain.AgentRun{}, json.RawMessage(tc.raw), []domain.Attachment{{Type: "image", FileID: "file_fallback"}})
		assertWriteArgumentError(t, obs, tc.code, tc.field)
		if len(s.calls) != 0 {
			t.Fatalf("explicit illegal input masked by attachment: %v", s.calls)
		}
	}
	s := newReadToolSpy()
	obs := readImageRuntime(s).toolSearchImageProducts(context.Background(), domain.AgentRun{}, json.RawMessage(`{}`), []domain.Attachment{{Type: "image", FileID: strings.Repeat("x", 65)}})
	assertWriteArgumentError(t, obs, "invalid_value", "file_id")
	if len(s.calls) != 0 {
		t.Fatal(s.calls)
	}
}

func TestReadToolsKnowledgeScopeValidationBeforeTrustedOverride(t *testing.T) {
	for _, tc := range []struct{ raw, code, field string }{
		{`{"query":"a","query":"b"}`, "duplicate_field", "query"}, {`{"query":12}`, "invalid_type", "query"},
		{`{"document_id":null}`, "null_not_allowed", "document_id"}, {`{"document_title":false}`, "invalid_type", "document_title"},
		{`{"limit":0}`, "invalid_value", "limit"}, {`{"oops":1}`, "unknown_field", "oops"},
		{`null`, "null_not_allowed", "$"}, {`[]`, "expected_object", "$"}, {``, "missing_field", "$"},
	} {
		s := newReadToolSpy()
		r := readRuntime(s)
		obs := r.executeTool(context.Background(), domain.AgentRun{}, reactAction{Tool: toolSearchKnowledge, Arguments: json.RawMessage(tc.raw)}, toolExecutionContext{TrustedDocumentTitle: "用户标题"})
		assertWriteArgumentError(t, obs, tc.code, tc.field)
		if len(s.calls) != 0 {
			t.Fatal("scope washed invalid arguments", s.calls)
		}
	}
	for _, raw := range []string{`{}`, `{"query":"用户标题","document_id":"guessed","document_title":"模型标题","product_id":"p_intersection"}`, `{"query":"","document_id":"guessed"}`} {
		s := newReadToolSpy()
		r := readRuntime(s)
		obs := r.executeTool(context.Background(), domain.AgentRun{}, reactAction{Tool: toolSearchKnowledge, Arguments: json.RawMessage(raw)}, toolExecutionContext{TrustedDocumentTitle: "用户标题"})
		if !obs.OK || len(s.plans) != 1 || s.plans[0].DocumentTitle != "用户标题" || s.plans[0].DocumentID != "" || s.plans[0].Query != "" {
			t.Fatal(observationForModel(obs), s.plans)
		}
		if strings.Contains(raw, "p_intersection") && s.plans[0].ProductID != "p_intersection" {
			t.Fatal("trusted title widened product intersection")
		}
	}
}

func TestReadToolsEvaluationDefaultsFalseSwitchesAndRawRejection(t *testing.T) {
	s := newReadToolSpy()
	r := readRuntime(s)
	off := false
	request := ProductSearchEvalRequest{Query: "鼠标", RerankModelEnabled: &off, LLMFilterEnabled: &off}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"limit":0`) || strings.Contains(string(raw), `null`) {
		t.Fatal("internal defaults produce invalid arguments", string(raw))
	}
	args, argErr := decodeReadToolArguments(toolSearchProducts, raw)
	if argErr != nil || args.Limit != 5 || args.RerankModelEnabled == nil || *args.RerankModelEnabled || args.LLMFilterEnabled == nil || *args.LLMFilterEnabled {
		t.Fatal(args, argErr)
	}
	s.products = []domain.ProductCard{{ProductID: "p_mouse", Name: "鼠标", Brand: "Q", CategoryID: "c_mouse"}}
	r.llm = NewLLMClient(ModelConfig{APIKey: "local", BaseURL: "http://model.invalid"})
	r.llm.http.Transport = writeToolRoundTripper(func(*http.Request) (*http.Response, error) {
		t.Fatal("false evaluation switches invoked a model")
		return nil, fmt.Errorf("unexpected model")
	})
	result := r.EvaluateProductSearch(context.Background(), domain.AgentRun{}, request)
	if !result.OK || result.Error != nil || s.calls[toolSearchProducts] != 1 {
		t.Fatal(result, s.calls)
	}
	for _, raw := range []string{`{"query":"mouse","limit":0}`, `{"query":"mouse","limit":11}`, `{"query":"mouse","limit":null}`, `{"query":"mouse","limit":"x"}`, `{"query":"mouse","query":"other"}`} {
		s := newReadToolSpy()
		result := readRuntime(s).EvaluateProductSearchArguments(context.Background(), domain.AgentRun{}, json.RawMessage(raw))
		if result.OK || result.Error == nil || len(s.calls) != 0 || result.RelevanceStatus == relevanceNoMatch {
			t.Fatal("eval masked parameter error", result, s.calls)
		}
	}
	request.Limit = -1
	s = newReadToolSpy()
	result = readRuntime(s).EvaluateProductSearch(context.Background(), domain.AgentRun{}, request)
	if result.Error == nil || len(s.calls) != 0 {
		t.Fatal(result, s.calls)
	}
}
