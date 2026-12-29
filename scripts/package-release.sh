#!/usr/bin/env bash
# Package the portable Nix output, including the static dependencies' licenses.
set -euo pipefail

output=${1:?expected a portable package directory}
tag=${2:?expected a vX.Y.Z tag}
arch=$(uname -m)
case "$arch" in
x86_64) arch=amd64 ;;
aarch64) arch=arm64 ;;
*)
  echo "Unsupported architecture: $arch" >&2
  exit 1
  ;;
esac
version=$("$output/bin/ichnora" version)
if [[ ! $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ || v${version%% *} != "$tag" ]]; then
  printf 'Tag %s does not match binary version %s\n' "$tag" "$version" >&2
  exit 1
fi
for file in LICENSE THIRD_PARTY_NOTICES.txt LICENSES/{musl-COPYRIGHT,zlib-LICENSE,GCC-COPYING3,GCC-COPYING.RUNTIME}.txt; do
  test -s "$output/share/doc/ichnora/$file"
done
name="ichnora-$tag-linux-$arch"
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime=@0 \
  --transform="s,^,$name/," -czf "$name.tar.gz" -C "$output" bin/ichnora share/doc/ichnora
