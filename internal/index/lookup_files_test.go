package index

import (
	"reflect"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/analyzer"
	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// TestLookupFilesSharedContract pins POST /api/v1/files semantics shared with
// dok3search-rs (see dok3search-design/conformance): exact paths, svcids from
// file names, exact names, (source_id, path) order, request-ordered unmatched.
func TestLookupFilesSharedContract(t *testing.T) {
	idx := NewInMemory("gen-files", analyzer.NewBuiltinEngine())
	idx.UpsertDocument(makeTestDoc("v", "View", "userService.verifyUser(x)", "code", domain.PublicScope(), "web/WSVC.AB_LOGIN_view.js"))
	idx.UpsertDocument(makeTestDoc("u2", "UtilB", "b", "code", domain.PublicScope(), "b/util.js"))
	idx.UpsertDocument(makeTestDoc("u1", "UtilA", "a", "code", domain.PublicScope(), "a/util.js"))
	idx.Commit(nil)

	off := false
	res := idx.LookupFiles(domain.AnonymousPublic(), domain.FileBatchRequest{
		Paths:            []string{"util.js"},
		SvcIDs:           []string{"AB_LOGIN", "ZZ_NONE"},
		Names:            []string{"util.js"},
		IncludeBodyAlias: &off,
	})
	var paths []string
	for _, f := range res.Files {
		paths = append(paths, f.Path)
		if f.Body != nil {
			t.Fatalf("include_body=false must omit body, got %+v", f)
		}
		if f.Source != f.SourceID || f.Name == "" {
			t.Fatalf("source/name fields not populated: %+v", f)
		}
	}
	if want := []string{"a/util.js", "b/util.js", "web/WSVC.AB_LOGIN_view.js"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
	if res.Files[2].SvcID != "AB_LOGIN" {
		t.Fatalf("svcid = %q", res.Files[2].SvcID)
	}
	// A bare name in paths is not a path match.
	if want := []string{"util.js", "ZZ_NONE"}; !reflect.DeepEqual(res.Unmatched, want) {
		t.Fatalf("unmatched = %v, want %v", res.Unmatched, want)
	}

	withBody := idx.LookupFiles(domain.AnonymousPublic(), domain.FileBatchRequest{Paths: []string{"web/WSVC.AB_LOGIN_view.js"}})
	if len(withBody.Files) != 1 || withBody.Files[0].Body == nil {
		t.Fatalf("body must default to true, got %+v", withBody)
	}
}

func TestSvcIDOfMatchesLegacyRule(t *testing.T) {
	cases := map[string]string{
		"WSVC.AB_LOGIN_view.js": "AB_LOGIN",
		"SVC.CD_100_biz.jsp":    "CD_100",
		"AB_LOGIN.xml":          "AB_LOGIN",
		"util.js":               "",
		"ab_login.js":           "",
		"ABLOGIN.js":            "",
	}
	for name, want := range cases {
		if got := domain.SvcIDOf(name); got != want {
			t.Errorf("SvcIDOf(%q) = %q, want %q", name, got, want)
		}
	}
}
