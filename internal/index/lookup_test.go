package index

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func lookupDoc(source, path string, scope domain.AclScope) domain.Document {
	d := makeTestDoc(source+":"+path, path, "body of "+path, "code", scope, path)
	d.SourceID = source
	d.Source = source
	return d
}

func TestLookupFilesContract(t *testing.T) {
	ops, _ := domain.TryInternalScope("ops")
	idx := NewInMemory("gen-lookup", analyzer.NewBuiltinEngine())
	for _, d := range []domain.Document{
		lookupDoc("pt", "web/view/app/P_M_ABC_14_view.jsp", domain.PublicScope()),
		lookupDoc("pt", "web/view/app/P_M_ABC_14_task.jsp", domain.PublicScope()),
		lookupDoc("pt", "web/WEB-INF/svc/xml/WSVC.REPORT_PRINT_VIEW.xml", domain.PublicScope()),
		lookupDoc("bt", "web/biz/BT_XYZ_01_biz.jsp", domain.PublicScope()),
		lookupDoc("bt", "web/index.jsp", domain.PublicScope()),
		lookupDoc("pt", "web/index.jsp", domain.PublicScope()),
		lookupDoc("pt", "secret/OPS_ONLY_01.jsp", ops),
	} {
		idx.UpsertDocument(d)
	}
	idx.Commit(nil)
	pub := domain.AnonymousPublic()
	yes := true

	// svcid matches every file whose name derives it; body only on request.
	r := idx.LookupFiles(pub, domain.FileBatchRequest{SvcIDs: []string{"P_M_ABC_14", "REPORT_PRINT_VIEW", "NOPE_01"}})
	if len(r.Files) != 3 || len(r.Unmatched) != 1 || r.Unmatched[0] != "NOPE_01" {
		t.Fatalf("svcid lookup = %+v", r)
	}
	for _, f := range r.Files {
		if f.Body != nil || f.SvcID == "" || f.Name == "" || f.Source != "pt" || f.SourceID != "pt" {
			t.Fatalf("svcid item = %+v", f)
		}
	}
	r = idx.LookupFiles(pub, domain.FileBatchRequest{SvcIDs: []string{"BT_XYZ_01"}, IncludeBody: &yes})
	if len(r.Files) != 1 || r.Files[0].Body == nil || *r.Files[0].Body == "" || r.Files[0].SvcID != "BT_XYZ_01" || r.Files[0].Name != "BT_XYZ_01_biz.jsp" {
		t.Fatalf("svcid with body = %+v", r)
	}

	// A bare file name is not a path; names match the file name in any source.
	r = idx.LookupFiles(pub, domain.FileBatchRequest{Paths: []string{"index.jsp", "./web/index.jsp"}, SourceID: "bt"})
	if len(r.Files) != 1 || r.Files[0].SourceID != "bt" || len(r.Unmatched) != 1 || r.Unmatched[0] != "index.jsp" {
		t.Fatalf("path lookup = %+v", r)
	}
	r = idx.LookupFiles(pub, domain.FileBatchRequest{Names: []string{"index.jsp"}})
	if len(r.Files) != 2 || len(r.Unmatched) != 0 {
		t.Fatalf("name lookup = %+v", r)
	}

	// ACL: a hidden document is unmatched for the public caller only.
	r = idx.LookupFiles(pub, domain.FileBatchRequest{SvcIDs: []string{"OPS_ONLY_01"}, Paths: []string{"secret/OPS_ONLY_01.jsp"}})
	if len(r.Files) != 0 || len(r.Unmatched) != 2 {
		t.Fatalf("ACL leak: %+v", r)
	}
	op := domain.Principal{Subject: "op", AllowedScopes: []domain.AclScope{domain.PublicScope(), ops}}
	r = idx.LookupFiles(op, domain.FileBatchRequest{SvcIDs: []string{"OPS_ONLY_01"}})
	if len(r.Files) != 1 {
		t.Fatalf("operator lookup = %+v", r)
	}

	// limit caps returned files; a key counts as matched only through a
	// returned file (rs), and an explicit 0 returns nothing.
	one, zero := 1, 0
	r = idx.LookupFiles(pub, domain.FileBatchRequest{Names: []string{"index.jsp"}, Limit: &one})
	if len(r.Files) != 1 || len(r.Unmatched) != 0 {
		t.Fatalf("limited lookup = %+v", r)
	}
	r = idx.LookupFiles(pub, domain.FileBatchRequest{SvcIDs: []string{"BT_XYZ_01", "REPORT_PRINT_VIEW"}, Limit: &one})
	if len(r.Files) != 1 || len(r.Unmatched) != 1 || r.Unmatched[0] != "REPORT_PRINT_VIEW" {
		t.Fatalf("limit 1 with two files = %+v", r)
	}
	r = idx.LookupFiles(pub, domain.FileBatchRequest{SvcIDs: []string{"BT_XYZ_01"}, Paths: []string{"web/biz/BT_XYZ_01_biz.jsp"}, SourceID: "bt", Limit: &one})
	if len(r.Files) != 1 || len(r.Unmatched) != 0 {
		t.Fatalf("two keys on one returned file must both match: %+v", r)
	}
	r = idx.LookupFiles(pub, domain.FileBatchRequest{Names: []string{"index.jsp"}, Limit: &zero})
	if len(r.Files) != 0 || len(r.Unmatched) != 1 {
		t.Fatalf("limit 0 = %+v", r)
	}
}

