#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MODE="${1:-all}"
VERSION="${VERSION:-0.0.1}"
export GOPROXY="${GOPROXY:-off}"
NSIS="${MAKENSIS:-makensis}"
case "$MODE" in all|desktop|web) ;; *) echo "usage: $0 [all|desktop|web]" >&2; exit 2 ;; esac
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "VERSION must be numeric major.minor.patch" >&2; exit 2; }
OUT_FINAL="$ROOT/build/packages/$VERSION"
OVERWRITE_RELEASE="${OVERWRITE_RELEASE:-0}"
[[ "$OVERWRITE_RELEASE" == 0 || "$OVERWRITE_RELEASE" == 1 ]] || { echo "OVERWRITE_RELEASE must be 0 or 1" >&2; exit 2; }
if [[ -e "$OUT_FINAL" && "$OVERWRITE_RELEASE" != 1 ]]; then echo "refusing to overwrite existing release directory: $OUT_FINAL (set OVERWRITE_RELEASE=1 to replace after a successful build)" >&2; exit 1; fi
for command in go npm rsync; do command -v "$command" >/dev/null || { echo "missing required tool: $command" >&2; exit 1; }; done
if [[ "$MODE" != web ]]; then
 command -v pkgbuild >/dev/null || { echo "desktop installers require macOS pkgbuild" >&2; exit 1; }
 command -v "$NSIS" >/dev/null || { echo "desktop Windows installers require NSIS (override with MAKENSIS)" >&2; exit 1; }
 for command in sips iconutil codesign; do command -v "$command" >/dev/null || { echo "missing required macOS tool: $command" >&2; exit 1; }; done
fi
command -v zip >/dev/null || { echo "missing required tool: zip" >&2; exit 1; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/lathe-package.XXXXXXXX")"
cleanup(){ rm -rf "$WORK"; }
trap cleanup EXIT
SRC="$WORK/source"
OUT="$WORK/release"
mkdir -p "$SRC" "$OUT"
rsync -a --delete \
 --exclude='.git' --exclude='.DS_Store' --exclude='build/bin' --exclude='build/packages' --exclude='frontend/node_modules' \
 --exclude='frontend/dist' --exclude='*.exe' "$ROOT/" "$SRC/"

# Generate both Windows resource objects and the macOS installer icon only in temporary trees.
ICON_ICNS="$WORK/Lathe.icns"
if [[ "$MODE" != web ]]; then
 (cd "$SRC" && LATHE_VERSION="$VERSION" go run build/winres/main.go)
 iconset="$WORK/Lathe.iconset"
 mkdir -p "$iconset"
 for spec in 16:16 16:32 32:32 32:64 128:128 128:256 256:256 256:512; do
  size="${spec%%:*}"; pixels="${spec#*:}"
  suffix="${size}x${size}"
  [[ "$pixels" == "$((size * 2))" ]] && suffix="${suffix}@2x"
  sips -z "$pixels" "$pixels" "$SRC/build/appicon.png" --out "$iconset/icon_${suffix}.png" >/dev/null
 done
 iconutil -c icns "$iconset" -o "$ICON_ICNS"
fi

(cd "$SRC/frontend" && npm ci --offline --cache "${NPM_CONFIG_CACHE:-$HOME/.npm}")
(cd "$SRC/frontend" && npm run build)

build_web(){
 local goos="$1" goarch="$2" ext="$3" name="lathe-web-$1-$2-$VERSION"
 local bin="$WORK/bin-$name$ext" stage="$WORK/$name"
 mkdir -p "$stage"
 (cd "$SRC" && CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -tags 'web,production' -trimpath -ldflags '-s -w' -o "$bin" .)
 mv "$bin" "$stage/lathe$ext"
 cat >"$stage/README.txt" <<'EOF'
Run this program from a terminal. It listens on 127.0.0.1:3210 by default and writes its access token to the startup log. Set LATHE_WEB_PORT to choose a fixed port, LATHE_WEB_ADDR=0.0.0.0 for Docker publishing, and LATHE_WEB_TOKEN to configure a token of at least 16 characters. Enter the logged token in the browser; refresh requires signing in again. For external access, publish only behind an HTTPS reverse proxy. Press Ctrl+C to exit. Application data is stored in ~/.lathe; AGENT_DATA_DIR overrides the directory.
EOF
 case "$goos" in windows) (cd "$WORK" && zip -X -qr "$OUT/$name.zip" "$name") ;; *) tar -C "$WORK" -czf "$OUT/$name.tar.gz" "$name" ;; esac
}

