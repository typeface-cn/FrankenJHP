# FrankenJHP — JHP, the FrankenPHP way

FrankenJHP 把 [JHP](../jhp)（`<?js … js?>` 模板引擎）包装成**一个二进制**的 Web 服务器：
和 FrankenPHP 对 PHP 做的事情一样 —— Caddy 负责 HTTP/1.1、HTTP/2、HTTP/3、自动 HTTPS、
压缩、日志，`.jhp` 模板交给**本进程内的** JHP 运行时执行。没有子进程，也没有 FastCGI：

```
浏览器 ──HTTP/1.1·2·3──> frankenjhp (Caddy) ──线程──> libjhp ──> QuickJS / V8 ──> *.jhp
```

`libjhp` 是一个可 `dlopen` 的共享库（Windows `libjhp.dll`、Linux `libjhp.so`、macOS
`libjhp.dylib`），里面装着 JHP 的编译器和一个 JS 引擎；宿主用 cgo 打开它，每个 worker 起
一个引擎实例，请求在该 worker 的线程上跑，结果直接返回给 Caddy 的 handler。这和 FrankenPHP
把 PHP(ZTS) 塞进 Caddy 进程是同一套结构。

**引擎有两个上游实现，编译期二选一**（下一个章节）：默认的
[typeface-cn/JHP-QuickJS](../JHP-QuickJS) 把 QuickJS 链进 `libjhp`，库自包含；`-tags jhp_v8`
则对准 [typeface-cn/JHP](../jhp)，那是 libnode/V8 形态，`libjhp` 还需要同目录的 libnode 与
`jhp-embed.cjs`。两者的 C ABI、HTTP 语义、FastCGI 语义完全一致，宿主侧只有打包路径和
`jhp-fpm` 命令行不同。

一条命令、一个配置文件就能跑起一个 JHP 站点：

```bash
frankenjhp run --config Caddyfile --adapter caddyfile
```

## 编译期选运行时：JHP-QuickJS 还是 JHP

两个上游仓库导出同一套 `libjhp` C ABI，但打包方式和 `jhp-fpm` 的目录布局不同。选哪个不是
运行时开关，而是 build tag —— 一个二进制只对一种库：

```bash
go build -tags jhp_embed                 # 默认：typeface-cn/JHP-QuickJS
go build -tags jhp_embed,jhp_v8          # typeface-cn/JHP（Node/V8）
go build -tags jhp_embed,jhp_v8,jhp_quickjs   # 编译错误：两个都选不了
```

（都不带 `jhp_v8` 时，即使只写 `-tags jhp_embed` 也是 QuickJS；两个 tag 同时给会在编译期
报 `undefined: pick_one_runtime_flavour__…` —— 刻意不留一个"上次构建"的隐式默认。）

| | `-tags jhp_embed`（默认，JHP-QuickJS） | `-tags jhp_embed,jhp_v8`（JHP） |
| --- | --- | --- |
| `libjhp` 依赖 | 自包含（外加 `jhp8ts.so`/`.dylib`/`.dll`） | 还要 libnode（发行包里的 `jhp8ts.*`、`libnode.so.108`） |
| JS 包 | 无（模板由库自己编译） | 必须有 `jhp-embed.cjs`，缺了直接启动失败 |
| `app_root` 里该有什么 | `libjhp.*`、`ext/` | `libjhp.*`、libnode、`jhp-embed.cjs`、`ext/` |
| `bundle <file>` | 配置了会报错（这个 flavor 没有 JS 包） | `$app_root/dist/jhp-embed.cjs`，可覆盖 |
| `jhp-fpm` 参数 | `-l <endpoint> -w <n> -c <ini>` | 同上（不传 `--docroot`：监听端点与文档根都由 FrankenJHP 给） |
| `workers > 1` 的端点 | unix socket（master 先 `listen` 再 fork，worker 继承同一 fd） | TCP 回环（V8 版的 worker 各自 listen，socket 不共享） |
| 启动日志 | `"runtime":"jhp-quickjs"` | `"runtime":"jhp"` |