// TestLookupFilesSourceFilterUsesSourceID: a source whose label equals
// another source's ID must not leak into that source's lookups.
func TestLookupFilesSourceFilterUsesSourceID(t *testing.T) {
	idx := NewInMemory("gen-label", analyzer.NewBuiltinEngine())
	a := lookupDoc("pt", "web/index.jsp", domain.PublicScope())
	b := lookupDoc("bt", "web/index.jsp", domain.PublicScope())
	b.Source = "pt" // label collides with the other source's ID
	idx.UpsertDocument(a)
	idx.UpsertDocument(b)
	idx.Commit(nil)
	for _, req := range []domain.FileBatchRequest{
		{SourceID: "pt", Names: []string{"index.jsp"}},
		{Source: "pt", Names: []string{"index.jsp"}},
	} {
		r := idx.LookupFiles(domain.AnonymousPublic(), req)
		if len(r.Files) != 1 || r.Files[0].SourceID != "pt" {
			t.Fatalf("source filter %+v = %+v", req, r)
		}
	}
}

// TestLookupFilesLargeCorpus guards against candidate-window misses: every
// key must resolve no matter how many documents precede it.
func TestLookupFilesLargeCorpus(t *testing.T) {
	idx := NewInMemory("gen-large", analyzer.NewBuiltinEngine())
	const n = 60_000
	for i := range n {
		idx.UpsertDocument(lookupDoc("pt", fmt.Sprintf("web/view/S%05d_01_view.jsp", i), domain.PublicScope()))
	}
	idx.Commit(nil)
	last := fmt.Sprintf("S%05d_01", n-1)
	r := idx.LookupFiles(domain.AnonymousPublic(), domain.FileBatchRequest{
		Paths:  []string{fmt.Sprintf("web/view/S%05d_01_view.jsp", n-2)},
		SvcIDs: []string{last},
	})
	if len(r.Files) != 2 || len(r.Unmatched) != 0 {
		t.Fatalf("large corpus lookup = %+v", r)
	}
}

// TestIdentModeWholeTokenLikeRust pins ident search to dok3search-rs: the
// query must equal a whole [A-Za-z0-9_$] run, case-insensitively.
func TestIdentModeWholeTokenLikeRust(t *testing.T) {
	idx := NewInMemory("gen-ident", analyzer.NewBuiltinEngine())
	for id, body := range map[string]string{
		"plain":  "var x = DEFAULT;",
		"snake":  "var default_value = 1;",
		"dollar": "var $default = 1;",
		"dotted": "obj.default.call()",
		"korean": "값default값",
		"svc":    "call('P_M_ABC_14')",
	} {
		idx.UpsertDocument(makeTestDoc(id, id, body, "code", domain.PublicScope(), id+".js"))
	}
	idx.Commit(nil)
	hits := func(q string) []string {
		req := domain.DefaultSearchRequest()
		req.Query = q
		req.SearchMode = domain.ModeIdent
		req.Limit = 50
		var out []string
		for _, h := range idx.Search(domain.AnonymousPublic(), req).Hits {
			out = append(out, h.DocumentID)
		}
		sort.Strings(out)
		return out
	}
	if got := strings.Join(hits("default"), ","); got != "dotted,korean,plain" {
		t.Fatalf("ident default = %s, want dotted,korean,plain", got)
	}
	if got := strings.Join(hits("P_M_ABC_14"), ","); got != "svc" {
		t.Fatalf("ident svcid = %s", got)
	}
	if got := hits("obj.default"); len(got) != 0 {
		t.Fatalf("non-identifier query must match nothing, got %v", got)
	}
	// U+212A KELVIN SIGN lower-cases to ASCII 'k'; rs rejects it as a
	// non-identifier character, so it must not reach "kelvin".
	idx.UpsertDocument(makeTestDoc("kelvin", "kelvin", "var kelvin = 1;", "code", domain.PublicScope(), "kelvin.js"))
	idx.Commit(nil)
	if got := hits("kelvin"); len(got) != 1 {
		t.Fatalf("ident kelvin = %v", got)
	}
	if got := hits("\u212Aelvin"); len(got) != 0 {
		t.Fatalf("non-ASCII ident query must match nothing, got %v", got)
	}
}
