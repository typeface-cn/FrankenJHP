# Changelog

All notable changes to FrankenJHP are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/), versions use
[semantic versioning](https://semver.org/).

## 0.1.1 — 2026-12-21

JHP now runs **inside** the Caddy process, the way FrankenPHP runs PHP — the
FastCGI/supervised-child model of 0.1.0 is still available as `engine fpm`.

### Added

- `embed/`: cgo binding that `dlopen()`s `libjhp` (the JHP embedding library,
  Windows `libjhp.dll`) and drives one V8 isolate per worker. Built with
  `-tags jhp_embed`; without the tag the binary is exactly 0.1.0.
- Caddyfile directives `engine auto|embedded|fpm`, `app_root`, `bundle`.
- `engine auto` falls back to the supervised FastCGI runtime when `libjhp`
  cannot be loaded; `engine embedded` fails provisioning instead of silently
  degrading.
- Lazy engine start on the first request when the site root is only known per
  request, with the failure surfaced as 502 for templates while static files
  keep being served.
- `scripts/smoke.sh --embedded` end-to-end variant; `build/linux.sh EMBED=1`
  and `build/windows.ps1 -Embed` produce release archives that carry
  `libjhp.*` and `jhp-embed.cjs`.

### Changed

- Default execution model is now in-process (`engine auto`); no `jhp-fpm` child
  process, no FastCGI hop, `SAPI` reports `embed`.
- `binary` is only read in `engine fpm` mode and logs a warning when set while
  the embedded engine is active.

## 0.1.0 — 2026-12-21

First release: JHP served the FrankenPHP way — one binary, one Caddyfile.

### Added

- `http.handlers.jhp_server` Caddy module: owns `.jhp` requests, the
  front-controller fallback and static-file dispatch, registered before
  `file_server`.
- Caddyfile directives `root`, `index`, `binary`, `fpm`, `workers`, `ini`, `env`,
  `watch`, `early_hints`, `max_body`.
- Supervised `jhp-fpm` lifecycle: endpoint selection,启动, health wait, restart,
  cleanup — unix socket for a single worker, TCP loopback for `workers > 1` and
  on Windows.
- Built-in minimal FastCGI client (connection pool, `FCGI_KEEP_CONN`, stdin
  streaming, hop-by-hop header filtering).
- 103 Early Hints generated from the `<link href>` / `<script src>` references in
  an HTML response (same-origin absolute paths only, at most 6).
- File watcher (`watch`) that restarts the runtime on `.jhp` / `.ini` / `.html`
  changes, with rollback to the previous runtime if the new one never becomes
  ready.
- Request retry across a restart window so a reload does not surface as 502.
- `internal/fakefpm` + `cmd/fakefpm`: a tiny FastCGI responder so tests and CI
  can exercise the whole HTTP path without Node or a JHP checkout.
- `build/linux.sh`, `build/windows.ps1`, `scripts/smoke.sh`,
  `scripts/smoke.ps1`, and GitHub Actions workflows for both platforms.
- `frankenjhp version` reports the FrankenJHP version and the Caddy build it is
  based on.

### Fixed

- The supervised child is started with `exec.Command`, not
  `exec.CommandContext`: a `caddy.Context` is done once provisioning ends, which
  killed every runtime started by a watched reload (`signal: killed`).
- The FastCGI endpoint is re-pointed after a reload instead of dialing the dead
  port.
- `SCRIPT_NAME` is the request path relative to the site root (CGI semantics);
  `SCRIPT_FILENAME` carries the disk path, and `PATH_INFO` is filled for the
  front-controller case, so templates can route on the URL.
- `parseCGIResponse` allocates its header map, so a zero-value response cannot
  panic.
- The watcher starts lazily on the first request when the site root comes from
  the Caddyfile `root` directive (placeholders are only resolvable per request).
- `CaddyModule` uses a pointer receiver, so `go vet` no longer warns about
  copying the module's locks.