`frankenjhp version` 会把编译进去的那个直接说出来：

```
jhp runtime: jhp-quickjs (typeface-cn/JHP-QuickJS (QuickJS inside libjhp; no JS bundle))
```

**命令行只有一个方言**：`jhp-fpm` 一律按 JHP-QuickJS 的拼法传 `-l` / `-w` / `-c`，V8 flavor
也是。宿主不该去猜某个库今天认哪种拼法；`typeface-cn/JHP` 正在向同一套参数名对齐，早于那次
改动的 V8 构建会**明确报错**而不是把这些参数当未知项静默忽略（后者正是 0.1.3 之前
`--listen` 死活不起作用的原因：`jhp-fpm` 不认识就忽略，回落到 `jhp.fpm.listen` 的
`127.0.0.1:9000`，而 FrankenJHP 在等另一个端点）。

`-w` 永远显式传，包括 `workers 1`：`jhp-fpm` 自己的默认不是 1（未配置时 2 个进程，配了
`jhp.fpm.max_children` 就按它），省掉这个参数等于让站点比配置里写的更大。

## 与 FrankenPHP 的差异（先说清楚，避免误解）

| | FrankenPHP | FrankenJHP |
| --- | --- | --- |
| 交付形态 | 单个 `frankenphp` 二进制，内嵌 Caddy + PHP(ZTS) | 单个 `frankenjhp` 二进制，内嵌 Caddy + libjhp（QuickJS 或 libnode/V8，编译期选定） |
| 执行模型 | PHP 以 ZTS 线程跑在 Caddy 进程内，无 FastCGI | `dlopen("libjhp")` + cgo，每 worker 一个引擎实例，在 Caddy 进程内执行 |
| worker 模式 | `php_server` + `num_workers` 复用常驻运行时 | `workers N` = N 个引擎实例，请求轮转复用（引擎常驻，不重启动） |
| 热重载 | 文件监视，改动后重载 worker | `watch`：轮询站点目录，改动后重建引擎实例 |
| 兼容路径 | – | `engine fpm` 仍保留 0.1.0 的托管 `jhp-fpm` 子进程 + FastCGI |
| 扩展 | `ext/*.so` 由 PHP 加载 | `ext/*` 由 JHP 运行时加载，型号与 `jhp-fpm` 完全相同 |

两处必须知道的差别：

1. **构建开关（两个维度）**。**发布包默认带 cgo 桥**：`build/linux.sh` 与
   `build/windows.ps1` 不传参数就编 `-tags jhp_embed`，运行时再 `dlopen` `libjhp.dll` /
   `libjhp.so`（见下文"运行时查找顺序"）。`EMBED=0` / `-NoEmbed` 是给没有 C/C++ 工具链的
   机器的退路，编出来的就是 0.1.0 的行为（纯托管 `jhp-fpm`）。第二个维度是运行时：
   `FLAVOR=quickjs`（默认）→ `-tags jhp_embed`，`FLAVOR=v8` → `-tags jhp_embed,jhp_v8`
   （见上一章）。裸 `go build ./...` 仍然不带 tag，所以没有工具链也能编译整个仓库、跑测试。
   装的是哪种，`frankenjhp version` 会直接说出来（`embed support: yes|no` +
   `jhp runtime: …`）—— build tag 在运行时没有任何痕迹，只能让二进制自己报。
2. **worker 隔离粒度**。和 FrankenPHP 一样：一个 worker 就是一条 OS 线程
   （`runtime.LockOSThread()`，引擎实例的创建/执行/销毁都在该线程上），线程里跑一个实例，
   每个请求拿到一个干净的上下文 —— 模板里 `globalThis.x = …` 只活到本次请求结束。所以请求
   之间不共享 JS 全局，共享的只有进程与文件系统，和 `jhp-fpm -w N` 的语义一致。

