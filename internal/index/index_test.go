package index

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func makeTestDoc(id, title, body, category string, scope domain.AclScope, samplePath string) domain.Document {
	var sp *string
	if samplePath != "" {
		v := samplePath
		sp = &v
	}
	return domain.Document{
		ID:          id,
		RevisionID:  "sha256:" + id,
		SourceID:    "test",
		Source:      "test",
		Title:       title,
		Summary:     body,
		Category:    category,
		Tag:         id,
		Tags:        []string{id},
		Language:    "text",
		Version:     "v1",
		SourceURI:   "kb://test/" + id,
		SamplePath:  sp,
		AclScope:    scope,
		ContentHash: id,
		Body:        body,
	}
}

func TestSearchParityAndACLIsolation(t *testing.T) {
	ops, _ := domain.TryInternalScope("ops")
	idx := NewInMemory("gen-test", analyzer.NewBuiltinEngine())

	idx.UpsertDocument(makeTestDoc("camel", "Ref", "writeX handler", "code", domain.PublicScope(), "src/write.go"))
	idx.UpsertDocument(makeTestDoc("private-camel", "Ref", "writeX secret", "policy", ops, "secret/write.go"))
	idx.UpsertDocument(makeTestDoc("korean", "폐쇄망 가이드", "안전한 세대전환절차 안내", "guide", domain.PublicScope(), "docs/ko.md"))
	idx.UpsertDocument(makeTestDoc("ident-exact", "Auth", "func verifyUser() {}", "code", domain.PublicScope(), "src/auth.go"))
	idx.UpsertDocument(makeTestDoc("ident-prefix", "Auth", "func preVerifyUser() {}", "code", domain.PublicScope(), "src/pre.go"))
	idx.Commit(nil)

	// Public caller must never see private-camel or policy category.
	req := domain.DefaultSearchRequest()
	req.Query = "write x"
	resp := idx.Search(domain.AnonymousPublic(), req)
	if resp.TotalHits != 1 || resp.Hits[0].DocumentID != "camel" {
		t.Fatalf("public search got %+v, want only camel", resp.Hits)
	}
	for _, cc := range resp.CategoryCounts {
		if cc.ID == "policy" && cc.Count > 0 {
			t.Fatalf("ACL leak into category_counts: %+v", resp.CategoryCounts)
		}
	}

	// Escalation attempt must return 0 hits.
	reqEsc := req
	reqEsc.RequestedScope = &ops
	denied := idx.Search(domain.AnonymousPublic(), reqEsc)
	if denied.TotalHits != 0 || len(denied.Hits) != 0 || len(denied.CategoryCounts) != 0 {
		t.Fatalf("ACL escalation leaked: %+v", denied)
	}

	// Authorized operator narrowing to internal:ops sees only private-camel.
	operator := domain.Principal{Subject: "op", AllowedScopes: []domain.AclScope{domain.PublicScope(), ops}}
	authResp := idx.Search(operator, reqEsc)
	if authResp.TotalHits != 1 || authResp.Hits[0].DocumentID != "private-camel" {
		t.Fatalf("authorized search got %+v", authResp.Hits)
	}

	// Korean substring via n-gram fallback ("전환절차").
	koReq := domain.DefaultSearchRequest()
	koReq.Query = "전환절차"
	koResp := idx.Search(domain.AnonymousPublic(), koReq)
	if koResp.TotalHits != 1 || koResp.Hits[0].DocumentID != "korean" {
		t.Fatalf("korean n-gram search got %+v", koResp.Hits)
	}

	// Chosung query ("ㅍㅅㅁ").
	choReq := domain.DefaultSearchRequest()
	choReq.Query = "ㅍㅅㅁ"
	choResp := idx.Search(domain.AnonymousPublic(), choReq)
	if choResp.TotalHits != 1 || choResp.Hits[0].DocumentID != "korean" {
		t.Fatalf("chosung search got %+v", choResp.Hits)
	}

	// Ident exact match excludes prefix variant.
	identReq := domain.DefaultSearchRequest()
	identReq.Query = "verifyUser"
	identReq.SearchMode = domain.ModeIdent
	identResp := idx.Search(domain.AnonymousPublic(), identReq)
	if identResp.TotalHits != 1 || identResp.Hits[0].DocumentID != "ident-exact" {
		t.Fatalf("ident search got %+v", identResp.Hits)
	}

	// Exact file batch lookup respects ACL.
	files := idx.LookupFiles(domain.AnonymousPublic(), domain.FileBatchRequest{
		Paths: []string{"src/auth.go", "secret/write.go"},
	})
	if len(files.Files) != 1 || files.Files[0].DocumentID != "ident-exact" || len(files.Unmatched) != 1 {
		t.Fatalf("LookupFiles got %+v", files)
	}

	// Semantic & hybrid search modes find synonym-related Korean doc.
	semReq := domain.DefaultSearchRequest()
	semReq.Query = "에어갭"
	semReq.SearchMode = domain.ModeSemantic
	semResp := idx.Search(domain.AnonymousPublic(), semReq)
	if semResp.TotalHits == 0 || semResp.Hits[0].DocumentID != "korean" {
		t.Fatalf("semantic search got %+v, want korean", semResp.Hits)
	}
	hybReq := semReq
	hybReq.SearchMode = domain.ModeHybrid
	hybResp := idx.Search(domain.AnonymousPublic(), hybReq)
	if hybResp.TotalHits == 0 || hybResp.Hits[0].DocumentID != "korean" {
		t.Fatalf("hybrid search got %+v, want korean", hybResp.Hits)
	}
}

