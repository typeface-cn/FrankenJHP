// Package frankenjhp implements the JHP handler for Caddy: Caddy terminates
// HTTP/1.1, HTTP/2 and HTTP/3, does automatic HTTPS and static files, and hands
// `.jhp` requests to a supervised JHP runtime over FastCGI.
//
// It is the JHP counterpart of FrankenPHP's `php_server`: one binary, one
// Caddyfile, no nginx location blocks and no hand-written fpm unit.
package frankenjhp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/typeface-cn/frankenjhp/embed"
)

// Version is reported as SERVER_SOFTWARE and by `frankenjhp version`.
const (
	Version  = "0.1.3"
	varsRoot = "{http.vars.root}"
)

func init() {
	caddy.RegisterModule(new(FrankenJHP))
	httpcaddyfile.RegisterHandlerDirective("jhp_server", parseCaddyfile)
	httpcaddyfile.RegisterHandlerDirective("frankenjhp", parseCaddyfile)
	// Run before file_server so `.jhp` templates win over the bare file; static
	// files that jhp_server does not claim still fall through to file_server.
	httpcaddyfile.RegisterDirectiveOrder("jhp_server", httpcaddyfile.Before, "file_server")
}

// FrankenJHP serves a directory of `.jhp` templates and static files.
type FrankenJHP struct {
	// Root is the document root. Defaults to the site root set by `root`, then
	// to the current directory.
	Root string `json:"root,omitempty"`

	// Index lists the file names tried for directory requests, in order.
	Index []string `json:"index,omitempty"`

	// FPM is an existing FastCGI endpoint (`unix:/run/jhp-fpm.sock` or
	// `127.0.0.1:9000`). When empty FrankenJHP starts and supervises its own
	// `jhp-fpm`, which is the usual mode.
	FPM string `json:"fpm,omitempty"`

	// Binary is the runtime command to supervise, e.g. `jhp-fpm` or
	// `node ./jhp/bin/jhp-fpm`.
	Binary string `json:"binary,omitempty"`

	// Workers is the number of JHP workers: isolates when the engine is
	// embedded, processes when it is jhp-fpm.
	Workers int `json:"workers,omitempty"`

	// Engine picks how templates run: `auto` (embedded when this binary has it,
	// else FastCGI), `embedded` (libjhp inside the Caddy process, like
	// FrankenPHP's ZTS threads) or `fpm` (supervised jhp-fpm over FastCGI).
	Engine string `json:"engine,omitempty"`

	// AppRoot is where ext/ and jhp-embed.cjs live for the embedded engine.
	AppRoot string `json:"app_root,omitempty"`

	// Bundle overrides the path of jhp-embed.cjs.
	Bundle string `json:"bundle,omitempty"`

	// Ini is an optional jhp.ini passed to the runtime with -c.
	Ini string `json:"ini,omitempty"`

	// Env adds environment variables for the runtime process.
	Env map[string]string `json:"env,omitempty"`

	// Watch restarts the runtime when a template changes.
	Watch bool `json:"watch,omitempty"`

	// EarlyHints sends a 103 response advertising the CSS/JS the page needs.
	EarlyHints bool `json:"early_hints,omitempty"`

	// MaxBody caps request bodies handed to the runtime (default 8 MiB).
	MaxBody int64 `json:"max_body,omitempty"`

	logger *zap.Logger
	ctx    caddy.Context

	proc    *runtimeProcess
	client  *fcgiClient
	network string
	address string

	// Embedded engine (libjhp inside this process).
	//
	// runnerMu guards every read and write of runner: the pool is created on the
	// first request (or at provision time), replaced by the watcher, and closed
	// by Cleanup, which can all overlap with a request that is still in flight.
	runnerMu      sync.Mutex
	runner        embed.Runner
	runnerStart   sync.Once
	runnerPending bool
	runnerErr     error
	runnerRoot    string

	// watchStop is created by Provision and closed by Cleanup. A watcher that
	// starts after Cleanup (the module can be unloaded while a request is still
	// in flight) sees it closed and returns immediately, instead of leaking a
	// goroutine that would later restart a runtime nobody owns.
	watchMu      sync.Mutex
	watchStop    chan struct{}
	watchStart   sync.Once
	watchPending bool
}

