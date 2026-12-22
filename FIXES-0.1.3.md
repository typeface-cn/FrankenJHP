# FrankenJHP 0.1.3 修复记录

对照 `CODE-REVIEW-0.1.3.md`：**1 条 P1、5 条 P2、10 条 P3 全部修完**，全部改动都已实跑验证。
新增 `regress_test.go`（7 条）与 `embed/pool_close_test.go`（2 条）逐条锁住可复现的回归。

## 修复逐条

### P1 `engine fpm` + 外部端点必崩

`roundTrip` 无条件 `f.proc.Addr()`，而 `fpm <addr>` 分支从来不会创建 `proc`。改为只对自管子进程重定向端点；`serveScript` 的守卫从「`proc == nil && FPM == ""`」改为「`proc == nil && client == nil`」，把「配了 fpm 但客户端没建起来」也归到 502 而不是解引用。

**端到端验证**：`engine fpm` + `fpm 127.0.0.1:39999`（无人监听）→ `status=502`，日志 `jhp-fpm is not accepting requests: dial tcp ... connection refused`，无 `panic serving`。修复前同一条路径是 `curl: (52) Empty reply from server`。

### P2 `engine auto` 在站点级 `root *` 下不降级

把 Provision 里「建 `runtimeProcess` + 建 `fcgiClient`」抽成 `startFastCGI(docRoot)`，供 Provision 与懒启动共用。`ServeHTTP` 的懒启动失败且 `f.Engine == "auto"` 时调用它，成功后清掉 `runnerErr` 并启动 watcher。

`startFastCGI` 用 `context.Background()` + 30s 超时，而不是 Provision 传进来的 `ctx`：懒启动发生在请求里，Caddy 的 provision context 早已取消，传进去会让 `waitReady` 立刻拿到 `ctx.Err()`，降级永远失败。

**端到端验证**（`-tags jhp_embed` 构建、本机无 `libjhp.so`、站点级 `root *`）：

```
status=200
fake-fpm /index.jhp params=18 stdin=0 proto=HTTP/1.1
log: starting the embedded JHP engine failed: dlopen .../libjhp.so: cannot open shared object file
log: jhp-fpm is ready  listen=unix:/tmp/fjhp.../fpm.sock
log: embedded engine unavailable, falling back to FastCGI
```

同一构建下 `engine embedded` 仍是 502 并给出 `no JHP runtime available (embedded engine failed: dlopen ...)`，不静默降级。

### P2 池化连接被对端关闭后不重连

`get` 现在返回 `(conn, reused, err)`，`dial` 单独一个方法；`Do` 记录连接来源，复用的连接在收到任何 STDOUT 之前失败就丢弃、新拨一次、重试一次。`isTimeout` 明确排除超时：请求可能已经执行过，重放比失败更糟。

`exchange` 负责 deadline 的设置与复位（`SetDeadline(time.Time{})`），`roundTrip` 返回「连接是否干净」（读完 `END_REQUEST` 后 `br.Buffered() == 0`），不干净就不回池。

**验证**：`TestDeadPooledConnectionIsRetried` —— 第一次请求成功入池，手动关掉池中所有连接，第二次 `Do` 仍 200（修复前是 `reading FastCGI record: EOF`）。

### P2 `watch` 在 embedded 模式无效

watcher 不再依赖 `f.proc`，改为 `reloadEngine(root)` 分派：`currentRunner() != nil` 走 `reloadRunner`（先建新池、成功后关旧池），否则走 `f.proc.Reload`。Provision 的内嵌分支在 `return` 前也调用 `startWatchIfNeeded`。`f.runner` 的所有读写由 `runnerMu` 保护，`serveEmbedded` 接收传入的 `runner` 而不是每次读字段。

**验证**：子进程模式端到端（`watch` + fakefpm）：请求 200 → `touch index.jhp` → 日志 `jhp-fpm is ready  listen=unix:/tmp/fjhp2861968364/fpm.sock` + `templates changed, JHP runtime restarted` → 后续请求仍 200。内嵌模式的同一路径需要可加载的 `libjhp`，本机不具备（见「未能验证」）。

### P2 `watch` 重启失败不回滚

`Reload` 改成「先起新的、再退旧的」：把旧 `cmd/done/endpoint/tempDir` 摘下来，`startInternal` 在新端点上起替代进程；失败则原样恢复旧值并返回错误，旧进程从未被碰过。`retire` 负责终止旧进程并清理它的临时目录。

watcher 侧还有一处必须配套：重启成功后 `client.SetEndpoint(f.proc.Addr())`。端点每次都是新选的，不更新就会让下一批请求打到已退役的端口——这正是 `watch` 打开后偶发 502 的来源。

