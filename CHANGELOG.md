# Changelog

All notable changes to FrankenJHP are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/), versions use
[semantic versioning](https://semver.org/).

## 0.1.3 — 2026-12-21

内嵌引擎的 worker 真正变成线程，请求上下文真正独立：

- **一个 worker 一个 OS 线程**。worker 在自己的 goroutine 里 `runtime.LockOSThread()`，
  isolate 的创建、每次 `exec`、销毁都发生在同一条线程上。之前 engine 在任一 goroutine
  里直调，Go 调度器可以把同一次请求的前后两半放到不同线程，而 V8 isolate 是线程亲和的。
- **每请求一个 realm**。JHP 侧 `Runtime` 现在各自持有一个 `vm.createContext()` 出的
  realm，模板里的 `globalThis.x = …` 只活到本次请求结束；编译缓存仍跨请求共享，命中时
  只把生成的函数体重绑到本请求的 realm（`compiled.bind(context)`）。
- `workers` 默认值从 1 改为 `runtime.NumCPU()`，与 FrankenPHP 的 num_workers 一致。
- `EnginePool.Threads()` 报告每个 worker 的 OS 线程号，启动日志里带 `threads` 字段，
  `scripts/smoke.sh --embedded` 断言「线程数 == worker 数」。
- `embed/pool_test.go`：worker 数等于线程数、40 个并发请求全对、单 worker 连跑三次
  请求 `globalThis` 不串、Close 后拒绝新请求。
- `scripts/smoke.ps1` 增加 `-Embedded`：和 `smoke.sh --embedded` 对齐，断言
  「线程数 == worker 数且互不相同」、12 个并行请求全 200、SAPI 报 `embed`。Windows CI
  现在用一份 JHP win64 包跑两遍冒烟（fpm + 进程内），普通 push 会从 JHP 最新 release
  取包，取不到就跳过而不是失败。

### 修正

- Linux CI 的 `smoke test (fake runtime)` 报 `scripts/smoke.sh: Permission denied`
  （exit 126）：git 只存 mode 位，Windows 上的 checkout / 网页上传都会把 `.sh` 存成
  100644，`./scripts/smoke.sh` 因此不可执行。workflow 改成 `bash scripts/smoke.sh`、
  `bash build/linux.sh`，不依赖执行位；README 的示例同步改成 `bash <脚本>`。

### 变更

- **发布构建默认带 `-tags jhp_embed`**：`build/linux.sh` 的 `EMBED` 默认 1（`EMBED=0` 关），
  `build/windows.ps1` 默认开 cgo（`-NoEmbed` 关，`-Embed` 保留为空操作）。之前两个脚本
  都得显式开关，于是 CI 发出去的 zip 里 `embed` 是 stub，`engine auto` 永远走 fpm。
- 压缩包现在同时带 `libjhp.*` 与 `jhp-embed.cjs`（之前在树里找不到库时只拷 exe，包里
  缺 bundle）。
- 跨架构（`build/linux.sh amd64 arm64` 的 arm64）自动退回纯 Go 构建并打 note。
- `frankenjhp version` 增加一行 `embed support: yes|no`，CI 的 pack release 步骤解开压缩包
  断言这一行 —— build tag 运行时没有痕迹，只能问二进制自己。
- `engine embedded` 在没编 cgo 的二进制上不再静默降级成 fpm（之前会去报"找不到 jhp-fpm"），
  provision 阶段直接给出 rebuild 提示；`engine auto` 才允许降级并 warn。

### 修正

- `windows.yaml` 的 step 名 `smoke test (real JHP runtime: fpm + in-process)` 里带
  `": "`，YAML 会把它读成嵌套映射，整份 workflow 判语法错（GitHub 报 line 93）。
  改成加引号的标量。
- 新增 `scripts/check-workflows.py`：用真 YAML 解析器检查 workflow，逐条列出 step，
  解析失败时打印行列并以非 0 退出。上一个版本的「校验」把 stderr 吞了，误报成了
  pyyaml 缺失，才有这次失败。

## 0.1.2 — 2026-12-21

Windows 上的加载路径更硬：`libjhp.dll` 的依赖解析不再只靠宿主进程的 PATH。

### Fixed

- Windows 分支的 `jhp_dlopen` 先用 `LoadLibraryA`，失败（典型是 126 = 依赖缺失）
  后改用 `LoadLibraryExA(..., LOAD_WITH_ALTERED_SEARCH_PATH)` 以库自身目录为
  搜索基准重试，因此 `jhp8ts.dll` 与 `libjhp.dll` 同目录就能被找到，即使该目录
  不在 PATH 上。两次都失败时保留信息量更大的错误码交给 `jhp_last_error`。
- `scripts/smoke.ps1`：穿越检查原先用 `-like "*[fonts]*"`（`[]` 在 PowerShell
  里是字符集通配，凡是含 f/o/n/t/s 的页面都会误报），且 `Invoke-WebRequest`
  会在请求发出前把 `../` 规范化掉。改为 `TcpClient` 发送原始请求，再用
  `-match '(?i)\[fonts\]'` 匹配字面量。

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