func TestPersistRoundTripAndCorruption(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	idx := NewInMemory("gen-disk-1", eng)
	for i := range 20 {
		idx.UpsertDocument(makeTestDoc(fmt.Sprintf("doc-%d", i), fmt.Sprintf("Title %d", i), "폐쇄망 검색 엔진 테스트", "guide", domain.PublicScope(), fmt.Sprintf("docs/%d.md", i)))
	}
	snap := idx.Commit(nil)
	dir := t.TempDir()
	if err := saveToDir(snap, dir); err != nil {
		t.Fatalf("saveToDir: %v", err)
	}
	loaded, err := LoadFromDir(dir, eng)
	if err != nil {
		t.Fatalf("LoadFromDir: %v", err)
	}
	if loaded.DocCount() != 20 {
		t.Fatalf("loaded docs = %d, want 20", loaded.DocCount())
	}
	req := domain.DefaultSearchRequest()
	req.Query = "폐쇄망"
	resp := loaded.Search(eng, domain.AnonymousPublic(), req)
	if resp.TotalHits != 20 {
		t.Fatalf("reloaded search hits = %d, want 20", resp.TotalHits)
	}
	// Unmap before rewriting the file: Windows refuses to truncate a mapped file.
	if err := loaded.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Corrupt one byte and ensure CRC check fails.
	segPath := filepath.Join(dir, segmentFileName)
	raw, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	raw[len(raw)-10] ^= 0xff
	if err := os.WriteFile(segPath, raw, 0o644); err != nil {
		t.Fatalf("write corrupt segment: %v", err)
	}
	if _, err := LoadFromDir(dir, eng); err == nil {
		t.Fatal("expected error for corrupted index segment")
	}
}

func TestConcurrentReadAndCommitRace(t *testing.T) {
	idx := NewInMemory("gen-race", analyzer.NewBuiltinEngine())
	idx.UpsertDocument(makeTestDoc("d0", "Start", "rust go search", "guide", domain.PublicScope(), "a.md"))
	idx.Commit(nil)

	var wg sync.WaitGroup
	for g := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			req := domain.DefaultSearchRequest()
			req.Query = "search"
			for range 100 {
				_ = idx.Search(domain.AnonymousPublic(), req)
			}
			_ = id
		}(g)
	}
	for i := range 20 {
		idx.UpsertDocument(makeTestDoc(fmt.Sprintf("d%d", i+1), "Doc", "search engine", "guide", domain.PublicScope(), fmt.Sprintf("%d.md", i)))
		idx.Commit(nil)
	}
	wg.Wait()
}

