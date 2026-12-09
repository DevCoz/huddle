@echo off
setlocal DisableDelayedExpansion

set "ARCH=%PROCESSOR_ARCHITECTURE%"
if /I "%PROCESSOR_ARCHITEW6432%"=="AMD64" set "ARCH=AMD64"

if /I not "%ARCH%"=="AMD64" (
  echo huddle: unsupported Windows architecture "%ARCH%" ^(supported: windows/amd64^). 1>&2
  exit /b 127
)

set "BIN=%~dp0windows-amd64\huddle.exe"
if not exist "%BIN%" (
  echo huddle: missing binary "%BIN%". 1>&2
  exit /b 127
)

"%BIN%" %*
exit /b %ERRORLEVEL%
