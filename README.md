# dok3search-go

Pure Go, zero-dependency (`CGO_ENABLED=0`, empty `go.mod` `require`) air-gapped document and code search backend compatible with the [`dok3search-rs`](https://github.com/LeeYudok/dok3search-rs) REST API. The web UI (SPA) ships in [`frontend/`](frontend/), taken from dok3search-rs `f5b89cc`, so one repository builds both the server and the UI.

**[한국어 매뉴얼](docs/index.md)** ([사이트로 보기](website/README.md)) · [Quick start](docs/quickstart.md) · [REST API](docs/rest.md) · [MCP / ACP / A2A](docs/agents.md)

## Why Pure Go + Zero Dependencies?

In air-gapped Windows environments where operators must modify code and rebuild locally using `cmd.exe`:
- **No MSVC Build Tools or Windows SDK** required (`CGO_ENABLED=0`)
- **No vendor directory or offline package cache** required (`go.mod` has 0 external dependencies)
- **Single Go installer** is enough to edit, test, and rebuild `dok3search.exe`

## Feature Parity

- **Search & Analysis**: Lock-free `atomic.Pointer[Snapshot]` over Zap/Scorch-style `DOK3IDX3` flat `mmap` segments (sorted binary-search term dictionary, zero-alloc delta-varint posting scanner, direct-mmap sections, 16-doc flate-compressed lazy body blocks, `int8` quantized 128-dim FNV-1a hash embeddings), Korean lexicon/compound/particle DP + `DKKODIC\0` v1 (`--compile-kodic`) + `DOK3_USER_DICT_PATH`, Korean-to-English technical glossary for queries (with a dictionary), chosung, char n-grams, synonyms, quoted phrase search (`"..."`), Levenshtein fuzzy term matching, ACL-first filtering, `matched_section_id`.
- **Parsers (Pure Go, Zero External Deps)**: Markdown, PlainText, HTML, DOCX, PDF (`FlateDecode`, `Tj`/`TJ`, UTF-16BE, `ToUnicode` CMap), HWPX (`archive/zip` + `encoding/xml`), Code symbols (Rust, Go, Java, JSP, JS/TS/TSX, Python, SQL), and optional [OCR](#ocr-on-prem-vision-model) of scanned PDF pages and PNG/JPEG files through an on-prem vision model.
- **Agent Protocols**: MCP 8 tools incl. `kb_fetch` read-url replacement (`--mcp-stdio` & `POST/GET /mcp` with `DOK3_MCP_AUTH_TOKENS` Bearer auth), ACP (`--acp-stdio` & `POST /acp`), A2A (`/.well-known/agent.json`, `POST /a2a`), `/llms.txt`.
- **Connectors & Operations**: Read-only SQL guard, pure-Go PostgreSQL v3 & MySQL HandshakeV10 wire drivers, SQLite/Oracle adapters, Git/SVN connectors, block-compressed `documents_bodies-*.pack` + `documents_meta.json.gz`, slim `scan_state.json`, parallel multi-core directory scanning & indexing, durable `sources.json`/`index_jobs.json`/`source_cursors.json`, incremental mtime+size no-op scan, Blue-Green generations/rollback/recovery, offline LLM classifier (`DOK3_CLASSIFIER_ENDPOINT`, loopback/RFC1918 only), default manual & `DOK3_DESIGN_DIR` seed mode.
- **dok3search-rs REST contract**: `POST /api/v1/sources` indexes the new source before it answers and `DELETE /api/v1/sources/{id}` drops its documents at once; `local_dir` sources accept `extra_extensions` (for example `["xml"]`) to also scan plain-text formats outside the default scan set (`json`, `yaml`, `yml`, `toml`, `xml`, `csv`; `txt` and `log` are scanned by default); `POST /api/v1/index/jobs` honors `source_id` and carries every other document over; `POST /api/v1/files` matches exact `paths` (also accepting `./`, a leading `/` and backslashes), `svcids` (derived from the file name like rs `svcid_of`) and file `names`, filters `source`/`source_id` on the source ID, returns `source`/`name`/`svcid`, returns bodies only with `include_body` (alias `body`), and counts a key as matched only through a returned file (`limit`, explicit `0` returns none).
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

## Web UI (`frontend/`)

The server serves `frontend/dist` when it exists in the working directory, or the path in `DOK3_STATIC_DIR`. Building the UI needs Node.js 22+ and the pnpm packages pinned in `frontend/pnpm-lock.yaml` (in an air-gapped network, point pnpm at an internal registry mirror). The Go server itself still has zero external dependencies.

```sh
pnpm --dir frontend install --frozen-lockfile
pnpm --dir frontend run build   # type check + vite build → frontend/dist
pnpm --dir frontend test
```

## Memory Tuning

A re-index keeps only document metadata in memory. Parsed text waits in a compressed temporary file under `DOK3_DATA_DIR`, and postings are written to disk as sorted runs and merged, so plan for free disk space of about twice the data directory while a job runs.

Indexing 27,961 Markdown files (206 MB) with 4 cores on macOS arm64 peaked at 0.69 GB of resident memory, including the memory-mapped index file (0.25 GB). Version 0.4.0 peaked at 2.94 GB on the same job. On memory-constrained hosts, set the standard Go runtime limits; indexing takes longer:

```bat
:: Windows cmd.exe
set GOMEMLIMIT=500MiB
set GOMAXPROCS=2
```

`GOMEMLIMIT` is a soft limit: it never fails allocations, it only makes the garbage collector run more often as the heap approaches it.

## OCR (On-Prem Vision Model)

Scanned PDF pages carry no text layer, so they are not searchable on their own. Set `DOK3_OCR_ENDPOINT` to an on-prem vision model behind an OpenAI-compatible chat completions API (vLLM, llama.cpp server, Ollama, LM Studio) and dok3search sends each image-only page to it:

```bat
:: vLLM example: vllm serve Qwen/Qwen2.5-VL-7B-Instruct --served-model-name qwen2.5-vl-7b-instruct
set DOK3_OCR_ENDPOINT=http://10.0.0.7:8000
set DOK3_OCR_MODEL=qwen2.5-vl-7b-instruct
```

| Variable | Default | Meaning |
| --- | --- | --- |
| `DOK3_OCR_ENDPOINT` | off | `http://` URL on loopback or RFC1918 only (same air-gap guard as the classifier); an empty path means `/v1/chat/completions` |
| `DOK3_OCR_MODEL` | `qwen2.5-vl-7b-instruct` | Model name sent in each request |
| `DOK3_OCR_API_KEY` | none | Sent as `Authorization: Bearer` (vLLM `--api-key`) |
| `DOK3_OCR_PROMPT` | verbatim transcription prompt | Instruction sent with each image |
| `DOK3_OCR_CONCURRENCY` | `2` | Simultaneous requests to the model server |
| `DOK3_OCR_TIMEOUT_SECS` | `120` | Timeout per page |
| `DOK3_OCR_MAX_PAGES` | `50` | Image-only pages recognized per PDF |

- Only pages without extractable text are sent; digital pages are parsed as before. With OCR on, `.png`, `.jpg` and `.jpeg` files are indexed too.
- The page image goes to the model as it is stored in the PDF: JPEG (`DCTDecode`) streams unchanged, Flate-compressed gray/RGB/CMYK/1-bit images as PNG. Pages stored as `CCITTFaxDecode`, `JBIG2Decode` or `JPXDecode` images are skipped with a parse warning.
- Recognized text is cached under `DOK3_DATA_DIR/ocr-cache`, keyed by image content, model and prompt, so a full rebuild never repeats a request. Turning OCR on re-parses PDFs that were indexed without it on the next sync.
- With `nk` (narak-go) installed, `nk` still converts the PDF and the text recognized on its image-only pages is appended as `Page N (OCR)` sections.
- A page whose request fails is indexed without its text, and a file with no other text is skipped. Neither is retried until the file changes or a full rebuild runs.

## Supported Platforms

Every CI run verifies `buildcheck` and the REST conformance suite (`go run ./scripts/go/conformance`) across:

| Platform | Target | CI Jobs |
| --- | --- | --- |
| Ubuntu (Linux) | `linux/amd64` | `buildcheck`, `conformance`, `manual`, `frontend`, `docs`, `image` (container build) |
| Rocky Linux 9.8 (container) | `linux/amd64` | `rocky` (both checks) |
| Windows | `windows/amd64` | `buildcheck`, `conformance` |
| macOS | `darwin/arm64` | `buildcheck`, `conformance` |

`go run ./scripts/go/buildcheck` also cross-compiles `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, and `windows/amd64` with `CGO_ENABLED=0`.

## Documentation

- [BENCHMARK.md](BENCHMARK.md) — Measured Rust (Tantivy) vs. Pure-Go comparison (synthetic quality/ACL/load + real corpus)
- [deploy/windows/README.md](deploy/windows/README.md) — Pure `cmd.exe` air-gap build, run, redeploy, and smoke test guide
- [AGENTS.md](AGENTS.md) — Architecture, layer boundaries, and zero-dependency rules
