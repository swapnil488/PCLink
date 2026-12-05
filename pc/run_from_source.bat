@echo off
rem Runs PC Link from source with Python (use PCLink.exe instead if you downloaded it)
cd /d "%~dp0"
python -m pip install --user -r requirements.txt
start "" pythonw "%~dp0pclink_server.py"
