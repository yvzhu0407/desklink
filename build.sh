#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")"

echo "==> 1. 构建单文件前端 UI (pnpm)"
cd web
pnpm install --prefer-offline --silent
pnpm build
cd ..

mkdir -p dist

echo "==> 2. 编译 macOS arm64 独立原生应用包 (DeskLink.app, 零 Qt 依赖)"
APP_DIR="dist/DeskLink.app"
rm -rf "$APP_DIR"
mkdir -p "$APP_DIR/Contents/MacOS" "$APP_DIR/Contents/Resources"

CGO_ENABLED=1 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o "$APP_DIR/Contents/MacOS/DeskLink" ./cmd/desklink

if [ -f "/Applications/Deskflow.app/Contents/Resources/Deskflow.icns" ]; then
  cp "/Applications/Deskflow.app/Contents/Resources/Deskflow.icns" "$APP_DIR/Contents/Resources/DeskLink.icns"
fi

cat > "$APP_DIR/Contents/Info.plist" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleDevelopmentRegion</key>
  <string>zh_CN</string>
  <key>CFBundleDisplayName</key>
  <string>DeskLink</string>
  <key>CFBundleExecutable</key>
  <string>DeskLink</string>
  <key>CFBundleIconFile</key>
  <string>DeskLink.icns</string>
  <key>CFBundleIdentifier</key>
  <string>com.desklink.app</string>
  <key>CFBundleInfoDictionaryVersion</key>
  <string>6.0</string>
  <key>CFBundleName</key>
  <string>DeskLink</string>
  <key>CFBundlePackageType</key>
  <string>APPL</string>
  <key>CFBundleShortVersionString</key>
  <string>1.0.0</string>
  <key>CFBundleVersion</key>
  <string>1</string>
  <key>LSMinimumSystemVersion</key>
  <string>13.0</string>
  <key>NSHighResolutionCapable</key>
  <true/>
</dict>
</plist>
EOF

codesign --force --deep --sign - "$APP_DIR"

echo "==> 3. 交叉编译 Windows amd64 单文件原生程序 (desklink.exe, 零外部 DLL)"
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-s -w -H=windowsgui" -o dist/desklink.exe ./cmd/desklink

du -sh "$APP_DIR" dist/desklink.exe
