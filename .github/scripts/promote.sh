#!/usr/bin/env bash
set -euo pipefail

case "$CHANNEL" in
    latest)
        selected=$(gh api "repos/$GITHUB_REPOSITORY/releases/latest" --jq '.id')
        ;;
    beta)
        selected=$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" \
            --jq '.[] | select(.prerelease and (.draft | not)) | {id,published_at}' \
            | jq -s -r 'if length == 0 then "" else max_by([.published_at,.id]).id end')
        ;;
    *) echo 'Unknown release channel' >&2; exit 1 ;;
esac
if [[ "$selected" != "$RELEASE_ID" ]]; then
    echo "Release is not the newest $CHANNEL release"
    exit 0
fi
docker buildx imagetools create --tag "$IMAGE:$CHANNEL" "$IMAGE@$DIGEST"
