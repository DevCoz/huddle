@echo off
setlocal DisableDelayedExpansion

set "ARCH=%PROCESSOR_ARCHITECTURE%"
if /I "%PROCESSOR_ARCHITEW6432%"=="AMD64" set "ARCH=AMD64"

if /I not "%ARCH%"=="AMD64" (
  echo huddle: unsupported Windows architecture "%ARCH%" ^(supported: windows/amd64^). 1>&2
  exit /b 127
)

set "BIN=%~dp0windows-amd64\huddle.exe"
if exist "%BIN%" goto run
set "ARCHIVE=%~dp0windows-amd64\huddle.tar.xz"
if not exist "%ARCHIVE%" (
  echo huddle: missing binary or archive in "%~dp0windows-amd64". 1>&2
  exit /b 127
)

rem Unpack into a content-addressed user cache. Moving the completed file into
rem place lets simultaneous launches share it, including from read-only skills.
set "HASH="
for /f "tokens=1,2" %%I in ('powershell.exe -NoProfile -NonInteractive -Command "$digest=[BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash([IO.File]::ReadAllBytes($env:ARCHIVE))).Replace('-',''); $digest + ' ' + [Guid]::NewGuid().ToString('N')"') do (
  set "HASH=%%I"
  set "UNPACK_ID=%%J"
)
if not defined HASH exit /b 1
set "CACHE=%LOCALAPPDATA%\huddle\cache"
set "BIN=%CACHE%\%HASH%\huddle.exe"
if not defined HUDDLE_SKILL_DIR set "HUDDLE_SKILL_DIR=%~dp0.."
if exist "%BIN%" goto run
set "STAGE=%CACHE%\unpack-%UNPACK_ID%"
mkdir "%STAGE%" || exit /b 1
"%SystemRoot%\System32\tar.exe" -xf "%ARCHIVE%" -C "%STAGE%" huddle.exe huddle-startup.exe
if errorlevel 1 goto cleanup
ren "%STAGE%" "%HASH%" 2>nul
if not errorlevel 1 goto run

:cleanup
if exist "%STAGE%\huddle.exe" del /q "%STAGE%\huddle.exe"
if exist "%STAGE%\huddle-startup.exe" del /q "%STAGE%\huddle-startup.exe"
rd "%STAGE%"
if not exist "%BIN%" exit /b 1

:run
"%BIN%" %*
exit /b %ERRORLEVEL%
