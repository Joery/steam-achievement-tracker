#!/usr/bin/env bash
set -euo pipefail

version=${RELEASE_TAG#v}
core='(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'
if [[ ! "$version" =~ ^${core}(-[0-9A-Za-z]+([.-][0-9A-Za-z]+)*)?$ ]] || (( ${#version} > 128 )); then
    echo 'Use a release tag such as 1.0.0 or 1.0.0-beta.1' >&2
    exit 1
fi

case "$PRERELEASE" in
    true) channel=beta ;;
    false)
        if [[ ! "$version" =~ ^${core}$ ]]; then
            echo 'Stable releases require a semantic version' >&2
            exit 1
        fi
        channel=latest
        ;;
    *) echo 'Invalid prerelease flag' >&2; exit 1 ;;
esac

image="ghcr.io/${GITHUB_REPOSITORY,,}"
printf 'image=%s\nversion=%s\nchannel=%s\n' "$image" "$version" "$channel" >> "$GITHUB_OUTPUT"