// CaddyModule returns the Caddy module information.
func (f *FrankenJHP) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.jhp_server",
		New: func() caddy.Module { return new(FrankenJHP) },
	}
}

// Provision sets defaults and starts the runtime.
func (f *FrankenJHP) Provision(ctx caddy.Context) error {
	f.ctx = ctx
	f.logger = ctx.Logger()

	// No `root` in the jhp_server block: inherit the site root that the Caddyfile
	// `root` directive puts in vars, exactly like file_server does.
	if f.Root == "" {
		f.Root = varsRoot
	}
	docRoot := ""
	if !strings.Contains(f.Root, "{") {
		abs, err := filepath.Abs(f.Root)
		if err != nil {
			return fmt.Errorf("resolving root %q: %w", f.Root, err)
		}
		f.Root = abs
		if st, err := os.Stat(abs); err != nil || !st.IsDir() {
			return fmt.Errorf("document root %q is not a directory", abs)
		}
		docRoot = abs
	}

	if len(f.Index) == 0 {
		f.Index = []string{"index.jhp", "index.html"}
	}
	if f.Workers <= 0 {
		// FrankenPHP sizes its worker pool from the CPU count; so does this.
		f.Workers = runtime.NumCPU()
	}
	if f.MaxBody <= 0 {
		f.MaxBody = 8 << 20
	}

	if f.Engine == "" {
		f.Engine = "auto"
	}
	switch f.Engine {
	case "auto", "embedded", "fpm":
	default:
		return fmt.Errorf("engine must be auto, embedded or fpm, not %q", f.Engine)
	}

	// Which runtime this binary drives is a build-time choice; say it once, up
	// front, so an operator reading the log knows what a failure refers to.
	f.logger.Info("JHP runtime selected at build time",
		zap.String("runtime", compiledFlavor.Name),
		zap.String("about", compiledFlavor.Summary),
		zap.String("app_root", f.appRoot()))
	// `bundle` is a V8-only knob. Accepting it silently on a QuickJS build would
	// leave a config line that looks meaningful and does nothing.
	if f.Bundle != "" && !compiledFlavor.Bundle {
		return fmt.Errorf("bundle %q: this binary targets %s, which has no JavaScript bundle; `bundle` only applies to binaries built with -tags jhp_v8",
			f.Bundle, compiledFlavor.Name)
	}
	// ext/ only matters to the in-process engine: a supervised jhp-fpm loads
	// extensions from its own jhp.ini. Warning about it in fpm mode would send an
	// operator looking for a directory that this process never reads.
	usesEmbedded := f.Engine == "embedded" || (f.Engine == "auto" && embed.Available())
	if usesEmbedded {
		if advisory := compiledFlavor.extAdvisory(f.appRoot()); advisory != "" {
			f.logger.Warn("extensions are not available", zap.String("detail", advisory))
		}
	}
	// `embedded` is a promise about this process, `auto` is a preference.
	// A binary without the cgo bridge can never dlopen libjhp, so saying
	// "embedded" must fail loudly instead of quietly supervising jhp-fpm and
	// then blaming a missing jhp-fpm binary on PATH.
	if f.Engine == "embedded" && !embed.Available() {
		return fmt.Errorf("engine embedded: this frankenjhp was built without -tags jhp_embed, so libjhp can never be loaded; rebuild with -tags jhp_embed, or use engine fpm/auto")
	}
	if f.Engine == "auto" && !embed.Available() {
		f.logger.Info("embedded engine is not compiled into this binary; falling back to supervised jhp-fpm",
			zap.String("hint", "rebuild with -tags jhp_embed for in-process workers"))
	}

	f.watchStop = make(chan struct{})

	if f.Engine != "fpm" && embed.Available() {
		if docRoot == "" {
			// The site root is only known per request; start on the first one.
			f.runnerPending = true
			f.logger.Info("JHP runs embedded: workers start on the first request")
		} else if err := f.startEmbedded(docRoot); err != nil {
			if f.Engine == "embedded" {
				return err
			}
			f.logger.Warn("embedded engine unavailable, falling back to FastCGI", zap.Error(err))
		}
	}
	if f.currentRunner() != nil || f.runnerPending {
		f.logger.Info("serving templates in-process",
			zap.String("engine", "libjhp"),
			zap.String("runtime", compiledFlavor.Name),
			zap.Int("workers", f.Workers))
		if f.Binary != "" {
			f.logger.Warn("`binary` is ignored while the embedded engine is active; use `engine fpm` to supervise jhp-fpm")
		}
		// The watcher rebuilds the pool here, not a child process, so `watch`
		// means the same thing for both engines.
		f.startWatchIfNeeded(docRoot)
		return nil
	}

	if err := f.startFastCGI(docRoot); err != nil {
		return err
	}
	f.startWatchIfNeeded(docRoot)
	return nil
}

