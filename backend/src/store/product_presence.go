package store

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Source lookup is scoped to the persisted original message and the same account
// and session. No assistant answer or generated summary participates.
func (s *MySQLStore) ProductUserSources(ctx context.Context, account, runID string, since time.Time, limit int) (domain.ProductUserSources, error) {
	var result domain.ProductUserSources
	err := s.db.QueryRowContext(ctx, `SELECT um.message_id,um.session_id,um.account_id,um.content FROM agent_runs ar JOIN user_messages um ON um.message_id=ar.message_id AND um.account_id=ar.account_id AND um.session_id=ar.session_id JOIN chat_sessions cs ON cs.session_id=ar.session_id AND cs.account_id=ar.account_id WHERE ar.run_id=? AND ar.account_id=? AND cs.deleted_at IS NULL`, runID, account).Scan(&result.Current.MessageID, &result.Current.SessionID, &result.Current.AccountID, &result.Current.Content)
	if err != nil {
		return result, errors.New("user_source_unavailable")
	}
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	rows, err := s.db.QueryContext(ctx, `SELECT ar.run_id,ar.message_id,ar.session_id,ar.account_id,um.content,ar.created_at,COALESCE(CAST(ar.blocks_json AS CHAR),'') `+ConversationHistoryEligibilitySQL+` AND um.session_id=ar.session_id AND ar.account_id=? AND ar.session_id=? AND ar.run_id<>? AND ar.created_at>=? ORDER BY ar.created_at DESC,ar.run_id DESC LIMIT ?`, account, result.Current.SessionID, runID, since, limit)
	if err != nil {
		return result, errors.New("user_source_unavailable")
	}
	defer rows.Close()
	for rows.Next() {
		var item domain.ConversationRecord
		var blocks string
		if err = rows.Scan(&item.RunID, &item.MessageID, &item.SessionID, &item.AccountID, &item.UserQuery, &item.CreatedAt, &blocks); err != nil {
			return result, errors.New("user_source_unavailable")
		}
		item.ProductIDs, item.ProductRefs = productRefsFromBlocksJSON(blocks)
		result.History = append(result.History, item)
	}
	if rows.Err() != nil {
		return result, errors.New("user_source_unavailable")
	}
	for i, j := 0, len(result.History)-1; i < j; i, j = i+1, j-1 {
		result.History[i], result.History[j] = result.History[j], result.History[i]
	}
	rows.Close()
	s.conversationToolEvidence(ctx, result.History)
	return result, nil
}
func literalLike(value string) string {
	r := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")
	return "%" + r.Replace(strings.ToLower(value)) + "%"
}

// A bounded, current SQL read, independent of recommendation filters and vector
// TopK. A lexical miss is explicitly NOT proof of platform-wide non-existence.
func (s *MySQLStore) LookupProductPresence(ctx context.Context, targets []string) (domain.ProductPresenceReport, error) {
	return s.readProductInventory(ctx, targets, nil, nil, nil)
}

// Inventory evidence supplements recommendation recall with inactive items and
// live SKU availability. A verified price boundary applies before the row cap.
func (s *MySQLStore) ProductSearchInventory(ctx context.Context, targets []string, minCents, maxCents *int64, recalled []string) (domain.ProductPresenceReport, error) {
	return s.readProductInventory(ctx, targets, minCents, maxCents, recalled)
}

