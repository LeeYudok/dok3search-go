package auth

import (
	"errors"
	"net/http"
	"testing"

	"github.com/LeeYudok/dok3search-go/internal/domain"
)

func TestAuthModes(t *testing.T) {
	// Bearer mode.
	cfg, err := ParseConfig("bearer", "", "", "secret1:alice:ops,dev:admin;secret2:bob:public")
	if err != nil {
		t.Fatalf("ParseConfig bearer: %v", err)
	}
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	if _, err := cfg.ResolvePrincipal(req, domain.AnonymousPublic()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized without header, got %v", err)
	}
	req.Header.Set("Authorization", "Bearer secret1")
	p, err := cfg.ResolvePrincipal(req, domain.AnonymousPublic())
	if err != nil || p.Subject != "alice" || !p.IsAdmin {
		t.Fatalf("bearer alice = %+v, %v", p, err)
	}
	ops, _ := domain.TryInternalScope("ops")
	if !p.Allows(ops) {
		t.Fatalf("alice should allow internal:ops: %+v", p.AllowedScopes)
	}

	// Trusted header mode.
	thCfg, err := ParseConfig("trusted_header", "X-Auth-User", "X-Auth-Groups", "")
	if err != nil {
		t.Fatalf("ParseConfig trusted_header: %v", err)
	}
	thReq, _ := http.NewRequest(http.MethodGet, "/", nil)
	thReq.Header.Set("X-Auth-User", "carol")
	thReq.Header.Set("X-Auth-Groups", "ops,admin")
	tp, err := thCfg.ResolvePrincipal(thReq, domain.AnonymousPublic())
	if err != nil || tp.Subject != "carol" || !tp.IsAdmin || !tp.Allows(ops) {
		t.Fatalf("trusted_header carol = %+v, %v", tp, err)
	}
}
