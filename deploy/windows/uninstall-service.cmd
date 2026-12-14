@echo off
setlocal

if "%DOK3_SERVICE_NAME%"=="" set DOK3_SERVICE_NAME=dok3search

sc query "%DOK3_SERVICE_NAME%" >nul 2>&1
if not errorlevel 1 (
    net stop "%DOK3_SERVICE_NAME%" >nul 2>&1
    if not "%NSSM_PATH%"=="" if exist "%NSSM_PATH%" (
        "%NSSM_PATH%" remove "%DOK3_SERVICE_NAME%" confirm
    ) else (
        sc delete "%DOK3_SERVICE_NAME%"
    )
) else (
    schtasks /End /TN "%DOK3_SERVICE_NAME%" >nul 2>&1
    schtasks /Delete /TN "%DOK3_SERVICE_NAME%" /F >nul 2>&1
)

echo Removed "%DOK3_SERVICE_NAME%". Operational DOK3_DATA_DIR was preserved.
endlocal
