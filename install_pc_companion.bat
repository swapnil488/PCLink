@echo off
rem Installs the PC Link companion's Python packages, tests it, and (re)starts it in the tray.
setlocal
set "ROOT=%~dp0"
set "LOG=%ROOT%install_log.txt"
set "PY=%USERPROFILE%\anaconda3\python.exe"
set "PYW=%USERPROFILE%\anaconda3\pythonw.exe"
if not exist "%PY%" set "PY=python"
if not exist "%PYW%" set "PYW=pythonw"
echo Python: %PY% > "%LOG%"
"%PY%" --version >> "%LOG%" 2>&1
powershell -NoProfile -Command "Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -like '*pclink_server.py*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }" >> "%LOG%" 2>&1
"%PY%" -m pip install --user -r "%ROOT%pc\requirements.txt" >> "%LOG%" 2>&1
"%PY%" -c "import pystray, PIL; print('DEPS=OK')" >> "%LOG%" 2>&1
"%PY%" "%ROOT%pc\tests\test_api.py" >> "%LOG%" 2>&1
start "" "%PYW%" "%ROOT%pc\pclink_server.py"
echo STARTED>> "%LOG%"
