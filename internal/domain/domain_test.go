package domain

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestAclScopeAndPrincipalDefaultDeny(t *testing.T) {
	pub, err := ParseAclScope("public")
	if err != nil || pub.String() != "public" {
		t.Fatalf("ParseAclScope(public) = %v, %v", pub, err)
	}
	ops, err := ParseAclScope("internal:ops")
	if err != nil || ops.String() != "internal:ops" {
		t.Fatalf("ParseAclScope(internal:ops) = %v, %v", ops, err)
	}
	for _, bad := range []string{"", "internal:", "internal:a b", "private"} {
		if _, err := ParseAclScope(bad); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("ParseAclScope(%q) err = %v, want ErrInvalidInput", bad, err)
		}
	}

	anon := AnonymousPublic()
	if !anon.Allows(pub) {
		t.Fatal("anonymous should allow public")
	}
	if anon.Allows(ops) {
		t.Fatal("anonymous must not allow internal:ops")
	}
	if got := anon.EffectiveScopes(&ops); len(got) != 0 {
		t.Fatalf("escalation must yield 0 scopes, got %v", got)
	}

	operator := Principal{Subject: "op", AllowedScopes: []AclScope{pub, ops}}
	if got := operator.EffectiveScopes(&ops); len(got) != 1 || got[0] != ops {
		t.Fatalf("narrowing failed: got %v", got)
	}

	raw, err := json.Marshal(ops)
	if err != nil || string(raw) != `"internal:ops"` {
		t.Fatalf("marshal scope = %s, %v", raw, err)
	}
	var roundTrip AclScope
	if err := json.Unmarshal(raw, &roundTrip); err != nil || roundTrip != ops {
		t.Fatalf("unmarshal scope = %v, %v", roundTrip, err)
	}
}

func TestParseQueryOperators(t *testing.T) {
	got := ParseQueryOperators("path:/src/auth/ ext:.rs sym:VerifyToken symbol:Login extra term")
	if got.FreeQuery != "extra term" {
		t.Errorf("FreeQuery = %q, want %q", got.FreeQuery, "extra term")
	}
	if len(got.PathTerms) != 1 || got.PathTerms[0] != "src/auth/" {
		t.Errorf("PathTerms = %v", got.PathTerms)
	}
	if len(got.ExtTerms) != 1 || got.ExtTerms[0] != "rs" {
		t.Errorf("ExtTerms = %v", got.ExtTerms)
	}
	if len(got.SymbolTerms) != 2 || got.SymbolTerms[0] != "verifytoken" || got.SymbolTerms[1] != "login" {
		t.Errorf("SymbolTerms = %v", got.SymbolTerms)
	}

	gotPhrase := ParseQueryOperators(`"세대 전환" path:docs/ manual`)
	if len(gotPhrase.Phrases) != 1 || gotPhrase.Phrases[0] != "세대 전환" {
		t.Errorf("Phrases = %v, want [세대 전환]", gotPhrase.Phrases)
	}
	if len(gotPhrase.PathTerms) != 1 || gotPhrase.PathTerms[0] != "docs/" {
		t.Errorf("PathTerms = %v", gotPhrase.PathTerms)
	}
}

func TestSearchRequestNormalizationAndJSONArrays(t *testing.T) {
	req := (SearchRequest{Page: 0, Limit: 500}).Normalized()
	if req.Page != 1 || req.Limit != 100 || !req.WantsSnippets() || !req.WantsFuzzy() {
		t.Fatalf("unexpected normalized request: %+v", req)
	}

	doc := Document{ID: "d1", AclScope: PublicScope()}
	detail := doc.ToDetail(nil)
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatalf("marshal detail: %v", err)
	}
	if strings.Contains(string(raw), `"tags":null`) || strings.Contains(string(raw), `"sections":null`) {
		t.Fatalf("empty slices must not serialize as null: %s", raw)
	}
}

func TestBuildCatalogAndRecommendationsRespectACL(t *testing.T) {
	ops, _ := TryInternalScope("ops")
	sp := "samples/rust-book/ch01.md"
	docs := []Document{
		{
			ID: "pub1", SourceID: "local-markdown", Source: "local",
			Title: "Rust 소유권 가이드", Summary: "폐쇄망에서 Rust 소유권 학습",
			Category: "guide", Tag: "rust", Tags: []string{"rust", "소유권"},
			Language: "ko", Version: "1.0", SamplePath: &sp, AclScope: PublicScope(),
		},
		{
			ID: "sec1", SourceID: "secret", Source: "secret",
			Title: "내부 비밀 키", Summary: "비밀 정책",
			Category: "policy", Tag: "secret-tag", Tags: []string{"secret-tag"},
			Language: "ko", Version: "1.0", AclScope: ops,
		},
	}

	total, corpora := BuildCorpusCatalog(docs, AnonymousPublic())
	if total != 1 || len(corpora) != 1 || corpora[0].CorpusID != "rust-book" {
		t.Fatalf("unexpected catalog: total=%d corpora=%+v", total, corpora)
	}

	nginxPath := "nginx-docs/http/ssl.html"
	nginxDoc := []Document{
		{
			ID: "ng1", SourceID: "local-markdown", Source: "Local Documents",
			Title: "SSL", Summary: "SSL config", Category: "guide",
			Tag: "nginx-docs", Tags: []string{"nginx-docs", "local"},
			SamplePath: &nginxPath, AclScope: PublicScope(),
		},
	}
	_, ngCorpora := BuildCorpusCatalog(nginxDoc, AnonymousPublic())
	if len(ngCorpora) != 1 || ngCorpora[0].CorpusID != "nginx-docs" {
		t.Fatalf("expected subdir corpus nginx-docs, got %+v", ngCorpora)
	}

	recs := BuildRecommendedTerms(docs, AnonymousPublic(), "", nil, 8)
	for _, r := range recs {
		if r.Term == "secret-tag" {
			t.Fatalf("ACL leak in recommendations: %+v", recs)
		}
	}
}

func TestClassificationValidators(t *testing.T) {
	if got, err := ValidateClassificationCategory(" CODE "); err != nil || got != "code" {
		t.Fatalf("ValidateClassificationCategory = %q, %v", got, err)
	}
	if _, err := ValidateClassificationCategory("unknown"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput, got %v", err)
	}
	terms, err := NormalizeClassificationTerms("tags", []string{" Go ", "go", "", "Rust"})
	if err != nil || len(terms) != 2 {
		t.Fatalf("NormalizeClassificationTerms = %v, %v", terms, err)
	}
}
