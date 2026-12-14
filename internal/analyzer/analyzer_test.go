package analyzer

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestIdentifierAndCodeTokenization(t *testing.T) {
	eng := NewBuiltinEngine()
	cases := []struct {
		input string
		want  []string
	}{
		{"writeX", []string{"writex", "write", "x"}},
		{"LoadX", []string{"loadx", "load", "x"}},
		{"read_y", []string{"read_y", "read", "y"}},
		{"cache::LookupRecord", []string{"cache", "lookuprecord", "lookup", "record"}},
		{"ORA-00904 invalid", []string{"ora-00904", "ora", "00904", "invalid"}},
		{"HTTP/2 v1.2", []string{"http/2", "http", "2", "v1.2", "v1", "2"}},
	}
	for _, tc := range cases {
		got := eng.NormalizeQueryTerms(tc.input)
		for _, w := range tc.want {
			if !slices.Contains(got, w) {
				t.Errorf("NormalizeQueryTerms(%q) = %v, missing %q", tc.input, got, w)
			}
		}
	}
}

func TestKoreanParticleAndCompoundExpansion(t *testing.T) {
	eng := NewBuiltinEngine()
	cases := []struct {
		input string
		want  []string
	}{
		{"은행은", []string{"은행은", "은행"}},
		{"계좌잔액조회", []string{"계좌잔액조회", "계좌", "잔액", "조회"}},
		{"여신심사기준은", []string{"여신심사기준은", "여신심사기준", "여신", "심사", "기준"}},
		{"폐쇄망배포", []string{"폐쇄망배포", "폐쇄망", "배포"}},
		{"세대전환은", []string{"세대전환은", "세대전환", "세대", "전환"}},
	}
	for _, tc := range cases {
		got := eng.NormalizeQueryTerms(tc.input)
		for _, w := range tc.want {
			if !slices.Contains(got, w) {
				t.Errorf("NormalizeQueryTerms(%q) = %v, missing %q", tc.input, got, w)
			}
		}
	}

	// Atomic words stay intact.
	db := eng.NormalizeQueryTerms("데이터베이스")
	if len(db) != 1 || db[0] != "데이터베이스" {
		t.Errorf("atomic word split unexpectedly: %v", db)
	}
}

func TestChosungAndSynonyms(t *testing.T) {
	if got := ExtractChosung("러스트 강의"); got != "ㄹㅅㅌ ㄱㅇ" {
		t.Errorf("ExtractChosung = %q, want %q", got, "ㄹㅅㅌ ㄱㅇ")
	}
	if !IsChosungQuery("ㄹㅅㅌ") || !IsChosungQuery("ㅍㅅㅁ ㄱㅂ") || IsChosungQuery("ㄱ") || IsChosungQuery("러스트") {
		t.Fatal("IsChosungQuery mismatch")
	}

	syn := NewBuiltinSynonymTable()
	peers := syn.Expand("에어갭")
	if !slices.Contains(peers, "폐쇄망") || !slices.Contains(peers, "airgap") {
		t.Errorf("Expand(에어갭) = %v", peers)
	}
	c1, ok1 := syn.Canonical("트러블슈팅")
	c2, ok2 := syn.Canonical("장애")
	if !ok1 || !ok2 || c1 != c2 {
		t.Errorf("Canonical mismatch: (%q,%v) vs (%q,%v)", c1, ok1, c2, ok2)
	}
}

func TestSelectMatchedSectionID(t *testing.T) {
	eng := NewBuiltinEngine()
	sections := []SectionCandidate{
		{SectionID: "title", Heading: "Title", Body: ""},
		{SectionID: "overview", Heading: "Overview", Body: "General introduction."},
		{SectionID: "struct-vec", Heading: "struct std::vec::Vec", Body: "Contiguous growable array."},
		{SectionID: "세대전환", Heading: "세대전환 절차", Body: "블루-그린 세대전환 시 활성 리더를 검증합니다."},
	}
	if got, ok := SelectMatchedSectionID(eng, "", sections); !ok || got != "overview" {
		t.Errorf("empty query = (%q,%v), want overview", got, ok)
	}
	if got, ok := SelectMatchedSectionID(eng, "Vec", sections); !ok || got != "struct-vec" {
		t.Errorf("Vec query = (%q,%v), want struct-vec", got, ok)
	}
	if got, ok := SelectMatchedSectionID(eng, "세대전환은", sections); !ok || got != "세대전환" {
		t.Errorf("Korean query = (%q,%v), want 세대전환", got, ok)
	}
}

