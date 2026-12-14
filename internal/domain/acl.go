package domain

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// AclScopeKind distinguishes public vs internal security scopes.
type AclScopeKind uint8

const (
	ScopePublic AclScopeKind = iota
	ScopeInternal
)

// AclScope represents an access-control scope attached to documents and principals.
type AclScope struct {
	Kind AclScopeKind
	Name string
}

// PublicScope returns the public ACL scope.
func PublicScope() AclScope {
	return AclScope{Kind: ScopePublic}
}

// TryInternalScope validates and builds an internal:<name> ACL scope.
func TryInternalScope(name string) (AclScope, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || strings.IndexFunc(trimmed, unicode.IsSpace) >= 0 {
		return AclScope{}, NewError(ErrKindInvalidInput, "internal ACL scope name must be non-empty without whitespace")
	}
	return AclScope{Kind: ScopeInternal, Name: trimmed}, nil
}

// ParseAclScope parses "public" or "internal:<name>".
func ParseAclScope(raw string) (AclScope, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "public" {
		return PublicScope(), nil
	}
	if rest, ok := strings.CutPrefix(trimmed, "internal:"); ok {
		if rest == "" || strings.IndexFunc(rest, unicode.IsSpace) >= 0 {
			return AclScope{}, NewError(ErrKindInvalidInput, fmt.Sprintf("invalid internal ACL scope %q", raw))
		}
		return AclScope{Kind: ScopeInternal, Name: rest}, nil
	}
	return AclScope{}, NewError(ErrKindInvalidInput, fmt.Sprintf("unsupported ACL scope %q (expected 'public' or 'internal:<name>')", raw))
}

// String formats the scope in canonical wire form.
func (s AclScope) String() string {
	if s.Kind == ScopeInternal {
		return "internal:" + s.Name
	}
	return "public"
}

// MarshalJSON encodes AclScope as its canonical string.
func (s AclScope) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.String())
}

// UnmarshalJSON decodes AclScope from a JSON string.
func (s *AclScope) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	parsed, err := ParseAclScope(raw)
	if err != nil {
		return err
	}
	*s = parsed
	return nil
}

// Principal represents an authenticated caller and server-derived allowed scopes.
type Principal struct {
	Subject       string     `json:"subject"`
	AllowedScopes []AclScope `json:"allowed_scopes"`
	IsAdmin       bool       `json:"is_admin"`
}

// AnonymousPublic returns the least-privilege anonymous public caller.
func AnonymousPublic() Principal {
	return Principal{
		Subject:       "anonymous",
		AllowedScopes: []AclScope{PublicScope()},
		IsAdmin:       false,
	}
}

// LocalAdmin returns a loopback administrator principal.
func LocalAdmin() Principal {
	return Principal{
		Subject:       "local-admin",
		AllowedScopes: []AclScope{PublicScope()},
		IsAdmin:       true,
	}
}

// Allows implements default-deny authorization.
func (p Principal) Allows(scope AclScope) bool {
	return slices.Contains(p.AllowedScopes, scope)
}

// EffectiveScopes narrows allowed scopes when requested is non-nil, never escalating access.
func (p Principal) EffectiveScopes(requested *AclScope) []AclScope {
	if requested != nil {
		if p.Allows(*requested) {
			return []AclScope{*requested}
		}
		return []AclScope{}
	}
	if len(p.AllowedScopes) == 0 {
		return []AclScope{}
	}
	return slices.Clone(p.AllowedScopes)
}
