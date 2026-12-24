#!/usr/bin/env bash
# Build the two immutable Linux assets and their canonical manifest.
set -euo pipefail

version="${1:?pass the release tag without a leading v}"
out="${2:?pass a new output directory}"
[[ "$version" =~ ^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$ ]] || exit 1
mkdir "$out"
out="$(cd "$out" && pwd)"
cd "$(dirname "$0")/.."
module=github.com/kobalt-digital/waakr-machine-agent
for cpu in amd64 arm64; do
    file="waakr-machine-linux-$cpu"
    CGO_ENABLED=0 GOOS=linux GOARCH="$cpu" go build -mod=readonly -trimpath -buildvcs=false \
        -ldflags="-s -w -X $module/internal/agent.Version=$version" -o "$out/$file" ./cmd/waakr-machine
    (cd "$out" && sha256sum "$file" > "$file.sha256")
done

printf 'waakr-machine %s\n' "$version" > "$out/waakr-machine.manifest"
cat "$out"/waakr-machine-linux-{amd64,arm64}.sha256 >> "$out/waakr-machine.manifest"
