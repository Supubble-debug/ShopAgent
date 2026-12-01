package store

import (
	"reflect"
	"testing"

	"github.com/LYP-leo/xzxg-shop/backend/src/domain"
)

func rrfCard(id string) domain.ProductCard {
	return domain.ProductCard{ProductID: id, Name: "card-" + id}
}

func rrfIDs(items []domain.ProductCard) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ProductID)
	}
	return ids
}

func TestFuseProductCardsRRFBothChannelsRankAboveSingleChannel(t *testing.T) {
	lexical := []domain.ProductCard{rrfCard("p_a"), rrfCard("p_b"), rrfCard("p_c")}
	vector := []domain.ProductCard{rrfCard("p_b"), rrfCard("p_a"), rrfCard("p_d")}

	got := fuseProductCardsRRF(lexical, vector, 60)
	want := []string{"p_b", "p_a", "p_d", "p_c"}
	if !reflect.DeepEqual(rrfIDs(got), want) {
		t.Fatalf("unexpected RRF order: got %v want %v", rrfIDs(got), want)
	}
}

func TestFuseProductCardsRRFVectorOnlyItemIsPreserved(t *testing.T) {
	lexical := []domain.ProductCard{rrfCard("p_a"), rrfCard("p_b")}
	vector := []domain.ProductCard{rrfCard("p_vector_only")}

	got := rrfIDs(fuseProductCardsRRF(lexical, vector, 60))
	want := []string{"p_vector_only", "p_a", "p_b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("vector-only candidate was lost or misordered: got %v want %v", got, want)
	}
}

func TestFuseProductCardsRRFTieBreakerPrefersVectorRank(t *testing.T) {
	// p_l and p_v1 have the same RRF score; the vector hit must win, and a
	// higher vector rank must win over a lower one.
	got := rrfIDs(fuseProductCardsRRF(
		[]domain.ProductCard{rrfCard("p_l")},
		[]domain.ProductCard{rrfCard("p_v1"), rrfCard("p_v2")},
		60,
	))
	want := []string{"p_v1", "p_l", "p_v2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("vector-first tie-break failed: got %v want %v", got, want)
	}

	got = rrfIDs(fuseProductCardsRRF(
		[]domain.ProductCard{rrfCard("p_x"), rrfCard("p_y")},
		[]domain.ProductCard{rrfCard("p_y"), rrfCard("p_x")},
		60,
	))
	want = []string{"p_y", "p_x"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("vector rank tie-break failed: got %v want %v", got, want)
	}
}

func TestFuseProductCardsRRFEmptyAndDuplicateInputs(t *testing.T) {
	if got := fuseProductCardsRRF(nil, nil, 60); len(got) != 0 {
		t.Fatalf("empty inputs must stay empty: %v", rrfIDs(got))
	}
	if got := fuseProductCardsRRF([]domain.ProductCard{}, []domain.ProductCard{}, 60); len(got) != 0 {
		t.Fatalf("empty slices must stay empty: %v", rrfIDs(got))
	}

	// Duplicate IDs inside one list only count their first occurrence.
	got := rrfIDs(fuseProductCardsRRF(
		[]domain.ProductCard{rrfCard("p_a"), rrfCard("p_a"), rrfCard("p_b")},
		[]domain.ProductCard{rrfCard("p_b"), rrfCard("p_b"), rrfCard("p_c")},
		60,
	))
	want := []string{"p_b", "p_a", "p_c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate IDs were counted more than once: got %v want %v", got, want)
	}

	got = rrfIDs(fuseProductCardsRRF(
		nil,
		[]domain.ProductCard{rrfCard("p_d"), rrfCard("p_d")},
		60,
	))
	want = []string{"p_d"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("duplicate vector IDs were not deduplicated: got %v want %v", got, want)
	}
}
