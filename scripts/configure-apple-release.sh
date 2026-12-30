#!/usr/bin/env bash
# Stable releases only, on the disposable GitHub-hosted macOS runner.
set -euo pipefail
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_ENVIRONMENT:-} == github-hosted && ${RUNNER_OS:-} == macOS ]]
: "${MACOS_CERTIFICATE:?}" "${MACOS_CERTIFICATE_PASSWORD:?}" "${APPLE_ID:?}" "${APPLE_TEAM_ID:?}" "${APPLE_APP_PASSWORD:?}"
umask 077
dir=$(mktemp -d "$RUNNER_TEMP/sparrow-signing.XXXXXX")
chain="$dir/release.keychain-db"
password=$(openssl rand -hex 32)
security create-keychain -p "$password" "$chain"
security set-keychain-settings -lut 21600 "$chain"
security unlock-keychain -p "$password" "$chain"
security list-keychains -d user -s "$chain" login.keychain-db
printf '%s' "$MACOS_CERTIFICATE" | base64 -D > "$dir/cert.p12"
security import "$dir/cert.p12" -k "$chain" -P "$MACOS_CERTIFICATE_PASSWORD" -T /usr/bin/codesign
unlink "$dir/cert.p12"
security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$password" "$chain" >/dev/null
identity=$(security find-identity -v -p codesigning "$chain" |
  awk -F '"' -v team="($APPLE_TEAM_ID)" '$2 ~ /^Developer ID Application: / && index($2, team) {print $2}')
[[ -n $identity && $identity != *$'\n'* ]] || { echo "Expected one Developer ID Application identity" >&2; exit 1; }
xcrun notarytool store-credentials sparrow-release --keychain "$chain" --apple-id "$APPLE_ID" \
  --team-id "$APPLE_TEAM_ID" --password "$APPLE_APP_PASSWORD"
jq --arg chain "$chain" --arg identity "$identity" '.macos.signingIdentity = $identity |
  .macos.notarize = {keychainProfile: "sparrow-release", keychain: $chain}' mygo.json > "$dir/config.json"
mv "$dir/config.json" mygo.json
