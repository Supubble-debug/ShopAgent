package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
	"github.com/LYP-leo/xzxg-shop/backend/src/rag"
)

func (s *MySQLStore) MigrateKnowledgeCoverage(ctx context.Context) error {
	exists, err := s.columnExists(ctx, "knowledge_documents", "product_link_state")
	if err != nil {
		return err
	}
	if !exists {
		_, err = s.db.ExecContext(ctx, `ALTER TABLE knowledge_documents ADD COLUMN product_link_state VARCHAR(32) NOT NULL DEFAULT ''`)
	}
	return err
}

type coverageRow struct {
	citation                                                              domain.Citation
	docID, product, merchant, status, kind, state, header, hash, metadata string
	fullMatch, edited                                                     bool
	chars                                                                 int
}

const coverageBody = `COALESCE(NULLIF(c.content,''),c.snippet)`
const coverageColumns = `SELECT c.chunk_id,c.title,LEFT(c.snippet,160),c.source,COALESCE(c.document_id,''),COALESCE(c.chunk_index,-1),CASE WHEN c.content IS NULL OR c.content='' THEN 'legacy_snippet' ELSE c.content_origin END,
 COALESCE(d.document_id,''),COALESCE(d.product_id,''),COALESCE(d.merchant_id,''),COALESCE(d.status,''),COALESCE(d.doc_type,''),COALESCE(d.product_link_state,''),
 COALESCE(BINARY ` + coverageBody + `=BINARY d.content,FALSE),COALESCE(d.updated_at<>d.created_at,FALSE),CHAR_LENGTH(` + coverageBody + `),SHA2(` + coverageBody + `,256),LEFT(COALESCE(CAST(d.metadata_json AS CHAR),'{}'),4096)`

var importerChunk = regexp.MustCompile(`^(.+)_ck_(marketing|faq_[0-9]+|review_[0-9]+)$`)

func importerDocument(id string) (product, document string, ok bool) {
	m := importerChunk.FindStringSubmatch(id)
	if len(m) != 3 {
		return "", "", false
	}
	return m[1], m[1] + "_doc_" + m[2], true
}
func legacyCoverageReason(c coverageRow, product, merchant string) string {
	p, d, ok := importerDocument(c.citation.ChunkID)
	switch {
	case !ok || p != product || c.citation.Source != product:
		return "unconfirmed_import_provenance"
	case c.citation.DocumentID != "" && c.citation.DocumentID != d:
		return "explicit_document_conflict"
	case c.docID == "":
		return "missing_import_document"
	case c.docID != d || c.merchant != merchant:
		return "ownership_conflict"
	case c.product != "" && c.product != product:
		return "bound_to_other_product"
	case c.state == "detached":
		return "explicitly_detached"
	case c.status != "indexed":
		return "document_unavailable"
	case c.product == "" && c.edited && c.state == "":
		return "historical_association_state_unverified"
	case !c.fullMatch:
		return "full_import_text_mismatch"
	default:
		return "verified_import_id_owner_full_text"
	}
}
func (s *MySQLStore) coverageRows(ctx context.Context, reader knowledgeReader, join, where string, args []any, limit int, header bool, lock ...bool) ([]coverageRow, error) {
	extra := `,''`
	if header {
		extra = `,LEFT(d.content,512)`
	}
	q := coverageColumns + extra + ` FROM knowledge_chunks c ` + join + ` WHERE ` + where + ` ORDER BY c.sort_order,c.chunk_id LIMIT ?`
	if len(lock) > 0 && lock[0] {
		q += ` FOR UPDATE`
	}
	args = append(args, limit+1)
	rows, err := reader.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, retrievalError("coverage_query_failed")
	}
	defer rows.Close()
	out := []coverageRow{}
	for rows.Next() {
		var c coverageRow
		if err = rows.Scan(&c.citation.ChunkID, &c.citation.Title, &c.citation.Snippet, &c.citation.Source, &c.citation.DocumentID, &c.citation.ChunkIndex, &c.citation.ContentOrigin, &c.docID, &c.product, &c.merchant, &c.status, &c.kind, &c.state, &c.fullMatch, &c.edited, &c.chars, &c.hash, &c.metadata, &c.header); err != nil {
			return nil, retrievalError("coverage_scan_failed")
		}
		out = append(out, c)
	}
	if rows.Err() != nil {
		return nil, retrievalError("coverage_rows_failed")
	}
	return out, nil
}

