# dok3search-go

Pure Go, zero-dependency (`CGO_ENABLED=0`, empty `go.mod` `require`) air-gapped document and code search backend compatible with [`dok3search-rs`](https://github.com/LeeYudok/dok3search-rs) REST API and SPA frontend.

## Why Pure Go + Zero Dependencies?

In air-gapped Windows environments where operators must modify code and rebuild locally using `cmd.exe`:
- **No MSVC Build Tools or Windows SDK** required (`CGO_ENABLED=0`)
- **No vendor directory or offline package cache** required (`go.mod` has 0 external dependencies)
- **Single Go installer** is enough to edit, test, and rebuild `dok3search.exe`

## Feature Parity

- **Search & Analysis**: Lock-free `atomic.Pointer[Snapshot]` over Zap/Scorch-style `DOK3IDX3` flat `mmap` segments (sorted binary-search term dictionary, zero-alloc delta-varint posting scanner, direct-mmap sections, 16-doc flate-compressed lazy body blocks, `int8` quantized 128-dim FNV-1a hash embeddings), Korean lexicon/compound/particle DP + `DKKODIC\0` v1 (`--compile-kodic`) + `DOK3_USER_DICT_PATH`, chosung, char n-grams, synonyms, quoted phrase search (`"..."`), Levenshtein fuzzy term matching, ACL-first filtering, `matched_section_id`.
- **Parsers (Pure Go, Zero External Deps)**: Markdown, PlainText, HTML, DOCX, PDF (`FlateDecode`, `Tj`/`TJ`, UTF-16BE, `ToUnicode` CMap), HWPX (`archive/zip` + `encoding/xml`), and Code symbols (Rust, Go, Java, JSP, JS/TS/TSX, Python, SQL).
- **Agent Protocols**: MCP 7 tools (`--mcp-stdio` & `POST/GET /mcp` with `DOK3_MCP_AUTH_TOKENS` Bearer auth), ACP (`--acp-stdio` & `POST /acp`), A2A (`/.well-known/agent.json`, `POST /a2a`), `/llms.txt`.
- **Connectors & Operations**: Read-only SQL guard, pure-Go PostgreSQL v3 & MySQL HandshakeV10 wire drivers, SQLite/Oracle adapters, Git/SVN connectors, block-compressed `documents_bodies.pack` + `documents_meta.json.gz`, slim `scan_state.json`, parallel multi-core directory scanning & indexing, durable `sources.json`/`index_jobs.json`/`source_cursors.json`, incremental mtime+size no-op scan, Blue-Green generations/rollback/recovery, offline LLM classifier (`DOK3_CLASSIFIER_ENDPOINT`, loopback/RFC1918 only), default manual & `DOK3_DESIGN_DIR` seed mode.
- **Air-Gap Windows Operations**: Pure `cmd.exe` scripts (`deploy/windows/*.cmd`) and native Windows SCM service (`--windows-service` via `advapi32.dll`, no NSSM required).

## Quick Start (Windows `cmd.exe` or Unix)

```bat
:: Windows cmd.exe (air-gapped)
deploy\windows\build-offline.cmd
deploy\windows\run-console.cmd
```

```sh
# Unix / macOS
go run ./scripts/go/buildcheck
CGO_ENABLED=0 go build -o bin/dok3search ./cmd/dok3search
```

## Documentation

- [BENCHMARK.md](BENCHMARK.md) — Measured Rust (Tantivy) vs. Pure-Go comparison (synthetic quality/ACL/load + real corpus)
- [deploy/windows/README.md](deploy/windows/README.md) — Pure `cmd.exe` air-gap build, run, redeploy, and smoke test guide
- [AGENTS.md](AGENTS.md) — Architecture, layer boundaries, and zero-dependency rules
