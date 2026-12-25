@echo off
setlocal

set CGO_ENABLED=0

@REM go build -tags timetzdata -trimpath -ldflags="-s -w" -o build/oputils.exe .

@REM linux amd64
set GOOS=linux
set GOARCH=arm64

go build -tags timetzdata -trimpath -ldflags="-s -w" -o build/oputils .

if errorlevel 1 (
    echo [FAIL] build linux error
    exit /b 1
)

echo [OK] build/oputils

endlocal