func TestPhraseAndLevenshteinFuzzySearch(t *testing.T) {
	eng := analyzer.NewBuiltinEngine()
	idx := NewInMemory("gen-phrase-fuzzy", eng)
	idx.UpsertDocument(makeTestDoc("exact-phrase", "운영 절차", "세대 전환 절차를 안내합니다.", "guide", domain.PublicScope(), "docs/phrase1.md"))
	idx.UpsertDocument(makeTestDoc("split-words", "운영 절차", "세대 별도로 관리하며 나중에 전환 합니다.", "guide", domain.PublicScope(), "docs/phrase2.md"))
	idx.UpsertDocument(makeTestDoc("rust-guide", "Rust Ownership", "Memory ownership and goroutine scheduling.", "guide", domain.PublicScope(), "docs/rust.md"))
	idx.Commit(nil)

	// Quoted phrase must match only contiguous "세대 전환".
	pReq := domain.DefaultSearchRequest()
	pReq.Query = `"세대 전환"`
	pResp := idx.Search(domain.AnonymousPublic(), pReq)
	if pResp.TotalHits != 1 || pResp.Hits[0].DocumentID != "exact-phrase" {
		t.Fatalf("quoted phrase search got %+v, want only exact-phrase", pResp.Hits)
	}

	// Levenshtein fuzzy typo matching ("ownreship" -> "ownership", "gorutine" -> "goroutine").
	for _, typo := range []string{"ownreship", "gorutine"} {
		fReq := domain.DefaultSearchRequest()
		fReq.Query = typo
		fResp := idx.Search(domain.AnonymousPublic(), fReq)
		if fResp.TotalHits == 0 || fResp.Hits[0].DocumentID != "rust-guide" {
			t.Fatalf("fuzzy search %q got %+v, want rust-guide", typo, fResp.Hits)
		}
	}
}

func TestAnchoredPathOperator(t *testing.T) {
	idx := NewInMemory("gen-anchored-path", analyzer.NewBuiltinEngine())
	idx.UpsertDocument(makeTestDoc("go-main", "Go", "Effective Go guide", "guide", domain.PublicScope(), "go-docs/index.html"))
	idx.UpsertDocument(makeTestDoc("go-sw", "Go SW", "Effective Go local copy", "guide", domain.PublicScope(), "sw-go-docs/index.html"))
	idx.Commit(nil)

	anchored := domain.DefaultSearchRequest()
	anchored.Query = "path:go-docs/ Effective"
	aResp := idx.Search(domain.AnonymousPublic(), anchored)
	if aResp.TotalHits != 1 || aResp.Hits[0].DocumentID != "go-main" {
		t.Fatalf("anchored path:go-docs/ got %+v, want only go-main", aResp.Hits)
	}

	unanchored := domain.DefaultSearchRequest()
	unanchored.Query = "path:go-docs Effective"
	uResp := idx.Search(domain.AnonymousPublic(), unanchored)
	if uResp.TotalHits != 2 {
		t.Fatalf("unanchored path:go-docs got %d hits, want 2", uResp.TotalHits)
	}
}

func TestCharNgramFallbackDoesNotPolluteUnrelatedDocs(t *testing.T) {
	idx := NewInMemory("gen-ngram-clean", analyzer.NewBuiltinEngine())
	idx.UpsertDocument(makeTestDoc("match-doc", "A", "foobarbazqux token", "guide", domain.PublicScope(), "a.md"))
	idx.UpsertDocument(makeTestDoc("noise-doc", "B", "foxxxxxxxxxxxxxxxxx", "guide", domain.PublicScope(), "b.md"))
	idx.Commit(nil)

	req := domain.DefaultSearchRequest()
	req.Query = "foobarbazqux"
	resp := idx.Search(domain.AnonymousPublic(), req)
	if resp.TotalHits != 1 || resp.Hits[0].DocumentID != "match-doc" {
		t.Fatalf("ngram fallback got %+v, want only match-doc", resp.Hits)
	}
}