func (s *MySQLStore) readProductInventory(ctx context.Context, targets []string, minCents, maxCents *int64, recalled []string) (domain.ProductPresenceReport, error) {
	report := domain.ProductPresenceReport{Targets: []domain.ProductPresenceTarget{}, CheckedAt: time.Now().UTC(), ExecutionStatus: "ok", EvidenceScope: "current_catalog_name_brand_id_literal_tokens; display_up_to_20_items_per_target; no_platform_absence_proof"}
	recallSet, available := map[string]bool{}, map[string]bool{}
	for _, id := range recalled {
		recallSet[id] = true
	}
	if len(targets) == 0 || len(targets) > 4 {
		return report, errors.New("invalid_presence_scope")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, target := range targets {
		terms := strings.Fields(target)
		if len(terms) == 0 || len(terms) > 8 || len([]rune(target)) > 128 {
			return report, errors.New("invalid_presence_scope")
		}
		pattern := strings.ReplaceAll(regexp.QuoteMeta(strings.ToLower(strings.Join(terms, " "))), " ", "[[:space:]]+")
		// A model number is a whole token. Pro 14 must never match Pro 140.
		pattern = "(^|[^a-z0-9_])" + pattern + "([^a-z0-9_]|$)"
		where := []string{`(REGEXP_LIKE(LOWER(p.name), ?) OR LOWER(p.brand)=? OR LOWER(p.product_id)=?)`}
		args := []any{pattern, strings.ToLower(target), strings.ToLower(target)}
		if minCents != nil {
			where = append(where, "p.price >= ? / 100.0")
			args = append(args, *minCents)
		}
		if maxCents != nil {
			where = append(where, "p.price <= ? / 100.0")
			args = append(args, *maxCents)
		}
		query := `SELECT p.product_id,COALESCE((SELECT MIN(sku_id) FROM product_skus ps WHERE ps.product_id=p.product_id AND ps.stock_status='in_stock' AND ps.stock_quantity>0),''),p.name,p.brand,p.price,p.status,m.status,p.stock_status,p.stock_quantity,(SELECT COUNT(*) FROM product_skus ps WHERE ps.product_id=p.product_id),(SELECT COUNT(*) FROM product_skus ps WHERE ps.product_id=p.product_id AND ps.stock_status='in_stock' AND ps.stock_quantity>0) FROM products p JOIN merchants m ON m.merchant_id=p.merchant_id WHERE ` + strings.Join(where, " AND ") + ` ORDER BY p.sort_order,p.product_id`
		if len(recallSet) == 0 {
			query += " LIMIT 21"
		}
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return report, errors.New("catalog_query_failed")
		}
		found := domain.ProductPresenceTarget{Target: target, State: "no_match_in_lexical_scope", Items: []domain.ProductPresenceItem{}}
		for rows.Next() {
			var item domain.ProductPresenceItem
			if err = rows.Scan(&item.ProductID, &item.SkuID, &item.Name, &item.Brand, &item.Price, &item.ProductStatus, &item.MerchantStatus, &item.StockStatus, &item.StockQuantity, &item.SKUCount, &item.AvailableSKUCount); err != nil {
				rows.Close()
				return report, errors.New("catalog_query_failed")
			}
			item.Availability = "in_stock"
			if item.ProductStatus != "active" || item.MerchantStatus != "active" {
				item.Availability = "inactive"
			} else if item.StockStatus != "in_stock" || item.StockQuantity <= 0 || item.SKUCount > 0 && item.AvailableSKUCount == 0 {
				item.Availability = "out_of_stock"
			}
			if item.Availability == "in_stock" && recallSet[item.ProductID] && !available[item.ProductID] {
				available[item.ProductID] = true
				report.AvailableRecallIDs = append(report.AvailableRecallIDs, item.ProductID)
			}
			if len(found.Items) < 20 {
				found.Items = append(found.Items, item)
			} else {
				found.Truncated = true
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return report, errors.New("catalog_query_failed")
		}
		if len(found.Items) > 0 {
			found.State = "exists"
		}
		report.Targets = append(report.Targets, found)
	}
	return report, nil
}

// Aliases are only whole components co-recorded in the catalog's brand field.
// There are no hardcoded brand/model exceptions, and no aliases from descriptions.
func (s *MySQLStore) ProductBrandLabels(ctx context.Context, values []string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > 20 {
		return nil, errors.New("brand_scope_too_large")
	}
	where := []string{}
	args := []any{}
	for _, value := range values {
		where = append(where, `LOWER(brand) LIKE ? ESCAPE '!'`)
		args = append(args, literalLike(value))
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT brand FROM products WHERE `+strings.Join(where, " OR ")+` ORDER BY brand LIMIT 50`, args...)
	if err != nil {
		return nil, errors.New("brand_evidence_unavailable")
	}
	defer rows.Close()
	labels := []string{}
	for rows.Next() {
		var v string
		if err = rows.Scan(&v); err != nil {
			return nil, errors.New("brand_evidence_unavailable")
		}
		labels = append(labels, v)
	}
	if rows.Err() != nil {
		return nil, errors.New("brand_evidence_unavailable")
	}
	return labels, nil
}
func (s *MySQLStore) SearchProductsChecked(ctx context.Context, query string, vectorLimit int) ([]domain.ProductCard, error) {
	return s.SearchProductsWithChannels(ctx, query, true, vectorLimit >= 0, vectorLimit)
}

// SearchProductsWithChannels runs lexical and vector recall as two independent
// channels. Lexical results keep their own ranker; vector results keep Milvus
// similarity order. Both channels are fused with reciprocal rank fusion.
func (s *MySQLStore) SearchProductsWithChannels(ctx context.Context, query string, keywordEnabled bool, vectorEnabled bool, vectorLimit int) ([]domain.ProductCard, error) {
	if !keywordEnabled && !vectorEnabled {
		return nil, nil
	}

	lexicalItems := []domain.ProductCard{}
	if keywordEnabled {
		sql, args := productListQuery(query, "")
		rows, err := s.db.QueryContext(ctx, sql+` ORDER BY p.sort_order,p.product_id`, args...)
		if err != nil {
			return nil, errors.New("product_query_failed")
		}
		for rows.Next() {
			p, e := scanProductCard(rows)
			if e != nil {
				rows.Close()
				return nil, errors.New("product_query_failed")
			}
			lexicalItems = append(lexicalItems, p)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, errors.New("product_query_failed")
		}
		lexicalItems = rankProductSearchResults(query, lexicalItems)
	}

	vectorItems := []domain.ProductCard{}
	if vectorEnabled && vectorLimit >= 0 && s.vector != nil && s.vector.Enabled() {
		if vectorLimit <= 0 {
			vectorLimit = 40
		}
		hits, e := s.vector.SearchProducts(ctx, query, vectorLimit)
		if e != nil {
			if !keywordEnabled {
				return nil, errors.New("product_vector_query_failed")
			}
			return lexicalItems, errors.New("product_vector_query_failed")
		}
		// The vector channel is never sent through the lexical ranker.
		vectorItems = s.productCardsByIDs(ctx, hitIDs(hits))
	}

	if !keywordEnabled || len(lexicalItems) == 0 {
		return vectorItems, nil
	}
	if len(vectorItems) == 0 {
		return lexicalItems, nil
	}
	return fuseProductCardsRRF(lexicalItems, vectorItems, 60), nil
}

// fuseProductCardsRRF fuses two independently ordered recall lists with
// reciprocal rank fusion (k=60 by default). Duplicate IDs inside one list only
// count their first occurrence. Ties prefer the vector channel, then the
// lexical channel, then ProductID ascending for deterministic output.
func fuseProductCardsRRF(lexicalItems, vectorItems []domain.ProductCard, k int) []domain.ProductCard {
	if k <= 0 {
		k = 60
	}

	scores := make(map[string]float64, len(lexicalItems)+len(vectorItems))
	cards := make(map[string]domain.ProductCard, len(lexicalItems)+len(vectorItems))
	lexicalRank := make(map[string]int, len(lexicalItems))
	vectorRank := make(map[string]int, len(vectorItems))

	for index, item := range lexicalItems {
		id := strings.TrimSpace(item.ProductID)
		if id == "" {
			continue
		}
		if _, seen := lexicalRank[id]; seen {
			continue
		}
		rank := index + 1
		lexicalRank[id] = rank
		scores[id] += 1.0 / float64(k+rank)
		if _, exists := cards[id]; !exists {
			cards[id] = item
		}
	}
	for index, item := range vectorItems {
		id := strings.TrimSpace(item.ProductID)
		if id == "" {
			continue
		}
		if _, seen := vectorRank[id]; seen {
			continue
		}
		rank := index + 1
		vectorRank[id] = rank
		scores[id] += 1.0 / float64(k+rank)
		if _, exists := cards[id]; !exists {
			cards[id] = item
		}
	}

	type fusedProduct struct {
		id    string
		item  domain.ProductCard
		score float64
	}
	fused := make([]fusedProduct, 0, len(cards))
	for id, card := range cards {
		fused = append(fused, fusedProduct{id: id, item: card, score: scores[id]})
	}
	sort.Slice(fused, func(i, j int) bool {
		if fused[i].score != fused[j].score {
			return fused[i].score > fused[j].score
		}
		aVectorRank, aInVector := vectorRank[fused[i].id]
		bVectorRank, bInVector := vectorRank[fused[j].id]
		if aInVector != bInVector {
			return aInVector
		}
		if aInVector && aVectorRank != bVectorRank {
			return aVectorRank < bVectorRank
		}
		aLexicalRank, aInLexical := lexicalRank[fused[i].id]
		bLexicalRank, bInLexical := lexicalRank[fused[j].id]
		if aInLexical != bInLexical {
			return aInLexical
		}
		if aInLexical && aLexicalRank != bLexicalRank {
			return aLexicalRank < bLexicalRank
		}
		return fused[i].id < fused[j].id
	})

	out := make([]domain.ProductCard, 0, len(fused))
	for _, entry := range fused {
		out = append(out, entry.item)
	}
	return out
}
