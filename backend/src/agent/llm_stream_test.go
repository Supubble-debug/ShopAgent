package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStreamCompletionSignals(t *testing.T) {
	for _, v := range []struct{ name, body, code string }{
		{"done", "data: [DONE]\n\n", ""},
		{"finish_only", "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n", ""},
		{"eof", "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n", "premature_eof"},
		{"parse", "data: invalid\n\n", "stream_parse_error"},
		{"length", "data: {\"choices\":[{\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n", "upstream_length"},
	} {
		t.Run(v.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, v.body) }))
			defer s.Close()
			c := NewLLMClient(ModelConfig{BaseURL: s.URL, APIKey: "local"})
			err := c.Stream(context.Background(), "test", nil, 0, func(string) error { return nil })
			if v.code == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				var e *LLMError
				if !errors.As(err, &e) || e.Code != v.code {
					t.Fatalf("%s: %v", v.code, err)
				}
			}
		})
	}
}
