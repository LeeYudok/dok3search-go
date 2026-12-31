package index

import (
	"slices"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func fusedOrder(lists ...[]scoredDoc) []uint32 {
	out := fuseRRF(lists...)
	slices.SortFunc(out, func(a, b scoredDoc) int {
		if a.score != b.score {
			if a.score > b.score {
				return -1
			}
			return 1
		}
		return int(a.docID) - int(b.docID)
	})
	ids := make([]uint32, len(out))
	for i, c := range out {
		ids[i] = c.docID
	}
	return ids
}

func TestFuseRRF(t *testing.T) {
	keyword := func() []scoredDoc { return []scoredDoc{{1, 9}, {2, 5}, {3, 1}} }
	vector := func() []scoredDoc { return []scoredDoc{{4, 0.9}, {2, 0.8}} }
	// 2 is second in both lists and beats the winner of either one.
	if got := fusedOrder(keyword(), vector()); !slices.Equal(got, []uint32{2, 1, 4, 3}) {
		t.Errorf("fused = %v", got)
	}
	if got := fusedOrder(keyword(), nil); !slices.Equal(got, []uint32{1, 2, 3}) {
		t.Errorf("empty vector list = %v", got)
	}
	if got := fusedOrder(nil, vector()); !slices.Equal(got, []uint32{4, 2}) {
		t.Errorf("empty keyword list = %v", got)
	}
	if got := fuseRRF(nil, nil); len(got) != 0 {
		t.Errorf("both empty = %v", got)
	}
	// Equal scores share a rank whatever order they arrive in.
	tied := fuseRRF([]scoredDoc{{7, 1}, {5, 1}, {6, 1}, {8, 0.5}})
	for _, c := range tied {
		if want := 1.0 / 61; c.docID != 8 && c.score != want {
			t.Errorf("doc %d = %v, want %v", c.docID, c.score, want)
		}
		if c.docID == 8 && c.score != 1.0/64 {
			t.Errorf("doc 8 = %v", c.score)
		}
	}
}

func TestHybridRRFAppliesACLAndFilters(t *testing.T) {
	ops, err := domain.TryInternalScope("ops")
	if err != nil {
		t.Fatal(err)
	}
	doc := func(id, tag string, scope domain.AclScope) domain.Document {
		return domain.Document{ID: id, Title: "connection pool", Summary: "connection pool size", Tag: tag, Tags: []string{tag},
			Category: "guide", SourceURI: "file:///" + id, AclScope: scope, Body: "connection pool size"}
	}
	idx := NewInMemory("g", analyzer.NewBuiltinEngine())
	for _, d := range []domain.Document{doc("a", "x", domain.PublicScope()), doc("b", "y", domain.PublicScope()), doc("secret", "x", ops)} {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	req := domain.SearchRequest{Query: "connection pool", SearchMode: domain.ModeHybrid, Fusion: domain.FusionRRF}
	if got := idx.Search(domain.AnonymousPublic(), req); got.TotalHits != 2 || got.Hits[0].DocumentID != "a" || got.Hits[1].DocumentID != "b" {
		t.Errorf("acl: %+v", got.Hits)
	}
	req.Filters.Tags = []string{"y"}
	// b is first in both lists once a is filtered out.
	if got := idx.Search(domain.AnonymousPublic(), req); got.TotalHits != 1 || got.Hits[0].DocumentID != "b" || got.Hits[0].Score != float32(2.0/61) {
		t.Errorf("filter: %+v", got.Hits)
	}
}
