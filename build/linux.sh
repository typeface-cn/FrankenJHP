#!/usr/bin/env bash
# Builds FrankenJHP for Linux and packs a release tarball next to the binary.
#
#   build/linux.sh                 # host arch, build/bin/linux-<arch>
#   build/linux.sh amd64 arm64     # several arches
#   NO_PACKAGE=1 build/linux.sh    # binary only, no dist/*.tar.gz
#   EMBED=0 build/linux.sh         # skip the cgo bridge (plain Go, fpm only)
#   FLAVOR=v8 build/linux.sh       # target typeface-cn/JHP (Node/V8) instead of
#                                  # the default typeface-cn/JHP-QuickJS
#
# The cgo bridge is compiled in by default: libjhp.so is dlopen()ed inside the
# Caddy process, which is the shipping shape. EMBED=0 exists for machines with
# no C++ toolchain, where the server still runs and supervises jhp-fpm.
#
# FLAVOR picks the runtime the bridge is compiled against: `quickjs` (default,
# -tags jhp_embed) or `v8` (-tags jhp_embed,jhp_v8). It changes both the tag and
# what the tarball carries — a QuickJS install is self-contained, a V8 one also
# needs libnode and jhp-embed.cjs.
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
flavor=${FLAVOR:-quickjs}
case "$flavor" in
quickjs) embed_tags=jhp_embed ;;
v8) embed_tags=jhp_embed,jhp_v8 ;;
*)
	echo "FLAVOR must be quickjs or v8, not $flavor" >&2
	exit 2
	;;
esac
host_arch=$(go env GOARCH)

echo "==> frankenjhp ${version} (${commit}) flavor ${flavor}"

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
			go build -tags "$embed_tags" -trimpath -ldflags "-s -w" -o "$out/frankenjhp" ./cmd/frankenjhp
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
		# Search order puts the flavor's own build tree first; the JHP paths
		# stay as a fallback because a V8 tarball is often packed from a tree
		# that only has the released runtime.
		found_lib=0
		for lib in libjhp.so \
			../JHP-QuickJS/build/bin/libjhp.so \
			../jhp/build/bin/libjhp.so \
			../jhp/build/embed/libjhp.so \
			../jhp/dist/linux/libjhp.so; do
			if [ -f "$lib" ]; then cp "$lib" "$dir/"; found_lib=1; break; fi
		done
		if [ "$found_lib" = "0" ]; then
			echo "    note: libjhp.so not found in this tree; take it from a JHP release and put it next to frankenjhp"
		fi
		if [ "${flavor}" = "quickjs" ]; then
			# Runtime library loaded by libjhp; without it dlopen fails with
			# "libjhp8ts.so: cannot open shared object file".
			for helper in libjhp8ts.so ../JHP-QuickJS/build/bin/libjhp8ts.so \
				../jhp/build/bin/libjhp8ts.so jhp8ts.so ../jhp/dist/linux/jhp8ts.so; do
				if [ -f "$helper" ]; then cp "$helper" "$dir/"; break; fi
			done
			# ext/ is loaded from app_root, so shipping it makes the tarball
			# usable without a JHP source tree.
			for extdir in ../JHP-QuickJS/build/bin/ext ../jhp/build/bin/ext; do
				if [ -d "$extdir" ]; then cp -r "$extdir" "$dir/"; break; fi
			done
			cp ../JHP-QuickJS/build/bin/jhp-fpm "$dir/" 2>/dev/null || true
			cp ../JHP-QuickJS/build/bin/jhp.ini "$dir/" 2>/dev/null || true
		else
			found_bundle=0
			for bundle in jhp-embed.cjs ../jhp/build/embed/jhp-embed.cjs ../jhp/dist/linux/jhp-embed.cjs; do
				if [ -f "$bundle" ]; then cp "$bundle" "$dir/"; found_bundle=1; break; fi
			done
			if [ "$found_bundle" = "0" ]; then
				echo "    note: jhp-embed.cjs not found; the V8 flavor cannot start without it"
			fi
			for helper in jhp8ts.so libnode.so.108 libjhp8ts.so; do
				for cand in "$helper" "../jhp/build/bin/$helper" "../jhp/dist/linux/$helper"; do
					if [ -f "$cand" ]; then cp "$cand" "$dir/"; break; fi
				done
			done
		fi
	fi
	mkdir -p "$dir/examples"
	cp -r examples/public examples/Caddyfile "$dir/examples/"
	mkdir -p dist
	suffix=""
	[ "$flavor" = "v8" ] && suffix="-v8"
	tar -C "$stage" -czf "dist/frankenjhp-${version}-linux-${arch}${suffix}.tar.gz" "frankenjhp-${version}-linux-${arch}"
	rm -rf "$stage"
	echo "    dist/frankenjhp-${version}-linux-${arch}${suffix}.tar.gz"
done

echo "==> done"
