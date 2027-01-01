# Benchmark: Pure-Go (`dok3search-go` M11) vs. Bleve v2 vs. Rust (Tantivy)

Measured on a single local workstation comparing:
- **`dok3search-go` (M11, `DOK3IDX3`)**: 100% pure Go, `CGO_ENABLED=0`, **0 external dependencies**, Zap/Scorch-style `mmap` flat segment, sorted binary-search term dictionary, zero-alloc delta-varint posting scanner, direct-mmap sections, 16-doc flate-compressed lazy body blocks (`documents_bodies.pack` + `documents_meta.json.gz`), `int8` quantized 128-dim embeddings, quoted phrase & Levenshtein fuzzy search.
- **`blevesearch/bleve/v2` (`v2.6.4`)**: Pure-Go (`CGO_ENABLED=0`, 52 external Go modules) Scorch v2 + `mmap` baseline (default `standard` analyzer, minimal JSON response without snippets/facets/originals/embeddings).
- **[`dok3search-rs`](https://github.com/LeeYudok/dok3search-rs) (Rust)**: Rust + Tantivy + bundled SQLite + Tree-sitter.

## Environment

- **OS / Arch**: Darwin 27.2.0 `arm64`
- **Go**: `go1.27.4 darwin/arm64` (`CGO_ENABLED=0`, `go.mod` `require`: 0)
- **Rust**: `rustc 1.100.0`, `cargo 1.100.0` (`--release`)
- **Reproduce**:
  ```sh
  go run ./scripts/go/benchcompare -rust-repo ../dok3search-rs
  ```

---

## 1. M10 → M11 Engine Overhaul Delta (`dok3search-go`, 2,045 Real Docs)

Porting Bleve/Scorch's architectural strengths directly into pure Go (still **0 external dependencies**):

| Metric | M10 (Before) | M11 (`DOK3IDX3`, After) | Improvement |
| --- | ---: | ---: | ---: |
| Cold full indexing (2,045 docs) | 11.18 s (`182.9 docs/s`) | **7.00 s** (`292.1 docs/s`) | **1.60x faster** |
| Disk footprint (`DOK3_DATA_DIR`) | 143.22 MB | **47.06 MB** | **3.04x smaller** |
| Warm restart (`DOK3_FAST_STARTUP=true`) | 0.71 s | **0.20 s** (`mmap`) | **3.55x faster** |
| Steady RSS after cold index | 396.48 MB | **359.23 MB** | **-37.25 MB** |
| HTTP search QPS (`c=1`, full DTO) | 886.37 (`p50 0.78 ms`) | **943.21** (`p50 0.77 ms`) | **+6.4% faster** |
| Query capabilities | BM25 + chosung + n-gram + hybrid | **+ Quoted phrase (`"..."`) & Levenshtein fuzzy** | Bleve/Tantivy parity |

---

## 2. Three-Way Real Corpus Comparison (2,045 Documents)

All servers indexed the exact same combined corpus (`frontend/src/samples/` + `docs/manual/`, **2,045 documents** including Rust/Go guides, rustdoc Markdown, TypeScript/Java/JSP/Python code, design docs, and operations manual).

### Build, Footprint, Indexing & Warm Restart

| Metric | `dok3search-go` (M11, 0-dep) | `blevesearch/bleve/v2` (`v2.6.4`)* | `dok3search-rs` (Rust Tantivy) |
| --- | ---: | ---: | ---: |
| External dependencies | **0** (`CGO_ENABLED=0`) | 52 Go modules (`CGO_ENABLED=0`) | Cargo + C bundles |
| Clean cold release build | **3.03 s** (`go build -a`) | 3.79 s (`go build -a`) | 34.81 s (`cargo build --release`) |
| Incremental rebuild | **0.20 s** | **0.20 s** | 0.26 s – 0.95 s |
| Binary size | **12.05 MB** | 22.77 MB | 23.15 MB |
| Indexed documents | 2,045 | 2,045 | 2,045 |
| Cold full indexing time | 7.00 s (`292.1 docs/s`) | **1.89 s** (`1,082.0 docs/s`)* | 52.57 s (`38.9 docs/s`) |
| Disk footprint (`DOK3_DATA_DIR`) | **47.06 MB** *(incl. originals + embeddings)* | 48.04 MB* *(index only)* | 93.93 MB |
| Steady RSS memory | 359.23 MB | **228.16 MB*** | 402.86 MB |
| Warm restart (`DOK3_FAST_STARTUP=true`) | **0.20 s** (`mmap`) | 0.28 s (`mmap`) | 0.25 s (`mmap`) |

### Live HTTP Search Latency & Throughput (`POST /api/v1/search`, 0 Errors)

10 mixed queries (`ownership`, `E0382`, `goroutine`, `폐쇄망`, `세대 전환`, `Tantivy`, `SQLite`, `kordoc`, `Vec`, `VerifyToken`), 30 warmup requests + 200 requests per worker.

| Concurrency | Requests | Go M11 QPS | Rust QPS | Go M11 p50 (ms) | Rust p50 (ms) | Go M11 p95 (ms) | Rust p95 (ms) | Go M11 p99 (ms) | Rust p99 (ms) |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 200 | **943.21** | 484.17 | **0.77** | 1.21 | **2.80** | 6.41 | **3.32** | 6.59 |
| 4 | 800 | **3,268.93** | 1,582.17 | **0.83** | 1.46 | **3.39** | 7.56 | **3.79** | 8.10 |
| 16 | 3,200 | **6,551.84** | 4,254.47 | **1.69** | 2.28 | **6.51** | 9.11 | **8.37** | 12.93 |

*\*Note on Bleve v2 baseline*: The standalone Bleve v2 harness used Bleve's default `standard` analyzer and returned minimal JSON (without Korean morphological/compound analysis, code identifier splitting, char n-grams, snippets, category/tag facets, `matched_section_id`, content-addressed originals, or embeddings). Under that minimal pipeline, Bleve v2 reached `4,513 / 11,192 / 10,990 QPS` (`p50 0.19 / 0.36 / 1.27 ms`), while scoring only `Recall@5 = 0.2857` on the code+Korean synthetic suite below.

---

## 3. Synthetic Quality, ACL & In-Process Load Parity

Mirrors `dok3search`'s `backend/rust/crates/dok3-benchmark/comparison/tantivy.rs` (1,000 background docs + 7 default cases / 10 Korean cases, each paired with an `internal:ops` document; 4 workers × 500 iterations after 50 warmups per case).

| Engine / Suite | Docs | Index Build (ms) | Recall@5 | MRR@5 | ACL Violations | ACL Metadata Violations | Authorized Internal |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `dok3search-go` `default` (7 cases) | 1,014 | **19.00** | **1.0000** | **1.0000** | **0** | **0** | **7/7** |
| `dok3search-go` `korean` (10 cases) | 1,020 | **12.52** | **1.0000** | **1.0000** | **0** | **0** | **10/10** |
| `bleve/v2` `default` (`MemOnly`, std analyzer) | 1,014 | 51.24 | 0.2857 | 0.2857 | 0 | — | — |

### Per-Case In-Process Latency (`default` suite, 4 goroutines × 500 iters = 2,000 reqs/case, 0 errors)

| Case | Query | Go M11 p50 (ms) | Go M11 p95 (ms) | Go M11 p99 (ms) | Go M11 QPS | Bleve v2 QPS |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| `camel` | `write x` | **0.0030** | 0.0075 | 0.0559 | **759,193** | 313,715 |
| `pascal` | `load x` | **0.0030** | 0.0068 | 0.0463 | **755,299** | 383,206 |
| `snake` | `read y` | **0.0028** | 0.0059 | 0.0460 | **770,021** | 398,003 |
| `namespace` | `cache::lookup` | **0.0030** | 0.0063 | 0.0407 | **774,431** | 147,767 |
| `code` | `ORA-00904` | **0.0033** | 0.0071 | 0.0745 | **708,383** | 122,977 |
| `korean` | `전환절차` | **0.0042** | 0.0096 | 0.0813 | **570,369** | 357,864 |
| `acl` | `rotate token` | **0.0027** | 0.0057 | 0.0451 | **890,323** | 350,941 |

---

## 4. Full Feature-Parity Matrix (`dok3search-go` M1–M11)

| Subsystem | Ported Capabilities (100% Pure Go, 0 External Dependencies) |
| --- | --- |
| **Core Search & Index (`DOK3IDX3`)** | Lock-free `atomic.Pointer[Snapshot]` over Zap/Scorch-style `mmap` flat segments, sorted binary-search term dictionary (0 Go posting maps in heap), zero-alloc delta-varint posting scanner, direct-mmap sections, 16-doc flate-compressed lazy body blocks, `int8` quantized 128-dim embeddings (`hybrid`/`semantic`), typed generation-stamped scratch pool, quoted phrase (`"..."`), Levenshtein fuzzy term search, Blue-Green generations/rollback/recovery, ACL-first filtering, `matched_section_id`, exact path lookup (`/api/v1/files`) |
| **Korean & Code Analyzer** | Identifier splitting (`camel`/`Pascal`/`snake`/`::`), Korean lexicon/compound/particle DP, `DKKODIC\0` v1 (`--compile-kodic`, Viterbi), `DOK3_USER_DICT_PATH` CSV merging, chosung, char n-grams, synonyms |
| **Document & Code Parsers** | Markdown, PlainText, HTML, DOCX, PDF (`FlateDecode`, `Tj`/`TJ`, literal/hex/UTF-16BE, `ToUnicode` CMap, per-page sections), HWPX (`archive/zip` + `encoding/xml`), Code symbols (Rust/Go/Java/JSP/JS/TS/TSX/Python/SQL) |
| **Agent Protocols** | MCP 7 SSOT tools (`--mcp-stdio` & `POST/GET /mcp`, `DOK3_MCP_AUTH_TOKENS` Bearer auth, protocol `2026-07-28`), ACP (`--acp-stdio` & `POST /acp`), A2A (`/.well-known/agent.json`, `POST /a2a`), `GET /llms.txt` |
| **Connectors** | Read-only SQL guard, 5-dialect relational adapters (pure-Go PostgreSQL v3 & MySQL HandshakeV10 wire drivers, SQLite CLI, MariaDB, Oracle, cursors & tombstones), Git & SVN connectors |
| **Operations & Storage** | Block-compressed `documents_bodies.pack` + `documents_meta.json.gz`, slim `scan_state.json`, parallel multi-core directory scan & indexing, durable `sources.json`/`index_jobs.json`/`source_cursors.json`, offline LLM classifier (`DOK3_CLASSIFIER_ENDPOINT`, loopback/RFC1918 SSRF guard), default manual & `DOK3_DESIGN_DIR` seed mode, `public`/`trusted_header`/`bearer` auth, loopback admin guards |
| **Air-Gap Windows** | Pure `cmd.exe` build/run/redeploy/smoke scripts (`deploy/windows/*.cmd`) and native Windows SCM service (`--windows-service` via `advapi32.dll`, no NSSM required) |

---

## 5. M12 Indexing Memory & GC Overhaul

Cold full indexing (`SyncAll` full → `documents_bodies.pack` + `DOK3IDX3` generation) on a second, larger corpus, `main` (M11) vs. M12, alternating runs (3 each, median shown).

- **Environment**: Linux `amd64`, 4 vCPU container, `go1.24.7`, `CGO_ENABLED=0`
- **Corpus**: Go 1.24.7 standard library `src/` (first 6,000 `.go`/`.md`/`.html` files, `testdata/` excluded) + 1,500 generated Korean Markdown operations documents → **6,666 indexed documents, 122 MB**
- **Reproduce**:
  ```sh
  DOK3_PROFILE_CORPUS=/path/to/corpus go test ./cmd/dok3search -run TestIndexProfileCorpus -v -count=1
  # search: point DOK3_BENCH_INDEX_DIR at the generation dir (DOK3_PROFILE_DATA_DIR keeps it)
  DOK3_BENCH_INDEX_DIR=/path/to/generations/gen-... go test ./internal/index -run '^$' -bench SearchCorpus
  ```

| Metric (cold full index, 6,666 docs) | M11 (`main`) | M12 | Change |
| --- | ---: | ---: | ---: |
| Wall time | 8.14 s (`819 docs/s`) | **4.38 s** (`1,524 docs/s`) | **1.86x faster** |
| Total allocated during the build | 12,222 MB | **1,567 MB** | **7.8x less** |
| Heap allocations (mallocs) | 80.4 M | **7.25 M** | **11x fewer** |
| GC cycles | 45 | **17** | -62% |
| Peak RSS | 1,147–1,174 MB | **799–872 MB** | -27% |
| Live heap after indexing (server kept running) | 194.6 MB | **33–36 MB** | **5.5x smaller** |
| Resident memory after indexing | 304 MB | **85–91 MB** | **3.4x smaller** |
| Peak RSS with `GOMEMLIMIT=500MiB` | — | **558 MB** | opt-in |

The generated `DOK3IDX3` segment, `documents_bodies.pack` and `documents_meta.json.gz` are byte-identical to M11 output (apart from the timestamped generation ID and its CRC), and search responses for 60 keyword/hybrid/semantic/ident queries are identical (apart from the order of hits with exactly equal scores, which already varied between two runs of M11).

| `Snapshot.Search` on the same generation | M11 (`main`) | M12 |
| --- | ---: | ---: |
| Quoted phrase `"read deadline"` | 175 ms, 138 MB/op | **88 ms, 44 MB/op** |
| Korean `세대 전환` | 8.1 ms, 3.19 MB/op, 18,280 allocs | **6.3 ms, 1.81 MB/op, 7,802 allocs** |
| `goroutine`, `ServeHTTP`, `http request header`, hybrid `parse json` | 0.5–1.7 ms | unchanged (within ±20% run-to-run noise) |

What changed:

- **Analyzer streaming** (`ForEachTerm`, `ForEachCharNgram`): the indexer no longer builds a `[]string` per field, and body character n-grams stop at the 4,096 that are indexed instead of being generated for the whole body and truncated. Hangul compound segmentation slices 3-byte syllables instead of converting to `[]rune`. All public analyzer functions return byte-identical results (reference-checked against the previous implementation in `stream_equiv_test.go`).
- **Indexer accumulators**: per-worker interned term IDs, a dense per-document frequency counter in place of a fresh map per document and field, and chunked flat `(term, doc, freq)` postings in place of two growing slices per term.
- **Load-balanced analysis**: workers take 16-document chunks dynamically, and the per-field merge combines worker runs by docID. Equal fixed ranges had left cores idle behind a heavy range.
- **Reused flate writers/readers** (a bounded free list, since `sync.Pool` needs `any`), and a body block is decoded to the one requested entry instead of all 16.
- **Segment assembly** writes the encoded parts straight into the final buffer, and the active generation then serves from the `mmap` of its saved file instead of a heap copy. Retired generations are now unmapped once their last in-flight search finishes (reference-counted). Before, they were never unmapped.
- **Windows `mmap`** (`CreateFileMapping`/`MapViewOfFile` via `syscall`, still no cgo): Windows used to read every generation into the Go heap. Because Windows cannot delete a mapped file, generation directories the state no longer references are now removed on each rebuild and at startup, which also covers a deletion skipped while a search still held the old view.
- **Detached short fields**: parsers sliced title, summary and symbols out of the full text, so the catalog kept every document's full text alive after the bodies were moved to disk.
- **Originals streamed during the scan**: each file's bytes are written to the content-addressed store as soon as it is parsed, not held for the whole corpus.
- **Phrase filtering in docID order**: each compressed body block is inflated at most once per query.
