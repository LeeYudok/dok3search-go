# Windows Air-Gap Deployment (`cmd.exe` Only — No PowerShell, No MSVC)

`dok3search-go` is a pure Go, zero-dependency (`CGO_ENABLED=0`) backend with **native Windows SCM (`--windows-service`)** support via `advapi32.dll`.
Inside an air-gapped Windows environment, you only need **Go 1.24+ (Windows `.msi` or `.zip`)** to edit code, run tests, rebuild `dok3search.exe`, and operate the service using plain `cmd.exe`.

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

## 3. Native Windows Service Registration (`sc.exe` + `--windows-service`)

Run in an Administrator `cmd.exe`:

```bat
set DOK3_BIN=C:\dok3search\bin\dok3search.exe
set DOK3_SOURCE_DIR=C:\dok3search\knowledge
set DOK3_DATA_DIR=C:\dok3search\data
set DOK3_STATIC_DIR=C:\dok3search\frontend\dist
deploy\windows\install-service.cmd
```

- Registers `sc create dok3search binPath= "\"C:\dok3search\bin\dok3search.exe\" --windows-service" start= auto`.
- Stores service-scoped environment variables in `HKLM\SYSTEM\CurrentControlSet\Services\dok3search\Environment` (`REG_MULTI_SZ`) so `net start` picks them up immediately without rebooting.
- Writes service stdout/stderr logs to `%DOK3_DATA_DIR%\logs\dok3search-service.log`.
- Registers `sc failure` 5s/15s/30s automatic restart recovery.
- Optional: set `NSSM_PATH=C:\tools\nssm.exe` to wrap with NSSM instead.

## 4. Rebuild & Redeploy After Code Edits

```bat
deploy\windows\redeploy.cmd
```

Stops the running service (`net stop`), rebuilds `dok3search.exe`, copies it over the target binary, restarts (`net start`), and runs `deploy\windows\smoke.cmd`.

## 5. Smoke Verification (`curl.exe`)

```bat
deploy\windows\smoke.cmd http://127.0.0.1:8080
```

## 6. Uninstall (Preserves `DOK3_DATA_DIR`)

```bat
deploy\windows\uninstall-service.cmd
```
