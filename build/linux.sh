#!/usr/bin/env bash
# Builds FrankenJHP for Linux and packs a release tarball next to the binary.
#
#   build/linux.sh                 # host arch, build/bin/linux-<arch>
#   build/linux.sh amd64 arm64     # several arches
#   NO_PACKAGE=1 build/linux.sh    # binary only, no dist/*.tar.gz
#   EMBED=0 build/linux.sh         # skip the cgo bridge (plain Go, fpm only)
#
# The cgo bridge is compiled in by default: libjhp.so is dlopen()ed inside the
# Caddy process, which is the shipping shape. EMBED=0 exists for machines with
# no C++ toolchain, where the server still runs and supervises jhp-fpm.
#
# The bridge is only built for the host architecture. Cross-compiling cgo needs
# a matching C++ cross toolchain *and* a libjhp.so built for the target, so a
# foreign arch falls back to the plain Go build and says so.
set -euo pipefail

cd "$(dirname "$0")/.."
version=$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\(.*\)"/\1/p' module.go | head -1)
: "${version:=0.0.0}"
arches=${*:-$(go env GOARCH)}
commit=${GITHUB_SHA:-$(git rev-parse --short HEAD 2>/dev/null || echo unknown)}
want_embed=${EMBED:-1}
host_arch=$(go env GOARCH)

echo "==> frankenjhp ${version} (${commit})"

for arch in $arches; do
	out="build/bin/linux-${arch}"
	mkdir -p "$out"
	echo "--- linux/${arch}"

	embed=$want_embed
	if [ "$embed" = "1" ] && [ "$arch" != "$host_arch" ]; then
		echo "    note: linux/${arch} built without jhp_embed (needs a C++ cross toolchain and a target-arch libjhp.so)"
		embed=0
	fi

	if [ "$embed" = "1" ]; then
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
	if [ "$embed" = "1" ]; then
		# The engine is a separate shared object by design: swap it for a new JHP
		# without rebuilding the server. A missing file is not an error — the
		# binary also takes JHP_EMBED_LIBRARY / JHP_EMBED_BUNDLE at run time,
		# which is how a release built away from a JHP source tree still works.
		found_lib=0
		for lib in libjhp.so ../jhp/build/embed/libjhp.so ../jhp/dist/linux/libjhp.so; do
			if [ -f "$lib" ]; then cp "$lib" "$dir/"; found_lib=1; break; fi
		done
		found_bundle=0
		for bundle in jhp-embed.cjs ../jhp/build/embed/jhp-embed.cjs ../jhp/dist/linux/jhp-embed.cjs; do
			if [ -f "$bundle" ]; then cp "$bundle" "$dir/"; found_bundle=1; break; fi
		done
		if [ "$found_lib" = "0" ] || [ "$found_bundle" = "0" ]; then
			echo "    note: libjhp.so / jhp-embed.cjs not found in this tree; take them from a JHP release and put them next to frankenjhp"
		fi
	fi
	mkdir -p "$dir/examples"
	cp -r examples/public examples/Caddyfile "$dir/examples/"
	mkdir -p dist
	tar -C "$stage" -czf "dist/frankenjhp-${version}-linux-${arch}.tar.gz" "frankenjhp-${version}-linux-${arch}"
	rm -rf "$stage"
	echo "    dist/frankenjhp-${version}-linux-${arch}.tar.gz"
done

echo "==> done"
