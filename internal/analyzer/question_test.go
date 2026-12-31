package analyzer

import (
	"slices"
	"strings"
	"testing"
)

func TestQuestionQueries(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"client_max_body_size의 기본값이 얼마인지 알려줘", []string{"client_max_body_size 기본값", "client_max_body_size"}},
		{"고루틴은 채널로 어떻게 통신하나요?", []string{"고루틴 채널 통신", "고루틴 채널", "고루틴"}},
		{"computeIfAbsent maxThreads", nil},
		{"고루틴 채널", []string{"고루틴 채널", "고루틴"}},
		{"어떻게 하나요?", nil},
		{"", nil},
	}
	for _, c := range cases {
		if got := QuestionQueries(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%q = %q, want %q", c.in, got, c.want)
		}
	}
}

// Error codes, options, operators and quoted phrases survive every relaxation.
func TestQuestionQueriesKeepExactTerms(t *testing.T) {
	for in, keep := range map[string][]string{
		"에러 코드 40P01은 무슨 뜻인가요?":                        {"40P01"},
		"ORA-00904가 왜 발생하나요?":                          {"ORA-00904"},
		"HTTP/2에서 E0382 오류가 나면?":                       {"HTTP/2", "E0382"},
		"--max-old-space-size로 힙을 늘리는 방법":              {"--max-old-space-size"},
		`"could not serialize access" 오류는 재시도하나요?`:     {`"could not serialize access"`},
		`"FOR UPDATE"와 "SKIP LOCKED"를 함께 쓰나요?`:         {`"FOR UPDATE"`, `"SKIP LOCKED"`},
		"path:docs/ ext:md sym:runServer 함수는 어디에 있나요?": {"path:docs/", "ext:md", "sym:runServer"},
		"java.util.List의 removeIf는 언제 쓰나요?":            {"java.util.List", "removeIf"},
		`path:guide/ "닫지 않은 따옴표와 EADDRINUSE 오류`:        {"path:guide/", "EADDRINUSE"},
		`"매핑 함수가 null을 반환하면" 구절은 어디 있나요?`:              {`"매핑 함수가 null을 반환하면"`},
	} {
		got := QuestionQueries(in)
		if len(got) == 0 || len(got) > maxQuestionQueries {
			t.Errorf("%q: %d queries", in, len(got))
		}
		for _, q := range got {
			for _, k := range keep {
				if !strings.Contains(q, k) {
					t.Errorf("%q: %q lost %q", in, q, k)
				}
			}
		}
	}
}
