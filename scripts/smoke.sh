#!/usr/bin/env bash
# End-to-end smoke test for FrankenJHP.
#
#   scripts/smoke.sh            # HTTP layer, using the bundled fake FastCGI responder
#   JHP_FPM="node ../jhp/bin/jhp-fpm" scripts/smoke.sh
#                               # same, but render real .jhp templates through JHP
#   scripts/smoke.sh --embedded # render through libjhp inside this process
#                               # (needs ../jhp/build/embed/libjhp.so, or
#                               #  JHP_EMBED_LIBRARY=/path/to/libjhp.so)
#
# Exits non-zero on the first failed assertion, so CI can rely on it.
set -euo pipefail

cd "$(dirname "$0")/.."
root=$(pwd)
embedded=0
if [ "${1:-}" = "--embedded" ]; then
	embedded=1
fi
port=${PORT:-30080}
work=$(mktemp -d)
pids=()

cleanup() {
	status=$?
	for pid in "${pids[@]:-}"; do
		kill "$pid" 2>/dev/null || true
	done
	if [ "$status" -ne 0 ]; then
		echo "--- server log ---" >&2
		tail -n 40 "$work/server.log" 2>/dev/null >&2 || true
	fi
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT INT TERM

echo "==> building"
mkdir -p build/bin
if [ "$embedded" = "1" ]; then
	go build -tags jhp_embed -o build/bin/frankenjhp ./cmd/frankenjhp
	lib=${JHP_EMBED_LIBRARY:-$root/../jhp/build/embed/libjhp.so}
	if [ ! -f "$lib" ]; then
		echo "smoke: libjhp not found at $lib (build it: ../jhp/build/embed.sh)" >&2
		exit 1
	fi
	export JHP_EMBED_LIBRARY="$lib"
else
	go build -o build/bin/frankenjhp ./cmd/frankenjhp
fi
go build -o build/bin/fakefpm ./cmd/fakefpm

backend=${JHP_FPM:-"$root/build/bin/fakefpm"}
if [ "$embedded" = "1" ]; then
	cat >"$work/Caddyfile" <<EOF
{
	admin off
	auto_https off
}

:$port {
	root * $root/examples/public

	jhp_server {
		engine embedded
		app_root $root/../jhp
		watch
		early_hints
		max_body 8M
	}

	file_server
}
EOF
else
cat >"$work/Caddyfile" <<EOF
{
	admin off
	auto_https off
}

:$port {
	root * $root/examples/public

	jhp_server {
		binary $backend
		watch
		early_hints
		max_body 8M
	}

	file_server
}
EOF
fi

const=""
[ "$embedded" = "1" ] && const="libjhp in-process"
echo "==> starting frankenjhp on :$port (backend: ${const:-$backend})"
./build/bin/frankenjhp run --config "$work/Caddyfile" --adapter caddyfile >"$work/server.log" 2>&1 &
pids+=($!)

for _ in $(seq 1 60); do
	if curl -fsS -o /dev/null "http://127.0.0.1:$port/app.css" 2>/dev/null; then
		break
	fi
	sleep 0.5
done

fail=0
check() { # check <label> <expected-status> <url> [substring]
	label=$1 want=$2 url=$3 needle=${4:-}
	body=$work/body.out
	code=$(curl -sS -o "$body" -w '%{http_code}' "$url" || echo 000)
	if [ "$code" != "$want" ]; then
		echo "FAIL $label: status $code, want $want ($url)" >&2
		fail=1
		return
	fi
	if [ -n "$needle" ] && ! grep -qF "$needle" "$body"; then
		echo "FAIL $label: body does not contain '$needle'" >&2
		sed -n 1,5p "$body" >&2 || true
		fail=1
		return
	fi
	echo "ok   $label ($code)"
}

if [ "$embedded" = "1" ]; then
	# The workers really are OS threads: one per isolate, each pinned.
	ready=$(grep -m1 'embedded JHP engine ready' "$work/server.log" 2>/dev/null || true)
	if [ -z "$ready" ]; then
		echo "FAIL workers: no 'embedded JHP engine ready' line" >&2
		fail=1
	else
		workers=$(printf '%s' "$ready" | grep -o '"workers":[0-9]*' | cut -d: -f2)
		list=$(printf '%s' "$ready" | grep -o '"threads":\[[0-9,]*\]' | cut -d: -f2)
		threads=0
		if [ -n "$list" ]; then
			threads=$(printf '%s' "$list" | tr -d '[]' | tr ',' '\n' | grep -c '^[0-9]*$')
		fi
		if [ -z "$workers" ] || [ "$workers" -lt 1 ]; then
			echo "FAIL workers: ready line has no worker count ($ready)" >&2
			fail=1
		elif [ "$threads" -ne "$workers" ]; then
			echo "FAIL workers: $workers workers but $threads threads ($ready)" >&2
			fail=1
		else
			echo "ok   workers are threads ($workers pinned OS threads)"
		fi
	fi
fi

base="http://127.0.0.1:$port"
if [ "$embedded" = "1" ]; then
	check "embedded render" 200 "$base/?name=smoke" "Hello, smoke!"
	check "embedded SAPI" 200 "$base/" "<code>embed</code>"
	check "extension stripped" 200 "$base/about" "About"
elif [ -n "${JHP_FPM:-}" ]; then
	check "template renders" 200 "$base/?name=smoke" "Hello, smoke!"
	check "extension stripped" 200 "$base/about" "About"
else
	check "template via runtime" 200 "$base/" "fake-fpm /index.jhp"
	check "extension stripped" 200 "$base/about" "fake-fpm /about.jhp"
fi
check "static asset" 200 "$base/app.css"
check "nested static asset" 200 "$base/assets/app.js"
check "front controller" 200 "$base/deep/link" 

code=$(curl -sS -o /dev/null -w '%{http_code}' -X POST -d 'a=1' "$base/")
[ "$code" = "200" ] && echo "ok   POST ($code)" || { echo "FAIL POST: $code" >&2; fail=1; }

code=$(curl -sS --path-as-is -o "$work/trav.out" -w '%{http_code}' "$base/../../../etc/passwd")
if grep -qE '^root:[^:]*:0:0:' "$work/trav.out"; then
	echo "FAIL traversal: served /etc/passwd" >&2
	fail=1
else
	echo "ok   traversal blocked ($code)"
fi

if [ "$fail" -ne 0 ]; then
	echo "smoke test: FAILED" >&2
	exit 1
fi
echo "smoke test: ok"
