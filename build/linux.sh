#!/usr/bin/env bash
# Builds FrankenJHP for Linux and packs a release tarball next to the binary.
#
#   build/linux.sh                 # host arch, build/bin/linux-<arch>
#   build/linux.sh amd64 arm64     # several arches
#   NO_PACKAGE=1 build/linux.sh    # binary only, no dist/*.tar.gz
#   EMBED=1 build/linux.sh         # cgo build: libjhp.so is dlopen()ed in-process
#                                  # (needs a C++ toolchain; put libjhp.so next to
#                                  # the binary or point JHP_EMBED_LIBRARY at it)
set -euo pipefail

cd "$(dirname "$0")/.."
version=$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\(.*\)"/\1/p' module.go | head -1)
: "${version:=0.0.0}"
arches=${*:-$(go env GOARCH)}
commit=${GITHUB_SHA:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}

echo "==> frankenjhp ${version} (${commit})"

for arch in $arches; do
	out="build/bin/linux-${arch}"
	mkdir -p "$out"
	echo "--- linux/${arch}"
	if [ "${EMBED:-0}" = "1" ]; then
		CGO_ENABLED=1 GOOS=linux GOARCH="$arch" \
			go build -tags jhp_embed -trimpath -ldflags "-s -w" -o "$out/frankenjhp" ./cmd/frankenjhp
	else
		CGO_ENABLED=0 GOOS=linux GOARCH="$arch" \
			go build -trimpath -ldflags "-s -w" -o "$out/frankenjhp" ./cmd/frankenjhp
	fi

	if [ "${NO_PACKAGE:-0}" = "1" ]; then
		continue
	fi
	stage=$(mktemp -d)
	mkdir -p "$stage/frankenjhp-${version}-linux-${arch}"
	dir="$stage/frankenjhp-${version}-linux-${arch}"
	cp "$out/frankenjhp" "$dir/"
	cp README.md "$dir/"
	if [ "${EMBED:-0}" = "1" ]; then
		# The engine is a separate shared object by design: swap it for a new JHP
		# without rebuilding the server.
		for lib in libjhp.so ../jhp/build/embed/libjhp.so; do
			if [ -f "$lib" ]; then cp "$lib" "$dir/"; break; fi
		done
	fi
	mkdir -p "$dir/examples"
	cp -r examples/public examples/Caddyfile "$dir/examples/"
	mkdir -p dist
	tar -C "$stage" -czf "dist/frankenjhp-${version}-linux-${arch}.tar.gz" "frankenjhp-${version}-linux-${arch}"
	rm -rf "$stage"
	echo "    dist/frankenjhp-${version}-linux-${arch}.tar.gz"
done

echo "==> done"
