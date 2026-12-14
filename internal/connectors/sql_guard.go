package connectors

import (
	"fmt"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

var forbiddenSQLKeywords = map[string]bool{
	"INSERT": true, "UPDATE": true, "DELETE": true, "DROP": true, "ALTER": true,
	"CREATE": true, "TRUNCATE": true, "REPLACE": true, "MERGE": true, "ATTACH": true,
	"DETACH": true, "PRAGMA": true, "CALL": true, "EXEC": true, "EXECUTE": true,
	"GRANT": true, "REVOKE": true, "VACUUM": true, "REINDEX": true, "ANALYZE": true,
}

type sqlTokKind uint8

const (
	tokWord sqlTokKind = iota
	tokSemicolon
	tokOther
)

type sqlToken struct {
	kind sqlTokKind
	word string
	pos  int
}

// ValidateReadOnlySelect validates that query is a single read-only SELECT or WITH...SELECT
// statement and strips at most one trailing semicolon.
func ValidateReadOnlySelect(query string) (string, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return "", domain.NewError(domain.ErrKindInvalidInput, "select_query must not be empty")
	}
	tokens, err := scanSQLTokens(trimmed)
	if err != nil {
		return "", err
	}
	if len(tokens) == 0 {
		return "", domain.NewError(domain.ErrKindInvalidInput, "select_query must not be empty")
	}

	cutAt := len(trimmed)
	for i, tok := range tokens {
		if tok.kind == tokSemicolon {
			if i+1 < len(tokens) {
				return "", domain.NewError(domain.ErrKindInvalidInput, "select_query must contain exactly one SELECT statement")
			}
			cutAt = tok.pos
		}
	}

	var meaningful []sqlToken
	for _, t := range tokens {
		if t.kind != tokSemicolon {
			meaningful = append(meaningful, t)
		}
	}
	if len(meaningful) == 0 {
		return "", domain.NewError(domain.ErrKindInvalidInput, "select_query must not be empty")
	}
	if meaningful[0].kind != tokWord {
		return "", domain.NewError(domain.ErrKindInvalidInput, "select_query must start with SELECT or WITH")
	}
	firstWord := strings.ToUpper(meaningful[0].word)
	if firstWord != "SELECT" && firstWord != "WITH" {
		return "", domain.NewError(domain.ErrKindInvalidInput, "select_query is SELECT-only; write and DDL statements are rejected")
	}

	hasSelect := firstWord == "SELECT"
	prevInto := false
	for _, tok := range meaningful {
		if tok.kind == tokWord {
			upper := strings.ToUpper(tok.word)
			if forbiddenSQLKeywords[upper] {
				return "", domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("select_query rejects forbidden SQL keyword %q", upper))
			}
			if prevInto && upper == "OUTFILE" {
				return "", domain.NewError(domain.ErrKindInvalidInput, "select_query rejects INTO OUTFILE")
			}
			prevInto = upper == "INTO"
			if upper == "SELECT" {
				hasSelect = true
			}
		} else {
			prevInto = false
		}
	}
	if !hasSelect {
		return "", domain.NewError(domain.ErrKindInvalidInput, "select_query must contain a SELECT clause")
	}
	return strings.TrimRight(trimmed[:cutAt], " \t\r\n"), nil
}

func scanSQLTokens(input string) ([]sqlToken, error) {
	var tokens []sqlToken
	n := len(input)
	i := 0
	for i < n {
		b := input[i]
		if b == ' ' || b == '\t' || b == '\n' || b == '\r' {
			i++
			continue
		}
		if b == '-' && i+1 < n && input[i+1] == '-' {
			i += 2
			for i < n && input[i] != '\n' {
				i++
			}
			continue
		}
		if b == '/' && i+1 < n && input[i+1] == '*' {
			i += 2
			closed := false
			for i+1 < n {
				if input[i] == '*' && input[i+1] == '/' {
					i += 2
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, domain.NewError(domain.ErrKindInvalidInput, "unterminated SQL block comment in select_query")
			}
			continue
		}
		if b == '\'' || b == '"' || b == '`' {
			quote := b
			i++
			closed := false
			for i < n {
				if input[i] == quote {
					if i+1 < n && input[i+1] == quote {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, domain.NewError(domain.ErrKindInvalidInput, "unterminated SQL string or identifier literal")
			}
			tokens = append(tokens, sqlToken{kind: tokOther, pos: i})
			continue
		}
		if b == ';' {
			tokens = append(tokens, sqlToken{kind: tokSemicolon, pos: i})
			i++
			continue
		}
		if isSQLWordStart(b) {
			start := i
			i++
			for i < n && isSQLWordChar(input[i]) {
				i++
			}
			tokens = append(tokens, sqlToken{kind: tokWord, word: input[start:i], pos: start})
			continue
		}
		tokens = append(tokens, sqlToken{kind: tokOther, pos: i})
		i++
	}
	return tokens, nil
}

func isSQLWordStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isSQLWordChar(b byte) bool {
	return isSQLWordStart(b) || (b >= '0' && b <= '9')
}
