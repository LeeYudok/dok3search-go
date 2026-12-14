# Benchmark: Rust (Tantivy) vs. Pure-Go (Zero-Dependency)

Measured on a single local workstation comparing [`dok3search`](https://github.com/LeeYudok/dok3search) (Rust + Tantivy + bundled SQLite) against `dok3search-go` (pure Go, `CGO_ENABLED=0`, 0 external dependencies) after **full M1–M10 feature parity**.

## Environment

- **OS / Arch**: Darwin 27.2.0 `arm64`
- **Go**: `go1.27.4 darwin/arm64` (`CGO_ENABLED=0`, `go.mod` `require`: 0)
- **Rust**: `rustc 1.100.0`, `cargo 1.100.0` (`--release`)
- **Reproduce**:
  ```sh
  RUST_REPO=../dok3search sh bench/compare.sh
  ```

---

## 1. Air-Gap Build & Artifact Footprint

| Metric | Pure-Go (`dok3search-go`) | Rust (`dok3search`) | Delta |
| --- | ---: | ---: | ---: |
| Clean cold release build | **3.14 s** (`go build -a`) | 34.81 s (`cargo build --release`, clean) | **11.1x faster** |
| Incremental rebuild | **0.21 s** | 0.90 s | **4.3x faster** |
| External dependencies | **0** (`CGO_ENABLED=0`) | Cargo workspace + bundled C (`rusqlite`, `zstd`, `tree-sitter`) | No MSVC / vendor needed |
| Binary size (full M1–M10 parity) | **11.87 MB** | 23.15 MB | **1.95x smaller** |

---

## 2. Real Corpus End-to-End Benchmark (2,045 Documents)

Both servers indexed the exact same combined corpus (`frontend/src/samples/` + `docs/manual/`, **2,045 documents** including Rust/Go guides, rustdoc Markdown, TypeScript/Java/JSP/Python code, design docs, and operations manual) into fresh `DOK3_DATA_DIR` directories with `DOK3_FAST_STARTUP=false`.

### Indexing, Disk, Memory & Restart

| Metric | Pure-Go (`dok3search-go`) | Rust (`dok3search`) | Winner |
| --- | ---: | ---: | --- |
| Indexed documents | 2,045 | 2,045 | Parity |
| Cold full indexing time | **11.18 s** (182.9 docs/s) | 53.16 s (38.5 docs/s) | **Go (4.75x)** |
| Disk footprint (`DOK3_DATA_DIR`) | 143.22 MB (incl. 128-dim embeddings & durable state) | **93.93 MB** | **Rust (1.52x)** |
| Steady RSS memory | **396.48 MB** | 405.50 MB | ~Parity |
| Warm restart (`DOK3_FAST_STARTUP=true`) | 0.71 s | **0.30 s** | **Rust (2.37x)** |

### Live HTTP Search Latency & Throughput (`POST /api/v1/search`)

10 mixed queries (`ownership`, `E0382`, `goroutine`, `폐쇄망`, `세대 전환`, `Tantivy`, `SQLite`, `kordoc`, `Vec`, `VerifyToken`), 30 warmup requests + 200 requests per worker, **0 errors** across all runs.

| Concurrency | Requests | Go QPS | Rust QPS | Go p50 (ms) | Rust p50 (ms) | Go p95 (ms) | Rust p95 (ms) | Go p99 (ms) | Rust p99 (ms) |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 200 | **886.37** | 455.64 | **0.78** | 1.26 | **3.14** | 6.88 | **3.35** | 7.21 |
| 4 | 800 | **3,257.19** | 1,530.41 | **0.83** | 1.48 | **3.22** | 7.63 | **4.18** | 8.23 |
| 16 | 3,200 | **6,729.87** | 4,114.31 | **1.62** | 2.45 | **6.31** | 9.49 | **8.36** | 13.02 |

---

## 3. Synthetic Quality, ACL & In-Process Load Parity

Mirrors `dok3search`'s `backend/rust/crates/dok3-benchmark/comparison/tantivy.rs` (1,000 background docs + 7 default cases / 10 Korean cases, each paired with an `internal:ops` document; 4 workers × 500 iterations after 50 warmups per case).

| Suite | Docs | Index Build (ms) | Recall@5 | MRR@5 | ACL Violations | ACL Metadata Violations | Authorized Internal |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `default` (7 cases) | 1,014 | 21.58 | **1.0000** | **1.0000** | **0** | **0** | **7/7** |
| `korean` (10 cases) | 1,020 | 19.25 | **1.0000** | **1.0000** | **0** | **0** | **10/10** |

### Per-Case In-Process Latency (`default` suite, 4 goroutines × 500 iters = 2,000 reqs/case, 0 errors)

| Case | Query | Go p50 (ms) | Go p95 (ms) | Go p99 (ms) | Go QPS |
| --- | --- | ---: | ---: | ---: | ---: |
| `camel` | `write x` | 0.0016 | 0.0039 | 0.0299 | 1,091,802 |
| `pascal` | `load x` | 0.0017 | 0.0055 | 0.0395 | 1,051,133 |
| `snake` | `read y` | 0.0017 | 0.0046 | 0.0092 | 1,184,864 |
| `namespace` | `cache::lookup` | 0.0019 | 0.0041 | 0.0075 | 1,318,753 |
| `code` | `ORA-00904` | 0.0020 | 0.0052 | 0.0083 | 1,211,693 |
| `korean` | `전환절차` | 0.0028 | 0.0053 | 0.0188 | 956,938 |
| `acl` | `rotate token` | 0.0018 | 0.0040 | 0.0067 | 1,358,696 |

---

## 4. Full Feature-Parity Matrix (`dok3search-go` M1–M10)

| Subsystem | Ported Capabilities (100% Pure Go, 0 External Dependencies) |
| --- | --- |
| **Core Search & Index** | Lock-free `atomic.Pointer[Snapshot]` BM25 inverted index, delta-varint disk segments + CRC32, Blue-Green generations/rollback/recovery, ACL-first filtering, `matched_section_id`, exact path lookup (`/api/v1/files`), 128-dim FNV-1a hash embeddings (`hybrid`/`semantic` modes) |
| **Korean & Code Analyzer** | Identifier splitting (`camel`/`Pascal`/`snake`/`::`), Korean lexicon/compound/particle DP, `DKKODIC\0` v1 (`--compile-kodic`, Viterbi), `DOK3_USER_DICT_PATH` CSV merging, chosung, char n-grams, synonyms |
| **Document & Code Parsers** | Markdown, PlainText, HTML, DOCX, PDF (`FlateDecode`, `Tj`/`TJ`, literal/hex/UTF-16BE, `ToUnicode` CMap, per-page sections), HWPX (`archive/zip` + `encoding/xml`), Code symbols (Rust/Go/Java/JSP/JS/TS/TSX/Python/SQL) |
| **Agent Protocols** | MCP 7 SSOT tools (`--mcp-stdio` & `POST/GET /mcp`, `DOK3_MCP_AUTH_TOKENS` Bearer auth, protocol `2026-07-28`), ACP (`--acp-stdio` & `POST /acp`), A2A (`/.well-known/agent.json`, `POST /a2a`), `GET /llms.txt` |
| **Connectors** | Read-only SQL guard, 5-dialect relational adapters (pure-Go PostgreSQL v3 & MySQL HandshakeV10 wire drivers, SQLite CLI, MariaDB, Oracle, cursors & tombstones), Git & SVN connectors |
| **Operations & Security** | Durable `sources.json`/`index_jobs.json`/`source_cursors.json`/`scan_state.json`, incremental mtime+size directory scan (`rebuilt: false` no-op), offline LLM classifier (`DOK3_CLASSIFIER_ENDPOINT`, loopback/RFC1918 SSRF guard), default manual & `DOK3_DESIGN_DIR` seed mode, `public`/`trusted_header`/`bearer` auth, loopback admin guards |
| **Air-Gap Windows** | Pure `cmd.exe` build/run/redeploy/smoke scripts (`deploy/windows/*.cmd`) and native Windows SCM service (`--windows-service` via `advapi32.dll`, no NSSM required) |

---

## 5. Engineering Takeaways & Trade-offs

- **Where Pure-Go (`dok3search-go`) excels**:
  - **Air-gapped Windows operations**: Requires only a Go installer (`CGO_ENABLED=0`, 0 external dependencies) — no MSVC Build Tools, no Windows SDK, no vendored crates, 3.1s clean rebuilds via `cmd.exe`, and native Windows SCM service support.
  - **Small-to-medium corpora (thousands to tens of thousands of documents)**: Lock-free `atomic.Pointer[Snapshot]` reads deliver **1.6x–2.1x higher HTTP search QPS** and **4.75x faster cold indexing** than the Rust+Tantivy+SQLite+Tree-sitter pipeline on the 2,045-doc corpus while remaining **1.95x smaller** in binary size (`11.87 MB` vs `23.15 MB`).
- **Where Rust (`dok3search`) excels**:
  - **Warm startup & disk compactness**: Tantivy `mmap` opens existing disk segments faster (`0.30s` vs `0.71s`) and uses less disk (`93.93 MB` vs `143.22 MB` when Go stores 128-dim embeddings).
  - **Very large corpora (100k–1M+ docs)**: Tantivy's `mmap` + FST + Block-Max WAND keeps heap usage bounded without loading the full posting map into RAM.
  - **AST-level code parsing**: Uses native Tree-sitter grammars for deep AST symbol extraction.