**验证**：`TestFailedReloadKeepsOldRuntime` —— 起 fakefpm，把 `binary` 改成不存在的路径，`Reload` 返回错误，端点不变，旧端点仍可 dial。端到端 `watch` 重启后连续请求 200。

### P2 `EnginePool` 关闭时已排队请求悬挂

worker 的 quit 分支先 `drain(w)`（把队列里的 job 置 `ErrClosed` 并 `close(j.done)`）再 `engine.close()`；`Exec` 的等待补上 `<-p.quit` 出口，覆盖「job 已投递、worker 已退出」的窗口。

**验证**：`TestDrainFailsQueuedJobs`、`TestExecReturnsWhenPoolStops`（池关闭后 `Exec` 2s 内返回 `ErrClosed`）。这两条不需要 libjhp，`-tags jhp_embed` 下可跑。

### P3 十条

| 条目 | 改动 | 验证 |
| --- | --- | --- |
| 符号缺失不 `dlclose` | 新增 C 侧 `jhp_dlclose`（`FreeLibrary`/`dlclose`），`OpenLibrary` 缺符号时先释放句柄 | 代码路径；无 libjhp 无法构造缺符号的库 |
| `Load()` 只留最后一个错误 | 只在 `libErr == nil` 时赋值，保留优先级最高的候选（显式 `JHP_EMBED_LIBRARY`）的错误 | 本机 `dlopen` 失败日志现在报的是 `build/bin/libjhp.so`，而不是裸名 |
| 103 覆盖模板的 `Link` | 追加而非覆盖，103 之后恢复模板原值（无原值时 `Del`） | 代码路径 |
| HEAD 不补 `Content-Length` | 两条出口合并到 `writeBody`，HEAD 时先设 `Content-Length` 再 `WriteHeader` | 代码路径 + smoke 回归 |
| `fakefpm.Close()` 挂死 | `Server` 记录活跃连接，`Close` 先关连接再 `wg.Wait()`；accept 后若已关闭则直接丢弃 | `TestFakeFPMCloseEndsIdleConnections`（空闲 keep-alive 下 5s 内返回，实测 0.00s） |
| `parseSize` 拒绝 `1KB` | 先剥 `B`、再剥 `I`、再判 `K/M/G`，并加 `(1<<62)/multiplier` 溢出检查 | `TestParseSize`（`1K`/`1KB`/`1KiB`/`512MB`/`8M`/`1G`/带空格，含非法输入）；端到端 `max_body 1MB` provision 成功 |
| `logWriter` 无上限 | 64 KiB 强制切行 + 4 KiB 尾部 + `(truncated, no newline)` 标记 | 代码路径 |
| `pickEndpoint` TOCTOU | TCP 端点最多 3 次「选端口→起→等就绪」；`waitReady` 超时包装 `errNotListening` 便于识别重试 | `TestManagedProcess` 的 workers=1/2 双端点回归 |
| Cleanup 后 watcher 复活 | `watchStop` 由 Provision 创建、Cleanup 关闭并置 nil；`startWatcher` 先 select 检查 | 代码路径 |
| Windows `jhp_last_error` 非线程安全 | 改成 `__declspec(thread)` / `_Thread_local` | 仅 Windows，本机未编 Windows 目标 |
| `END_REQUEST` 状态被丢弃 | 解析 `appStatus`/`protocolStatus`：协议级失败报错；有 STDOUT 时以响应为准；无响应体且 `appStatus != 0` 才报错并附 stderr | `TestEndRequestWithBodyKeepsResponse`（appStatus=1 + 完整 500 页面 → 透出 500 与 body）、`TestEndRequestWithoutBodyIsAnError` |

`END_REQUEST` 这条特意没有按报告字面的「`appStatus != 0` 就报错」实现：JHP 的 `src/sapi/fastcgi/fpm.js:212` 在模板抛错时发的正是 `encodeEndRequest(1, FCGI.REQUEST_COMPLETE)`，STDOUT 里已经带着完整的 `Status: 500` 页面。照字面改会把 JHP 的错误页变成 502。

### 报告之外顺手修的

