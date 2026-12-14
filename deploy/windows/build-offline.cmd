@echo off
setlocal enabledelayedexpansion

set CGO_ENABLED=0
set GOPROXY=off
set GOSUMDB=off
set GOTOOLCHAIN=local

if not exist bin mkdir bin

echo [1/3] Running go vet...
go vet ./...
if errorlevel 1 exit /b 1

echo [2/3] Running go test...
go test ./...
if errorlevel 1 exit /b 1

echo [3/3] Building bin\dok3search.exe (pure Go, zero dependencies)...
go build -o bin\dok3search.exe ./cmd/dok3search
if errorlevel 1 exit /b 1

echo Built bin\dok3search.exe successfully.
certutil -hashfile bin\dok3search.exe SHA256
endlocal
