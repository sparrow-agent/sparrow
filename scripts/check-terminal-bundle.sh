#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
app=${1:-dist/darwin-arm64/Sparrow.app}
# Never replace an executable through a symlink in the copied bundle.
for item in "$app" "$app/Contents" "$app/Contents/MacOS" "$app/Contents/Resources"; do
  [[ -d "$item" && ! -L "$item" ]] || exit 1
done
lib="$app/Contents/Resources/libghostty-vt.dylib"
[[ -f "$lib" && ! -L "$lib" ]] || exit 1
codesign --verify --deep --strict "$app"
codesign --verify --strict "$lib"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
# Keep the signed artifact untouched. Use a test executable in a disposable copy.
probe="$tmp/Sparrow.app"
mkdir "$tmp/home"
ditto "$app" "$probe"
rm "$probe/Contents/MacOS/Sparrow"
GOWORK=off go test -c -o "$probe/Contents/MacOS/Sparrow" ./app/terminal
# Restrict only the probe and its children. Do not change system networking.
runner=(env)
if [[ -x /usr/bin/sandbox-exec ]]; then
  runner=(/usr/bin/sandbox-exec -p '(version 1)(allow default)(deny network*)')
  echo "Terminal probe network denied"
else
  echo "sandbox-exec unavailable. Offline verification pending." >&2
fi
"${runner[@]}" env -i HOME="$tmp/home" PATH=/usr/bin:/bin:/usr/sbin:/sbin TMPDIR="$tmp" \
  SPARROW_TEST_BUNDLE=1 "$probe/Contents/MacOS/Sparrow" \
  -test.run '^TestBundleLogin$' -test.v -test.timeout=30s | tee "$tmp/result"
grep -q '^--- PASS: TestBundleLogin ' "$tmp/result"
