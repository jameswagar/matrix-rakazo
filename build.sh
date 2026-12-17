#!/bin/sh
set -eu
MAUTRIX_VERSION=$(grep 'maunium.net/go/mautrix ' go.mod | awk '{ print $2 }' | head -n1)
TAG=$(git describe --exact-match --tags 2>/dev/null || true)
BASE=$TAG
[ -n "$BASE" ] || BASE=$(git describe --tags --abbrev=0 2>/dev/null || true)
VERSION_FLAG=""
[ -n "$BASE" ] && VERSION_FLAG="-X main.Version=${BASE#v}"
COMMIT=$(git rev-parse --verify -q HEAD 2>/dev/null || echo unknown)
GO_LDFLAGS="-s -w -X 'main.Tag=$TAG' $VERSION_FLAG -X main.Commit=$COMMIT -X 'main.BuildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)' -X 'maunium.net/go/mautrix.GoModVersion=$MAUTRIX_VERSION'"
go build -tags goolm -ldflags="$GO_LDFLAGS" ./cmd/matrix-rakazo "$@"
