# dok3search-go

Pure Go, zero-dependency (`CGO_ENABLED=0`, empty `go.mod` `require`) air-gapped document and code search backend compatible with [`dok3search`](https://github.com/LeeYudok/dok3search) REST API and SPA frontend.

## Why Pure Go + Zero Dependencies?

In air-gapped Windows environments where operators must modify code and rebuild locally using `cmd.exe`:
- **No MSVC Build Tools or Windows SDK** required (`CGO_ENABLED=0`)
- **No vendor directory or offline package cache** required (`go.mod` has 0 external dependencies)
- **Single Go installer** is enough to edit, test, and rebuild `dok3search.exe`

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
