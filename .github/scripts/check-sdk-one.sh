#!/bin/sh
# Run from a full clone. Large files, real CLI and overnight soak are separate.
set -eu
cd "$(dirname "$0")/../.."
git rev-parse HEAD
go version
go vet ./...
go test -race -count=1 -timeout=8m ./...
go test -race -count=5 -cpu=1,4,16 -timeout=12m \
    -run 'Test(DriveWrite|DriveResume|Catalog|CacheProfile|Sync|LocalSendV2|PermissionBoundaries|FilesAndRecovery|SourceChange|ConfigAndDiscovery)' \
    ./internal/core ./daemon ./acl ./transport/localsend
sh .github/scripts/check-sdk.sh 2038bdf5f101550002891db3c08457cd4b2fe8f5
INTEROP_RACE=1 go -C experiments/interop test -race -count=1 -timeout=12m ./...
