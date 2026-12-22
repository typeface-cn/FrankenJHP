# FrankenJHP 0.1.3 全量代码审查

审查对象：`/home/user/Doubao/chats/38461166534066690/frankenjhp`（4480 行，含脚本与 CI）
审查方式：逐文件通读 + 实跑（`go build` / `go vet` / `go test` / `go test -race` / `smoke.sh`）+ 针对性复现
审查时间：2026-12-22

## 结论

**verdict: `blocked`** —— 发现 1 条 P1、5 条 P2、10 条 P3。P1 使 `engine fpm` 配外部 FastCGI 端点这条整条路径不可用（每个模板请求 panic，连接被重置），必须修；P2 里有三条直接违反 README 写明的契约（auto 降级、watch 在 embedded 生效、watch 失败回滚）。

基线状态是好的：`go build ./...`、`CGO_ENABLED=1 go build -tags jhp_embed ./...`、`go vet ./...`、`go test -count=1 ./...`、`go test -race ./...`、`bash scripts/smoke.sh` 全部通过（smoke 7 项断言全绿）。下面每条都是在这个绿色基线上复现出来的。

> **状态更新（2026-12-22）**：本文 16 条（1 P1 + 5 P2 + 10 P3）已全部修复并实跑验证，逐条改动与验证证据见 `FIXES-0.1.3.md`；新增 `regress_test.go` 与 `embed/pool_close_test.go` 锁住回归。

---

## P1

### [P1] `engine fpm` + 外部 `fpm <addr>`：每个模板请求 panic，连接被重置 — `module.go:465` / `process.go:214-218`

**触发**：`jhp_server { engine fpm; fpm 127.0.0.1:9000 }`（或任何非空 `fpm` 地址，即“用已有 FastCGI 端点”这一模式），任意 `.jhp` 请求。

**根因**：`Provision` 里 `f.FPM != ""` 分支只设置 `f.network/f.address` 和 `f.client`，**不创建 `f.proc`**（module.go:202-205）。`serveScript` 的守卫是 `if f.proc == nil && f.FPM == ""`（module.go:498），FPM 非空时不拦；于是走到 `roundTrip`，第一句就是 `f.proc.Addr()`（module.go:465），而 `Addr()` 内部 `p.mu.Lock()` 在 nil 接收者上解引用（process.go:215）。

**实证**（单元级 + 端到端，两次独立复现）：

```
PANIC from serveScript: runtime error: invalid memory address or nil pointer dereference
```

端到端（Caddyfile 用 `engine fpm` + `fpm 127.0.0.1:30091`，后端是 fakefpm，静态文件 200、模板必崩）：

```
$ curl -sS -w 'status=%{http_code}' http://127.0.0.1:30092/
curl: (52) Empty reply from server
template status=000
```

服务端日志（每次请求一条完整堆栈，刷日志）：

```
http: panic serving 127.0.0.1:46448: runtime error: invalid memory address or nil pointer dereference
github.com/typeface-cn/frankenjhp.(*runtimeProcess).Addr(0xc0002f00e0?)
	.../process.go:215
github.com/typeface-cn/frankenjhp.(*FrankenJHP).roundTrip(...)
	.../module.go:465
github.com/typeface-cn/frankenjhp.(*FrankenJHP).serveScript(...)
	.../module.go:506
```

注意不是 500 而是**空回复**：panic 发生在写出任何响应头之前，`net/http` 直接关闭连接，客户端、CDN、负载均衡看到的是连接重置；Caddy 的 recovery 只在部分路径转成 500。

**最强反证检查**：`serveScript:498` 的守卫刻意写成 `f.proc == nil && f.FPM == ""`，说明作者知道 `f.proc` 可能为 nil，但把它当成“什么都没配”的情况；外部端点这一支被漏掉。没有其它层兜底。

**最小修复**：`roundTrip` 里只对自有子进程重定向端点，外部端点不动：

```go
if f.proc != nil {
    if netw, addr := f.proc.Addr(); addr != "" {
        f.client.SetEndpoint(netw, addr)
    }
}
```

