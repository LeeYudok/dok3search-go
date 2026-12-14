@echo off
setlocal

if "%DOK3_SERVICE_NAME%"=="" set DOK3_SERVICE_NAME=dok3search
if "%DOK3_BIN%"=="" set DOK3_BIN=C:\dok3search\bin\dok3search.exe
if "%DOK3_BIND%"=="" set DOK3_BIND=127.0.0.1
if "%DOK3_PORT%"=="" set DOK3_PORT=8080
if "%DOK3_ANALYZER_PROFILE%"=="" set DOK3_ANALYZER_PROFILE=builtin

if "%DOK3_SOURCE_DIR%"=="" (
    echo [error] DOK3_SOURCE_DIR must be set.
    exit /b 1
)
if "%DOK3_DATA_DIR%"=="" (
    echo [error] DOK3_DATA_DIR must be set.
    exit /b 1
)
if not exist "%DOK3_BIN%" (
    echo [error] DOK3_BIN not found: %DOK3_BIN%
    exit /b 1
)
if not exist "%DOK3_DATA_DIR%\logs" mkdir "%DOK3_DATA_DIR%\logs"

if not "%NSSM_PATH%"=="" if exist "%NSSM_PATH%" (
    echo Installing Windows Service "%DOK3_SERVICE_NAME%" via NSSM...
    "%NSSM_PATH%" install "%DOK3_SERVICE_NAME%" "%DOK3_BIN%"
    if errorlevel 1 exit /b 1
    "%NSSM_PATH%" set "%DOK3_SERVICE_NAME%" AppStdout "%DOK3_DATA_DIR%\logs\dok3search-stdout.log"
    "%NSSM_PATH%" set "%DOK3_SERVICE_NAME%" AppStderr "%DOK3_DATA_DIR%\logs\dok3search-stderr.log"
    "%NSSM_PATH%" set "%DOK3_SERVICE_NAME%" Start SERVICE_AUTO_START
    reg add "HKLM\SYSTEM\CurrentControlSet\Services\%DOK3_SERVICE_NAME%" /v Environment /t REG_MULTI_SZ /d "DOK3_BIND=%DOK3_BIND%\0DOK3_PORT=%DOK3_PORT%\0DOK3_SOURCE_DIR=%DOK3_SOURCE_DIR%\0DOK3_DATA_DIR=%DOK3_DATA_DIR%\0DOK3_STATIC_DIR=%DOK3_STATIC_DIR%\0DOK3_ANALYZER_PROFILE=%DOK3_ANALYZER_PROFILE%\0DOK3_DICT_PATH=%DOK3_DICT_PATH%" /f
    sc failure "%DOK3_SERVICE_NAME%" reset= 86400 actions= restart/5000/restart/15000/restart/30000
    net start "%DOK3_SERVICE_NAME%"
    exit /b %errorlevel%
)

echo NSSM_PATH not set. Registering built-in Windows ONSTART scheduled task "%DOK3_SERVICE_NAME%"...
set LAUNCHER=%DOK3_DATA_DIR%\launch-dok3search.cmd
(
    echo @echo off
    echo set DOK3_BIND=%DOK3_BIND%
    echo set DOK3_PORT=%DOK3_PORT%
    echo set DOK3_SOURCE_DIR=%DOK3_SOURCE_DIR%
    echo set DOK3_DATA_DIR=%DOK3_DATA_DIR%
    echo set DOK3_STATIC_DIR=%DOK3_STATIC_DIR%
    echo set DOK3_ANALYZER_PROFILE=%DOK3_ANALYZER_PROFILE%
    echo set DOK3_DICT_PATH=%DOK3_DICT_PATH%
    echo "%DOK3_BIN%" ^>^> "%DOK3_DATA_DIR%\logs\dok3search.log" 2^>^&1
) > "%LAUNCHER%"

schtasks /Create /TN "%DOK3_SERVICE_NAME%" /TR "\"%LAUNCHER%\"" /SC ONSTART /RU SYSTEM /RL HIGHEST /F
if errorlevel 1 exit /b 1
schtasks /Run /TN "%DOK3_SERVICE_NAME%"
endlocal
