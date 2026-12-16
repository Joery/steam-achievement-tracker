#!/usr/bin/env python3

import re
import sys

def version_key(version):
    match = re.fullmatch(
        r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)"
        r"(?:-([0-9A-Za-z]+(?:[.-][0-9A-Za-z]+)*))?",
        version,
    )
    if match is None or len(version) > 128:
        raise ValueError(f"Invalid SAT version: {version!r}")
    major, minor, patch, prerelease = match.groups()
    identifiers = tuple(
        (0, int(part)) if part.isdigit() else (1, part)
        for part in prerelease.split(".")
    ) if prerelease else ()
    return int(major), int(minor), int(patch), prerelease is None, identifiers

if __name__ == "__main__":
    try:
        candidate, current = map(version_key, sys.argv[1:])
    except ValueError as exc:
        sys.exit(str(exc))
    print("true" if candidate > current else "false")
