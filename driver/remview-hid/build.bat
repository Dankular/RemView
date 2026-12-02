@echo off
rem Builds remview_hid.dll (UMDF 2.33) and remview_test.exe without the WDK VS extension.
set "PATH=C:\Windows\System32;C:\Windows"
call "C:\Program Files\Microsoft Visual Studio\2022\Professional\VC\Auxiliary\Build\vcvars64.bat" >nul || exit /b 1
set K=C:\Program Files (x86)\Windows Kits\10
set V=10.0.26100.0
set INC=/I"%K%\Include\%V%\um" /I"%K%\Include\%V%\shared" /I"%K%\Include\%V%\ucrt" /I"%K%\Include\wdf\umdf\2.33"
if not exist out mkdir out
cl /nologo /W4 /O2 /MT %EXTRA% /DUMDF_VERSION_MAJOR=2 /DUMDF_VERSION_MINOR=33 /DNTDDI_VERSION=0x0A000007 %INC% /Fo:out\ /LD remview_hid.c ^
 /Fe:out\remview_hid.dll /link /EXPORT:DriverEntry /LIBPATH:"%K%\Lib\wdf\umdf\x64\2.33" /LIBPATH:"%K%\Lib\%V%\um\x64" WdfDriverStubUm.lib VhfUm.lib ntdll.lib || exit /b 1
cl /nologo /W4 /O2 %INC% /Fo:out\ remview_test.c /Fe:out\remview_test.exe /link /LIBPATH:"%K%\Lib\%V%\um\x64" || exit /b 1

echo BUILD OK
