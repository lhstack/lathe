#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
MODE="${1:-all}"
branch_version="$(git -C "$ROOT" branch --show-current)" || exit 2
if [[ ! "$branch_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "release requires a numeric major.minor.patch Git branch (got: ${branch_version:-detached HEAD})" >&2
  exit 2
fi
if [[ -n "${VERSION:-}" && "$VERSION" != "$branch_version" ]]; then
  echo "VERSION must match the current Git branch: $branch_version" >&2
  exit 2
fi
VERSION="$branch_version"
export GOPROXY="${GOPROXY:-off}"
case "$MODE" in all|desktop|web) ;; *) echo "usage: $0 [all|desktop|web]" >&2; exit 2 ;; esac
OUT_FINAL="$ROOT/build/packages/$VERSION"
OVERWRITE_RELEASE="${OVERWRITE_RELEASE:-0}"
[[ "$OVERWRITE_RELEASE" == 0 || "$OVERWRITE_RELEASE" == 1 ]] || { echo "OVERWRITE_RELEASE must be 0 or 1" >&2; exit 2; }
if [[ -e "$OUT_FINAL" && "$OVERWRITE_RELEASE" != 1 ]]; then echo "refusing to overwrite existing release directory: $OUT_FINAL (set OVERWRITE_RELEASE=1 to replace after a successful build)" >&2; exit 1; fi
for command in go npm rsync; do command -v "$command" >/dev/null || { echo "missing required tool: $command" >&2; exit 1; }; done
if [[ "$MODE" != web ]]; then
 command -v hdiutil >/dev/null || { echo "desktop macOS disk images require macOS hdiutil" >&2; exit 1; }
 for command in sips iconutil codesign; do command -v "$command" >/dev/null || { echo "missing required macOS tool: $command" >&2; exit 1; }; done
fi
command -v zip >/dev/null || { echo "missing required tool: zip" >&2; exit 1; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/lathe-package.XXXXXXXX")"
STAGE=""
cleanup() {
 if [[ -n "$STAGE" ]]; then
  if [[ -e "$STAGE/previous" && ! -e "$OUT_FINAL" ]]; then
   if ! mv "$STAGE/previous" "$OUT_FINAL"; then
    echo "restore failed, previous release preserved at $STAGE/previous" >&2
    STAGE=""
   fi
  fi
  if [[ -n "$STAGE" ]]; then rm -rf "$STAGE"; fi
 fi
 rm -rf "$WORK"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
SRC="$WORK/source"
OUT="$WORK/release"
mkdir -p "$SRC" "$OUT"
rsync -a --delete \
 --exclude='.git' --exclude='.DS_Store' --exclude='build/bin' --exclude='build/packages' --exclude='frontend/node_modules' \
 --exclude='frontend/dist' --exclude='*.exe' "$ROOT/" "$SRC/"

# Generate Windows resource objects and the macOS disk-image icon only in temporary trees.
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

# 主控仅打包浏览器 WASM；避免 Node 依赖的安装脚本在 Linux 上额外联网拉取 CUDA。
(cd "$SRC/frontend" && ONNXRUNTIME_NODE_INSTALL_CUDA=skip npm ci --offline --cache "${NPM_CONFIG_CACHE:-$HOME/.npm}")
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
 case "$goos" in
  windows) (cd "$WORK" && zip -X -qr "$OUT/$name.zip" "$name") ;;
  *)
   # macOS tar can synthesize ._lathe from metadata even in a clean staging directory.
   local tar_flags=(--exclude='._*')
   if tar --no-mac-metadata --no-xattrs --version >/dev/null 2>&1; then
    tar_flags+=(--no-mac-metadata --no-xattrs)
   fi
   COPYFILE_DISABLE=1 tar "${tar_flags[@]}" -C "$WORK" -czf "$OUT/$name.tar.gz" "$name"
   ;;
 esac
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
  local stage="$WORK/$stem"
  mkdir -p "$stage"
  cp "$bin" "$stage/lathe.exe"
  cat >"$stage/README.txt" <<'EOF'
Windows 便携版

使用方法：解压整个压缩包到任意目录，双击 lathe.exe 即可运行，无需安装。
请勿只复制 lathe.exe；程序文件应保留在解压后的目录中。

应用数据保存在当前 Windows 用户的 %APPDATA%\Lathe 目录。
如启动失败，请确认系统已安装 Microsoft Edge WebView2 Runtime。
EOF
  (cd "$WORK" && zip -X -qr "$OUT/$stem.zip" "$stem")
 else
  local app="$WORK/Lathe-$goos-$goarch.app" dmgroot="$WORK/dmg-$goos-$goarch" stem="lathe-$goos-$goarch-$VERSION"
  mkdir -p "$app/Contents/MacOS" "$app/Contents/Resources" "$dmgroot"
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
<key>NSMicrophoneUsageDescription</key><string>在主控中心点击麦克风后录制语音，按选择的方式在本机听写或确认后发送。</string>
<key>NSSpeechRecognitionUsageDescription</key><string>仅在选择系统听写后，在本机将语音转换为可校对的文字。</string>
</dict></plist>
EOF
  chmod 755 "$app/Contents/MacOS/lathe"
  find "$app" -name '._*' -delete
  find "$app" -name '.__*' -delete
  codesign --force --deep --sign - "$app" >/dev/null
  mv "$app" "$dmgroot/Lathe.app"
  ln -s /Applications "$dmgroot/Applications"
  cat >"$dmgroot/安装说明.txt" <<'EOF'
安装方法：将 Lathe.app 拖到 Applications（应用程序）快捷方式。

如果 macOS 阻止打开从网络下载的磁盘映像，可先在终端对下载的 DMG 移除 quarantine 属性：
xattr -d com.apple.quarantine "/你的/下载路径/lathe-darwin-架构-版本.dmg"

若应用本身仍被阻止，可在复制到应用程序后执行：
xattr -dr com.apple.quarantine "/Applications/Lathe.app"

注意：移除 quarantine 会绕过 macOS 的下载来源检查，不会给应用添加 Apple Developer ID 签名或公证。请仅对可信来源的文件操作。
EOF
  hdiutil create -quiet -volname "Lathe" -srcfolder "$dmgroot" -ov -format UDZO "$OUT/$stem.dmg"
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
# Stage on the destination filesystem before moving the previous release aside.
mkdir -p "$(dirname "$OUT_FINAL")"
STAGE="$(mktemp -d "${OUT_FINAL}.stage.XXXXXXXX")"
mv "$OUT" "$STAGE/next"
if [[ -e "$OUT_FINAL" ]]; then
 if [[ "$OVERWRITE_RELEASE" != 1 ]]; then echo "refusing to overwrite existing release directory: $OUT_FINAL" >&2; exit 1; fi
 mv "$OUT_FINAL" "$STAGE/previous"
fi
mv "$STAGE/next" "$OUT_FINAL"
printf 'Release artifacts: %s\n' "$OUT_FINAL"
ls -lh "$OUT_FINAL"
