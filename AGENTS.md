# dok3search-go Agent Instructions

Pure Go, zero-dependency (`CGO_ENABLED=0`, empty `go.mod` `require`) air-gapped document and code search backend compatible with `dok3search` REST API and SPA frontend.

Machine-readable metadata lives in `AGENTS.yaml`. Keep `AGENTS.md` and `AGENTS.yaml` synchronized.

## Pure Go & Zero-Dependency Profile

- `go.mod` MUST have zero `require` directives and `CGO_ENABLED=0`.
- Only Go standard library packages and `github.com/LeeYudok/dok3search-go/...` may be imported.
- Architecture layers (enforced by `scripts/go/rulecheck`):
  - `internal/domain`: pure stdlib only (no `os`, no `net/http`, no other internal packages).
  - `internal/analyzer`, `internal/index`, `internal/storage`, `internal/indexmgr`, `internal/search`: core engine (no `net/http`; `archive/zip` & `encoding/xml` confined to `internal/parser`).
  - `internal/parser`: format parsers (`archive/zip`, `encoding/xml` allowed here only; no `net/http`).
  - `internal/auth`, `internal/api`: HTTP adapter layer (`net/http`, `compress/gzip` allowed; routes through `internal/search`).
  - `cmd/`, `scripts/`: CLI and verification tools.
- Forbidden in `internal/` non-test files: `any` in type positions, `interface{}`, `panic(...)`, `func init()`.
- Empty slices in JSON DTOs must serialize as `[]` (never `null`).
- Windows-safe atomic file replacement: always `Sync()` then `Close()` before `os.Rename()`, with retry on `os.ErrPermission`.

## Verification

Single entrypoint (also used by CI on Ubuntu and Windows):

```sh
go run ./scripts/go/buildcheck
```

This runs `gofmt` check, `go.mod` zero-require check, `go vet ./...`, `CGO_ENABLED=0 go build ./...`, Windows `amd64` cross-compile, `go test -race ./...`, and `go run ./scripts/go/rulecheck` under `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off`.
