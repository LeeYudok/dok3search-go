# dok3search-go Agent Instructions

Pure Go, zero-dependency (`CGO_ENABLED=0`, empty `go.mod` `require`) air-gapped document and code search backend compatible with `dok3search` REST API and SPA frontend.

Machine-readable metadata lives in `AGENTS.yaml`. Keep `AGENTS.md` and `AGENTS.yaml` synchronized.

## Pure Go & Zero-Dependency Profile

- `go.mod` MUST have zero `require` directives and `CGO_ENABLED=0`.
- Only Go standard library packages and `github.com/LeeYudok/dok3search-go/...` may be imported.
- Architecture layers (enforced by `scripts/go/rulecheck`):
  - `internal/domain`: pure stdlib only (no `os`, no `net/http`, no other internal packages).
  - `internal/analyzer`, `internal/index`, `internal/storage`, `internal/indexmgr`, `internal/search`: core engine (no `net/http`; `archive/zip` & `encoding/xml` confined to `internal/parser`; `DOK3IDX3` mmap flat segment + `documents_bodies-*.pack` flate block stores; updates add small immutable segments/packs listed in `segments.json` and the metadata).
  - `internal/parser`: format parsers (`md`, `txt`, `html`, `docx`, `pdf`, `hwpx`, code symbols; `archive/zip`, `encoding/xml`, `compress/zlib` allowed here only; no `net/http`).
  - `internal/connectors`: read-only SQL guard, 5-dialect relational adapters (pure-Go PostgreSQL v3 & MySQL HandshakeV10 wire drivers, SQLite CLI), Git & SVN connectors.
  - `internal/classifier`: offline OpenAI-compatible LLM classifier with strict `http://` loopback/RFC1918 SSRF guard.
  - `internal/ocr`: on-prem OpenAI-compatible vision model OCR client (same SSRF guard) implementing `parser.OCREngine`, with a content-addressed disk cache; the parser only extracts page images and never touches the network.
  - `internal/embedding`: optional on-prem OpenAI-compatible embedding client (same SSRF guard) implementing `index.Vectors`, with an append-only vector cache; it fills vectors in the background.
  - `internal/agent`: MCP (`--mcp-stdio`, `POST/GET /mcp`), ACP (`--acp-stdio`, `POST /acp`), A2A (`/.well-known/agent.json`, `POST /a2a`), and `/llms.txt`.
  - `internal/auth`, `internal/api`: HTTP adapter layer (`net/http`, `compress/gzip` allowed; routes through `internal/search`).
  - `cmd/`, `scripts/`: CLI (`--windows-service`, `--mcp-stdio`, `--acp-stdio`, `--compile-kodic`) and verification tools.
  - Optional live search uses `DOK3_LIVE_FD` and `DOK3_LIVE_RG` in `cmd/dok3search` through the `internal/search` port.
- Forbidden in `internal/` non-test files: `any` in type positions, `interface{}`, `panic(...)`, `func init()`.
- Empty slices in JSON DTOs must serialize as `[]` (never `null`).
- Windows-safe atomic file replacement: always `Sync()` then `Close()` before `os.Rename()`, with retry on `os.ErrPermission`.

## Frontend (`frontend/`)

- The SPA came from dok3search-rs `f5b89cc` `frontend/` (#31). It talks to the server only through the REST contract, so keep REST changes compatible with it.
- JavaScript dependencies live only in `frontend/pnpm-lock.yaml` and `website/pnpm-lock.yaml`; they never touch `go.mod`. Use `pnpm install --frozen-lockfile` (lock file as-is).
- The in-browser manual sample reads `docs/index.md` (`frontend/src/local-samples.ts`).
- Verify with `pnpm --dir frontend install --frozen-lockfile && pnpm --dir frontend run build && pnpm --dir frontend test` (CI job `frontend`).

## Documentation site (`website/`)

- `docs/*.md` is the only source; `website/scripts/sync.mjs` copies it at build time. A new page also needs a link in `docs/index.md` and an entry in the sidebar of `website/astro.config.mjs`.
- The Go server shows the built site at `/docs/latest/` (`internal/api/manual.go`), from `website/dist` or `DOK3_MANUAL_DIR`; the web UI shows documents at `/documents/<id>`.
- The site loads nothing from other servers. Verify with `pnpm --dir website install --frozen-lockfile && pnpm --dir website run build` (CI job `docs`), which also checks links and headings.

## Verification

Single entrypoint (also used by CI on Ubuntu, Windows, macOS and Rocky Linux 9.8):

```sh
go run ./scripts/go/buildcheck
```

This runs `gofmt` check, `go.mod` zero-require check, `go vet ./...`, `CGO_ENABLED=0 go build ./...`, Linux/macOS/Windows cross-compile, `go test -race ./...`, and `go run ./scripts/go/rulecheck` under `GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off`.
