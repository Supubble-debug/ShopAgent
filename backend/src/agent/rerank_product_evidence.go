package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/modelbudget"
)

type rerankCacheEntry struct {
	ready chan struct{}
	value rerankExtracted
	err   error
	used  time.Time
	bytes int
}
type rerankProductEvidence struct {
	ProductID    string                  `json:"product_id"`
	DetailStatus string                  `json:"detail_status"`
	Mode         string                  `json:"mode"`
	SourceHash   string                  `json:"source_hash"`
	Extraction   *rerankExtractionReport `json:"extraction,omitempty"`
	Bytes        int                     `json:"document_bytes"`
}

func (r *Runtime) cachedProductExtraction(ctx context.Context, work *rerankWork, sources []rerankSource) (rerankExtracted, error) {
	if err := ctx.Err(); err != nil {
		return rerankExtracted{}, err
	}
	values := r.rerankExtractionValues(ctx, work)
	if !boolFromMap(values, "retrieval.product.rerank.extraction.enabled", true) {
		return rerankExtracted{}, errors.New("extraction_unavailable")
	}
	cfg := r.llm.Config()
	model := r.rerankExtractionModel(ctx, work)
	raw, _ := json.Marshal(sources)
	key := modelbudget.Hash(string(raw) + rerankExtractionVersion + model + cfg.BaseURL + modelbudget.Hash(cfg.APIKey) + cfg.BudgetPolicy + cfg.ContextPolicy + values["ai.context.policy"] + fmt.Sprint(cfg.EnableThinking) + values["ai.budget.policy"] + values["retrieval.product.rerank.extraction.input_tokens"])
	r.extractionMu.Lock()
	if r.extractionCache == nil {
		r.extractionCache = map[string]*rerankCacheEntry{}
	}
	if e, ok := r.extractionCache[key]; ok && time.Since(e.used) < 10*time.Minute {
		e.used = time.Now()
		r.extractionMu.Unlock()
		select {
		case <-ctx.Done():
			return rerankExtracted{}, ctx.Err()
		case <-e.ready:
		}
		out := e.value
		out.Report.CacheHit = true
		out.Report.Calls = 0
		return out, e.err
	}
	// Bound entries, memory and concurrent distinct source extractions. In-flight
	// entries are never evicted; callers receive an explicit resource limitation.
	bytes := 0
	for _, e := range r.extractionCache {
		bytes += e.bytes
	}
	for len(r.extractionCache) >= 64 || bytes > 2<<20 {
		old := ""
		var used time.Time
		for k, e := range r.extractionCache {
			select {
			case <-e.ready:
				if old == "" || e.used.Before(used) {
					old, used = k, e.used
				}
			default:
			}
		}
		if old == "" {
			r.extractionMu.Unlock()
			return rerankExtracted{}, errors.New("extraction_cache_busy")
		}
		bytes -= r.extractionCache[old].bytes
		delete(r.extractionCache, old)
	}
	inflight := 0
	for _, e := range r.extractionCache {
		select {
		case <-e.ready:
		default:
			inflight++
		}
	}
	if inflight >= 2 {
		r.extractionMu.Unlock()
		return rerankExtracted{}, errors.New("extraction_concurrency_limit")
	}
	e := &rerankCacheEntry{ready: make(chan struct{}), used: time.Now()}
	r.extractionCache[key] = e
	r.extractionMu.Unlock()
	out, err := r.extractRerankSources(ctx, work, sources)
	// Cache selected, independently owned source text only. Do not retain a whole
	// large backing string or all input blocks after query-independent extraction.
	cached := out
	cached.Blocks = nil
	cached.Spans = map[string]rerankSpan{}
	for _, f := range out.Facts {
		for _, id := range f.SpanIDs {
			s := out.Spans[id]
			s.Text = strings.Clone(s.Text)
			cached.Spans[id] = s
		}
	}
	payload, _ := json.Marshal(cached)
	r.extractionMu.Lock()
	e.value = cached
	e.err = err
	e.bytes = len(payload)
	total := 0
	for _, entry := range r.extractionCache {
		total += entry.bytes
	}
	for total > 2<<20 {
		old := ""
		var used time.Time
		for k, entry := range r.extractionCache {
			if k == key {
				continue
			}
			select {
			case <-entry.ready:
				if old == "" || entry.used.Before(used) {
					old, used = k, entry.used
				}
			default:
			}
		}
		if old == "" {
			break
		}
		total -= r.extractionCache[old].bytes
		delete(r.extractionCache, old)
	}
	if err != nil || len(payload) > 256<<10 || total > 2<<20 {
		delete(r.extractionCache, key)
	}
	close(e.ready)
	r.extractionMu.Unlock()
	return out, err
}
func productEvidenceSources(p domain.ProductCard, d *domain.ProductDetail) []rerankSource {
	out := []rerankSource{}
	add := func(field, text string) {
		if strings.TrimSpace(text) != "" {
			out = append(out, rerankSource{ID: p.ProductID + "/" + field, Owner: p.ProductID, Field: field, Text: text})
		}
	}
	add("name", p.Name)
	add("brand", p.Brand)
	add("category", p.CategoryID)
	add("merchant", p.MerchantName)
	add("tags", strings.Join(p.Tags, "；"))
	add("selling_points", strings.Join(p.SellingPoints, "；"))
	add("recommend_reason", p.RecommendReason)
	add("risk_notes_card", strings.Join(p.RiskNotes, "；"))
	if d != nil {
		for i, a := range d.Attributes {
			add(fmt.Sprintf("attributes_%d", i), a.Key+": "+a.Value+" "+a.Unit)
		}
		add("suitable_for", strings.Join(d.SuitableFor, "；"))
		add("not_suitable_for", strings.Join(d.NotSuitableFor, "；"))
		if strings.Join(d.RiskNotes, "；") != strings.Join(p.RiskNotes, "；") {
			add("risk_notes_detail", strings.Join(d.RiskNotes, "；"))
		}
		add("description", d.Description)
		if d.RecommendReason != p.RecommendReason {
			add("recommend_reason_detail", d.RecommendReason)
		}
	}
	return out
}
func renderProductExtraction(p domain.ProductCard, x rerankExtracted, status string) string {
	parts := []string{"product_id: " + p.ProductID, "merchant_id: " + p.MerchantID, "price: " + p.Price, "stock_status: " + p.StockStatus, "detail_status: " + status, "source: 商家商品字段自述；尚非独立性能核验；仅作语义匹配"}
	ids := map[string]bool{}
	spans := []rerankSpan{}
	for _, f := range x.Facts {
		for _, id := range f.SpanIDs {
			if !ids[id] {
				ids[id] = true
				spans = append(spans, x.Spans[id])
			}
		}
	}
	sort.SliceStable(spans, func(i, j int) bool {
		if spans[i].SourceID == spans[j].SourceID {
			return spans[i].Start < spans[j].Start
		}
		return spans[i].SourceID < spans[j].SourceID
	})
	// Preserve order and qualifiers; merge adjacent spans to avoid duplicating text.
	for i := 0; i < len(spans); {
		s := spans[i]
		text := s.Text
		j := i + 1
		for j < len(spans) && spans[j].SourceID == s.SourceID && spans[j].Start == spans[j-1].End {
			text += spans[j].Text
			j++
		}
		parts = append(parts, s.Field+": "+text)
		i = j
	}
	if len(x.Unresolved) > 0 {
		parts = append(parts, "unresolved: 商品字段存在冲突或歧义，尚未核验；保留各自来源限定")
	}
	return strings.Join(parts, "\n")
}
func (r *Runtime) prepareRerankDocuments(ctx context.Context, model, query string, products []domain.ProductCard, work *rerankWork) ([]RerankDocument, []rerankProductEvidence, error) {
	if work == nil {
		work = r.newRerankWork(ctx, domain.AgentRun{})
	}
	details := map[string]domain.ProductDetail{}
	status := "capability_unavailable_card_only"
	if reader, ok := r.store.(interface {
		ProductDetailsForRerank(context.Context, []string) ([]domain.ProductDetail, error)
	}); ok {
		status = "missing_or_not_visible"
		detailCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		rows, err := reader.ProductDetailsForRerank(detailCtx, productCardIDs(products))
		cancel()
		if err != nil {
			status = "read_failed_card_only"
		} else {
			wanted := map[string]domain.ProductCard{}
			for _, p := range products {
				wanted[p.ProductID] = p
			}
			invalid := map[string]bool{}
			for _, d := range rows {
				if invalid[d.ProductID] {
					continue
				}
				p, ok := wanted[d.ProductID]
				if ok && p.MerchantID == d.MerchantID && (d.Status == "" || d.Status == domain.ProductStatusActive) {
					if _, duplicate := details[d.ProductID]; !duplicate {
						details[d.ProductID] = d
					} else {
						delete(details, d.ProductID)
						invalid[d.ProductID] = true
						status = "duplicate_detail_identity"
					}
				}
			}
		}
	}
	docs := make([]RerankDocument, len(products))
	reports := make([]rerankProductEvidence, len(products))
	sources := make([][]rerankSource, len(products))
	for i, p := range products {
		st := status
		var detail *domain.ProductDetail
		if d, ok := details[p.ProductID]; ok {
			detail = &d
			st = "loaded_merchant_claims_not_independently_verified"
		}
		sources[i] = productEvidenceSources(p, detail)
		raw, _ := json.Marshal(sources[i])
		reports[i] = rerankProductEvidence{ProductID: p.ProductID, DetailStatus: st, Mode: "raw_fields", SourceHash: modelbudget.Hash(string(raw))}
		text := productRerankDocument(p) + "\nsource: 商家商品字段自述；不是独立性能核验\ndetail_status: " + st
		if detail != nil {
			for _, s := range sources[i] {
				if strings.HasPrefix(s.Field, "attributes_") || containsAny(s.Field, []string{"suitable_for", "description", "risk_notes_detail", "recommend_reason_detail"}) {
					text += "\n" + s.Field + ": " + s.Text
				}
			}
		}
		docs[i] = RerankDocument{ID: p.ProductID, Text: text}
		reports[i].Bytes = len(text)
	}
	// Query/count failures cannot be repaired by dropping product fields.
	if _, err := productRerankBudget(model, query, []RerankDocument{}); err != nil {
		return docs, reports, err
	}
	minimum := make([]RerankDocument, len(docs))
	if _, e := productRerankBudget(model, query, minimum); e != nil {
		return docs, reports, e
	}
	attempted := map[int]bool{}
	for {
		if _, err := productRerankBudget(model, query, docs); err == nil {
			return docs, reports, nil
		}
		longest := -1
		for i, d := range docs {
			if !attempted[i] && (longest < 0 || len(d.Text) > len(docs[longest].Text)) {
				longest = i
			}
		}
		if longest < 0 {
			return docs, reports, &rerankInputLimitError{reason: "verified extraction still exceeds request/item budget; no candidates removed"}
		}
		i := longest
		attempted[i] = true
		x, err := r.cachedProductExtraction(ctx, work, sources[i])
		reports[i].Extraction = &x.Report
		if err != nil {
			reports[i].Mode = "extraction_failed_raw_still_over_budget"
			return docs, reports, err
		}
		docs[i].Text = renderProductExtraction(products[i], x, reports[i].DetailStatus)
		reports[i].Mode = "source_verified_extraction_semantics_not_proven"
		reports[i].Bytes = len(docs[i].Text)
	}
}
