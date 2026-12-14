# Windows Air-Gap Deployment (`cmd.exe` Only — No PowerShell, No MSVC)

`dok3search-go` is a pure Go, zero-dependency (`CGO_ENABLED=0`) backend.
Inside an air-gapped Windows environment, you only need **Go 1.24+ (Windows `.msi` or `.zip`)** to edit code, run tests, rebuild `dok3search.exe`, and operate the server using plain `cmd.exe`.

## 1. Air-Gap Build & Test (`cmd.exe`)

```bat
deploy\windows\build-offline.cmd
```

Produces `bin\dok3search.exe` with `CGO_ENABLED=0`, `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`.

## 2. Run in Console Mode

```bat
set DOK3_SOURCE_DIR=C:\dok3search\knowledge
set DOK3_DATA_DIR=C:\dok3search\data
set DOK3_STATIC_DIR=C:\dok3search\frontend\dist
deploy\windows\run-console.cmd
```

## 3. Background Service Registration (`nssm.exe` or `schtasks`)

Because `dok3search-go` is zero-dependency pure Go without a native SCM wrapper, run it as a background service using either:
- **Option A (`nssm.exe`)**:
  ```bat
  set NSSM_PATH=C:\tools\nssm.exe
  set DOK3_BIN=C:\dok3search\bin\dok3search.exe
  set DOK3_SOURCE_DIR=C:\dok3search\knowledge
  set DOK3_DATA_DIR=C:\dok3search\data
  set DOK3_STATIC_DIR=C:\dok3search\frontend\dist
  deploy\windows\install-service.cmd
  ```
- **Option B (Windows built-in `schtasks`, zero extra tools)**:
  If `NSSM_PATH` is not set, `install-service.cmd` registers a `SYSTEM` `ONSTART` scheduled task (`dok3search`) and starts it immediately.

## 4. Rebuild & Redeploy After Code Edits

```bat
deploy\windows\redeploy.cmd
```

Stops the running service/task cleanly (`net stop` / `schtasks /End`), rebuilds `dok3search.exe`, copies it over the target binary, restarts it, and runs `deploy\windows\smoke.cmd`.

## 5. Smoke Verification (`curl.exe`)

```bat
deploy\windows\smoke.cmd http://127.0.0.1:8080
```

## 6. Uninstall (Preserves `DOK3_DATA_DIR`)

```bat
deploy\windows\uninstall-service.cmd
```
