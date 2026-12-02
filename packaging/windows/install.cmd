@echo off
rem Double-click to install Game Server Agent. Arguments are passed to install.ps1.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1" %*