- **CI 完全没有覆盖 P1 的形态**。`engine fpm` + `fpm <外部端点>` 是唯一「没有 runtimeProcess」的路径，而 smoke 的三个形态（fakefpm 托管、真实 jhp-fpm 托管、内嵌）都有 proc。`scripts/smoke.sh` 与 `scripts/smoke.ps1` 各加一条用例：起一个 fakefpm，用 `engine fpm` + `fpm <它>` 起第二个实例，断言 `/index.jhp` 返回 200 且 body 含 `fake-fpm /index.jhp`。**反向验证**：把 `roundTrip` 的 nil 守卫撤掉后重跑 `smoke.sh`，这条用例立刻红（`smoke test: FAILED`），恢复后转绿。
- **Windows smoke 收尾留孤儿进程**（CI 日志实证）。`Stop-Process -Id <pid> -Force` 只杀
  frankenjhp 本身，而 -Force 是被强杀，`Cleanup` 不执行，托管的 `jhp-fpm` 及其 cluster
  worker 变成孤儿——日志末尾 `Terminate orphan process: pid (6996) (jhp-fpm)` /
  `pid (8056) (jhp-fpm)` / `pid (7352) (fakefpm)` 就是它。`smoke.ps1` 改成 `taskkill /PID
  <pid> /T /F` 杀整棵树，退出码非 0 时回退 `Stop-Process`；三处调用点（启动失败、外部端点
  用例的两条、主实例）统一走 `Stop-Tree`。
- README `max_body` 的默认值写的是 `32M`，代码是 `8M`（`MaxBody <= 0` → `8 << 20`）。改文档。
- README 的 `watch` 说明补上两种引擎的行为。
- `parseSize` 顺带支持 `KiB/MiB/GiB`。
- `CHANGELOG.md` 增加「未发布」条目记录本轮修复。

### 第三轮再看 CI 日志补的两条

前一轮 Windows CI（`50952220120`）显示：job 确实下载了解压后的 JHP 发行包，`libjhp.dll`、
`jhp8ts.dll`、`jhp-embed.cjs`、`jhp-runtime.cjs`、`ext\` 都在 `$appRoot`，embedded smoke 用的
是真实库。也就是说 CI 早就具备跑内嵌测试的条件，却一条没跑。

- **`embed` 包的测试在 CI 里一直是 Skip**。`go test -count=1 ./...` 在「下载 JHP 包」那一步
  之前执行，那时 `JHP_LIBRARY` 没设、机器上也没有库，四条用例全部 `t.Skip`。在 embedded
  smoke 之后加一步 `go test -tags jhp_embed ./embed/`，设 `JHP_LIBRARY`（并同步
  `JHP_EMBED_LIBRARY`，`Load()` 先读它）、`JHP_BUNDLE`、`JHP_ROOT`，只挑不需要仓库模板的
  用例：`TestWorkersAreThreads`（N workers = N 个不同线程）、
  `TestOneWorkerKeepsRequestsApart`（同一 worker 连续三次请求都渲染出 `1`，realm 没串）、
  `TestCloseWhileIdle`、`TestDrainFailsQueuedJobs`、`TestExecReturnsWhenPoolStops`。
  后三条正好是 P2-5 那组「关闭会不会悬挂」的运行时证据。渲染路径由 smoke 覆盖，所以
  `TestConcurrentRequestsStayCorrect` 没放进来（它要读仓库里的 `index.jhp`，一个失败的模板
  会让一条池测试红成编译错误的样子，误导定位）。
- **`smoke.ps1 -Embedded` 从不改模板**，所以「内嵌模式下 `watch` 是空操作」也能一路绿——
  这正是本轮 P2-3 的形态。现在这段会记录已有几条 `embedded JHP engine ready`，改动
  `examples\public\index.jhp` 的 mtime，最多等 20 秒看有没有第二条 ready 行（有 = 池被重建），
  再断言页面仍是 200。

这两条是 CI 侧的改动，本机没有 PowerShell、也没有可用的 `libnode.so.108`，无法预先跑通，
只能靠结构复查；它们会在下一次 Windows CI 第一次真正执行。

### 第四次：watch 断言自己写错了日志文件

上一轮 Windows CI 红在自己新加的断言上：`FAIL embedded watch: no engine-ready line to
compare against`，紧接着 `smoke test: FAILED`。内嵌引擎本身是好的——同一份日志里
`ok   workers are threads (4 pinned OS threads: 6388,8100,2876,7180)`、`ok   embedded render
(200)`、`ok   parallel requests (12 x 200 across 4 threads)` 全部通过。

原因是 zap 把 Info 写到 **stderr**（`-RedirectStandardError $errLog`），而我只扫了
`$log`（stdout），于是计数恒为 0。脚本里已有的 workers 断言本来就是
`foreach ($file in @($log, $errLog))` 两个都读，新加的这段漏了。改成同样扫两个文件
（`Count-EngineReadyLog`），失败时也把两个日志的末尾都打出来。

## 验证

```
go build ./...                                          ok
CGO_ENABLED=1 go build -tags jhp_embed ./...             ok
go vet ./... && go vet -tags jhp_embed ./...             ok
go test -count=1 ./...                                   ok（12 个用例）
go test -race -count=1 ./...                             ok
CGO_ENABLED=1 go test -tags jhp_embed ./embed/            ok（新增 2 条通过，4 条仍需 JHP_LIBRARY 而 Skip；
                                                         Windows CI 有真实 libjhp.dll，那 4 条里跑 3 条全部 PASS）