func TestKodicBinaryRoundTripAndViterbi(t *testing.T) {
	cats := []KodicCategory{
		{Name: "DEFAULT", Invoke: false, Group: true, Length: 0},
		{Name: "SPACE", Invoke: false, Group: true, Length: 0},
		{Name: "HANGUL", Invoke: false, Group: true, Length: 0},
	}
	ranges := []KodicCharRange{
		{Lo: 0x0020, Hi: 0x0020, Categories: []uint16{1}},
		{Lo: 0xAC00, Hi: 0xD7A3, Categories: []uint16{2}},
	}
	matrix := make([]int16, 4) // 2x2 zeros
	unkCat := []uint16{0, 1, 2}
	unkLex := KodicLexicon{
		LeftID:   []uint16{1, 1, 1},
		RightID:  []uint16{1, 1, 1},
		Cost:     []int16{6000, 6000, 6000},
		Features: []string{"UNK,*,*,*,*,*,*,*", "SP,*,*,*,*,*,*,*", "NNG,*,*,*,*,*,*,*"},
	}
	entries := []KodicBuildEntry{
		{Surface: "폐쇄망", LeftID: 1, RightID: 1, Cost: 1000, Features: "NNG,*,*,*,*,*,*,*"},
		{Surface: "배포", LeftID: 1, RightID: 1, Cost: 1000, Features: "NNG,*,*,*,*,*,*,*"},
		{Surface: "은", LeftID: 1, RightID: 1, Cost: 500, Features: "JX,*,*,*,*,*,*,*"},
	}

	dict := BuildSimpleKodicDictionary("test-kodic", cats, ranges, 2, 2, matrix, unkCat, unkLex, entries)
	binPath := filepath.Join(t.TempDir(), "ko-dic.bin")
	if err := SaveKodicDictionary(dict, binPath); err != nil {
		t.Fatalf("SaveKodicDictionary: %v", err)
	}
	loaded, err := LoadKodicDictionary(binPath)
	if err != nil {
		t.Fatalf("LoadKodicDictionary: %v", err)
	}
	morphemes := loaded.Segment("폐쇄망배포은")
	if len(morphemes) != 3 {
		t.Fatalf("Segment got %d morphemes (%+v), want 3", len(morphemes), morphemes)
	}
	if morphemes[0].Surface != "폐쇄망" || morphemes[1].Surface != "배포" || morphemes[2].Surface != "은" {
		t.Fatalf("unexpected morphemes: %+v", morphemes)
	}

	eng, err := NewEngine(ProfileNoriDiscard, loaded, nil)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	terms := eng.NormalizeQueryTerms("폐쇄망배포은")
	if !slices.Contains(terms, "폐쇄망") || !slices.Contains(terms, "배포") {
		t.Errorf("nori-discard terms missing expected stems: %v", terms)
	}

	// Merge user dictionary entry and confirm Viterbi recognizes it.
	merged := MergeUserEntries(loaded, []KodicBuildEntry{
		{Surface: "독삼엔진", LeftID: 1, RightID: 1, Cost: 100, Features: "NNP,*,*,*,*,*,*,*"},
	})
	m2 := merged.Segment("독삼엔진")
	if len(m2) != 1 || m2[0].Surface != "독삼엔진" {
		t.Fatalf("user dict segment got %+v, want single 독삼엔진", m2)
	}
}

func TestHashEmbeddingSimilarity(t *testing.T) {
	eng := NewBuiltinEngine()
	vAirgap := eng.EmbedText("에어갭 환경 검색 구축")
	vClosed := eng.EmbedText("폐쇄망 검색 가이드")
	vUnrelated := eng.EmbedText("금융 계좌 이체 한도")

	simRelated := CosineSimilarity(vAirgap, vClosed)
	simUnrelated := CosineSimilarity(vAirgap, vUnrelated)
	if simRelated <= simUnrelated || simRelated <= 0.2 {
		t.Fatalf("expected related (%f) > unrelated (%f) and > 0.2", simRelated, simUnrelated)
	}
	zero := eng.EmbedText("   ")
	for _, x := range zero {
		if x != 0 {
			t.Fatal("empty text must yield zero vector")
		}
	}
}
