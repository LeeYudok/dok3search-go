package domain

import (
	"strings"
	"testing"
)

func TestSvcIDOfMatchesRustRule(t *testing.T) {
	cases := map[string]string{
		"P_M_ABC1001_14_view.jsp":    "P_M_ABC1001_14",
		"P_M_ABC1001_14_task.jsp":    "P_M_ABC1001_14",
		"BT_XYZ2002_biz.jsp":         "BT_XYZ2002",
		"WSVC.REPORT_PRINT_VIEW.xml": "REPORT_PRINT_VIEW",
		"IMO.AB_CD.xml":              "AB_CD",
		"12345678_01_act.jsp":        "12345678_01",
		"DEMO_TEST_04.js":            "DEMO_TEST_04",
		"index.jsp":                  "",
		"Main_Page.jsp":              "",
		"NOUNDERSCORE.jsp":           "",
		"_LEADING.jsp":               "",
		"AB_CD_view_task.jsp":        "", // one suffix only; "_view" leaves lower-case
		"AB_CD.java":                 "",
		"":                           "",
	}
	for name, want := range cases {
		if got := SvcIDOf(name); got != want {
			t.Errorf("SvcIDOf(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestFileBatchRequestBodyAliasAndLimits(t *testing.T) {
	yes, no := true, false
	if (FileBatchRequest{}).WantsBody() {
		t.Fatal("body must default to false")
	}
	if !(FileBatchRequest{Body: &yes}).WantsBody() {
		t.Fatal("body alias must be honored")
	}
	if (FileBatchRequest{IncludeBody: &no, Body: &yes}).WantsBody() {
		t.Fatal("include_body must win over body")
	}

	r := FileBatchRequest{Paths: []string{" a ", "", "  "}, SvcIDs: []string{" X_Y "}}.Normalized()
	if len(r.Paths) != 1 || r.Paths[0] != "a" || r.SvcIDs[0] != "X_Y" {
		t.Fatalf("Normalized = %+v", r)
	}

	keys := make([]string, MaxFileBatchPaths)
	for i := range keys {
		keys[i] = "k"
	}
	if err := (FileBatchRequest{Paths: keys}).Validate(); err != nil {
		t.Fatalf("exactly %d keys must pass: %v", MaxFileBatchPaths, err)
	}
	err := (FileBatchRequest{Paths: keys, Names: []string{"one-more"}}).Validate()
	if err == nil || !strings.Contains(err.Error(), "too many lookup keys") {
		t.Fatalf("%d keys must fail, got %v", MaxFileBatchPaths+1, err)
	}

	big := MaxFileBatchPaths + 5
	small := 3
	if (FileBatchRequest{}).MaxFiles() != MaxFileBatchPaths || (FileBatchRequest{Limit: &big}).MaxFiles() != MaxFileBatchPaths || (FileBatchRequest{Limit: &small}).MaxFiles() != 3 {
		t.Fatal("MaxFiles must default to and cap at MaxFileBatchPaths")
	}
	zero, neg := 0, -1
	if (FileBatchRequest{Limit: &zero}).MaxFiles() != 0 {
		t.Fatal("explicit limit 0 must return no files")
	}
	if err := (FileBatchRequest{Limit: &neg, Paths: []string{"a"}}).Validate(); err == nil {
		t.Fatal("negative limit must fail")
	}
}