Windows 上等价的验证命令：

```powershell
# 进程内（需要 -tags jhp_embed 的构建，脚本会自己编）
pwsh scripts/smoke.ps1 -Embedded -LibJhp ..\jhp\dist\win64\libjhp.dll
```

它会从启动日志里取出 `workers` 与 `threads` 两份清单，断言数量一致且线程号互不重复，
再发 12 个并行请求全部要求 200 —— 也就是「N 个 worker 真的是 N 条线程，并且能同时干活」。

改 workflow 之前先跑一次 `python3 scripts/check-workflows.py`：`name:` 这类 plain
scalar 里只要出现 `": "`（比如 `smoke test (real JHP runtime: fpm + in-process)`），
YAML 就把它当嵌套映射，GitHub 直接判整份文件语法错，而编辑器里看不出任何异常。

## 快速开始

前置：Go 1.24+。内嵌模式还要求 `libjhp`：默认 flavor 用 JHP-QuickJS 的
`cmake -S . -B build -DCMAKE_BUILD_TYPE=Release && cmake --build build -j`，产物在
`build/bin/`（`libjhp.so`、`ext/`、`jhp-fpm`）；`-tags jhp_v8` 则用 JHP 的
`build/embed.sh` / `build\windows\build-embed.ps1` 产出。只跑托管模式则需要能启动的
`jhp-fpm`。

```bash
# 1. 构建（内嵌模式产出约 65 MB 的单文件二进制；默认对准 JHP-QuickJS）
go build -tags jhp_embed -o frankenjhp ./cmd/frankenjhp
#    对准 typeface-cn/JHP（Node/V8）：
go build -tags jhp_embed,jhp_v8 -o frankenjhp-v8 ./cmd/frankenjhp
#    或者直接铺垫好的发行包（默认就带内嵌能力，连 libjhp 一起打进压缩包）
bash build/linux.sh && ls dist/          # FLAVOR=v8 出 V8 包

# 2. 起站点（示例配置监听 :30000，站点目录 examples/public）
./frankenjhp run --config examples/Caddyfile --adapter caddyfile

# 3. 访问
curl http://127.0.0.1:30000/
```

示例站点的 Caddyfile：

```caddyfile
{
	admin off
	auto_https off
}

:30000 {
	root * ./examples/public

	jhp_server {
		engine auto                      # 能内嵌就内嵌；否则退回托管 jhp-fpm
		app_root ../JHP-QuickJS/build/bin # 内嵌引擎找 ext/（V8 flavor 还要 jhp-embed.cjs）
		workers 2                        # 两个引擎实例
		watch
		early_hints
		max_body 8M
	}

	encode zstd gzip
	file_server
}
```

## 指令

`jhp_server` 是一个 Caddy handler directive，注册顺序在 `file_server` 之前（它拥有 `.jhp`
和前端控制器 fallback，其余静态文件交给 `file_server`）。