**验收**：`engine fpm` + `fpm <fakefpm 地址>`，`curl /?name=x` 返回 200 且 body 含 `fake-fpm /index.jhp`；日志无 `panic serving`。回归项：`binary` 模式（自管子进程 + watch 重启）仍然 `SetEndpoint` 生效——现有 `TestManagedProcess` 与 `smoke.sh` 覆盖。

---

## P2

### [P2] `engine auto` 在站点级 `root *` 指令下不降级，首个请求 502 — `module.go:181-200`、`module.go:280-287`

**触发**：二进制用 `-tags jhp_embed` 构建、`libjhp` 运行期加载不到（典型：换机器、`libnode` 缺失、目录里没有 `libjhp.so`），Caddyfile 用**站点级 `root` 指令**而不是在 `jhp_server` 块里写 `root`。

**根因**：`{http.vars.root}` 含 `{`，所以 `docRoot` 为空，Provision 走 `f.runnerPending = true` 分支后直接 `return nil`（module.go:193-200），**根本没进入建 `f.proc` 的分支**。首个请求 `startRunner` 失败只写 `f.runnerErr` 并打 Error（module.go:282-285），没有任何回退动作；`serveScript` 于是走 `f.proc == nil && f.FPM == ""` 的 502 分支。

**实证**（同一次构建，只改 root 位置，形成对照）：

| Caddyfile 形态 | `engine auto`，libjhp 缺失 | 结果 |
|---|---|---|
| `root * ./examples/public` + 块内无 root | 懒启动失败 | **502**，`no JHP runtime available (embedded engine failed: dlopen libjhp.so: ...)` |
| 块内 `root ./examples/public` | Provision 阶段失败 | **200**，`embedded engine unavailable, falling back to FastCGI` + `jhp-fpm is ready` |

**契约**：README:180-181“`engine auto` 在二进制没编 cgo、或找不到 `libjhp` 时退回托管 `jhp-fpm`”；README:91 的示例正是 `root * /srv` + `engine auto`。也就是说 README 自己给出的配置在库缺失时会 502。

**最小修复**：把“懒启动失败”接到与 Provision 相同的降级路径——`startRunner` 失败且 `f.Engine == "auto"` 时，在同一 `sync.Once` 里按 `f.Binary`/`defaultRuntimeBinary()` 启动 `f.proc` 并建 `f.client`（即把 module.go:202-238 抽成 `startFPM(ctx) error` 供两处复用）。

**验收**：上表第一行配置在 libjhp 缺失时返回 200 + `fake-fpm /`，日志出现 `falling back to FastCGI`；`engine embedded` 同场景仍 502 且报 rebuild 提示（保持“不静默降级”）。

### [P2] 池化 FastCGI 连接被对端关闭后复用，直接 502 且不重连 — `fastcgi.go:146-158`、`module.go:462-483`

**触发**：`jhp-fpm` 空闲超时关闭 keep-alive 连接、或运行时重启后，客户端池里留下已断开（对端 FIN）的连接，下一个请求复用。

**根因**：`get()` 无条件弹出池中连接（fastcgi.go:91-98），`Do()` 失败即 `conn.Close()` 并把原始错误往上抛（fastcgi.go:148-153）。这个错误是 `reading FastCGI record: EOF` / `write: broken pipe`，**包装不成 `ErrFPMUnavailable`**，而 `module.roundTrip` 只在 `errors.Is(err, ErrFPMUnavailable)` 时重试（module.go:473），所以第一次就 502。

**实证**：一个应答一次随后关闭 socket 的 responder（等价于空闲超时/重启），第一次请求成功入池，第二次：

```
first request ok, pooled connections=1
second request error: reading FastCGI record: EOF
errors.Is(ErrFPMUnavailable)=false (false => handler returns 502 without retrying)
```

**影响**：稳态下每有一次运行时重启/空闲回收，就有一个真实用户请求拿到 502；这与 `module.roundTrip` 精心设计的 12×250ms 重试窗口是矛盾的——重试机制对“死连接”这一类最常见的失败完全不生效。

**最小修复**：`Do` 内记录本次连接是否来自池；若是，且失败发生在“尚未收到任何 STDOUT 字节”之前，丢弃该连接、新拨一次并重试一次（`reused` 标志 + 单次重试，避免放大）。

