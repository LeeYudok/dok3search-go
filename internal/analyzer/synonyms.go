package analyzer

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

var builtinSynonymGroups = [][]string{
	{"장애", "트러블슈팅", "오류", "에러", "error"},
	{"폐쇄망", "에어갭", "오프라인", "airgap", "offline"},
	{"러스트", "rust"},
	{"고랭", "golang", "go"},
	{"인증", "로그인", "sso", "oidc", "oauth"},
	{"검색", "조회", "search"},
	{"배포", "릴리스", "롤아웃", "deploy"},
	{"색인", "인덱스", "index"},
	{"보안", "취약점", "cve", "security"},
	{"데이터베이스", "db", "database"},
}

// SynonymTable holds symmetric synonym groups and canonical representatives.
type SynonymTable struct {
	peers     map[string][]string
	canonical map[string]string
}

// NewBuiltinSynonymTable returns the default built-in synonym table.
func NewBuiltinSynonymTable() *SynonymTable {
	return buildSynonymTable(builtinSynonymGroups)
}

// LoadSynonymFile parses a comma-separated synonym file (# comments ignored) merged with defaults.
func LoadSynonymFile(path string) (*SynonymTable, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, fmt.Errorf("read synonyms file %s: %w", path, err)
	}
	groups := make([][]string, 0, len(builtinSynonymGroups)+16)
	groups = append(groups, builtinSynonymGroups...)
	custom := 0
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		var terms []string
		for _, part := range strings.Split(trimmed, ",") {
			t := strings.TrimSpace(part)
			if t != "" {
				terms = append(terms, t)
			}
		}
		if len(terms) >= 2 {
			groups = append(groups, terms)
			custom++
		}
	}
	return buildSynonymTable(groups), custom, nil
}

func buildSynonymTable(groups [][]string) *SynonymTable {
	peerSets := make(map[string]map[string]bool)
	canonical := make(map[string]string)

	for _, grp := range groups {
		clean := make([]string, 0, len(grp))
		for _, raw := range grp {
			t := strings.ToLower(strings.TrimSpace(raw))
			if t != "" {
				clean = append(clean, t)
			}
		}
		if len(clean) < 2 {
			continue
		}
		canon := clean[0]
		for _, term := range clean {
			if _, exists := canonical[term]; !exists {
				canonical[term] = canon
			}
			set := peerSets[term]
			if set == nil {
				set = make(map[string]bool)
				peerSets[term] = set
			}
			for _, other := range clean {
				if other != term {
					set[other] = true
				}
			}
		}
	}

	peers := make(map[string][]string, len(peerSets))
	for k, set := range peerSets {
		list := make([]string, 0, len(set))
		for p := range set {
			list = append(list, p)
		}
		sort.Strings(list)
		peers[k] = list
	}
	return &SynonymTable{peers: peers, canonical: canonical}
}

// Expand returns sorted symmetric synonym expansions excluding term itself.
func (t *SynonymTable) Expand(term string) []string {
	if t == nil {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(term))
	if key == "" {
		return nil
	}
	src := t.peers[key]
	if len(src) == 0 {
		return nil
	}
	out := make([]string, len(src))
	copy(out, src)
	return out
}

// Canonical returns the canonical representative for term if present.
func (t *SynonymTable) Canonical(term string) (string, bool) {
	if t == nil {
		return "", false
	}
	key := strings.ToLower(strings.TrimSpace(term))
	if key == "" {
		return "", false
	}
	v, ok := t.canonical[key]
	return v, ok
}
