#!/bin/sh
# Builds PCLinkCP.dll (lock screen tile, needs mingw-w64) and PCLink.exe (Windows, x64).
set -e
cd "$(dirname "$0")"
x86_64-w64-mingw32-gcc -O2 -Wall -shared -s -static-libgcc -o PCLinkCP.dll cp/pclinkcp.c cp/pclinkcp.def \
  -lole32 -luuid -lsecur32 -ladvapi32 -lshlwapi
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H windowsgui -s -w" -o PCLink.exe .
ls -l PCLinkCP.dll PCLink.exe