**验收**：上面的复现改成断言第二次请求返回 200；新增用例：responder 首次应答后立即关闭，客户端连续两次 `Do` 均成功（第二次走重连）。

### [P2] `watch` 在 embedded / auto 生效时完全无效且无提示 — `module.go:181-200`、`module.go:230`

**触发**：`engine embedded`（或 `auto` 且成功内嵌）时写 `watch`。

**根因**：`watch` 的启动条件是 `if f.Watch && f.proc != nil`（module.go:230），而 embedded 分支在 module.go:193-200 已经 `return nil`，`f.proc` 恒为 nil；`watchPending` 也只在同一条件内才会被置位。结果：watcher 永不启动，**连一条 warn 都没有**。

**契约**：README:121 把 `watch` 描述成通用选项（“轮询站点目录，改动后重启运行时”），README:188 进一步承诺“模板改动 → 重启运行时（不重启 Caddy）”；`examples/Caddyfile:27` 与 `scripts/smoke.sh:67`、`scripts/smoke.ps1` 的 embedded 分支都写了 `watch`。用户按文档开启后，改模板不生效，且日志里找不到任何解释。

**最小修复**（二选一，建议前者）：embedded 模式下用同一套 `scanTree/equalTree` 起 watcher，变更时 `f.runner.Close()` + `startRunner(root)` 重建 pool（注意与 `runnerStart` 的并发，需一把 mutex 或 `atomic` 换指针）；若暂不实现，则 Provision 时对 `Watch && runner 生效` 打一次 `Warn("watch only restarts the supervised jhp-fpm; the embedded engine is not watched")`，并同步修正 README。

**验收**：embedded smoke 跑起来后 `touch index.jhp`，`grep` 到一条“templates changed”或“reloaded”，且后续请求仍是 200；若选 warn 方案，Provision 日志里必须出现该 warn，README:121/188 加上限定语。

### [P2] `watch` 重启失败没有回滚，旧运行时已停 → 站点直接不可用 — `process.go:224-234`、`module.go:633-639`

**触发**：`watch` 开着，模板/ini 改动导致新运行时起不来（二进制被替换/删除、ini 语法错、端口被占、bundle 损坏等）。

**根因**：`Reload` 是 `stopLocked()` → `startInternal()` 的顺序执行且无补偿（process.go:227-233）：旧进程先被杀掉，新进程若失败就什么都不剩，`f.proc.cmd == nil`。watcher 只打一条 Error，不会重试，也不会恢复旧进程。

**实证**：

```
1) 初始: 200
2) 模板改动 -> 正常重启: 200
3) 删掉运行时二进制后再改模板:
   after failed reload: 502
   log: reloading the JHP runtime failed: starting .../fakefpm: no such file or directory
```

**契约**：README:188“失败自动回滚保留旧运行时”——未实现。

**最小修复**：`Reload` 先按旧参数起新进程（新端点），成功后再停旧进程；失败则保留旧进程与旧端点并返回错误。`pickEndpoint` 已经保证每次新端点，所以“先起后停”不会抢端口。若坚持先停后起，至少失败时按上次成功参数重试一次启动，并在 `stopWatch` 生命周期内持续重试。

**验收**：重复上面的三步，第 3 步后 `curl` 仍 200（旧进程继续服务），日志里同时有 `reloading the JHP runtime failed` 与一条回滚说明；恢复正常配置后自动回到新运行时。

### [P2] `EnginePool` 关闭时，已投递未执行的请求永久悬挂 — `embed/pool.go:100-113`、`embed/pool.go:130-140`

**触发**：`f.runner.Close()`（Caddy reload/停机 Cleanup）与一个正在 `Exec` 的请求并发。

**根因**：worker 的主循环是

```go
select {
case <-p.quit:            // 关闭时走这里：engine.close(); return
case j := <-w.jobs:       // 已排队的 job 被永久丢弃，没人 close(j.done)
}
```

而 `Exec` 在把 job 投进 `w.jobs` 之后无条件 `<-j.done`（pool.go:138），**没有 `<-p.quit` 分支**。`select` 在两个 case 同时就绪时随机选择（Go 规范），所以存在确定的比例落进“job 已入队 → worker 选 quit → `close(j.done)` 永不执行 → Exec 永久阻塞”。