// startFastCGI either points the handler at an external endpoint or starts a
// supervised jhp-fpm and connects to it.
//
// It runs from Provision and, for the `auto` fallback, from the first request.
// Caddy's provision context is done by then, so it uses its own: handing a
// cancelled context to waitReady would make the fallback fail instantly with
// ctx.Err() instead of starting the runtime.
func (f *FrankenJHP) startFastCGI(docRoot string) error {
	if f.client != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if f.FPM != "" {
		f.network, f.address = parseEndpoint(f.FPM)
		f.logger.Info("using an existing FastCGI endpoint", zap.String("address", f.FPM))
	} else {
		argv := strings.Fields(f.Binary)
		if len(argv) == 0 {
			argv = []string{defaultRuntimeBinary()}
		}
		proc := &runtimeProcess{
			binary:  argv,
			root:    docRoot,
			iniPath: f.Ini,
			workers: f.Workers,
			env:     f.Env,
			logger:  f.logger,
		}
		if err := proc.start(ctx); err != nil {
			return fmt.Errorf("starting %s: %w", strings.Join(argv, " "), err)
		}
		f.proc = proc
		f.network, f.address = proc.Addr()
		f.logger.Info("supervising the JHP runtime",
			zap.String("command", strings.Join(argv, " ")),
			zap.String("address", f.address),
			zap.Int("workers", f.Workers))
	}

	f.client = newFCGIClient(f.network, f.address, f.Workers, 60*time.Second)
	return nil
}

// startWatchIfNeeded starts the change watcher when `watch` is enabled. The
// directory is only known per request when `root` comes from the Caddyfile
// directive, so that case defers to the first request.
func (f *FrankenJHP) startWatchIfNeeded(docRoot string) {
	if !f.Watch {
		return
	}
	if docRoot == "" {
		f.watchPending = true
		return
	}
	f.startWatcher(docRoot)
}