| 指令 | 默认 | 说明 |
| --- | --- | --- |
| `root <dir>` | 继承站点 `root` | 站点根目录；不写时沿用 Caddyfile 里 `root * <dir>` 的值 |
| `engine <mode>` | `auto` | `auto`（有 libjhp 就内嵌，否则托管 fpm）/ `embedded`（强制内嵌，不可用即报错）/ `fpm`（强制子进程 + FastCGI） |
| `app_root <dir>` | 二进制所在目录 | 内嵌引擎的运行目录：找 `ext/` 扩展；V8 flavor 还在这里找 `jhp-embed.cjs`。指向 `libjhp` 所在目录最稳 |
| `bundle <file>` | `$app_root/dist/jhp-embed.cjs` | 仅 V8 flavor：内嵌引擎加载的 JS 包。默认 flavor（QuickJS）配了这一项会直接报错 |
| `index <name…>` | `index.jhp index.html` | 目录索引与前端控制器 fallback 的候选文件 |
| `binary <cmd…>` | `jhp-fpm` | 仅 `engine fpm` 生效：启动运行时的命令（V8 版 JHP 是 `binary node ../jhp/bin/jhp-fpm`） |
| `fpm <addr>` | 自动 | 连接**已在运行**的 FastCGI 服务（`127.0.0.1:9000`、`unix:/run/jhp.sock`），此时不托管子进程 |
| `workers <n>` | `NumCPU` | 内嵌引擎是 worker 线程（= 引擎实例）数量；`engine fpm` 时是 `jhp-fpm -w`（端点选择见"特性"里的端点自适应） |
| `ini <path>` | – | 传给 `jhp-fpm -c` |
| `env KEY=VALUE` | – | 追加子进程环境变量，可重复 |
| `watch` | 关 | 轮询站点目录（`.jhp`/`.ini`/`.html`），改动后重启运行时；两种引擎都生效（内嵌引擎重建 worker 池，子进程模式重启 `jhp-fpm`），启动失败保留旧运行时 |
| `early_hints` | 关 | 对 HTML 响应发 103 Early Hints，预加载页面引用的同源 css/js |
| `max_body <size>` | `8M` | 请求体上限，超出返回 413；支持 `1KB`/`8M`/`1G` 与纯字节数 |

站点级还可以直接用 Caddy 自带的一切：`encode zstd gzip`、`tls`、`header`、`log`……

## 内嵌引擎（libjhp）

`engine embedded`（或 `auto` 且找到库）时，`.jhp` 在一个**本进程内的引擎实例**里执行
（默认 flavor 是 QuickJS 上下文，V8 flavor 是 isolate）：

```
Caddy handler ──> f.runner.Exec(req)
                    ├─ 选一个空闲 worker（channel 做槽位）
                    ├─ jhp_engine_exec(engine, request_json)
                    │    └─ worker 线程上跑本 flavor 的引擎
                    │         ├─ QuickJS：库自己编译模板
                    │         └─ V8：jhp-embed.cjs 的 handle()
                    │         └─ 统一返回 {status, headers, body(base64)}
                    └─ 头过滤后写回 ResponseWriter
```

### ABI

`libjhp` 只导出 6 个 C 函数（`native/embed/jhp_embed.h`），宿主侧不碰任何 C++/V8 类型：

| 符号 | 作用 |
| --- | --- |
| `jhp_engine_version()` | 返回 `JHP embed <ver>`，用于日志与健康检查 |
| `jhp_engine_new(options_json, err, errlen)` | 建一个引擎实例：QuickJS flavor 直接起运行时；V8 flavor 初始化 libnode、建 `Environment` 并加载 JS 包 |
| `jhp_engine_ready(engine)` | 引擎是否可用 |
| `jhp_engine_exec(engine, request_json, &result)` | 跑一个请求，返回状态/头/体 |
| `jhp_result_free(&result)` | 释放 `exec` 的返回 |
| `jhp_engine_free(engine)` | 关掉引擎实例 |

### 运行时查找顺序

1. `$JHP_EMBED_LIBRARY`（绝对路径，调试/多版本时用）
2. `frankenjhp` 二进制同目录的 `libjhp.dll` / `libjhp.so` / `libjhp.dylib`
3. 同目录的 `ext/` 下同名文件
4. 交给系统动态加载器（Linux 看 `ld.so.conf`/`LD_LIBRARY_PATH`，Windows 看 `PATH`）

找不到库时：`engine auto` 退回托管 `jhp-fpm` 并 warn；`engine embedded` 直接报错
（二进制本身没编 cgo 时也一样：provision 阶段就失败，指明要 `-tags jhp_embed`），
不会静默降级。

### 语义

- `SAPI` 是 `embed`，`SERVER_SOFTWARE` 是 `frankenjhp/<version>`，`X-Powered-By` 是
  `JHP/<version>` —— 模板里可以用它们判断自己跑在哪种宿主上。
