package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

type rerankDetailSpy struct {
	*readToolSpy
	rows  []domain.ProductDetail
	err   error
	calls int
	ids   []string
}

func (s *rerankDetailSpy) ProductDetailsForRerank(_ context.Context, ids []string) ([]domain.ProductDetail, error) {
	s.calls++
	s.ids = append([]string{}, ids...)
	return s.rows, s.err
}

type extractionRecorder struct {
	r         *Runtime
	requests  *[]recordedProductRerank
	calls     atomic.Int32
	transform func(rerankBlockOutput) rerankBlockOutput
	failure   bool
}

func newExtractionRecorder(t *testing.T) (*Runtime, *readToolSpy, domain.AgentRun, *extractionRecorder) {
	t.Helper()
	r, s, run, requests := rerankInputFixture(t)
	rec := &extractionRecorder{r: r, requests: requests}
	previous := r.llm.http.Transport
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/text-rerank") {
			return previous.RoundTrip(req)
		}
		rec.calls.Add(1)
		if rec.failure {
			return nil, errors.New("synthetic_extraction_offline")
		}
		var body struct {
			Messages []ChatMessage `json:"messages"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		switch body.Messages[0].Content {
		case rerankExtractPrompt:
			var b rerankBlock
			_ = json.Unmarshal([]byte(body.Messages[1].Content), &b)
			out := rerankBlockOutput{ID: b.ID, Owner: b.Owner, Unresolved: []string{}}
			for _, s := range b.Spans {
				// Controlled selector; these rules are fixture behavior, not production NLP.
				if !s.Protected && !containsAny(s.Text, []string{"偏好", "运动鞋", "夏天", "轻便", "透气", "外观", "每天", "主要", "使用者"}) && !containsString([]string{"name", "brand", "category", "merchant", "tags", "selling_points"}, s.Field) {
					continue
				}
				out.Facts = append(out.Facts, rerankFact{Kind: "other", SpanIDs: []string{s.ID}})
			}
			if rec.transform != nil {
				out = rec.transform(out)
			}
			raw, _ := json.Marshal(out)
			return memoryHTTPResponse(string(raw)), nil
		default:
			t.Fatalf("unexpected extraction prompt: %s", body.Messages[0].Content)
			return nil, errors.New("unexpected_prompt")
		}
	})
	return r, s, run, rec
}
func TestRerankDetailsActualHTTPAndCandidateSnapshot(t *testing.T) {
	r, s, run, rec := newExtractionRecorder(t)
	s.products[0].MerchantID = "m"
	s.products[0].RecommendReason = strings.Repeat("完整推荐说明", 60) + "末尾：雨天不适用。"
	card := s.products[0]
	d := domain.ProductDetail{ProductCard: card, Attributes: []domain.ProductAttribute{{Key: "单只42码重量", Value: "185", Unit: "g"}}, SuitableFor: []string{"夏天短程通勤"}, NotSuitableFor: []string{"通勤走长路"}, Description: "完整描述；不是经过独立验证的实际性能。"}
	d.Price = "99999.00"
	d.RiskNotes = []string{"注意湿滑路面"}
	spy := &rerankDetailSpy{readToolSpy: s, rows: []domain.ProductDetail{d}}
	r.replaceStoreForTest(spy)
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "夏天运动鞋预算500元以内"}, nil)
	obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
	if !obs.OK || len(*rec.requests) != 1 || spy.calls != 1 || rec.calls.Load() != 0 {
		t.Fatal(observationForModel(obs), spy.calls, rec.calls.Load())
	}
	doc := (*rec.requests)[0].Input.Documents[0]
	for _, want := range []string{"单只42码重量: 185 g", "夏天短程通勤", "通勤走长路", "注意湿滑路面", d.Description, card.RecommendReason, "price: 399.00"} {
		if !strings.Contains(doc, want) {
			t.Fatal("missing", want, doc)
		}
	}
	if strings.Contains(doc, "99999") {
		t.Fatal("detail replaced filtered price", doc)
	}
	t.Logf("actual recorded rerank HTTP query=%s documents=%s", (*rec.requests)[0].Input.Query, doc)
}
func TestRerankLongProductScopeTailAndCache(t *testing.T) {
	r, s, run, rec := newExtractionRecorder(t)
	card := s.products[0]
	card.MerchantID = "m"
	s.products[0] = card
	d := domain.ProductDetail{ProductCard: card, Attributes: []domain.ProductAttribute{{Key: "重量", Value: "单只42码185", Unit: "g"}}, SuitableFor: []string{"商家称适合短距离通勤"}, NotSuitableFor: []string{"长途"}, Description: "开头：单只42码重量185g。" + strings.Repeat("背景介绍。", 700) + "中间：雨天不宜使用，除非保持干燥。" + strings.Repeat("背景介绍。", 700) + "尾部：不适合通勤走长路。"}
	d.RiskNotes = []string{"适用信息有冲突，尚未核验"}
	spy := &rerankDetailSpy{readToolSpy: s, rows: []domain.ProductDetail{d}}
	r.replaceStoreForTest(spy)
	for _, query := range []string{"运动鞋", "透气运动鞋"} {
		ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "夏天通勤的运动鞋"}, nil)
		obs := rerankSearch(r, ctx, run, `{"query":"`+query+`","llm_filter_enabled":false}`)
		details := rerankDetails(t, obs)
		if details["model_call_succeeded"] != true {
			t.Fatal(details)
		}
	}
	if len(*rec.requests) != 2 {
		t.Fatal(len(*rec.requests))
	}
	calls := rec.calls.Load()
	if calls == 0 {
		t.Fatal("no extraction")
	}
	for _, req := range *rec.requests {
		doc := req.Input.Documents[0]
		for _, want := range []string{"单只42码重量185g", "雨天不宜使用，除非保持干燥", "不适合通勤走长路", "适合短距离通勤", "冲突"} {
			if !strings.Contains(doc, want) {
				t.Fatal("missing scope", want, doc)
			}
		}
		if strings.Contains(doc, strings.Repeat("背景介绍。", 20)) {
			t.Fatal("not compact")
		}
	}
	// Same sources, different query: cached extraction, no new model calls.
	x, err := r.cachedProductExtraction(t.Context(), r.newRerankWork(t.Context(), run), productEvidenceSources(card, &d))
	if err != nil || !x.Report.CacheHit || rec.calls.Load() != calls {
		t.Fatal(err, x.Report)
	}
	d.Description += "新增尾部限制：不用于越野。"
	spy.rows[0] = d
	ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "运动鞋"}, nil)
	rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
	if rec.calls.Load() <= calls || !strings.Contains((*rec.requests)[2].Input.Documents[0], "不用于越野") {
		t.Fatal("stale cache")
	}
	t.Logf("recorded compact HTTP document=%s; generation calls after changed source=%d", (*rec.requests)[0].Input.Documents[0], rec.calls.Load())
}
func TestRerankDetailUnavailableIdentityAndDisabled(t *testing.T) {
	for _, mode := range []string{"missing", "read_failed", "wrong_merchant", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			r, s, run, rec := newExtractionRecorder(t)
			s.products[0].MerchantID = "m"
			d := domain.ProductDetail{ProductCard: s.products[0], Description: "must_not_leak"}
			spy := &rerankDetailSpy{readToolSpy: s}
			r.replaceStoreForTest(spy)
			switch mode {
			case "read_failed":
				spy.err = errors.New("offline")
			case "wrong_merchant":
				d.MerchantID = "another"
				spy.rows = []domain.ProductDetail{d}
			case "disabled":
				spy.rows = []domain.ProductDetail{d}
			}
			args := `{"query":"运动鞋","llm_filter_enabled":false}`
			if mode == "disabled" {
				args = `{"query":"运动鞋","llm_filter_enabled":false,"rerank_model_enabled":false}`
			}
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "运动鞋"}, nil)
			obs := rerankSearch(r, ctx, run, args)
			if !obs.OK {
				t.Fatal(observationForModel(obs))
			}
			if mode == "disabled" {
				if spy.calls != 0 || len(*rec.requests) != 0 {
					t.Fatal("new dependency while disabled")
				}
				return
			}
			doc := (*rec.requests)[0].Input.Documents[0]
			if strings.Contains(doc, "must_not_leak") || !strings.Contains(doc, "detail_status:") {
				t.Fatal(doc)
			}
		})
	}
}
func TestRerankExtractionFailuresAndLimits(t *testing.T) {
	for _, mode := range []string{"forged", "omitted", "wrong_owner", "invalid_json", "unavailable", "budget", "call_limit", "canceled", "deadline", "model_failure"} {
		t.Run(mode, func(t *testing.T) {
			r, _, run, rec := newExtractionRecorder(t)
			ctx := t.Context()
			work := r.newRerankWork(ctx, run)
			src := []rerankSource{{ID: "p/description", Owner: "p", Field: "description", Text: "单只42码185g。尾部不适合通勤走长路。"}}
			switch mode {
			case "forged":
				rec.transform = func(o rerankBlockOutput) rerankBlockOutput { o.Facts[0].SpanIDs = []string{"forged"}; return o }
			case "omitted":
				rec.transform = func(o rerankBlockOutput) rerankBlockOutput { o.Facts = nil; return o }
			case "wrong_owner":
				rec.transform = func(o rerankBlockOutput) rerankBlockOutput { o.Owner = "other"; return o }
			case "invalid_json":
				if strictRerankJSON(`{"block_id":0,"unknown":1}`, &rerankBlockOutput{}) == nil {
					t.Fatal("unknown field accepted")
				}
				return
			case "unavailable":
				setReadConfig(t, r, "retrieval.product.rerank.extraction.enabled", "false")
				work = r.newRerankWork(ctx, run)
			case "budget":
				setReadConfig(t, r, "retrieval.product.rerank.extraction.input_tokens", "6000")
				work = r.newRerankWork(ctx, run)
				src[0].Text = strings.Repeat("单只42码185g", 200)
			case "call_limit":
				work.maxCalls = 0
			case "canceled":
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			case "deadline":
				c, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
				ctx = c
			case "model_failure":
				rec.failure = true
			}
			out, err := r.extractRerankSources(ctx, work, src)
			if err == nil || out.Report.Status == "source_verified" {
				t.Fatal(mode, err, out.Report)
			}
		})
	}
}
func TestRerankExtractionCacheConcurrencyAndConfigIsolation(t *testing.T) {
	r, _, run, rec := newExtractionRecorder(t)
	src := []rerankSource{{ID: "p/description", Owner: "p", Field: "description", Text: "单只42码185g。不适用长路。"}}
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.cachedProductExtraction(t.Context(), r.newRerankWork(t.Context(), run), src)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	if rec.calls.Load() != 1 {
		t.Fatal("not singleflight", rec.calls.Load())
	}
	setReadConfig(t, r, "ai.model.memory_retrieval", "changed-model")
	_, err := r.cachedProductExtraction(t.Context(), r.newRerankWork(t.Context(), run), src)
	if err != nil || rec.calls.Load() != 2 {
		t.Fatal("model config not isolated", err, rec.calls.Load())
	}
}
func TestRerankLongProductWithExtractionDisabledUsesPriceFilteredFallback(t *testing.T) {
	r, s, run, rec := newExtractionRecorder(t)
	setReadConfig(t, r, "retrieval.product.rerank.extraction.enabled", "false")
	s.products = append(s.products, domain.ProductCard{ProductID: "expensive", Name: "运动鞋", Price: "501.00"})
	s.products[0].RecommendReason = strings.Repeat("长商品介绍。", 1500) + "尾部不宜长路。"
	obs := rerankSearch(r, t.Context(), run, `{"query":"运动鞋","max_price":500,"llm_filter_enabled":false}`)
	d := rerankDetails(t, obs)
	if d["provider"] != "rule" || d["fallback"] != true || len(obs.ProductIDs) != 1 || obs.ProductIDs[0] == "expensive" || len(*rec.requests) != 0 || rec.calls.Load() != 0 {
		t.Fatal(observationForModel(obs))
	}
}

func setReadConfig(t *testing.T, r *Runtime, key, value string) {
	t.Helper()
	if _, err := r.configs.Upsert(t.Context(), domain.AppConfigInput{ConfigKey: key, ConfigValue: value}); err != nil {
		t.Fatal(err)
	}
}

func TestRerankActualMalformedJSONTimeoutAndCacheWaitCancel(t *testing.T) {
	for _, mode := range []string{"malformed", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			r, _, run, _ := newExtractionRecorder(t)
			r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
				if mode == "malformed" {
					return memoryHTTPResponse("not JSON"), nil
				}
				<-req.Context().Done()
				return nil, req.Context().Err()
			})
			setReadConfig(t, r, "retrieval.product.rerank.extraction.timeout_ms", "100")
			ctx := t.Context()
			x, err := r.extractRerankSources(ctx, r.newRerankWork(ctx, run), []rerankSource{{ID: "p", Owner: "p", Text: "单只42码185g。"}})
			if err == nil || x.Report.Status == "source_verified" {
				t.Fatal(err, x.Report)
			}
		})
	}
	r, _, run, _ := newExtractionRecorder(t)
	entered := make(chan struct{})
	release := make(chan struct{})
	r.llm.http.Transport = writeToolRoundTripper(func(req *http.Request) (*http.Response, error) {
		close(entered)
		<-release
		return nil, errors.New("synthetic_stop")
	})
	sources := []rerankSource{{ID: "p", Owner: "p", Text: "单只42码185g。"}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.cachedProductExtraction(t.Context(), r.newRerankWork(t.Context(), run), sources)
	}()
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.cachedProductExtraction(ctx, nil, sources); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	<-done
}

type recordingRerankCounter struct {
	payload []byte
	tokens  int
}

func (c *recordingRerankCounter) Count(raw []byte) (modelbudget.Count, error) {
	c.payload = append([]byte{}, raw...)
	return modelbudget.Count{Tokens: c.tokens, Method: "synthetic_verified_endpoint_adapter", Version: "test1", Source: "controlled_test"}, nil
}
func TestRerankVerifiedEndpointCounter(t *testing.T) {
	for _, tokens := range []int{100, 130001} {
		t.Run(fmt.Sprint(tokens), func(t *testing.T) {
			r, _, run, requests := rerankInputFixture(t)
			counter := &recordingRerankCounter{tokens: tokens}
			cfg := r.llm.Config()
			cfg.TokenCounter = func(endpoint, model string, thinking bool) modelbudget.Counter {
				if strings.HasSuffix(endpoint, "/text-rerank") && model == "qwen3-vl-rerank" && !thinking {
					return counter
				}
				return nil
			}
			r.llm.UpdateConfig(cfg)
			ctx := withProductUserSources(t.Context(), run, domain.UserMessage{MessageID: run.MessageID, Content: "运动鞋"}, nil)
			obs := rerankSearch(r, ctx, run, `{"query":"运动鞋","llm_filter_enabled":false}`)
			if len(counter.payload) == 0 || !strings.Contains(string(counter.payload), productRerankInstruction) {
				t.Fatal("counter missed final envelope")
			}
			if tokens > 120000 {
				if len(*requests) != 0 || rerankDetails(t, obs)["fallback"] != true {
					t.Fatal(observationForModel(obs))
				}
			} else {
				if len(*requests) != 1 {
					t.Fatal(observationForModel(obs))
				}
				var actual recordedProductRerank
				_ = json.Unmarshal(counter.payload, &actual)
				if actual.Input.Query != (*requests)[0].Input.Query || actual.Input.Documents[0] != (*requests)[0].Input.Documents[0] {
					t.Fatal("counted different input")
				}
			}
		})
	}

}

func TestRerankCoreFieldsCannotBeDiscardedByExtraction(t *testing.T) {
	r, _, run, rec := newExtractionRecorder(t)
	rec.transform = func(o rerankBlockOutput) rerankBlockOutput { o.Facts = nil; return o }
	for _, field := range []string{"name", "brand", "category", "merchant"} {
		out, err := r.extractRerankSources(t.Context(), r.newRerankWork(t.Context(), run), []rerankSource{{ID: "p/" + field, Owner: "p", Field: field, Text: "基础商品字段"}})
		if err == nil || out.Report.Status == "source_verified" {
			t.Fatal("base field dropped", field, out.Report)
		}
	}
}
