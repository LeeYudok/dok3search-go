# dok3search-go

Pure Go, zero-dependency (`CGO_ENABLED=0`, empty `go.mod` `require`) air-gapped document and code search backend compatible with [`dok3search-rs`](https://github.com/LeeYudok/dok3search-rs) REST API and SPA frontend.

## Why Pure Go + Zero Dependencies?

In air-gapped Windows environments where operators must modify code and rebuild locally using `cmd.exe`:
- **No MSVC Build Tools or Windows SDK** required (`CGO_ENABLED=0`)
- **No vendor directory or offline package cache** required (`go.mod` has 0 external dependencies)
- **Single Go installer** is enough to edit, test, and rebuild `dok3search.exe`

## Feature Parity

- **Search & Analysis**: Lock-free `atomic.Pointer[Snapshot]` over Zap/Scorch-style `DOK3IDX3` flat `mmap` segments (sorted binary-search term dictionary, zero-alloc delta-varint posting scanner, direct-mmap sections, 16-doc flate-compressed lazy body blocks, `int8` quantized 128-dim FNV-1a hash embeddings), Korean lexicon/compound/particle DP + `DKKODIC\0` v1 (`--compile-kodic`) + `DOK3_USER_DICT_PATH`, chosung, char n-grams, synonyms, quoted phrase search (`"..."`), Levenshtein fuzzy term matching, ACL-first filtering, `matched_section_id`.
- **Parsers (Pure Go, Zero External Deps)**: Markdown, PlainText, HTML, DOCX, PDF (`FlateDecode`, `Tj`/`TJ`, UTF-16BE, `ToUnicode` CMap), HWPX (`archive/zip` + `encoding/xml`), Code symbols (Rust, Go, Java, JSP, JS/TS/TSX, Python, SQL), and optional [OCR](#ocr-on-prem-vision-model) of scanned PDF pages and PNG/JPEG files through an on-prem vision model.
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

## Memory Tuning

The server uses the Go runtime defaults (`GOGC=100`), which favor indexing speed. A full re-index briefly holds the whole document corpus in memory, so peak RSS during a rebuild is about twice its live data. On memory-constrained hosts, set the standard Go runtime limit instead of changing code:

```bat
:: Windows cmd.exe: keep the heap near 500 MiB while indexing (GC works harder only near the limit)
set GOMEMLIMIT=500MiB
```

`GOMEMLIMIT` is a soft limit: it never fails allocations, it only makes the garbage collector run more often as the heap approaches it. On the reference corpus in [BENCHMARK.md](BENCHMARK.md#5-m12-indexing-memory--gc-overhaul), `GOMEMLIMIT=500MiB` cut the cold-index peak RSS from 870 MB to 560 MB for a 5–20% longer build. `GOGC=25` gives a similar result by making every collection more aggressive.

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
- A page whose request fails is indexed without its text and listed in the document's parse warnings.

## Documentation

- [BENCHMARK.md](BENCHMARK.md) — Measured Rust (Tantivy) vs. Pure-Go comparison (synthetic quality/ACL/load + real corpus)
- [deploy/windows/README.md](deploy/windows/README.md) — Pure `cmd.exe` air-gap build, run, redeploy, and smoke test guide
- [AGENTS.md](AGENTS.md) — Architecture, layer boundaries, and zero-dependency rules
