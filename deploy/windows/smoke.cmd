@echo off
setlocal

set BASE_URL=%~1
if "%BASE_URL%"=="" set BASE_URL=http://127.0.0.1:8080

echo Checking %BASE_URL%/health/ready ...
curl.exe -fsS "%BASE_URL%/health/ready"
if errorlevel 1 (
    echo [error] /health/ready failed
    exit /b 1
)
echo.

echo Checking POST %BASE_URL%/api/v1/search ...
curl.exe -fsS -X POST "%BASE_URL%/api/v1/search" -H "Content-Type: application/json" -d "{\"query\":\"rust\",\"limit\":3}" >nul
if errorlevel 1 (
    echo [error] POST /api/v1/search failed
    exit /b 1
)

echo Windows smoke check PASSED (%BASE_URL%)
endlocal
