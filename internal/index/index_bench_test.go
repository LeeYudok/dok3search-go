package index

import (
	"fmt"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func BenchmarkSearchBM25(b *testing.B) {
	eng := analyzer.NewBuiltinEngine()
	idx := NewInMemory("gen-bench", eng)
	for i := range 1000 {
		idx.UpsertDocument(makeTestDoc(
			fmt.Sprintf("bg-%d", i),
			fmt.Sprintf("Module %d", i),
			fmt.Sprintf("Runtime reference module %d: memory allocation, scheduling, diagnostics", i),
			"guide",
			domain.PublicScope(),
			fmt.Sprintf("docs/bg-%d.md", i),
		))
	}
	idx.UpsertDocument(makeTestDoc("target", "Target", "cache::LookupRecord ORA-00904 폐쇄망배포", "code", domain.PublicScope(), "src/cache.rs"))
	idx.Commit(nil)

	req := domain.DefaultSearchRequest()
	req.Query = "cache::lookup"
	req.Limit = 5
	pub := domain.AnonymousPublic()

	for b.Loop() {
		resp := idx.Search(pub, req)
		if resp.TotalHits == 0 {
			b.Fatal("expected hit")
		}
	}
}
