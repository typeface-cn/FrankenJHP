# Changelog

All notable changes to FrankenJHP are recorded here. The format follows
[Keep a Changelog](https://keepachangelog.com/), versions use
[semantic versioning](https://semver.org/).

## 未发布 — 编译期选运行时（JHP-QuickJS / JHP）

`libjhp` 有两个上游实现，导出同一套 C ABI，但打包方式和 `jhp-fpm` 的目录布局不同。现在由
build tag 选一个，默认是 `typeface-cn/JHP-QuickJS`。

### 新增

- **`-tags jhp_v8` 切换到 `typeface-cn/JHP`（Node/V8）**；不带这个 tag 就是
  `typeface-cn/JHP-QuickJS`（QuickJS 链在 `libjhp` 里，无 JS 包）。两个 tag 同时给会在编译期
  报 `undefined: pick_one_runtime_flavour__…` —— 不设"上一次构建"这种隐式默认，也不允许一个
  二进制同时对准两个库。
- `runtime_flavor.go` 把两边的差异收在一张表里：库文件名、`ext/` 目录、是否要
  `jhp-embed.cjs`、`jhp-fpm` 参数拼法、worker 能否共享 unix socket。`module.go`/`process.go`
  里不再有 "libnode"、"jhp-embed.cjs"、`--listen` 这类硬编码。
- `frankenjhp version` 多一行 `jhp runtime: <name> (<summary>)`，启动日志有
  `"runtime":"jhp-quickjs"`。build tag 在运行时没有任何痕迹，只能让二进制自己报。
- `build/linux.sh` 支持 `FLAVOR=v8`（产物名带 `-v8`），`build/windows.ps1` 支持
  `-Flavor v8`；`scripts/smoke.sh` 支持 `JHP_FLAVOR=v8`，`scripts/smoke.ps1` 支持
  `-Flavor v8`。打包时按 flavor 收依赖：QuickJS 包带 `libjhp.so` + `jhp8ts.so` + `ext/` +
  `jhp-fpm`，V8 包带 `libjhp` + libnode + `jhp-embed.cjs`。
- `flavor_test.go`：`fpmArgs` 的两种拼法、`-w` 恒传、V8 才有 docroot/bundle、`resolveBundle`
  的搜索顺序、`missingFiles`、`extAdvisory`、`layoutHint`。CI 另跑一遍
  `-tags jhp_embed,jhp_v8` 的 build + test，并断言"两个 tag 同时给必须编译失败"。

### 变更

- **`jhp-fpm` 一律用 `-l` / `-w` / `-c`**（JHP-QuickJS 的拼法），V8 flavor 也是。之前传的是
  `--listen` / `--workers` / `--docroot`，JHP-QuickJS 的 `jhp-fpm` 不认识就**静默忽略**，
  监听回落到 `jhp.fpm.listen`（`127.0.0.1:9000`），于是 `engine fpm` 永远等不到自己的端点：
  `jhp-fpm exited before it started listening`，Caddy 从未开始监听，还留下 `ppid=1` 的孤儿。
  参数名对齐后 `engine fpm` 才第一次真正能用（见下面"停止"一条）。
- **`-w` 永远显式传，包括 `workers 1`**。`jhp-fpm` 自己的默认不是 1（未配置时 2 个进程，
  配了 `jhp.fpm.max_children` 就按它），省掉这个 flag 等于让站点比配置里写的更大。
- `workers > 1` 不再无条件改走 TCP 回环：QuickJS 的 `jhp-fpm` 是 master 先 `listen` 再 fork，
  worker 继承同一个 fd，unix socket 在多 worker 下可用（实测 `-w 2` 起两个进程、
  socket 一个、请求全 200）。只有 Windows 和 V8 flavor（worker 各自 listen）才回退 TCP。
- `bundle` 在 QuickJS flavor 上配了就报错，不再是一条"看着有用、实际没人读"的配置；
  `ext/` 缺失的告警只在 `engine embedded`（或 `auto` 且真能内嵌）时出现 —— 托管模式下
  扩展由 `jhp-fpm` 按自己的 `jhp.ini` 加载。

### 修正

- **`engine fpm` 能起来却停不掉（P1-2 的宿主侧一半）**：`jhp-fpm` 把 `SIGTERM` 装成
  `signal(SIGTERM, on_signal)`（glibc 含 `SA_RESTART`），主循环的 `accept()` 被自动重启，
  `g_stop` 永不生效。FrankenJHP 现在把 `SIGTERM` 和随后的 `SIGKILL` 都发给
  **整个进程组**（`syscall.Kill(-pid, …)`，`Setpgid` 本来就有），不再只杀 master 而把
  worker 留成孤儿；`cmd.WaitDelay` 兜住"worker 继承 `cmd.Stdout` 管道导致 `cmd.Wait()` 永不
  返回"——这正是之前 Ctrl-C 后 Caddy 卡住 10 秒以上、`shutdown complete` 不出现的原因。
  实测：`SIGTERM` → 5 秒（等 `jhp-fpm` 那 5 秒无望的宽限）→ 整组杀掉 → `shutdown complete`、
  `exit_code 0`、无残留进程、临时 socket 目录被清掉。上游把 `jhp_fpm.c` 的信号处理改成
  "置标志 + 打断 accept" 之后，这 5 秒宽限自然消失。
- `examples/public/index.jhp` 用 `typeof php_sapi_name === 'function'` 兜底：QuickJS 的
  prelude 没有这个函数，示例站首个请求直接 502，README 的"快速开始"跟着一起坏。
  现在两种 flavor 都能渲染（V8 下仍打印真实的 SAPI 名）。

## 未发布 — 全量审查修复

`CODE-REVIEW-0.1.3.md` 里 1 条 P1、5 条 P2、10 条 P3 全部修完，`regress_test.go` 与
`embed/pool_close_test.go` 逐条锁住。

### 修正

- **Windows CI 现在真的跑内嵌引擎的测试**：这个 job 本来就会下载 JHP 发行包（`libjhp.dll`
  + `jhp8ts.dll` + `jhp-embed.cjs`），但 `go test ./...` 在下载之前跑，所以 `embed` 包的
  用例一直 `Skip`。加一步 `go test -tags jhp_embed ./embed/`，设 `JHP_LIBRARY`/`JHP_BUNDLE`，
  跑「N workers = N 线程」「单 worker 每请求干净 realm」「Close 后拒绝」「关闭时排队作业不
  悬挂」这四条——也就是这一轮改动里唯一没有运行时证据的那部分。
- **Windows smoke 验证内嵌 `watch`**：`smoke.ps1 -Embedded` 之前只请求页面，从不改模板，
  所以「watch 在内嵌模式下是空操作」这种状态也能一路绿。现在会改动 `index.jhp`、等日志里
  出现第二条 `embedded JHP engine ready`（= 池被重建），再断言页面仍是 200。
- **CI 覆盖 P1**：`scripts/smoke.sh` 与 `scripts/smoke.ps1` 各加一条 `engine fpm` + 外部
  `fakefpm` 端点用例。这是唯一「没有 runtimeProcess」的形态，也是 P1 唯一能在 CI 复现的
  路径——撤掉修复后这条断言立刻变红（本地已验证）。
- **Windows smoke 留孤儿进程**：`Stop-Process -Force` 只杀 frankenjhp 本身，它是被强杀的，
  `Cleanup` 不会执行，托管的 `jhp-fpm`（及其 cluster worker）就留成了孤儿——CI 日志收尾
  处的 `Terminate orphan process: jhp-fpm` 两次正是这么来的。改成 `taskkill /T`，杀整棵
  进程树，失败再回退 `Stop-Process`。
- **`engine fpm` + 外部端点必崩（P1）**：`roundTrip` 无条件读 `f.proc.Addr()`，而外部端点
  模式下没有 `proc`。每个模板请求都在写出响应头之前 panic，客户端看到空回复。现在只对
  自管子进程重定向端点，`serveScript` 的守卫也从「没有 proc 且没配 fpm」改为「既没有
  proc 也没有 client」。
- **`engine auto` 在站点级 `root *` 下不降级（P2）**：`root` 来自 Caddyfile 指令时文档根
  要到首个请求才知道，懒启动失败只写日志、不回退，README 自己给的配置在缺 `libjhp` 时
  502。`Provision` 里建进程与客户端的一段抽成 `startFastCGI`，懒启动失败且 `engine auto`
  时调用它；它用独立的 `context.Background()`+30s，因为 Caddy 的 provision context 此时
  已取消，直接传进去会让 `waitReady` 立即返回 `ctx.Err()`。
- **池化连接被对端关闭后不重试（P2）**：运行时重启或空闲回收后，池里留着的死连接让下一个
  请求直接 502。`Do` 现在记录连接是否来自池，复用的连接在收到任何 STDOUT 之前失败就新拨
  一次重试一次；超时不重试（请求可能已经执行过，重放比失败更糟）。
- **`watch` 在 embedded 模式无效（P2）**：watcher 的启动条件依赖 `f.proc`，内嵌分支提前
  `return` 后它永不启动，且没有一条日志。现在两种引擎都起 watcher，通过 `reloadEngine`
  分派：内嵌引擎先用新配置建新池、成功后再关旧池（同样带回滚），子进程模式走 `Reload`。
  `f.runner` 的读写统一由 `runnerMu` 加锁。
- **`watch` 重启失败不回滚（P2）**：`Reload` 原本先停旧进程再起新的，新进程起不来就什么
  都不剩。改成先在新端点上起替代进程，成功后再 retire 旧的；失败则恢复旧端点与旧进程。
  另外 watcher 重启后必须 `client.SetEndpoint(proc.Addr())`，否则连接池还指着已退役的端口。
- **`EnginePool` 关闭时已排队的请求永久悬挂（P2）**：worker 收到 quit 就直接 `return`，
  排队的 job 没人 `close(j.done)`，`Exec` 无限等待。worker 退出前 drain 队列并置
  `ErrClosed`，`Exec` 的等待也加上 `<-p.quit` 出口。
- `OpenLibrary` 在符号缺失时 `dlclose`/`FreeLibrary`，不再泄漏句柄（P3）。
- `Load()` 保留首个候选的错误，显式 `JHP_EMBED_LIBRARY` 指错时能看到自己的路径（P3）。
- 103 Early Hints 改为在模板已有的 `Link` 之后追加，103 之后恢复模板的原值（P3）。
- HEAD 请求补 `Content-Length`，FastCGI 与内嵌两条出口合并到 `writeBody`（P3）。
- `fakefpm.Server.Close()` 关闭活跃连接再等待，空闲 keep-alive 不再让它挂死（P3）。
- `parseSize` 先剥 `B` 再判 `K/M/G`，`1KB`/`512MB`/`1KiB` 都能用，并加了溢出检查（P3）。
- `logWriter` 的缓冲加上限（64 KiB 强制切行、保留 4 KiB 尾部），无换行的巨量输出不再线性
  吃内存（P3）。
- `pickEndpoint` 的 TOCTOU：TCP 端点最多 3 次「选端口 → 起 → 等就绪」，`waitReady` 超时
  返回可识别的 `errNotListening`（P3）。
- `watchStop` 改成 Provision 创建、Cleanup 关闭的 channel，watcher 启动前先检查是否已关闭，
  模块卸载后不会再拉起孤儿进程（P3）。
- Windows 的 `jhp_last_error` 改成 thread-local，并发加载不会互相覆盖错误文本（P3）。
- 解析 `END_REQUEST` 的 `appStatus`/`protocolStatus`：协议级失败直接报错；已有 STDOUT 响应
  时以响应为准（JHP 的错误路径正是 `appStatus=1` + 一个完整的 500 页面，不能把它当 502）；
  只有「没有任何响应体且 `appStatus != 0`」才报错并附 stderr（P3）。
- README 的 `max_body` 默认值从 `32M` 修正为代码里的 `8M`，`watch` 说明补上两种引擎的
  行为（P3 之外发现的文档不一致）。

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
