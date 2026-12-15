package index

import (
	"os"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// BenchmarkSearchCorpus measures end-to-end Snapshot.Search over a real saved
// generation. It runs only when DOK3_BENCH_INDEX_DIR names a generation
// directory (one holding index.dok3), e.g. one produced by
// cmd/dok3search's TestIndexProfileCorpus with DOK3_PROFILE_DATA_DIR.
func BenchmarkSearchCorpus(b *testing.B) {
	dir := strings.TrimSpace(os.Getenv("DOK3_BENCH_INDEX_DIR"))
	if dir == "" {
		b.Skip("DOK3_BENCH_INDEX_DIR not set")
	}
	eng := analyzer.NewBuiltinEngine()
	snap, err := LoadFromDir(dir, eng)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = snap.Close() }()
	cases := []struct {
		name string
		mode domain.SearchMode
		q    string
	}{
		{"word", domain.ModeKeyword, "goroutine"},
		{"identifier", domain.ModeKeyword, "ServeHTTP"},
		{"multi", domain.ModeKeyword, "http request header"},
		{"korean", domain.ModeKeyword, "세대 전환"},
		{"phrase", domain.ModeKeyword, `"read deadline"`},
		{"hybrid", domain.ModeHybrid, "parse json"},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			req := domain.DefaultSearchRequest()
			req.Query = c.q
			req.SearchMode = c.mode
			b.ReportAllocs()
			for b.Loop() {
				resp := snap.Search(eng, domain.AnonymousPublic(), req)
				if resp.TotalHits == 0 {
					b.Fatalf("no hits for %q", c.q)
				}
			}
		})
	}
}