// Scope declarations have a deliberately finite grammar. A title/brand/merchant
// match never becomes applicability. Declared scope still isn't verified fact.
type declaredKnowledgeScope struct {
	ProductIDs  []string `json:"product_ids"`
	Models      []string `json:"models"`
	Chips       []string `json:"chips"`
	Series      []string `json:"series"`
	GeneralOnly bool     `json:"general_only"`
}

func declaredApplicability(profile, id, header, metadata string) string {
	var meta struct {
		Applicability *declaredKnowledgeScope `json:"applicability"`
	}
	if json.Unmarshal([]byte(metadata), &meta) != nil {
		return ""
	}
	scope := declaredKnowledgeScope{}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(",，、;；", r) })
	}
	if meta.Applicability != nil {
		scope = *meta.Applicability
	} else {
		for _, line := range strings.Split(header, "\n") {
			line = strings.TrimSpace(line)
			for _, entry := range []struct {
				prefix string
				dest   *[]string
			}{{"适用商品：", &scope.ProductIDs}, {"适用型号：", &scope.Models}, {"适用芯片：", &scope.Chips}, {"适用系列：", &scope.Series}} {
				if strings.HasPrefix(line, entry.prefix) {
					*entry.dest = append(*entry.dest, split(strings.TrimPrefix(line, entry.prefix))...)
				}
			}
			if line == "适用范围：通用原理" || line == "适用范围：通用说明" {
				scope.GeneralOnly = true
			}
		}
	}
	same := func(a, b string) bool {
		return strings.EqualFold(strings.Join(strings.Fields(a), " "), strings.Join(strings.Fields(b), " "))
	}
	known := false
	generation := false
	if len(scope.ProductIDs) > 0 {
		match := false
		for _, v := range scope.ProductIDs {
			if same(v, id) {
				match = true
			}
		}
		if !match {
			return ""
		}
		known = true
		generation = true
	}
	for _, axis := range []struct {
		values []string
		chip   bool
	}{{scope.Models, false}, {scope.Chips, true}, {scope.Series, false}} {
		if len(axis.values) == 0 {
			continue
		}
		match := false
		for _, v := range axis.values {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if axis.chip {
				for _, want := range rag.IdentityAnchors(profile) {
					for _, got := range rag.IdentityAnchors(v) {
						if same(want, got) {
							match = true
							generation = true
						}
					}
				}
			} else if strings.Contains(strings.ToLower(profile), strings.ToLower(v)) {
				match = true
				generation = generation || len(rag.IdentityAnchors(v)) > 0
			}
		}
		if !match {
			return ""
		}
		known = true
	}
	if scope.GeneralOnly {
		return "general_only_unverified"
	}
	if known && generation {
		return "declared_model_scope_unverified"
	}
	// A series/brand declaration without an exact product or generation is not
	// product applicability; generic explanation requires explicit general_only.
	return ""
}
func (s *MySQLStore) searchProductKnowledgeLayered(ctx context.Context, plan rag.RetrievalPlan) (domain.RetrievalResult, error) {
	plan = rag.NormalizePlan(plan)
	policy := plan.Coverage
	ctx, cancel := context.WithTimeout(ctx, time.Duration(policy.TimeoutMS)*time.Millisecond)
	defer cancel()
	cov := &domain.KnowledgeCoverage{Status: "incomplete", ProductID: plan.ProductID, Paths: []domain.KnowledgeCoveragePath{}, Decisions: []domain.KnowledgeCoverageDecision{}, Gaps: []string{}, Sufficiency: "unverified", MaxQueries: policy.MaxQueries, MaxCandidates: policy.MaxCandidates, MaxBodyChars: policy.MaxBodyChars, TimeoutMS: policy.TimeoutMS}
	result := domain.RetrievalResult{Coverage: cov, Items: []domain.Citation{}, ExecutionStatus: "ok", EvidenceStatus: "unknown", Channels: map[string]domain.RetrievalChannel{"scope": {Status: "ok"}, "keyword": {Status: "ok"}, "vector": {Status: "disabled", Code: "bounded_product_layers"}, "hydrate": {Status: "skipped"}}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		result.ExecutionStatus = "error"
		result.Channels["scope"] = domain.RetrievalChannel{Status: "error", Code: "scope_query_failed"}
		return result, retrievalError("coverage_snapshot_failed")
	}
	defer tx.Rollback()
	var profile, merchant, status string
	cov.Queries++
	err = tx.QueryRowContext(ctx, `SELECT name,merchant_id,status FROM products WHERE product_id=?`, plan.ProductID).Scan(&profile, &merchant, &status)
	code := ""
	if errors.Is(err, sql.ErrNoRows) {
		code = "product_not_found"
	} else if err != nil {
		code = "scope_query_failed"
	} else if status != "active" {
		code = "product_unavailable"
	}
	if code != "" {
		result.ExecutionStatus = "error"
		result.Channels["scope"] = domain.RetrievalChannel{Status: "error", Code: code}
		return result, retrievalError(code)
	}
	accepted := []coverageRow{}
	seen := map[string]bool{}
	failed, successful := false, false
	boundCount := 0
	phases := []string{"associated_documents", "verified_legacy_import", "unbound_discovery"}
	for _, phase := range phases {
		if cov.Queries >= cov.MaxQueries || cov.Candidates >= cov.MaxCandidates {
			cov.Partial = true
			cov.Gaps = append(cov.Gaps, "lookup_budget_exhausted")
			break
		}
		per := cov.MaxCandidates / 3
		if per < 1 {
			per = 1
		}
		if per > cov.MaxCandidates-cov.Candidates {
			per = cov.MaxCandidates - cov.Candidates
		}
		join, where, args := `JOIN knowledge_documents d ON d.document_id=COALESCE(NULLIF(c.document_id,''),c.source)`, `d.product_id=? AND d.status='indexed'`, []any{plan.ProductID}
		header := false
		switch phase {
		case "verified_legacy_import":
			join = `LEFT JOIN knowledge_documents d ON d.document_id=REPLACE(c.chunk_id,'_ck_','_doc_')`
			where = `c.source=? AND NOT EXISTS(SELECT 1 FROM knowledge_documents linked WHERE linked.document_id=COALESCE(NULLIF(c.document_id,''),c.source) AND linked.product_id=? AND linked.status='indexed')`
			args = []any{plan.ProductID, plan.ProductID}
		case "unbound_discovery":
			header = true
			where = `d.product_id IS NULL AND d.status='indexed' AND d.product_link_state<>'detached'`
			selectors := []string{`LEFT(d.content,512) LIKE ? ESCAPE '!'`}
			args = []any{literalLike(plan.ProductID)}
			for _, anchor := range rag.IdentityAnchors(profile + " " + plan.Query) {
				selectors = append(selectors, `REGEXP_LIKE(LOWER(CONCAT_WS(' ',c.title,d.content)),?)`)
				args = append(args, rag.IdentityPattern(anchor))
			}
			// General scope is discoverable, but can only support general explanation.
			for _, term := range rag.QueryTerms(plan.Query) {
				if len([]rune(term)) >= 2 && (strings.Contains(term, "芯片") || strings.Contains(term, "架构")) {
					selectors = append(selectors, `(LEFT(d.content,512) LIKE '适用范围：通用%' AND d.content LIKE ? ESCAPE '!')`)
					args = append(args, literalLike(term))
					break
				}
			}
			where += ` AND (` + strings.Join(selectors, ` OR `) + `)`
		}
		if header {
			n := (cov.MaxBodyChars-cov.BodyChars)/512 - 1
			if n < per {
				per = n
			}
			if per <= 0 {
				cov.Partial = true
				cov.Gaps = append(cov.Gaps, "discovery_header_budget_exhausted")
				continue
			}
		}
		cov.Queries++
		rows, e := s.coverageRows(ctx, tx, join, where, args, per, header)
		path := domain.KnowledgeCoveragePath{Path: phase, Status: "ok", Candidates: len(rows)}
		if e != nil {
			failed = true
			path.Status = "error"
			cov.Gaps = append(cov.Gaps, string(e.(retrievalError)))
			cov.Paths = append(cov.Paths, path)
			continue
		}
		successful = true
		if header {
			for _, row := range rows {
				cov.BodyChars += len([]rune(row.header))
			}
		}
		if len(rows) > per {
			rows = rows[:per]
			cov.Partial = true
			cov.Gaps = append(cov.Gaps, phase+"_candidate_limit")
		}
		if phase == "associated_documents" {
			boundCount = len(rows)
		}
		cov.Candidates += len(rows)
		for _, row := range rows {
			reason, applicability := "explicit_product_association", "product_association_not_fact_sufficiency"
			if phase == "verified_legacy_import" {
				reason = legacyCoverageReason(row, plan.ProductID, merchant)
				if reason == "verified_import_id_owner_full_text" && row.state == "" && row.product == "" && !policy.LegacyCompat {
					reason = "unmarked_legacy_state_review_required"
					cov.Gaps = append(cov.Gaps, reason)
				}
				applicability = "verified_product_provenance_not_fact_sufficiency"
			}
			if phase == "unbound_discovery" {
				applicability = declaredApplicability(profile, plan.ProductID, row.header, row.metadata)
				if row.state == "" && !policy.LegacyCompat {
					applicability = ""
					cov.Gaps = append(cov.Gaps, "unmarked_document_relation_state_review_required")
				}
				reason = "explicit_scope_declaration_not_verified_fact"
				if applicability == "" {
					reason = "applicability_unconfirmed_or_identity_conflict"
				}
			}
			if phase == "associated_documents" && rag.IdentityConflict(profile, row.citation.Title) && !rag.IdentityRelevant(profile, row.citation.Title) {
				reason = "associated_title_identity_conflict"
			}
			if phase == "verified_legacy_import" && reason == "verified_import_id_owner_full_text" && rag.IdentityConflict(profile, row.citation.Title+" "+row.citation.Snippet) && !rag.IdentityRelevant(profile, row.citation.Title+" "+row.citation.Snippet) {
				reason = "legacy_identity_conflict"
			}
			ok := phase == "associated_documents" && reason == "explicit_product_association" || phase == "verified_legacy_import" && reason == "verified_import_id_owner_full_text" || phase == "unbound_discovery" && applicability != ""
			if phase == "associated_documents" && strings.Contains(row.metadata, `"applicability"`) && declaredApplicability(profile, plan.ProductID, "", row.metadata) == "" {
				ok = false
				reason = "explicit_applicability_conflict"
			}
			if ok && cov.BodyChars+row.chars > cov.MaxBodyChars {
				ok = false
				reason = "body_budget_exhausted"
				cov.Partial = true
			}
			if seen[row.citation.ChunkID] {
				ok = false
				reason = "already_in_prior_path"
			}
			cov.Decisions = append(cov.Decisions, domain.KnowledgeCoverageDecision{ChunkID: row.citation.ChunkID, DocumentID: row.docID, Path: phase, Reason: reason, Accepted: ok})
			if !ok {
				continue
			}
			cov.BodyChars += row.chars
			row.citation.DocumentID = row.docID
			row.citation.EvidencePath = phase
			row.citation.Applicability = applicability
			row.citation.Authority = "unverified_source"
			row.citation.EvidenceKind = row.kind
			accepted = append(accepted, row)
			seen[row.citation.ChunkID] = true
			path.Accepted++
		}
		cov.Paths = append(cov.Paths, path)
	}
	result.Channels["scope"] = domain.RetrievalChannel{Status: "ok", Count: boundCount}
	if boundCount == 0 {
		result.Channels["scope"] = domain.RetrievalChannel{Status: "ok", Code: "no_associated_documents"}
		cov.Gaps = append(cov.Gaps, "association_coverage_incomplete")
	}
	// Hydrate only pre-selected IDs whose total declared body size fits the budget.
	if len(accepted) > 0 && cov.Queries < cov.MaxQueries {
		ids := []string{}
		byID := map[string]domain.Citation{}
		for _, c := range accepted {
			ids = append(ids, c.citation.ChunkID)
			byID[c.citation.ChunkID] = c.citation
		}
		cov.Queries++
		marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		values := []any{}
		for _, id := range ids {
			values = append(values, id)
		}
		items, e := readKnowledgeFrom(ctx, tx, knowledgeSelect+` WHERE chunk_id IN (`+marks+`)`, values...)
		if e != nil {
			failed = true
			successful = false
			result.Channels["hydrate"] = domain.RetrievalChannel{Status: "error", Code: "coverage_hydrate_failed"}
		} else {
			result.Channels["hydrate"] = domain.RetrievalChannel{Status: "ok", Count: len(items)}
			ranked := []rag.Candidate{}
			byFull := map[string]domain.Citation{}
			for _, item := range items {
				meta := byID[item.ChunkID]
				meta.Content = item.Content
				meta.ContentOrigin = item.ContentOrigin
				meta.OriginalChars = len([]rune(item.Content))
				// Concurrent edits invalidate the metadata body budget and import proof.
				expectedHash := ""
				for _, row := range accepted {
					if row.citation.ChunkID == item.ChunkID {
						expectedHash = row.hash
					}
				}
				if fmt.Sprintf("%x", sha256.Sum256([]byte(item.Content))) != expectedHash || cov.BodyChars > cov.MaxBodyChars || len([]rune(item.Content)) > cov.MaxBodyChars {
					cov.Partial = true
					continue
				}
				byFull[item.ChunkID] = meta
				ranked = append(ranked, rag.Candidate{ChunkID: item.ChunkID, Title: item.Title, Content: item.Content, Snippet: item.Snippet})
			}
			// A scoped related record is not rejected just because its paraphrase lacks
			// the query's literal identity. It remains explicitly insufficient/unverified.
			rankPlan := plan
			rankPlan.Query = ""
			rankPlan.Rerank.TopK = len(ranked)
			ranked = rag.RankCandidates(rankPlan, ranked)
			sort.SliceStable(ranked, func(i, j int) bool {
				a, b := byFull[ranked[i].ChunkID], byFull[ranked[j].ChunkID]
				sa := rag.ScoreCandidate(rag.Candidate{Title: a.Title, Content: a.Content}, rag.QueryTerms(plan.Query), nil)
				sb := rag.ScoreCandidate(rag.Candidate{Title: b.Title, Content: b.Content}, rag.QueryTerms(plan.Query), nil)
				return sa > sb
			})
			if len(ranked) > plan.Rerank.TopK {
				ranked = ranked[:plan.Rerank.TopK]
				cov.Partial = true
			}
			for _, c := range ranked {
				meta := byFull[c.ChunkID]
				meta.Score = rag.ScoreCandidate(rag.Candidate{Title: meta.Title, Content: meta.Content}, rag.QueryTerms(plan.Query), nil)
				result.Items = append(result.Items, meta)
			}
		}
	} else if len(accepted) > 0 {
		cov.Partial = true
		cov.Gaps = append(cov.Gaps, "hydrate_query_budget_exhausted")
	}
	cov.Gaps = append(cov.Gaps, "semantic_fact_sufficiency_not_verified")
	if len(result.Items) == 0 {
		result.EvidenceStatus = "no_match"
		cov.Status = "no_verified_applicable_evidence"
	} else {
		cov.Status = "sources_found_coverage_unverified"
	}
	if failed {
		result.ExecutionStatus = "degraded"
		if !successful {
			result.ExecutionStatus = "error"
			result.EvidenceStatus = "unknown"
			return result, retrievalError("coverage_failed")
		}
	}
	return result, nil
}
