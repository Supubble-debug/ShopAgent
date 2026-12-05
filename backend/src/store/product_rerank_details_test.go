package store

import (
	"context"
	"github.com/LYP-leo/xzxg-shop/backend/internal/ragtest"
	"strings"
	"testing"
)

func TestProductRerankDetailsBatchVisibilityMySQL(t *testing.T) {
	db := ragtest.Open(t)
	s := NewMySQLStore(db)
	ctx := context.Background()
	input := productDetailsInput(t, `"attributes":[{"key":"单只42码重量","value":"185","unit":"g"}],"suitable_for":["短途"],"not_suitable_for":["长路"],"description":"尾部不得湿用"`)
	p, err := s.CreateProduct(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.ProductDetailsForRerank(ctx, []string{p.ProductID, p.ProductID, "missing"})
	if err != nil || len(rows) != 1 || len(rows[0].Attributes) != 1 || rows[0].Attributes[0].Unit != "g" || rows[0].Description != "尾部不得湿用" {
		t.Fatal(rows, err)
	}
	if _, err = db.Exec("UPDATE products SET status='inactive' WHERE product_id=?", p.ProductID); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ProductDetailsForRerank(ctx, []string{p.ProductID})
	if err != nil || len(rows) != 0 {
		t.Fatal("invisible detail leaked", rows, err)
	}
	if _, err = s.ProductDetailsForRerank(ctx, strings.Split(strings.Repeat("x,", 201), ",")); err != nil {
		t.Fatal("dedup must precede limit", err)
	}
	ids := []string{}
	for i := 0; i < 201; i++ {
		ids = append(ids, strings.Repeat("x", i+1))
	}
	if _, err = s.ProductDetailsForRerank(ctx, ids); err == nil {
		t.Fatal("unbounded batch accepted")
	}
}
