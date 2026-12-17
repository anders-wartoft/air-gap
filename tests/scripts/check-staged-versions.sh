#!/bin/sh

if ! go_source=$(git show :src/version/version.go); then
    echo "Warning: could not read staged Go version; version comparison skipped." >&2
    exit 0
fi
if ! pom=$(git show :java-streams/pom.xml); then
    echo "Warning: could not read staged Java version; version comparison skipped." >&2
    exit 0
fi

go_version=$(printf '%s\n' "$go_source" | sed -n 's/^var GitVersion = "\([^"]*\)"$/\1/p')
java_version=$(printf '%s\n' "$pom" | sed -n 's/^  <version>\(.*\)<\/version>$/\1/p')
case "$go_version:$java_version" in
    :*|*:) echo "Warning: could not determine staged Go or Java version; version comparison skipped." >&2 ;;
    *'
'*) echo "Warning: multiple staged Go or Java versions found; version comparison skipped." >&2 ;;
    *) if [ "$go_version" != "$java_version" ]; then
        echo "Warning: staged versions differ: Go=$go_version, Java=$java_version." >&2
    fi ;;
esac
