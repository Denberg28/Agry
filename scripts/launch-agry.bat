@echo off
REM Agri Drive Thru — Local Offline Single-Station Launcher (Windows)
REM Stores data locally in %LOCALAPPDATA%\Agry\agry.db (or pass --data-dir).
setlocal
cd /d "%~dp0"
echo Starting Agri Drive Thru (Local Offline Mode)...
agry.exe %*
if errorlevel 1 (
    echo.
    echo Agry exited with an error. Press any key to close.
    pause >nul
)
