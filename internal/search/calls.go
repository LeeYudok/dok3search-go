package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

type CallSite struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
	Text   string `json:"text"`
}

type CallResult struct {
	Status      string     `json:"status"`
	Candidates  int        `json:"candidates"`
	Unsupported int        `json:"unsupported"`
	Sites       []CallSite `json:"sites"`
}

var callName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9]{0,127}\.[a-zA-Z_][a-zA-Z_0-9]{0,127}$`)

func ValidCall(call string) bool { return callName.MatchString(call) }

func (s *Service) HasASTGrep() bool {
	if !filepath.IsAbs(s.ASTGrepPath) {
		return false
	}
	_, err := exec.LookPath(s.ASTGrepPath)
	return err == nil
}

func supportedLanguage(lang string) bool { return lang == "go" || lang == "java" }

// FilterCalls rechecks store permissions because the index and store can change independently.
func (s *Service) FilterCalls(p domain.Principal, hits []domain.SearchHit, call string, language *string) CallResult {
	result := CallResult{Status: "ok", Sites: []CallSite{}}
	switch {
	case !callName.MatchString(call):
		result.Status = "invalid_call"
	case language != nil && !supportedLanguage(*language):
		result.Status = "unsupported_language"
	case s.ASTGrepPath == "":
		result.Status = "disabled"
	case !s.HasASTGrep():
		result.Status = "missing_tool"
	}
	if result.Status != "ok" {
		return result
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	inputLeft, outputLeft := 8<<20, 2<<20
	for _, hit := range hits {
		doc, err := s.GetDocument(p, hit.DocumentID)
		if err != nil || doc.RevisionID != hit.RevisionID {
			continue
		}
		result.Candidates++
		if !supportedLanguage(doc.Language) {
			result.Unsupported++
			continue
		}
		inputLeft -= len(doc.Body)
		if len(doc.Body) > 1<<20 || inputLeft < 0 || result.Candidates > 100 {
			result.Status = "limit_exceeded"
			return result
		}
		file := doc.SourceURI
		if doc.SamplePath != nil {
			file = *doc.SamplePath
		}
		if file == "" {
			file = doc.ID
		}
		sites, n, status := runASTGrep(ctx, s.ASTGrepPath, doc.Language, call, doc.Body, file, outputLeft)
		if status != "ok" {
			result.Status = status
			return result
		}
		outputLeft -= n
		result.Sites = append(result.Sites, sites...)
	}
	if result.Unsupported > 0 {
		result.Status = "unsupported_language"
	}
	return result
}

type boundedOutput struct {
	buf  bytes.Buffer
	left int
}

func (w *boundedOutput) Write(b []byte) (int, error) {
	w.left -= len(b)
	if w.left < 0 {
		return 0, io.ErrShortWrite
	}
	return w.buf.Write(b)
}

func runASTGrep(ctx context.Context, path, lang, call, body, file string, limit int) ([]CallSite, int, string) {
	args := []string{"run", "--stdin", "--lang", lang, "--json=compact"}
	pattern := call + "($$$)"
	if lang == "go" {
		// A bare Go selector can parse as a qualified type instead of a call.
		pattern = "func f(){ " + pattern + " }"
		args = append(args, "--selector", "call_expression")
	}
	cmd := exec.CommandContext(ctx, path, append(args, "--pattern", pattern)...)
	cmd.Env = []string{"LANG=C"}
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Stdin = strings.NewReader(body)
	out := boundedOutput{left: limit}
	cmd.Stdout = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, 0, "timeout"
	}
	if out.left < 0 {
		return nil, 0, "limit_exceeded"
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, "missing_tool"
	}
	// ast-grep exits 1 with an empty JSON array when there are no matches.
	if err != nil && !(cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 1 && bytes.Equal(bytes.TrimSpace(out.buf.Bytes()), []byte("[]"))) {
		return nil, 0, "tool_error"
	}
	var matches []struct {
		Text  string
		Range struct{ ByteOffset struct{ Start, End int } }
	}
	if json.Unmarshal(out.buf.Bytes(), &matches) != nil || matches == nil {
		return nil, 0, "tool_error"
	}
	sites := make([]CallSite, 0, len(matches))
	// Count bytes in the stored source, including multibyte characters.
	prev, line, start := 0, 1, 0
	for _, m := range matches {
		span := m.Range.ByteOffset
		if span.Start < prev || span.End <= span.Start || span.End > len(body) || body[span.Start:span.End] != m.Text {
			return nil, 0, "tool_error"
		}
		for ; prev < span.Start; prev++ {
			if body[prev] == '\n' {
				line++
				start = prev + 1
			}
		}
		out.left -= len(file)
		if out.left < 0 {
			return nil, 0, "limit_exceeded"
		}
		sites = append(sites, CallSite{file, line, span.Start - start + 1, m.Text})
	}
	return sites, limit - out.left, "ok"
}