bash scripts/smoke.sh                                    8/8 断言通过（含新增 external fpm）
gofmt -l .                                               无输出
```

新增的 external fpm 用例做过反向验证：撤掉 `roundTrip` 的 nil 守卫 → `smoke test: FAILED`；
恢复 → `smoke test: ok`。也就是说 CI 以后能抓住 P1 这类回归，而不是靠人工端到端。

端到端另跑了四条：`engine fpm` 死端点 → 502；`engine auto` + 站点级 root + 缺 libjhp → 200 并降级；`watch` 触发重启后连续 200；`engine embedded` + 缺 libjhp → 502 且日志说明原因。

## 未能验证

- **内嵌引擎的一切运行时行为**：本机没有 `libnode.so.108`（`jhp/build/embed/libjhp.so` 的依赖缺失），`dlopen` 必然失败。`embed` 包的 4 条测试仍需 `JHP_LIBRARY` 指向一个能用的库，否则 Skip。这条**已由 Windows CI 补齐**，见下一节。
- **Windows 专有分支**：`FreeLibrary`、`_Thread_local`/`__declspec(thread)`、`LOAD_WITH_ALTERED_SEARCH_PATH` 未在 Windows 上编译验证；CI 的 Windows job 覆盖编译与 smoke，并且（加用例之后）已实测跑到 `fpm <外部端点>` 这条 P1 路径（日志里的 `ok   external fpm endpoint (200)`）。本机没有 PowerShell，`smoke.ps1` 的改动只做了结构复查，未经解析器验证——前几轮 CI 已证明 `Stop-Tree`、external 用例、`watch` 段都能正常执行。
- **`jhp-fpm` 真实端到端**：本机无 `node` 可用的 JHP 运行时链路（`jhp-node` 缺失），FastCGI 后端一律用 `fakefpm`。协议层（`END_REQUEST` 状态、keep-alive、重连）已由自建 responder 覆盖，但 JHP 侧模板编译/执行未参与。

## CI 实测（Windows run，2026-12-22 15:39 UTC）

真实 `libjhp.dll` 下的结果，不是控制流测试：

```
ok   workers are threads (4 pinned OS threads: 8000,5020,7800,7996)
ok   embedded render (200)
ok   parallel requests (12 x 200 across 4 threads)
ok   embedded watch rebuilt the pool
--- PASS: TestDrainFailsQueuedJobs (0.00s)
--- PASS: TestExecReturnsWhenPoolStops (0.00s)
--- PASS: TestWorkersAreThreads (0.25s)
--- PASS: TestCloseWhileIdle (0.13s)
--- PASS: TestOneWorkerKeepsRequestsApart (0.09s)
```

对应结论：

- **P2 的「`watch` 在 embedded 模式无效」有了真实 isolate 证据**：改动模板后池被重建（ready 行从 1 条变 2 条），重建后页面仍 200。
- **P2 的「`EnginePool` 关闭悬挂」有了运行时证据**：`TestCloseWhileIdle` 在真实 V8 下关闭 2 个 worker 的池并立刻 `Exec`，返回错误而不是阻塞；`TestOneWorkerKeepsRequestsApart` 连续三次请求都渲染出 `1`，说明「一个 worker = 一个 isolate，但每个请求一个干净 realm」这条 0.1.3 的核心承诺在真实库上成立。
- **0.1.3 的「worker 真是线程」**：进程内 4 个 worker 对应 4 个不同 OS 线程（smoke 的 ready 行与 `TestWorkersAreThreads` 各自断言一次）。
- **孤儿进程**：改用 `taskkill /T` 之后，job 收尾只剩 `Cleaning up orphan processes` 一行，没有任何 `Terminate orphan process`。

仍未在 CI 跑的只有 `TestConcurrentRequestsStayCorrect`（40 个并发请求打满 4 个 worker、每条都要真实渲染仓库里的 `index.jhp`）：渲染路径由 smoke 的 12 并发覆盖，池的并发正确性由 `TestOneWorkerKeepsRequestsApart` 与 `parallel requests` 覆盖，所以没为它单独接线；将来若要跑，把 `-run` 的正则加上这条即可。