- 每个请求都是干净的请求上下文：`$_GET`/`$_POST`/`$_SERVER` 重新构建，模板自己的
  `globalThis` 也重新开一个 realm，和 `jhp-fpm` 一致。
- 一个 worker 一条线程、一个引擎实例，同时只跑一个请求（同步 ABI）；并发由 `workers`
  个 worker 承担，`workers` 默认 `NumCPU`。`exec` 侧超时 60 秒，`init` 侧 30 秒。

## 特性

- **静态优先**：`.jhp` 以外的文件由 `file_server` 直出（Range / If-Modified-Since 由 Caddy 处理）。
- **进程内执行**：`dlopen libjhp → 每 worker 一个引擎实例 → 请求直接回调`，没有子进程开销，
  也不需要 `jhp-fpm`/`fastcgi_pass`；`SAPI` 报 `embed`，`X-Powered-By` 报 `JHP/<ver>`。
- **引擎常驻**：`workers N` 在启动时就开 N 条线程、N 个实例，之后复用；启动日志的
  `threads` 字段就是这 N 条线程的 OS 线程号。
- **可降级**：`engine auto` 在二进制没编 cgo、或找不到 `libjhp` 时退回托管 `jhp-fpm`，
  日志里一条 info/warn 说明原因；但 `engine embedded` 不会降级 —— 没能力就在 provision
  阶段失败，并告诉你要用 `-tags jhp_embed` 重建。
- **扩展名剥离**：`/about` → `about.jhp`；`/blog/post` → `blog/post.jhp`。
- **目录索引**：`/` → `index.jhp`，其次 `index.html`。
- **前端控制器**：没命中任何文件时回退到根 `index.jhp`，路由交给模板自己。
- **103 Early Hints**：从响应体里抽 `<link href=*.css>`、`<script src=*.js>`，只取同源绝对路径，
  最多 6 条，先发 103 再发 200 —— 浏览器可以提前抓资源。
- **热重载**：`watch` 打开后，模板改动 → 重启运行时（不重启 Caddy），失败自动回滚保留旧运行时。
- **端点自适应**：默认走临时目录里的 unix socket，`workers` 多于 1 也走（QuickJS 的
  `jhp-fpm` 是 master 先 `listen` 再 fork，worker 继承同一个 fd）；只有 Windows、以及
  `UnixWorkers=false` 的 V8 flavor 在 `workers > 1` 时改用 TCP 回环 —— 那套 worker 各自
  listen，socket 不共享（见 `runtime_flavor.go`、`process.go` 的 `pickEndpoint`）。
- **停止不留孤儿**：SIGTERM 与随后的 SIGKILL 都发给运行时的**整个进程组**。`jhp-fpm -w N`
  会 fork worker，只杀 master 会让它们攥着监听 fd 和继承来的 stdout 继续活着；`cmd.WaitDelay`
  兜住"worker 握着管道导致 Wait 不返回"这一层。
- **安全细节**：路径穿越防护（`within`）、hop-by-hop 头过滤、请求体上限、`SERVER_SOFTWARE`
  如实报告 `frankenjhp/0.1.3`。
- **零 nginx**：不需要 `fastcgi_pass`、`fastcgi_param` 一长串模板，参数由 handler 直接生成。

## Windows

