@echo off
setlocal

if "%DOK3_BIND%"=="" set DOK3_BIND=127.0.0.1
if "%DOK3_PORT%"=="" set DOK3_PORT=8080
if "%DOK3_BIN%"=="" set DOK3_BIN=bin\dok3search.exe

if not exist "%DOK3_BIN%" (
    echo [error] Binary not found: %DOK3_BIN%
    echo Run deploy\windows\build-offline.cmd first.
    exit /b 1
)

echo Starting %DOK3_BIN% on http://%DOK3_BIND%:%DOK3_PORT% ...
"%DOK3_BIN%"
endlocal
