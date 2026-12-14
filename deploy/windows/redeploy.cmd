@echo off
setlocal

if "%DOK3_SERVICE_NAME%"=="" set DOK3_SERVICE_NAME=dok3search
if "%DOK3_BIN%"=="" set DOK3_BIN=C:\dok3search\bin\dok3search.exe
if "%DOK3_BASE_URL%"=="" set DOK3_BASE_URL=http://127.0.0.1:8080

echo [1/4] Rebuilding dok3search.exe offline...
call "%~dp0build-offline.cmd"
if errorlevel 1 exit /b 1

echo [2/4] Stopping running service/task...
sc query "%DOK3_SERVICE_NAME%" >nul 2>&1
if not errorlevel 1 (
    net stop "%DOK3_SERVICE_NAME%"
) else (
    schtasks /End /TN "%DOK3_SERVICE_NAME%" >nul 2>&1
)

echo [3/4] Replacing binary at %DOK3_BIN%...
for %%I in ("%DOK3_BIN%") do if not exist "%%~dpI" mkdir "%%~dpI"
copy /Y bin\dok3search.exe "%DOK3_BIN%"
if errorlevel 1 exit /b 1

echo [4/4] Starting service/task and running smoke check...
sc query "%DOK3_SERVICE_NAME%" >nul 2>&1
if not errorlevel 1 (
    net start "%DOK3_SERVICE_NAME%"
    if errorlevel 1 exit /b 1
) else (
    schtasks /Run /TN "%DOK3_SERVICE_NAME%"
    if errorlevel 1 exit /b 1
)

timeout /t 2 /nobreak >nul
call "%~dp0smoke.cmd" "%DOK3_BASE_URL%"
endlocal
