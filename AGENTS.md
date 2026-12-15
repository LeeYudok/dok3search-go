# dok3search-go Agent Instructions

Pure Go, zero-dependency (`CGO_ENABLED=0`, empty `go.mod` `require`) air-gapped document and code search backend compatible with `dok3search` REST API and SPA frontend.

Machine-readable metadata lives in `AGENTS.yaml`. Keep `AGENTS.md` and `AGENTS.yaml` synchronized.

## Pure Go & Zero-Dependency Profile

- `go.mod` MUST have zero `require` directives and `CGO_ENABLED=0`.
- Only Go standard library packages and `github.com/LeeYudok/dok3search-go/...` may be imported.
- Architecture layers (enforced by `scripts/go/rulecheck`):
  - `internal/domain`: pure stdlib only (no `os`, no `net/http`, no other internal packages).
  - `internal/analyzer`, `internal/index`, `internal/storage`, `internal/indexmgr`, `internal/search`: core engine (no `net/http`; `archive/zip` & `encoding/xml` confined to `internal/parser`; `DOK3IDX3` mmap flat segment + `documents_bodies.pack` flate block store).
  - `internal/parser`: format parsers (`md`, `txt`, `html`, `docx`, `pdf`, `hwpx`, code symbols; `archive/zip`, `encoding/xml`, `compress/zlib` allowed here only; no `net/http`).
  - `internal/connectors`: read-only SQL guard, 5-dialect relational adapters (pure-Go PostgreSQL v3 & MySQL HandshakeV10 wire drivers, SQLite CLI), Git & SVN connectors.
  - `internal/classifier`: offline OpenAI-compatible LLM classifier with strict `http://` loopback/RFC1918 SSRF guard.
  - `internal/agent`: MCP (`--mcp-stdio`, `POST/GET /mcp`), ACP (`--acp-stdio`, `POST /acp`), A2A (`/.well-known/agent.json`, `POST /a2a`), and `/llms.txt`.
  - `internal/auth`, `internal/api`: HTTP adapter layer (`net/http`, `compress/gzip` allowed; routes through `internal/search`).
  - `cmd/`, `scripts/`: CLI (`--windows-service`, `--mcp-stdio`, `--acp-stdio`, `--compile-kodic`) and verification tools.
- Forbidden in `internal/` non-test files: `any` in type positions, `interface{}`, `panic(...)`, `func init()`.
- Empty slices in JSON DTOs must serialize as `[]` (never `null`).
- Windows-safe atomic file replacement: always `Sync()` then `Close()` before `os.Rename()`, with retry on `os.ErrPermission`.

## Verification

Single entrypoint (also used by CI on Ubuntu and Windows):

```sh
go run ./scripts/go/buildcheck
```

This runs `gofmt` check, `go.mod` zero-require check, `go vet ./...`, `CGO_ENABLED=0 go build ./...`, Windows `amd64` cross-compile, `go test -race ./...`, and `go run ./scripts/go/rulecheck` under `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off`.

## Parity with `dok3search-rs`

`dok3search-rs` (Rust) and this repository implement the same REST contract and must keep the same behaviour.

- The single source of truth is the black-box suite in [`dok3search-design/conformance`](https://github.com/LeeYudok/dok3search-design/tree/main/conformance): a synthetic corpus, `cases.json`, and a Python-stdlib runner and comparer.
- CI job `conformance` checks out the design commit pinned by `DOK3_CONFORMANCE_REF` in `.github/workflows/ci.yml` and runs the suite against `bin/dok3search`. `dok3search-rs` pins the same value.
- To change behaviour: update the design suite first and merge it, then bump `DOK3_CONFORMANCE_REF` in both implementation PRs and make both pass.
- Local run: `scripts/run-conformance.sh [../dok3search-design]`. Compare two reports with `python3 ../dok3search-design/conformance/compare.py <rust.json> <go.json>`.
- `POST /api/v1/files` follows the shared contract in `conformance/README.md`: `paths` exact relative path, `svcids` via `domain.SvcIDOf`, `names` exact file name, `body` default `true` (alias `include_body`), files ordered by `(source_id, path)`.

