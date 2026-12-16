#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

is_newer() {
    python3 "$script_dir/compare-versions.py" "$1" "$2"
}

channel_version() {
    local ref="$IMAGE:$1" result
    if result=$(docker buildx imagetools inspect "$ref" --format '{{json .Image}}' 2>&1); then
        jq -er '(.["linux/amd64"] // .).config.Labels["org.opencontainers.image.version"] | select(type == "string" and length > 0)' <<< "$result"
    else
        case "$result" in
            *"$ref: not found"*|*"$ref: manifest unknown"*|*"$ref: MANIFEST_UNKNOWN"*) return 0 ;;
            *) printf '%s\n' "$result" >&2; return 1 ;;
        esac
    fi
}

candidate_ref="$IMAGE@$DIGEST"
candidate_version="$VERSION"
is_newer "$candidate_version" "$candidate_version" >/dev/null

case "$CHANNEL" in
    latest)
        selected=$(gh api "repos/$GITHUB_REPOSITORY/releases/latest" --jq '.id')
        if [[ "$selected" != "$RELEASE_ID" ]]; then
            echo 'Release is not the selected latest release'
            exit 0
        fi
        docker buildx imagetools create --tag "$IMAGE:latest" "$candidate_ref"
        ;;
    beta)
        latest_version=$(channel_version latest)
        if [[ -n "$latest_version" ]]; then
            newer=$(is_newer "$latest_version" "$candidate_version")
            if [[ "$newer" == true ]]; then
                candidate_ref="$IMAGE:latest"
                candidate_version="$latest_version"
            fi
        fi
        ;;
    *) echo 'Unknown release channel' >&2; exit 1 ;;
esac

beta_version=$(channel_version beta)
if [[ -n "$beta_version" ]]; then
    newer=$(is_newer "$candidate_version" "$beta_version")
    if [[ "$newer" != true ]]; then
        echo "Keeping beta at $beta_version (candidate: $candidate_version)"
        exit 0
    fi
fi

docker buildx imagetools create --tag "$IMAGE:beta" "$candidate_ref"
echo "Updated beta to $candidate_version"
