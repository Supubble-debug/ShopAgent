package rag

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type evidenceEmbedder struct{ err error }

func (e evidenceEmbedder) EmbedText(context.Context, []string) ([][]float32, error) {
	if e.err != nil {
		return nil, e.err
	}
	return [][]float32{{1, 0}}, nil
}

type failingVectorTransport struct{}

func (failingVectorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("vector transport interrupted")
}
func TestSearchStageErrors(t *testing.T) {
	for _, code := range []string{"embedding_failed", "vector_search_failed"} {
		t.Run(code, func(t *testing.T) {
			embedder := evidenceEmbedder{}
			if code == "embedding_failed" {
				embedder.err = context.DeadlineExceeded
			}
			client := NewClient(Config{Enabled: true, MilvusAddress: "http://isolated.test"}, embedder)
			client.ready = true
			client.client = &http.Client{Transport: failingVectorTransport{}}
			_, err := client.SearchKnowledge(context.Background(), "鞋带", 3)
			var stage *SearchStageError
			if !errors.As(err, &stage) || stage.Code != code {
				t.Fatalf("%v", err)
			}
		})
	}
}

type rejectingVectorTransport struct{}

func (rejectingVectorTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"code":1100,"message":"private upstream error","data":[]}`))}, nil
}
func TestVectorServiceErrorIsNotHealthyEmpty(t *testing.T) {
	client := NewClient(Config{Enabled: true, MilvusAddress: "http://isolated.test"}, evidenceEmbedder{})
	client.ready = true
	client.client = &http.Client{Transport: rejectingVectorTransport{}}
	_, err := client.SearchKnowledge(context.Background(), "保修", 3)
	var stage *SearchStageError
	if !errors.As(err, &stage) || stage.Code != "vector_search_failed" {
		t.Fatalf("service failure swallowed: %v", err)
	}
}