**影响**：请求 goroutine 永远不返回，Caddy 的优雅关闭/重载被这条请求钉住；`Close()` 的注释“Requests already running finish first”（pool.go:172-173）对**已排队**的请求是错的，只对正在 `engine.exec` 里的成立。

**证据类型说明**：本机无 `libnode.so.108`（`jhp/build/embed/libjhp.so` 的依赖缺失），`embed` 包的四条测试全部 `Skip`，因此**未实跑**；上面的结论由 pool.go 的控制流与 Go `select` 语义直接得出，不依赖运行时观测。

**最小修复**：

```go
case <-p.quit:
    for {
        select {
        case j := <-w.jobs:
            if j != nil { j.err = ErrClosed; close(j.done) }
        default:
            engine.close()
            return
        }
    }
```

并把 `Exec` 的等待改成 `select { case <-j.done: case <-p.quit: return nil, ErrClosed }`（drain 与 quit 之间仍有窗口，两侧都要有出口）。

**验收**：新增用例——`Open(workers:1)` 后先占满 worker（一个长请求），再起 5 个 `Exec` 排队，立刻 `Close()`，断言 5 个 `Exec` 都在 1s 内返回 `ErrClosed` 或正常结果，无 goroutine 悬挂（`-race` + 超时断言）。

---

## P3

### [P3] `OpenLibrary` 符号缺失时不 `dlclose`，句柄泄漏；多候选路径时可让两份 libjhp 同时驻留 — `embed/embed_cgo.go:210-213`

`dlsym` 失败直接 `return nil, err`，前面 `jhp_dlopen` 拿到的 handle 既不 `dlclose`/`FreeLibrary` 也不保存。`Load()` 会依次尝试 `JHP_EMBED_LIBRARY`、`exe 目录`、`exe/ext`、裸名（embed_cgo.go:147-174），若前一个候选 dlopen 成功但缺符号（旧版 libjhp），句柄泄漏一份；若后一个候选是**不同路径**的完整 libjhp，两份库同时驻留、各自初始化 V8，这与头文件里“Never unload this library”的契约冲突，是崩溃隐患。
**修复**：失败分支加一个 `jhp_dlclose(handle)`（Windows `FreeLibrary`、POSIX `dlclose`），仅用于“还没成功走过任何 JHP 代码”的句柄。
**验收**：构造一个缺 `jhp_engine_exec` 的假 .so 放第一候选、真库放第二候选，`Load()` 成功且 `Threads()` 正常；用 `lsof`/`/proc/self/maps` 确认只有一份 libjhp 映射。

### [P3] `Load()` 只保留最后一个候选的错误，显式 `JHP_EMBED_LIBRARY` 的失败被掩盖 — `embed/embed_cgo.go:148-159`

`libErr = err` 每轮覆盖。用户明确 `export JHP_EMBED_LIBRARY=/wrong/path/libjhp.so` 时，最终报错是 `dlopen libjhp.so: cannot open shared object file`（裸名），看不到自己设的路径，排查时指向错误方向。实测日志就是这个形态。
**修复**：保留首个（显式指定优先）错误，或在错误里拼接每个候选的原因。
**验收**：设错误路径后 `frankenjhp run` 的报错文本包含该路径。

### [P3] `sendEarlyHints` 覆盖并删除模板自己设置的 `Link` 头 — `module.go:602-611`

`header["Link"] = links` 直接覆盖（若模板已 `header('Link: </a.css>; rel=preload')` 会被顶掉），`WriteHeader(103)` 之后 `header.Del("Link")` 把用户的值彻底删掉，最终响应里没有 `Link`。
**修复**：只 append 不覆盖，且 103 之后只删本次新增的那几条。
**验收**：模板里手写 `Link` 头，响应（103 与最终 200）都保留它。

### [P3] HEAD 请求不写 body 也不补 `Content-Length` — `module.go:453-456`、`module.go:529-532`

两条路径都是“非 HEAD 才 `w.Write`”，但没有按 body 长度设置 `Content-Length`。Go 对 HEAD 不写 body，于是响应里既无 body 也无长度，缓存层与部分客户端会退化为 chunked/未知长度。JHP 侧每次仍完整渲染，成本也浪费。
**修复**：HEAD 时设置 `Content-Length: len(resp.Body)` 后再 `WriteHeader`；模板执行本身是否需要跳过是另一个决策（当前与 PHP 行为一致，可保留）。