// Validate is where configuration mistakes that do not need I/O belong.
func (f *FrankenJHP) Validate() error {
	for _, name := range f.Index {
		if strings.ContainsAny(name, `/\`) {
			return fmt.Errorf("index entry %q must be a bare file name", name)
		}
	}
	if f.Workers < 1 {
		return fmt.Errorf("workers must be at least 1")
	}
	return nil
}

// Cleanup stops the watcher, the embedded worker pool and the supervised runtime.
func (f *FrankenJHP) Cleanup() error {
	f.watchMu.Lock()
	if f.watchStop != nil {
		close(f.watchStop)
		f.watchStop = nil
	}
	f.watchMu.Unlock()

	// Take the runner out under the lock so a request that is between the nil
	// check and Exec sees a closed pool (ErrClosed → 502) instead of a nil map.
	f.runnerMu.Lock()
	runner := f.runner
	f.runner = nil
	f.runnerMu.Unlock()
	if runner != nil {
		runner.Close()
	}

	if f.client != nil {
		f.client.Close()
	}
	if f.proc != nil {
		return f.proc.Stop()
	}
	return nil
}

// ServeHTTP resolves the request against the document root and either serves a
// static file or executes the matching template.
func (f *FrankenJHP) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	root := f.rootFor(r)
	if f.runnerPending {
		f.runnerStart.Do(func() {
			if err := f.startEmbedded(root); err != nil {
				f.logger.Error("starting the embedded JHP engine failed", zap.Error(err))
				f.runnerErr = err
				// `auto` promises a supervised jhp-fpm when the embedded engine is
				// unavailable. A lazy start has to honour that too: with a
				// Caddyfile `root` directive the root is only known here, so this
				// is the path every typical site actually takes.
				if f.Engine != "auto" {
					return
				}
				if fallbackErr := f.startFastCGI(root); fallbackErr != nil {
					f.logger.Error("falling back to FastCGI also failed", zap.Error(fallbackErr))
					f.runnerErr = fmt.Errorf("%v; FastCGI fallback failed: %w", err, fallbackErr)
					return
				}
				f.runnerErr = nil
				f.logger.Warn("embedded engine unavailable, falling back to FastCGI", zap.Error(err))
				f.startWatchIfNeeded(root)
			}
		})
	}
	if f.watchPending {
		f.watchStart.Do(func() { f.startWatcher(root) })
	}
	script, static := f.resolve(root, r.URL.Path)

	switch {
	case script != "":
		return f.serveScript(w, r, root, script)
	case static != "":
		f.serveFile(w, r, static)
		return nil
	}
	// Nothing claimed the path: let file_server answer (it renders the 404).
	if next != nil {
		return next.ServeHTTP(w, r)
	}
	return caddyhttp.Error(http.StatusNotFound, nil)
}

// rootFor resolves the effective document root for one request: an explicit
// `root` wins, otherwise the site root set by the Caddyfile `root` directive
// (`{http.vars.root}`), expanded through the request replacer.
func (f *FrankenJHP) rootFor(r *http.Request) string {
	root := f.Root
	if repl, ok := r.Context().Value(caddy.ReplacerCtxKey).(*caddy.Replacer); ok {
		if v, ok := repl.Get("http.vars.root"); ok {
			if s, ok := v.(string); ok && s != "" {
				root = s
			}
		}
		root = repl.ReplaceAll(root, ".")
	}
	if root == "" || strings.Contains(root, "{") {
		root = "."
	}
	if abs, err := filepath.Abs(root); err == nil {
		return abs
	}
	return root
}

// resolve turns a URL path into either a template to execute or a file to send.
// Order matters: an existing file wins over an implicit `.jhp` sibling, and the
// root index is the last resort (the "front controller" pattern).
func (f *FrankenJHP) resolve(root, urlPath string) (script, static string) {
	clean := path.Clean("/" + urlPath)
	full := filepath.Join(root, filepath.FromSlash(clean))
	if !within(root, full) {
		return "", ""
	}

	if st, err := os.Stat(full); err == nil {
		if st.IsDir() {
			for _, name := range f.Index {
				candidate := filepath.Join(full, name)
				if isFile(candidate) {
					if isTemplate(name) {
						return candidate, ""
					}
					return "", candidate
				}
			}
			return "", ""
		}
		if isTemplate(full) {
			return full, ""
		}
		return "", full
	}

	// Extensionless URLs: /about → about.jhp, like a rewrite rule would.
	if candidate := full + ".jhp"; isFile(candidate) {
		return candidate, ""
	}

	// Front controller: unknown paths fall back to the root template.
	for _, name := range f.Index {
		if !isTemplate(name) {
			continue
		}
		candidate := filepath.Join(root, name)
		if isFile(candidate) {
			return candidate, ""
		}
	}
	return "", ""
}

// appRoot is where this binary looks for the runtime's files (`libjhp`,
// `ext/`, and for the V8 runtime the JS bundle): the configured `app_root`,
// else the directory of the running executable.
func (f *FrankenJHP) appRoot() string {
	if f.AppRoot != "" {
		return f.AppRoot
	}
	if exe, err := os.Executable(); err == nil {
		return filepath.Dir(exe)
	}
	return ""
}

// engineOptions is what the pool needs to come up for a given document root.
func (f *FrankenJHP) engineOptions(root string) embed.Options {
	appRoot := f.appRoot()
	return embed.Options{
		Root:    root,
		Ini:     f.Ini,
		AppRoot: appRoot,
		// Only the V8 runtime loads a JavaScript bundle; resolveBundle answers
		// "" for JHP-QuickJS, which compiles templates itself.
		Bundle:  compiledFlavor.resolveBundle(appRoot, f.Bundle),
		Workers: f.Workers,
	}
}

// startEmbedded proves that this binary's runtime layout is on disk before
// dlopen() gets a chance to report it as "libnode.so.108: cannot open shared
// object file" — an error that names the library instead of the file the
// operator forgot to install.
func (f *FrankenJHP) startEmbedded(root string) error {
	appRoot := f.appRoot()
	if missing := compiledFlavor.missingFiles(appRoot, compiledFlavor.resolveBundle(appRoot, f.Bundle)); len(missing) > 0 {
		return fmt.Errorf("%s; missing %s", compiledFlavor.layoutHint(appRoot), strings.Join(missing, ", "))
	}
	return f.startRunner(root)
}

// currentRunner is the pool a request should use, or nil.
func (f *FrankenJHP) currentRunner() embed.Runner {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()
	return f.runner
}

// startRunner boots the embedded engine pool (libjhp inside this process).
func (f *FrankenJHP) startRunner(root string) error {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()

	runner, err := embed.Open(f.engineOptions(root))
	if err != nil {
		return err
	}
	f.runner = runner
	f.runnerRoot = root
	f.logRunner(runner, root)
	return nil
}

// reloadRunner replaces the pool after a template change. The replacement is
// built before the old pool is closed, so a failed build leaves the previous
// engine serving — the rollback `watch` promises. Closing the old pool waits for
// its in-flight requests (EnginePool.Close), so no request is cut in half.
func (f *FrankenJHP) reloadRunner(root string) error {
	f.runnerMu.Lock()
	defer f.runnerMu.Unlock()

	runner, err := embed.Open(f.engineOptions(root))
	if err != nil {
		return err
	}
	old := f.runner
	f.runner = runner
	f.runnerRoot = root
	f.logRunner(runner, root)
	if old != nil && old != runner {
		old.Close()
	}
	return nil
}

func (f *FrankenJHP) logRunner(runner embed.Runner, root string) {
	fields := []zap.Field{
		zap.String("engine", runner.Version()),
		zap.String("runtime", compiledFlavor.Name),
		zap.Int("workers", runner.Size()),
		zap.String("root", root),
	}
	if threads, ok := runner.(interface{ Threads() []uint64 }); ok {
		fields = append(fields, zap.Uint64s("threads", threads.Threads()))
	}
	f.logger.Info("embedded JHP engine ready", fields...)
}

// serveEmbedded runs one template through libjhp on a worker isolate.
func (f *FrankenJHP) serveEmbedded(w http.ResponseWriter, r *http.Request, runner embed.Runner, root, script string, body []byte) error {
	req := embed.Request{
		Method:         r.Method,
		URI:            r.RequestURI,
		Query:          r.URL.RawQuery,
		ScriptFilename: script,
		ScriptName:     scriptName(root, script),
		Headers:        r.Header.Clone(),
		Body:           body,
		Protocol:       r.Proto,
		ServerName:     r.Host,
		RemoteAddr:     clientIP(r),
		HTTPS:          r.TLS != nil,
		ServerSoftware: "frankenjhp/" + Version,
	}
	if !strings.EqualFold(req.ScriptName, r.URL.Path) {
		req.PathInfo = r.URL.Path
	}
	if host, port := splitHostPort(r.Host); host != "" {
		req.ServerName = host
		if port != "" {
			if parsed, err := strconv.Atoi(port); err == nil {
				req.ServerPort = parsed
			}
		}
	}

	resp, err := runner.Exec(req)
	if err != nil {
		f.logger.Error("embedded engine request failed",
			zap.String("script", script), zap.Error(err))
		return caddyhttp.Error(http.StatusBadGateway, err)
	}

	dst := w.Header()
	for name, values := range resp.Headers {
		if isHopByHop(name) {
			continue
		}
		dst[name] = append([]string(nil), values...)
	}
	if f.EarlyHints && isHTMLResponseBody(resp.Body, dst) && r.Method != http.MethodHead {
		f.sendEarlyHints(w, resp.Body)
	}
	writeBody(w, r, resp.Status, resp.Body)
	return nil
}

// roundTrip sends one FastCGI request, tolerating the short window in which a
// watched restart has stopped the old process but the new one is not ready yet.
func (f *FrankenJHP) roundTrip(ctx context.Context, params map[string]string, body []byte) (*fcgiResponse, error) {
	var lastErr error
	for attempt := 0; attempt < 12; attempt++ {
		// f.proc is nil when the endpoint came from `fpm` (or when a reload has
		// not run yet); reading Addr() unconditionally is the original panic.
		if f.proc != nil {
			if netw, addr := f.proc.Addr(); addr != "" {
				f.client.SetEndpoint(netw, addr)
			}
		}
		resp, err := f.client.Do(ctx, params, body)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if !errors.Is(err, ErrFPMUnavailable) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil, lastErr
}

// serveScript runs one template through the FastCGI runtime.
func (f *FrankenJHP) serveScript(w http.ResponseWriter, r *http.Request, root, script string) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, f.MaxBody+1))
	if err != nil {
		return caddyhttp.Error(http.StatusBadRequest, err)
	}
	if int64(len(body)) > f.MaxBody {
		return caddyhttp.Error(http.StatusRequestEntityTooLarge, nil)
	}

	if runner := f.currentRunner(); runner != nil {
		return f.serveEmbedded(w, r, runner, root, script, body)
	}
	if f.proc == nil && f.client == nil {
		// Nothing can run this template: say so instead of falling through to a
		// nil process. `engine embedded` deliberately has no FastCGI fallback.
		return caddyhttp.Error(http.StatusBadGateway,
			fmt.Errorf("no JHP runtime available (embedded engine failed: %v)", f.runnerErr))
	}

	params := f.cgiParams(r, root, script, len(body))
	resp, err := f.roundTrip(r.Context(), params, body)
	if err != nil {
		f.logger.Error("runtime request failed",
			zap.String("script", script),
			zap.Error(err),
			zap.ByteString("stderr", nil))
		return caddyhttp.Error(http.StatusBadGateway, err)
	}
	if len(resp.Stderr) > 0 {
		f.logger.Warn("runtime stderr", zap.ByteString("output", resp.Stderr))
	}

	if f.EarlyHints && isHTMLResponse(resp) && r.Method != http.MethodHead {
		f.sendEarlyHints(w, resp.Body)
	}

	dst := w.Header()
	for name, values := range resp.Headers {
		if isHopByHop(name) {
			continue
		}
		dst[name] = append([]string(nil), values...)
	}
	writeBody(w, r, resp.Status, resp.Body)
	return nil
}

// writeBody sends the status and body, and gives a HEAD request the
// Content-Length a GET would have carried: Go drops the body for HEAD and
// nothing else fills the length in.
func writeBody(w http.ResponseWriter, r *http.Request, status int, body []byte) {
	if status == 0 {
		status = http.StatusOK
	}
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}

// scriptName is the URL path of a script, i.e. its path relative to the site
// root. CGI wants a request path here; SCRIPT_FILENAME carries the disk path.
func scriptName(root, script string) string {
	rel, err := filepath.Rel(root, script)
	if err != nil || strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(script)
	}
	return "/" + filepath.ToSlash(rel)
}

// cgiParams builds the FastCGI environment for one request.
func (f *FrankenJHP) cgiParams(r *http.Request, root, script string, bodyLen int) map[string]string {
	pathInfo := ""
	if scriptName(root, script) != r.URL.Path {
		// The root index stood in for this URL: expose the real path so the
		// template can route on it, exactly like a front controller expects.
		pathInfo = r.URL.Path
	}
	params := map[string]string{
		"GATEWAY_INTERFACE": "CGI/1.1",
		"SERVER_SOFTWARE":   "frankenjhp/" + Version,
		"SERVER_PROTOCOL":   r.Proto,
		"REQUEST_METHOD":    r.Method,
		"REQUEST_URI":       r.RequestURI,
		"QUERY_STRING":      r.URL.RawQuery,
		"SCRIPT_FILENAME":   script,
		"SCRIPT_NAME":       scriptName(root, script),
		"PATH_INFO":         pathInfo,
		"DOCUMENT_ROOT":     root,
		"REMOTE_ADDR":       clientIP(r),
		"CONTENT_LENGTH":    strconv.Itoa(bodyLen),
	}
	if r.TLS != nil {
		params["HTTPS"] = "on"
		params["REQUEST_SCHEME"] = "https"
	} else {
		params["REQUEST_SCHEME"] = "http"
	}
	host, port := splitHostPort(r.Host)
	params["SERVER_NAME"] = host
	if port == "" {
		if r.TLS != nil {
			port = "443"
		} else {
			port = "80"
		}
	}
	params["SERVER_PORT"] = port
	params["HTTP_HOST"] = r.Host

	if ct := r.Header.Get("Content-Type"); ct != "" {
		params["CONTENT_TYPE"] = ct
	}
	for name, values := range r.Header {
		lower := strings.ToLower(name)
		if lower == "content-type" || lower == "content-length" || isHopByHop(lower) {
			continue
		}
		key := "HTTP_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		params[key] = strings.Join(values, ", ")
	}
	return params
}

// sendEarlyHints emits a 103 with Link headers for the assets the body
// references, so the browser can start fetching before the template finishes.
func (f *FrankenJHP) sendEarlyHints(w http.ResponseWriter, body []byte) {
	links := discoverAssets(body)
	if len(links) == 0 {
		return
	}
	header := w.Header()
	// A template may set its own Link header; the 103 adds to it instead of
	// replacing it, and the final response keeps only the template's value.
	existing := append([]string(nil), header.Values("Link")...)
	header["Link"] = append(append([]string(nil), existing...), links...)
	w.WriteHeader(http.StatusEarlyHints)
	if len(existing) == 0 {
		header.Del("Link")
	} else {
		header["Link"] = existing
	}
}

// startWatcher polls the document root and restarts the engine on change. Both
// engines are watched: the embedded pool is rebuilt, the supervised process is
// restarted, and either one keeps serving when the replacement fails.
func (f *FrankenJHP) startWatcher(root string) {
	f.watchMu.Lock()
	stop := f.watchStop
	f.watchMu.Unlock()
	if stop == nil {
		return
	}
	select {
	case <-stop:
		// Cleanup already ran: a watcher started now would outlive the module
		// and restart a runtime nobody owns.
		return
	default:
	}

	snapshot := scanTree(root)
	f.logger.Info("watching for template changes", zap.String("root", root))

	go func() {
		ticker := time.NewTicker(700 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				current := scanTree(root)
				if equalTree(snapshot, current) {
					continue
				}
				snapshot = current
				if err := f.reloadEngine(root); err != nil {
					f.logger.Error("reloading the JHP runtime failed", zap.Error(err))
				} else {
					f.logger.Info("templates changed, JHP runtime restarted")
				}
			}
		}
	}()
}

// reloadEngine restarts whichever engine serves this root.
func (f *FrankenJHP) reloadEngine(root string) error {
	if f.currentRunner() != nil {
		return f.reloadRunner(root)
	}
	if f.proc == nil {
		return errors.New("no JHP runtime to reload")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := f.proc.Reload(ctx); err != nil {
		return err
	}
	// The replacement listens on a freshly picked endpoint, so the pool has to
	// follow it; otherwise the next request dials the retired child's port.
	if f.client != nil {
		f.client.SetEndpoint(f.proc.Addr())
	}
	return nil
}

// ------------------------------------------------------------------ helpers

func parseEndpoint(addr string) (network, address string) {
	if strings.HasPrefix(addr, "unix:") {
		return "unix", strings.TrimPrefix(addr, "unix:")
	}
	if strings.HasPrefix(addr, "/") {
		return "unix", addr
	}
	return "tcp", addr
}

// defaultRuntimeBinary looks for jhp-fpm next to this binary, then on PATH.
func defaultRuntimeBinary() string {
	names := []string{"jhp-fpm"}
	if isWindows() {
		names = []string{"jhp-fpm.exe", "jhp-fpm"}
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		for _, name := range names {
			candidate := filepath.Join(dir, name)
			if isFile(candidate) {
				return candidate
			}
		}
	}
	return names[0]
}

func isFile(name string) bool {
	st, err := os.Stat(name)
	return err == nil && st.Mode().IsRegular()
}

func isTemplate(name string) bool {
	return strings.HasSuffix(strings.ToLower(name), ".jhp")
}

// within reports whether target stays inside root (path traversal guard).
func within(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isHopByHop(name string) bool {
	switch strings.ToLower(name) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

// isHTMLResponseBody answers the same question for an embedded-engine response,
// where the headers are already an http.Header.
func isHTMLResponseBody(_ []byte, header http.Header) bool {
	return strings.Contains(strings.ToLower(header.Get("Content-Type")), "text/html")
}

func isHTMLResponse(resp *fcgiResponse) bool {
	return strings.Contains(strings.ToLower(resp.Headers.Get("Content-Type")), "text/html")
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func splitHostPort(hostport string) (host, port string) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return hostport, ""
	}
	return host, port
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func isWindows() bool {
	return os.PathSeparator == '\\'
}