if [[ "$MODE" != desktop ]]; then
 build_web windows amd64 .exe
 build_web windows arm64 .exe
 build_web linux amd64 ''
 build_web linux arm64 ''
 build_web darwin arm64 ''
 build_web darwin amd64 ''
fi

build_desktop(){
 local goos="$1" goarch="$2"
 local stem="lathe-$goos-$goarch-$VERSION" bin="$WORK/lathe-$goos-$goarch" cgo=0
 if [[ "$goos" == darwin ]]; then cgo=1; fi
 (cd "$SRC" && CGO_ENABLED="$cgo" GOOS="$goos" GOARCH="$goarch" go build -tags 'desktop,production' -trimpath -ldflags "-s -w$( [[ "$goos" == windows ]] && printf ' -H windowsgui' )" -o "$bin" .)
 if [[ "$goos" == windows ]]; then
  local inst="$WORK/lathe-installer.nsi"
  cat >"$inst" <<EOF
Unicode true
Name "Lathe $VERSION"
OutFile "$OUT/$stem-setup.exe"
InstallDir "\$LOCALAPPDATA\\Programs\\Lathe"
RequestExecutionLevel user
!include "MUI2.nsh"
!define MUI_ABORTWARNING
!insertmacro MUI_PAGE_WELCOME
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "SimpChinese"
Section "Lathe" SEC_MAIN
 SetOutPath "\$INSTDIR"
 File "$bin"
 WriteUninstaller "\$INSTDIR\\Uninstall.exe"
 CreateDirectory "\$SMPROGRAMS\\Lathe"
 CreateShortcut "\$SMPROGRAMS\\Lathe\\Lathe.lnk" "\$INSTDIR\\lathe.exe"
 CreateShortcut "\$SMPROGRAMS\\Lathe\\卸载 Lathe.lnk" "\$INSTDIR\\Uninstall.exe"
SectionEnd
Section "Uninstall"
 Delete "\$SMPROGRAMS\\Lathe\\Lathe.lnk"
 Delete "\$SMPROGRAMS\\Lathe\\卸载 Lathe.lnk"
 RMDir "\$SMPROGRAMS\\Lathe"
 Delete "\$INSTDIR\\lathe.exe"
 Delete "\$INSTDIR\\Uninstall.exe"
 RMDir "\$INSTDIR"
SectionEnd
EOF
  "$NSIS" "$inst"
 else
  local app="$WORK/Lathe-$goos-$goarch.app" root="$WORK/component-$goos-$goarch"
  mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources" "$root/Applications"
  COPYFILE_DISABLE=1 cp "$bin" "$app/Contents/MacOS/lathe"
  COPYFILE_DISABLE=1 cp "$ICON_ICNS" "$app/Contents/Resources/icon.icns"
  COPYFILE_DISABLE=1 cp "$ROOT/LICENSE" "$app/Contents/Resources/LICENSE"
  cat >"$app/Contents/Info.plist" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>CFBundleExecutable</key><string>lathe</string>
<key>CFBundleIdentifier</key><string>com.lhstack.lathe</string>
<key>CFBundleName</key><string>Lathe</string>
<key>CFBundleDisplayName</key><string>Lathe</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleIconFile</key><string>icon.icns</string>
<key>CFBundleShortVersionString</key><string>$VERSION</string>
<key>CFBundleVersion</key><string>$VERSION</string>
<key>LSMinimumSystemVersion</key><string>13.0</string>
<key>NSHighResolutionCapable</key><true/>
</dict></plist>
EOF
  chmod 755 "$app/Contents/MacOS/lathe"
  find "$app" -name '._*' -delete
  find "$app" -name '.__*' -delete
  codesign --force --deep --sign - "$app" >/dev/null
  mv "$app" "$root/Applications/Lathe.app"
  pkgbuild --root "$root" --identifier com.lhstack.lathe --version "$VERSION" --install-location / "$OUT/$stem.pkg" >/dev/null
 fi
}

if [[ "$MODE" != web ]]; then
 build_desktop darwin arm64
 build_desktop darwin amd64
 build_desktop windows amd64
 build_desktop windows arm64
fi

(
 cd "$OUT"
 shasum -a 256 * > SHA256SUMS.txt
)
mkdir -p "$(dirname "$OUT_FINAL")"
if [[ -e "$OUT_FINAL" ]]; then
 if [[ "$OVERWRITE_RELEASE" != 1 ]]; then echo "refusing to overwrite existing release directory: $OUT_FINAL" >&2; exit 1; fi
 rm -rf "$OUT_FINAL"
fi
mv "$OUT" "$OUT_FINAL"
printf 'Release artifacts: %s\n' "$OUT_FINAL"
ls -lh "$OUT_FINAL"
