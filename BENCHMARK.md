# Benchmark: Rust (Tantivy) vs. Pure-Go (Zero-Dependency)

Measured on a single local workstation comparing [`dok3search`](https://github.com/LeeYudok/dok3search) (Rust + Tantivy + bundled SQLite) against `dok3search-go` (pure Go, `CGO_ENABLED=0`, 0 external dependencies).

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
| Clean cold release build | **3.10 s** (`go build -a`) | 34.81 s (`cargo build --release`) | **11.2x faster** |
| Incremental rebuild | **0.21 s** | — | sub-second |
| External dependencies | **0** (`CGO_ENABLED=0`) | Cargo workspace + bundled C (`rusqlite`, `zstd`, `tree-sitter`) | No MSVC / vendor needed |
| Binary size | **10.71 MB** | 23.15 MB | **2.16x smaller** |

---

## 2. Real Corpus End-to-End Benchmark (2,045 Documents)

Both servers indexed the exact same combined corpus (`frontend/src/samples/` + `docs/manual/`, **2,045 documents** including Rust/Go guides, rustdoc Markdown, TypeScript/Java/JSP/Python code, design docs, and operations manual) into fresh `DOK3_DATA_DIR` directories with `DOK3_FAST_STARTUP=false`.

### Indexing, Disk, Memory & Restart

| Metric | Pure-Go (`dok3search-go`) | Rust (`dok3search`) | Winner |
| --- | ---: | ---: | --- |
| Indexed documents | 2,045 | 2,045 | Parity |
| Cold full indexing time | **11.89 s** (172.0 docs/s) | 54.36 s (37.6 docs/s) | **Go (4.57x)** |
| Disk footprint (`DOK3_DATA_DIR`) | 94.50 MB | **93.93 MB** | ~Parity |
| Steady RSS memory | **368.44 MB** | 379.81 MB | ~Parity |
| Warm restart (`DOK3_FAST_STARTUP=true`) | 0.46 s | **0.26 s** | **Rust (1.77x)** |

### Live HTTP Search Latency & Throughput (`POST /api/v1/search`)

10 mixed queries (`ownership`, `E0382`, `goroutine`, `폐쇄망`, `세대 전환`, `Tantivy`, `SQLite`, `kordoc`, `Vec`, `VerifyToken`), 30 warmup requests + 200 requests per worker, **0 errors** across all runs.

| Concurrency | Requests | Go QPS | Rust QPS | Go p50 (ms) | Rust p50 (ms) | Go p95 (ms) | Rust p95 (ms) | Go p99 (ms) | Rust p99 (ms) |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 200 | **919.32** | 469.79 | **0.76** | 1.24 | **2.99** | 6.54 | **3.13** | 7.17 |
| 4 | 800 | **3,296.50** | 1,588.15 | **0.83** | 1.46 | **3.20** | 7.57 | **4.20** | 8.28 |
| 16 | 3,200 | **6,571.58** | 4,237.59 | **1.58** | 2.34 | **6.77** | 9.32 | **9.47** | 13.02 |

---

## 3. Synthetic Quality, ACL & In-Process Load Parity

Mirrors `dok3search`'s `backend/rust/crates/dok3-benchmark/comparison/tantivy.rs` (1,000 background docs + 7 default cases / 10 Korean cases, each paired with an `internal:ops` document; 4 workers × 500 iterations after 50 warmups per case).

| Suite | Docs | Index Build (ms) | Recall@5 | MRR@5 | ACL Violations | ACL Metadata Violations | Authorized Internal |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `default` (7 cases) | 1,014 | 21.30 | **1.0000** | **1.0000** | **0** | **0** | **7/7** |
| `korean` (10 cases) | 1,020 | 15.75 | **1.0000** | **1.0000** | **0** | **0** | **10/10** |

### Per-Case In-Process Latency (`default` suite, 4 goroutines × 500 iters = 2,000 reqs/case, 0 errors)

| Case | Query | Go p50 (ms) | Go p95 (ms) | Go p99 (ms) | Go QPS |
| --- | --- | ---: | ---: | ---: | ---: |
| `camel` | `write x` | 0.0022 | 0.0046 | 0.0294 | 899,635 |
| `pascal` | `load x` | 0.0022 | 0.0047 | 0.0342 | 1,019,043 |
| `snake` | `read y` | 0.0022 | 0.0048 | 0.0280 | 1,014,713 |
| `namespace` | `cache::lookup` | 0.0023 | 0.0049 | 0.0083 | 1,081,593 |
| `code` | `ORA-00904` | 0.0025 | 0.0061 | 0.0321 | 895,556 |
| `korean` | `전환절차` | 0.0033 | 0.0080 | 0.0555 | 560,748 |
| `acl` | `rotate token` | 0.0022 | 0.0044 | 0.0209 | 1,093,494 |

---

## 4. Engineering Takeaways & Trade-offs

- **Where Pure-Go (`dok3search-go`) excels**:
  - **Air-gapped Windows operations**: Requires only a Go installer (`CGO_ENABLED=0`, 0 external dependencies) — no MSVC Build Tools, no Windows SDK, no vendored crates, and 3.1s clean rebuilds via `cmd.exe`.
  - **Small-to-medium corpora (thousands to tens of thousands of documents)**: Lock-free `atomic.Pointer[Snapshot]` reads deliver 1.5x–2.1x higher HTTP search QPS and 4.6x faster cold indexing than the Rust+Tantivy+SQLite+Tree-sitter pipeline on the 2,045-doc corpus.
- **Where Rust (`dok3search`) excels**:
  - **Warm startup**: Tantivy `mmap` opens existing disk segments faster (`0.26s` vs `0.46s`).
  - **Very large corpora (100k–1M+ docs)**: Tantivy's `mmap` + FST + Block-Max WAND keeps heap usage bounded without loading the full posting map into RAM.
  - **Extended format & connector breadth**: Includes Tree-sitter AST parsing, PDF (`lopdf`), and SQLite/PostgreSQL/MySQL/Oracle connectors out of the box.
