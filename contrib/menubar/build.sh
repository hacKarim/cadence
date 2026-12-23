#!/bin/bash
# Builds CadenceBar.app (menu bar app for cadence) and installs it in ~/Applications.
#   contrib/menubar/build.sh            build and install
#   contrib/menubar/build.sh --no-install   build into contrib/menubar/build/ only
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
out="$here/build/CadenceBar.app"
rm -rf "$out"
mkdir -p "$out/Contents/MacOS" "$out/Contents/Resources"
swiftc -O -swift-version 5 -framework AppKit "$here/CadenceBar.swift" -o "$out/Contents/MacOS/CadenceBar"
cat > "$out/Contents/Info.plist" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>CFBundleName</key><string>CadenceBar</string>
  <key>CFBundleDisplayName</key><string>Cadence</string>
  <key>CFBundleIdentifier</key><string>com.cadence.menubar</string>
  <key>CFBundleExecutable</key><string>CadenceBar</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleShortVersionString</key><string>0.1</string>
  <key>LSMinimumSystemVersion</key><string>13.0</string>
  <key>LSUIElement</key><true/>
</dict></plist>
EOF
codesign --force --sign - "$out" >/dev/null 2>&1 || true   # ad-hoc signature so macOS runs it
echo "built $out"
if [ "${1:-}" != "--no-install" ]; then
  mkdir -p "$HOME/Applications"
  rm -rf "$HOME/Applications/CadenceBar.app"
  cp -R "$out" "$HOME/Applications/"
  echo "installed $HOME/Applications/CadenceBar.app (open it to start)"
fi
