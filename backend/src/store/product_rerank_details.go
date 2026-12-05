package store

import (
	"context"
	"errors"
	"strings"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

// Optional recommendation relevance reader; one tree read, never per product.
func (s *MySQLStore) ProductCategoryTreeForRelevance(ctx context.Context) []domain.Category {
	return s.ListCategories(ctx)
}

// Optional read capability. Older Store implementations keep the card-only path.
// One bounded query, with the same visibility predicate as product recall.
func (s *MySQLStore) ProductDetailsForRerank(ctx context.Context, ids []string) ([]domain.ProductDetail, error) {
	seen := map[string]bool{}
	args := []any{}
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			args = append(args, id)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	if len(args) > 200 {
		return nil, errors.New("rerank_detail_batch_limit")
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	rows, err := s.db.QueryContext(ctx, productDetailSelect()+" WHERE "+activeProductCardPredicate()+" AND p.product_id IN ("+marks+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.ProductDetail{}
	for rows.Next() {
		p, err := scanProductDetail(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}
