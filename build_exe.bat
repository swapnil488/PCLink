@echo off
title Building PCLink.exe - please wait, do not close this window
setlocal
set "ROOT=%~dp0"
set "LOG=%ROOT%build_exe_log.txt"
set "WORK=%LOCALAPPDATA%\PCLinkBuild"
set "PY=%USERPROFILE%\anaconda3\python.exe"
if not exist "%PY%" set "PY=python"
echo.
echo   Building PCLink.exe. This takes 1-3 minutes.
echo   Please don't close this window - it closes by itself when done.
echo.
echo build %DATE% %TIME% > "%LOG%"
if not exist "%WORK%" mkdir "%WORK%"
if not exist "%WORK%\venv\Scripts\python.exe" "%PY%" -m venv "%WORK%\venv" >> "%LOG%" 2>&1
set "VPY=%WORK%\venv\Scripts\python.exe"
if not exist "%VPY%" set "VPY=%PY%"
echo using %VPY%>> "%LOG%"
"%VPY%" -m pip install --disable-pip-version-check pystray==0.19.5 pillow pyinstaller >> "%LOG%" 2>&1
cd /d "%ROOT%pc"
"%VPY%" -c "import pclink_server as s; s.make_icon_image().save(r'%WORK%\pclink.ico', sizes=[(16,16),(24,24),(32,32),(48,48),(64,64)])" >> "%LOG%" 2>&1
if exist "%ROOT%PCLink.exe" del /q "%ROOT%PCLink.exe" >nul 2>&1
"%VPY%" -m PyInstaller --noconfirm --onefile --windowed --name PCLink --icon "%WORK%\pclink.ico" --hidden-import pystray._win32 --distpath "%WORK%\dist" --workpath "%WORK%\work" --specpath "%WORK%" "%ROOT%pc\pclink_server.py" >> "%LOG%" 2>&1
if exist "%WORK%\dist\PCLink.exe" (
  copy /y "%WORK%\dist\PCLink.exe" "%ROOT%PCLink.exe" >> "%LOG%"
  echo RESULT=OK>> "%LOG%"
) else (
  echo RESULT=FAILED>> "%LOG%"
)