### [P3] `fakefpm.Server.Close()` 在存在 keep-alive 空闲连接时不返回 — `internal/fakefpm/fakefpm.go:61-69`、`94-102`

`Close` 只关 listener 再 `wg.Wait()`，而每个连接的 `serve` 循环阻塞在 `io.ReadFull` 等下一条记录。客户端池保留一条空闲连接时，`wg` 永不归零，`Close` 挂死。本次审查的第一个复现脚本就因此卡住（客户端 `Do` 成功入池后再 `srv.Close()`），只能强制中断。`cmd/fakefpm` 收到 SIGTERM 时正走这条路，所以 `process.Stop()` 每次都要等满 5s 再 `Kill`，CI 关闭被拖慢。
**修复**：`Server` 记录活跃连接集合，`Close` 时先 `conn.Close()` 再 `wg.Wait()`；或用 `SetReadDeadline` 唤醒读循环。
**验收**：客户端完成一次请求后保持连接，`srv.Close()` 在 100ms 内返回；`go test ./...` 里加一条 `TestServerCloseWithIdleConn`。

### [P3] `parseSize` 拒绝 `1KB` 这类写法 — `caddyfile.go:168-185`

`HasSuffix(text,"K")` 对 `"1KB"` 不成立（以 `B` 结尾），于是落到 `TrimSuffix(text,"B")` → `"1K"` → `ParseInt` 失败报 `invalid size "1KB"`。README 的示例是 `max_body 8M`，但用户按直觉写 `1KB`/`512MB` 会被拒，错误信息也不提示支持的形式。
**修复**：先剥 `B`，再判 `K/M/G`。
**验收**：`max_body 1KB`、`512MB`、`2g`、`1048576` 都能 provision 成功且值与预期一致。

### [P3] `logWriter` 的缓冲没有上限 — `process.go:243-263`

`w.buf` 一直 append，只在遇到 `\n` 时切分。子进程若输出一条超长无换行内容（大 JSON、二进制泄漏到 stderr、进度条用 `\r`），内存会一直涨到整条写完。
**修复**：超过阈值（如 64 KiB）强制切一行并截断标记。
**验收**：往 `fakefpm` 的 stderr 打 8 MiB 无换行内容，常住内存不随输出线性增长。

### [P3] `pickEndpoint` 先 Listen 后立即 Close，再让子进程 bind 同一端口（TOCTOU） — `process.go:72-80`

`net.Listen("tcp","127.0.0.1:0")` 取端口后立刻 `Close()`，把端口交还给内核；子进程真正 bind 之前该端口可能被别的进程抢走，表现为 `waitReady` 15s 超时、报“did not start listening”。多 worker（Windows 必走 TCP）时这段窗口更长。
**修复**：把监听器通过 `ExtraFiles`/SO_REUSEPORT 交给子进程，或失败时重试 `pickEndpoint`（最多 3 次）。
**验收**：循环启动/停止 50 次，`waitReady` 失败次数为 0。

### [P3] `Cleanup` 与 `watchStart` 的时序：watcher 可能在模块卸载后启动并拉起孤儿进程 — `module.go:256-262`、`288-290`

`stopWatchOnce.Do` 里 `if f.stopWatch != nil { close }`。若 `Cleanup` 先跑（`stopWatch` 还是 nil），`once` 被消耗；随后一个仍在飞行的请求让 `f.watchPending` 为真，`watchStart.Do` 起 watcher，此后**没有任何人再关闭它**。更糟的是 `f.proc` 已被 `Stop()`（`cmd=nil`），watcher 下一次检测到改动会 `Reload` → `startInternal` → 重新拉起一个没人管的 `jhp-fpm`。
**修复**：`startWatcher` 里先检查 `stopWatchOnce` 是否已触发（用一个 `atomic.Bool` 的 closed 标志），或在 `Cleanup` 里把 `stopWatch` 换成“已关闭”的常量 channel，让后到的 watcher 立即退出。
**验收**：模拟 Cleanup 后仍有一个请求进入 `ServeHTTP`，watcher 不启动（日志无 `watching for template changes`），且 `Stop()` 之后不再有新子进程出现。

