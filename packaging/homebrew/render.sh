#!/bin/sh
# Renders the Homebrew formula of release X.Y.Z from its checksums.txt:
#
#   packaging/homebrew/render.sh X.Y.Z checksums.txt > files.rb
#
# Fails, printing nothing on stdout, when one of the four archives the
# formula names is missing from checksums.txt, listed twice, or listed with
# a malformed line.
set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 X.Y.Z checksums.txt" >&2
  exit 2
fi
version=$1
sums=$2
here=$(cd "$(dirname "$0")" && pwd)
if ! printf '%s\n' "$version" | grep -Eqx '(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)'; then
  echo "render: $version is not X.Y.Z" >&2
  exit 2
fi
[ -f "$sums" ] || {
  echo "render: no $sums" >&2
  exit 1
}

# The SHA-256 checksums.txt lists for files_<version>_<os>_<arch>.tar.gz.
digest() {
  name="files_${version}_$1.tar.gz"
  count=$(awk -v name="$name" '$2 == name' "$sums" | wc -l | tr -d ' ')
  if [ "$count" != 1 ]; then
    echo "render: checksums.txt has $count lines for $name" >&2
    exit 1
  fi
  found=$(awk -v name="$name" 'length($1) == 64 && $1 ~ /^[0-9a-f]+$/ && $0 == $1 "  " name { print $1 }' "$sums")
  if [ -z "$found" ]; then
    echo "render: checksums.txt has a malformed line for $name" >&2
    exit 1
  fi
  printf '%s' "$found"
}

darwin_arm64=$(digest darwin_arm64)
darwin_amd64=$(digest darwin_amd64)
linux_arm64=$(digest linux_arm64)
linux_amd64=$(digest linux_amd64)
sed -e "s/@VERSION@/$version/g" \
  -e "s/@SHA256_DARWIN_ARM64@/$darwin_arm64/g" \
  -e "s/@SHA256_DARWIN_AMD64@/$darwin_amd64/g" \
  -e "s/@SHA256_LINUX_ARM64@/$linux_arm64/g" \
  -e "s/@SHA256_LINUX_AMD64@/$linux_amd64/g" \
  "$here/files.rb.in"
