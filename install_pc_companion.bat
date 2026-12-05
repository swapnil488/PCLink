@echo off
rem Builds PCLink.exe, installs it to %LOCALAPPDATA%\Programs\PCLink, adds a Start menu
rem shortcut "PC Link", sets it to start with Windows, and (re)starts it in the tray.
setlocal
set "ROOT=%~dp0"
set "LOG=%ROOT%install_log.txt"
set "PY=%USERPROFILE%\anaconda3\python.exe"
if not exist "%PY%" set "PY=python"
set "DEST=%LOCALAPPDATA%\Programs\PCLink"
echo PC Link install %DATE% %TIME% > "%LOG%"
"%PY%" --version >> "%LOG%" 2>&1

echo --- stopping old copies>> "%LOG%"
powershell -NoProfile -Command "Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*pclink_server.py*' -or $_.Name -eq 'PCLink.exe' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }" >> "%LOG%" 2>&1

echo --- installing build tools>> "%LOG%"
"%PY%" -m pip install --user -r "%ROOT%pc\requirements.txt" pyinstaller >> "%LOG%" 2>&1

echo --- tests>> "%LOG%"
"%PY%" "%ROOT%pc\tests\test_api.py" >> "%LOG%" 2>&1

echo --- building PCLink.exe>> "%LOG%"
cd /d "%ROOT%pc"
"%PY%" -c "import pclink_server as s; s.make_icon_image().save('pclink.ico', sizes=[(16,16),(24,24),(32,32),(48,48),(64,64)])" >> "%LOG%" 2>&1
"%PY%" -m PyInstaller --noconfirm --onefile --windowed --name PCLink --icon pclink.ico --hidden-import pystray._win32 --distpath "%ROOT%pc\dist" --workpath "%ROOT%pc\build" --specpath "%ROOT%pc\build" pclink_server.py >> "%LOG%" 2>&1
if not exist "%ROOT%pc\dist\PCLink.exe" (
  echo RESULT=BUILD_FAILED>> "%LOG%"
  exit /b 1
)

echo --- installing to %DEST%>> "%LOG%"
if not exist "%DEST%" mkdir "%DEST%"
copy /y "%ROOT%pc\dist\PCLink.exe" "%DEST%\PCLink.exe" >> "%LOG%"
copy /y "%ROOT%pc\setup_windows.bat" "%DEST%\" >> "%LOG%"
copy /y "%ROOT%pc\setup_windows.ps1" "%DEST%\" >> "%LOG%"
copy /y "%ROOT%pc\pclink.ico" "%DEST%\" >> "%LOG%"

echo --- Start menu shortcut>> "%LOG%"
powershell -NoProfile -Command "$s=(New-Object -ComObject WScript.Shell).CreateShortcut([Environment]::GetFolderPath('Programs')+'\PC Link.lnk'); $s.TargetPath='%DEST%\PCLink.exe'; $s.WorkingDirectory='%DEST%'; $s.IconLocation='%DEST%\PCLink.exe,0'; $s.Description='Control this laptop from your phone'; $s.Save(); 'shortcut ok'" >> "%LOG%" 2>&1

echo --- start with Windows>> "%LOG%"
"%DEST%\PCLink.exe" --autostart on
reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v PCLink >> "%LOG%" 2>&1

start "" "%DEST%\PCLink.exe"
echo RESULT=OK>> "%LOG%"
