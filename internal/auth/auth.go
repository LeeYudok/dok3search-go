package auth

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

// ErrUnauthorized indicates missing or invalid caller credentials.
var ErrUnauthorized = errors.New("unauthorized")

// Mode selects authentication strategy (DOK3_AUTH_MODE).
type Mode string

const (
	ModePublic        Mode = "public"
	ModeTrustedHeader Mode = "trusted_header"
	ModeBearer        Mode = "bearer"
)

// BearerTokenEntry represents one configured bearer token.
type BearerTokenEntry struct {
	Token         string
	Subject       string
	AllowedScopes []domain.AclScope
	IsAdmin       bool
}

// Config holds authentication settings.
type Config struct {
	Mode         Mode
	UserHeader   string
	GroupsHeader string
	Tokens       []BearerTokenEntry
}

// DefaultConfig returns public mode auth config.
func DefaultConfig() Config {
	return Config{
		Mode:         ModePublic,
		UserHeader:   "X-Auth-User",
		GroupsHeader: "X-Auth-Groups",
	}
}

// ParseConfig parses DOK3_AUTH_MODE, headers, and DOK3_AUTH_TOKENS.
func ParseConfig(modeRaw, userHeader, groupsHeader, tokensRaw string) (Config, error) {
	var mode Mode
	switch strings.ToLower(strings.TrimSpace(modeRaw)) {
	case "", "public":
		mode = ModePublic
	case "trusted_header":
		mode = ModeTrustedHeader
	case "bearer":
		mode = ModeBearer
	default:
		return Config{}, domain.NewError(domain.ErrKindInvalidInput, fmt.Sprintf("unsupported auth mode %q", modeRaw))
	}

	var tokens []BearerTokenEntry
	if strings.TrimSpace(tokensRaw) != "" {
		for _, entry := range strings.Split(tokensRaw, ";") {
			trimmed := strings.TrimSpace(entry)
			if trimmed == "" {
				continue
			}
			parts := strings.Split(trimmed, ":")
			if len(parts) < 3 || len(parts) > 4 {
				return Config{}, domain.NewError(domain.ErrKindInvalidInput, "invalid DOK3_AUTH_TOKENS entry (expected token:subject:scope1,scope2[:admin])")
			}
			tok := strings.TrimSpace(parts[0])
			subj := strings.TrimSpace(parts[1])
			if tok == "" || subj == "" {
				return Config{}, domain.NewError(domain.ErrKindInvalidInput, "DOK3_AUTH_TOKENS token and subject must be non-empty")
			}
			scopes := []domain.AclScope{domain.PublicScope()}
			for _, rawScope := range strings.Split(parts[2], ",") {
				rs := strings.TrimSpace(rawScope)
				if rs == "" || rs == "public" {
					continue
				}
				var sc domain.AclScope
				var err error
				if strings.HasPrefix(rs, "internal:") {
					sc, err = domain.ParseAclScope(rs)
				} else {
					sc, err = domain.TryInternalScope(rs)
				}
				if err != nil {
					return Config{}, err
				}
				if !slices.Contains(scopes, sc) {
					scopes = append(scopes, sc)
				}
			}
			isAdmin := len(parts) == 4 && strings.EqualFold(strings.TrimSpace(parts[3]), "admin")
			tokens = append(tokens, BearerTokenEntry{
				Token:         tok,
				Subject:       subj,
				AllowedScopes: scopes,
				IsAdmin:       isAdmin,
			})
		}
	}

	if strings.TrimSpace(userHeader) == "" {
		userHeader = "X-Auth-User"
	}
	if strings.TrimSpace(groupsHeader) == "" {
		groupsHeader = "X-Auth-Groups"
	}

	return Config{
		Mode:         mode,
		UserHeader:   strings.TrimSpace(userHeader),
		GroupsHeader: strings.TrimSpace(groupsHeader),
		Tokens:       tokens,
	}, nil
}

// ResolvePrincipal resolves the caller's Principal from the HTTP request.
func (c Config) ResolvePrincipal(r *http.Request, defaultPrincipal domain.Principal) (domain.Principal, error) {
	switch c.Mode {
	case "", ModePublic:
		return defaultPrincipal, nil
	case ModeTrustedHeader:
		user := strings.TrimSpace(r.Header.Get(c.UserHeader))
		if user == "" {
			return domain.Principal{}, fmt.Errorf("missing %s header: %w", c.UserHeader, ErrUnauthorized)
		}
		scopes := []domain.AclScope{domain.PublicScope()}
		isAdmin := false
		for _, g := range strings.Split(r.Header.Get(c.GroupsHeader), ",") {
			group := strings.TrimSpace(g)
			if group == "" || group == "public" {
				continue
			}
			if strings.EqualFold(group, "admin") {
				isAdmin = true
				continue
			}
			var sc domain.AclScope
			var err error
			if strings.HasPrefix(group, "internal:") {
				sc, err = domain.ParseAclScope(group)
			} else {
				sc, err = domain.TryInternalScope(group)
			}
			if err == nil && !slices.Contains(scopes, sc) {
				scopes = append(scopes, sc)
			}
		}
		return domain.Principal{
			Subject:       user,
			AllowedScopes: scopes,
			IsAdmin:       isAdmin,
		}, nil
	case ModeBearer:
		authz := strings.TrimSpace(r.Header.Get("Authorization"))
		token, ok := strings.CutPrefix(authz, "Bearer ")
		if !ok {
			token, ok = strings.CutPrefix(authz, "bearer ")
		}
		token = strings.TrimSpace(token)
		if !ok || token == "" {
			return domain.Principal{}, fmt.Errorf("missing bearer token: %w", ErrUnauthorized)
		}
		for _, entry := range c.Tokens {
			if subtle.ConstantTimeCompare([]byte(token), []byte(entry.Token)) == 1 {
				return domain.Principal{
					Subject:       entry.Subject,
					AllowedScopes: slices.Clone(entry.AllowedScopes),
					IsAdmin:       entry.IsAdmin,
				}, nil
			}
		}
		return domain.Principal{}, fmt.Errorf("invalid bearer token: %w", ErrUnauthorized)
	default:
		return domain.Principal{}, fmt.Errorf("unsupported auth mode: %w", ErrUnauthorized)
	}
}