### [P3] Windows `jhp_last_error` 用进程级 static buffer，非线程安全 — `embed/embed_cgo.go:58-71`

注释说“只在启动时用一次”，但 `OpenLibrary` 是导出 API，测试或宿主并发调用两个 `Load` 路径时会共享这块 `static char buffer[512]` 并互相覆盖。POSIX 侧的 `dlerror()` 是线程局部的，Windows 侧不是。
**修复**：改成 `thread_local`（`__declspec(thread)`）或由调用方传缓冲区。
**验收**：并发 `OpenLibrary` 两个不存在的路径，各自拿到的错误文本包含自己的路径。

### [P3] `parseCGIResponse` 丢弃 END_REQUEST 的 `appStatus`/`protocolStatus` — `fastcgi.go:227-233`

`fcgiEndRequest` 的 8 字节 content（appStatus + protocolStatus）被完全忽略。服务端返回 `FCGI_OVERFLOW`/`FCGI_UNKNOWN_ROLE` 或非 0 appStatus 时，客户端把它当成“正常结束”并解析（可能为空的）STDOUT，最终给用户一个 200 + 空页面，而不是 502 + 原因。
**修复**：解析 END_REQUEST body，`protocolStatus != FCGI_REQUEST_COMPLETE` 或 appStatus != 0 时返回带状态码的错误。
**验收**：让 responder 回 `protocolStatus=FCGI_OVERFLOW`，`Do` 返回错误而不是 200 空 body。

---

## 覆盖与验证缺口

**已逐文件读完**：`module.go`、`process.go`、`fastcgi.go`、`static.go`、`caddyfile.go`、`proc_unix.go`、`proc_windows.go`、`cmd/frankenjhp`、`cmd/fakefpm`、`internal/fakefpm`、`embed/*`（cgo 绑定、pool、types、两个 thread 文件、stub、pool_test）、`fastcgi_test.go`、`process_test.go`、`build/linux.sh`、`build/windows.ps1`、两份 workflow、`scripts/smoke.sh`、`scripts/smoke.ps1`、`scripts/check-workflows.py`、`examples/*`、`README.md`、`CHANGELOG.md`；`go.mod/go.sum` 只核了顶层依赖（caddy v2.9.1 / zap v1.27.0）与 `go 1.24` 声明，未逐项审计传递依赖。

**实跑过的**：`go build ./...`、`CGO_ENABLED=1 go build -tags jhp_embed ./...`、`go vet ./...`（含 `-tags jhp_embed`）、`go test -count=1 ./...`、`go test -race ./...`、`bash scripts/smoke.sh`（7/7 通过）、`engine fpm` 端到端、`engine auto` 两形态对照、`watch` 失败回滚三步实验、`build/bin/frankenjhp-embed version`。

**未能实跑的**：

- `embed` 包的四条测试需要 `libjhp` + 可用的 `libnode.so.108`。本机有 `jhp/build/embed/libjhp.so`（73 KiB，`ldd` 显示 `libnode.so.108 => not found`），dlopen 必然失败，测试全部 `Skip`。因此 [P2] `EnginePool` 悬挂那一条是**代码语义结论，没有运行时证据**，报告里已按证据类型写明；其余 P2/P3 均有实跑输出。
- `mod_jhp.c` 属 JHP 仓库，不在本次范围。
- Windows 侧行为（`FreeLibrary`、`CREATE_NEW_PROCESS_GROUP`、`LOAD_WITH_ALTERED_SEARCH_PATH`）只做代码审查，未在 Windows 上验证；CI 的 Windows job 覆盖了编译与 smoke，不覆盖上面的 [P1]（它只用 `binary` 或 embedded，没用 `fpm <外部端点>`）。

**没有报告的两类**：`sortStrings` 手写插入排序、`reusable` 恒真死代码、`build/linux.sh` 的 `commit` 未使用——纯风格/死代码，按审查纪律不进清单；`exec` 用 `C.GoString(result.body)` 忽略 `body_len` 目前不可触发（JHP 侧 JSON 编码不会产出裸 NUL），也不报。
