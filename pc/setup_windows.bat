@echo off
rem Runs setup_windows.ps1 as Administrator
powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Process -FilePath powershell -Verb RunAs -ArgumentList @('-NoProfile','-ExecutionPolicy','Bypass','-File','\"%~dp0setup_windows.ps1\"')"