把对应 flavor 的 Windows 发行包解开，例如 `C:\jhp\`：默认 flavor 需要 `libjhp.dll`、
`jhp8ts.dll`、`ext\`；`-tags jhp_v8` 编出来的还需要 `jhp-embed.cjs` 与 libnode。两种包都有
托管模式要的 `jhp-fpm.exe`。`libjhp.dll` 与 `frankenjhp.exe` 放在一起最省事（查找顺序见上文）：

```caddyfile
:8080 {
	root * C:\sites\demo
	jhp_server {
		engine embedded
		app_root C:\jhp
		workers 4
		watch
	}
	file_server
}
```

托管模式（不想要 cgo 或暂时没编 libjhp.dll）把 `engine fpm` 写上即可：Windows 上没有
unix socket，任何 `workers` 都走 `127.0.0.1:<随机端口>`，命令行是 `-l <addr> -w <n>`；
`frankenjhp.exe` 还会把 `JHP_ROOT` 设成 `binary` 所在目录，让 `jhp8ts.dll` 与 `ext\` 能被
找到。

## 构建与测试

```bash
go build -o frankenjhp ./cmd/frankenjhp                  # 纯 Go 构建（托管 fpm 模式，无工具链也能编）
go build -tags jhp_embed -o frankenjhp ./cmd/frankenjhp  # 内嵌模式 + QuickJS（需 cgo 工具链）
go build -tags jhp_embed,jhp_v8 -o frankenjhp-v8 ./cmd/frankenjhp  # 内嵌模式 + V8
go vet ./...                                             # 静态检查
go test ./...                                            # 单元/集成测试（无 JHP 也能跑：用内置假后端）
go test -tags jhp_embed,jhp_v8 ./...                      # 同一套测试跑另一种 flavor
bash scripts/smoke.sh                                    # 端到端冒烟（engine fpm）
bash scripts/smoke.sh --embedded                         # 端到端冒烟（需要 libjhp.so）
JHP_FLAVOR=v8 bash scripts/smoke.sh --embedded            # 同上，针对 V8 flavor 的二进制
# 去掉 .sh 的执行位（Windows 上 checkout 的仓库就是这样）也照样能跑：
# 用 `bash <脚本>` 调，不要用 `./<脚本>`
```

`build/linux.sh`（Linux）与 `build/windows.ps1`（Windows）**默认**就编内嵌版并把
`libjhp.*` 一起放进压缩包（V8 flavor 还会带上 `jhp-embed.cjs`）；`EMBED=0` / `-NoEmbed`
关掉 cgo，`FLAVOR=v8` / `-Flavor v8` 换成 V8 运行时，
`JHP_EMBED_LIBRARY` 可在运行时指向别处的库。跨架构（如 `build/linux.sh amd64 arm64`
里的 `arm64`）会自动退回纯 Go 构建并打一行 note —— cgo 交叉编译需要目标架构的 C++
工具链和目标架构的 `libjhp.so`，两者都不在包里。

CI 见 `.github/workflows/linux.yaml`（构建 + 测试 + 冒烟 + 产物）与
`.github/workflows/windows.yaml`（`frankenjhp.exe` + 模块注册检查；如需端到端，把 JHP 的
Windows 发行包地址填进 `jhp_win64_zip_url`）。

## 目录

```
cmd/frankenjhp/     入口：caddycmd.Main() + 标准模块 + 本模块
module.go           http.handlers.jhp_server：路由、CGI 参数、103、watch、重试
caddyfile.go        Caddyfile 指令解析
fastcgi.go          最小 FastCGI 客户端（连接池 + KEEP_CONN）
process.go          jhp-fpm 生命周期：选端点、启动、健康等待、重启、清理
runtime_flavor.go   编译期 flavor：库名、ext/、bundle、jhp-fpm 参数表
flavor_quickjs.go   compiledFlavor = jhp-quickjs（默认）
flavor_v8.go        compiledFlavor = jhp（-tags jhp_v8）
proc_unix.go        POSIX 进程组 / SIGTERM / 整组 SIGKILL
proc_windows.go     Windows 进程属性 / 终止
static.go           静态文件、资产抽取、目录扫描
embed/              内嵌引擎：cgo dlopen libjhp（embed_cgo.go）+ 无 cgo 时的 stub
internal/fakefpm/   测试用的极小 FastCGI 后端（不依赖 Node）
examples/           示例站点与 Caddyfile
```

## 许可

与 JHP 一致。
