@echo off
rem Builds PCLink.apk with a Java 17-24 JDK (Gradle 8.14 can't run on Java 25+) and your Android SDK.
setlocal
set "ROOT=%~dp0"
set "LOG=%ROOT%build_log.txt"
echo PC Link APK build started %DATE% %TIME% > "%LOG%"
set "PICKED="
set "ORIG_JAVA_HOME=%JAVA_HOME%"
if defined ORIG_JAVA_HOME call :try "%ORIG_JAVA_HOME%"
call :try "%ProgramFiles%\Android\Android Studio\jbr"
call :try "%ProgramFiles%\Android\Android Studio1\jbr"
call :try "%LOCALAPPDATA%\Programs\Android Studio\jbr"
for /d %%D in ("%USERPROFILE%\.jdks\*" "%USERPROFILE%\.gradle\jdks\*" "%ProgramFiles%\Java\*" "%ProgramFiles%\Eclipse Adoptium\*" "%ProgramFiles%\Microsoft\jdk*" "%ProgramFiles%\Zulu\*" "%ProgramFiles%\Android\*") do call :try "%%~D"
for /d %%D in ("%ProgramFiles%\Android\*") do call :try "%%~D\jbr"
if not defined PICKED (
  echo No Java 17-24 JDK found.>> "%LOG%"
  echo RESULT=NO_JDK>> "%LOG%"
  exit /b 1
)
set "JAVA_HOME=%PICKED%"
if not defined ANDROID_HOME if exist "%LOCALAPPDATA%\Android\Sdk" set "ANDROID_HOME=%LOCALAPPDATA%\Android\Sdk"
echo Using JAVA_HOME=%JAVA_HOME%>> "%LOG%"
echo ANDROID_HOME=%ANDROID_HOME%>> "%LOG%"
cd /d "%ROOT%android"
call gradlew.bat --stop >nul 2>&1
call gradlew.bat assembleRelease --console=plain >> "%LOG%" 2>&1
if exist "app\build\outputs\apk\release\app-release.apk" (
  copy /y "app\build\outputs\apk\release\app-release.apk" "%ROOT%PCLink.apk" >> "%LOG%"
  echo RESULT=OK>> "%LOG%"
) else (
  echo RESULT=FAILED>> "%LOG%"
)
exit /b 0

:try
if defined PICKED exit /b 0
if not exist "%~1\bin\java.exe" exit /b 0
"%~1\bin\java.exe" -version 2> "%TEMP%\pclink_jv.txt"
for /f "usebackq delims=" %%L in ("%TEMP%\pclink_jv.txt") do (
  echo   found %~1 : %%L>> "%LOG%"
  goto :checkver
)
:checkver
findstr /r /c:"version \"1[7-9]" /c:"version \"2[0-4]" "%TEMP%\pclink_jv.txt" >nul && set "PICKED=%~1"
exit /b 0
