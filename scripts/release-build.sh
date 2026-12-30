#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export GOWORK=off
mode= platform=darwin/arm64 version=
while (($#)); do
  case "$1" in
    --platform) platform=${2:?}; shift ;;
    --version) version=${2:?}; shift ;;
    --snapshot|--upload) [[ -z $mode ]] || exit 2; mode=$1 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
  shift
done
[[ $platform == darwin/arm64 && -n $mode ]] || { echo "expected darwin/arm64 and --snapshot or --upload" >&2; exit 2; }
jq -e '.out == "dist" and (.updates | has("privateKey") or has("privateKeys") | not)' mygo.json >/dev/null
configured=$(jq -er .version mygo.json)
verify=(--dir dist/darwin-arm64)
if [[ $mode == --upload ]]; then
  : "${MYGO_UPDATER_PRIVATE_KEY:?}" "${GH_TOKEN:?}"
  [[ $version == "v$configured" && $version == "$GITHUB_REF_NAME" ]]
  python3 scripts/release.py guard
  verify+=(--with-updates)
else
  unset MYGO_UPDATER_PRIVATE_KEY GH_TOKEN GITHUB_TOKEN
  version=${version:-$configured}
fi
version=${version#v}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[a-zA-Z0-9.-]+)?$ ]] || exit 2
commit=$(git rev-parse --short HEAD)
export MYGO_LDFLAGS="-X main.buildCommit=$commit -X main.buildDate=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# Only replace this platform's generated output.
[[ ! -L dist ]]
rm -rf dist/darwin-arm64
rm -f dist/SHA256SUMS
go tool mygo build -platform "$platform" -version "$version"
unset MYGO_UPDATER_PRIVATE_KEY
bash scripts/verify-release-assets.sh "${verify[@]}" --version "$version"
if [[ $mode == --upload ]]; then
  python3 scripts/release.py upload
fi
