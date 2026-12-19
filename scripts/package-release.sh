#!/bin/sh
# Builds the release archives for one version tag.
#
#   scripts/package-release.sh v0.8.0 dist
#
# Writes dist/cheesedb_<version>_<os>_<arch>.tar.gz for macOS and Linux (arm64
# and amd64), and dist/checksums.txt with the SHA-256 of each. Each archive
# holds the cheesedb program, LICENSE and README.md at its top level.
# The program is built with the standard library only and no cgo, so one
# machine builds all four. Run it from the repository root. The output
# folder must be new or empty, so two versions never mix.
set -eu

if [ $# -ne 2 ]; then
  echo "usage: scripts/package-release.sh <tag, such as v0.8.0> <output folder>" >&2
  exit 1
fi
tag=$1
out=$2

# The whole tag must be vX.Y.Z or vX.Y.Z-suffix on ONE line. (grep -x alone
# checks each line, so a tag with a line break in it is refused separately.)
if [ "$(printf '%s' "$tag" | wc -l | tr -d ' ')" != 0 ] ||
   ! printf '%s\n' "$tag" | grep -qxE 'v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?'; then
  echo "not a release tag (expected the form v0.8.0 or v0.8.0-rc1)" >&2
  exit 1
fi
version=${tag#v}

mkdir -p "$out"
if [ -n "$(ls -A "$out")" ]; then
  echo "$out is not empty: use a new folder so versions do not mix" >&2
  exit 1
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export COPYFILE_DISABLE=1   # macOS tar: leave out extended attributes

for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64; do
  os=${target%/*}
  arch=${target#*/}
  dir="$work/$os-$arch"
  mkdir "$dir"
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch \
    go build -trimpath -ldflags "-s -w -X main.builtVersion=$tag" \
    -o "$dir/cheesedb" ./cmd/cheesedb
  cp LICENSE README.md "$dir/"
  tar -C "$dir" -czf "$out/cheesedb_${version}_${os}_${arch}.tar.gz" cheesedb LICENSE README.md
done

if command -v shasum >/dev/null 2>&1; then
  sha256() { shasum -a 256 "$@"; }
else
  sha256() { sha256sum "$@"; }
fi
(cd "$out" && sha256 ./*.tar.gz | sed 's| \./| |' > checksums.txt)
echo "wrote $(ls "$out"/*.tar.gz | wc -l | tr -d ' ') archives and checksums.txt in $out"
