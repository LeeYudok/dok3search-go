package index

import (
	"math/rand"
	"slices"
	"sort"
	"testing"
)

func TestSortFirstMatchesFullSort(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	before := func(x, y scoredDoc) bool {
		if x.score != y.score {
			return x.score > y.score
		}
		return x.docID < y.docID
	}
	for range 500 {
		docs := make([]scoredDoc, rng.Intn(300))
		for i := range docs {
			docs[i] = scoredDoc{docID: uint32(i), score: float64(rng.Intn(20))}
		}
		rng.Shuffle(len(docs), func(i, j int) { docs[i], docs[j] = docs[j], docs[i] })
		want := slices.Clone(docs)
		sort.Slice(want, func(i, j int) bool { return before(want[i], want[j]) })
		n := rng.Intn(60)
		sortFirst(docs, n, before)
		if k := min(n, len(docs)); !slices.Equal(docs[:k], want[:k]) {
			t.Fatalf("first %d of %d differ", n, len(docs))
		}
		sort.Slice(docs, func(i, j int) bool { return before(docs[i], docs[j]) })
		if !slices.Equal(docs, want) {
			t.Fatal("documents were lost")
		}
	}
}
