package frankenjhp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
)

// errNotListening marks "the child came up but never bound the endpoint", which
// is the failure a lost port race produces and the one worth retrying.
var errNotListening = errors.New("runtime did not start listening")

// runtimeProcess supervises the `jhp-fpm` child process that actually executes
// templates. FrankenPHP can run PHP inside its own threads; a JHP runtime is a
// Node isolate, so the truthful equivalent is one supervised runtime process
// (or a cluster of them) that FrankenJHP owns: it picks the socket, starts the
// process, waits until it accepts connections, restarts it on reload, and kills
// it on shutdown. From the operator's side it still is "one binary, one
// command" — no hand-written fpm unit and no nginx config.
type runtimeProcess struct {
	binary  []string // argv prefix, e.g. ["jhp-fpm"] or ["node", "./bin/jhp-fpm"]
	root    string   // document root handed to jhp-fpm (-t)
	iniPath string   // optional jhp.ini (-c)
	workers int
	env     map[string]string
	logger  *zap.Logger

	network string // "unix" or "tcp"
	address string
	tempDir string

	mu   sync.Mutex
	cmd  *exec.Cmd
	done chan struct{}
}

// listenDescription renders the endpoint the way jhp-fpm's --listen expects it.
func (p *runtimeProcess) listenArg() string {
	if p.network == "unix" {
		return "unix:" + p.address
	}
	return p.address
}

// pickEndpoint reserves a socket path (POSIX) or a free loopback port.
//
// A unix socket is preferred: nothing on the network can reach it, and there is
// no port to lose to another process between picking and binding. Two cases
// fall back to loopback TCP: Windows, where AF_UNIX support is uneven, and
// runtimes whose workers each bind their own listener instead of inheriting the
// master's descriptor (compiledFlavor.FPM.UnixWorkers) — with such a runtime a
// socket path plus `-w 2` leaves every worker on its own socket and the master
// with none, which shows up here as "never started listening".
func (p *runtimeProcess) pickEndpoint() error {
	if runtime.GOOS != "windows" && (p.workers <= 1 || compiledFlavor.FPM.UnixWorkers) {
		dir, err := os.MkdirTemp("", "fjhp")
		if err != nil {
			return err
		}
		// sun_path is ~104 bytes on Linux; MkdirTemp in TMPDIR is short enough.
		p.tempDir = dir
		p.network = "unix"
		p.address = filepath.Join(dir, "fpm.sock")
		return nil
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	addr := listener.Addr().(*net.TCPAddr)
	_ = listener.Close()
	p.network = "tcp"
	p.address = net.JoinHostPort("127.0.0.1", strconv.Itoa(addr.Port))
	return nil
}

func (p *runtimeProcess) start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.startInternal(ctx)
}

// startInternal starts the child; the caller holds p.mu.
func (p *runtimeProcess) startInternal(ctx context.Context) error {
	if p.cmd != nil {
		return nil
	}

	// pickEndpoint reserves a TCP port by listening once and closing it, so the
	// port can be taken by someone else before the child binds it. That race is
	// rare but it fails provision outright, so a TCP endpoint gets a few tries on
	// fresh ports. A unix socket cannot lose this race.
	attempts := 1
	if p.network == "" || p.network == "tcp" {
		attempts = 3
	}

	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if p.network == "" {
			if err = p.pickEndpoint(); err != nil {
				return err
			}
		}
		err = p.launch(ctx)
		if err == nil {
			return nil
		}
		_ = p.stopLocked()
		if !errors.Is(err, errNotListening) || p.network != "tcp" {
			return err
		}
		p.network, p.address = "", ""
	}
	return err
}

// launch starts the child once on the endpoint p already picked.
func (p *runtimeProcess) launch(ctx context.Context) error {
	if _, err := os.Stat(p.binary[0]); err != nil && !strings.ContainsRune(p.binary[0], os.PathSeparator) {
		if _, lookErr := exec.LookPath(p.binary[0]); lookErr != nil {
			return fmt.Errorf("cannot find the JHP FastCGI server %q: %w", p.binary[0], lookErr)
		}
	}

	// The CLI belongs to the runtime, not to us: compiledFlavor is the only
	// place that knows which flags this build's `jhp-fpm` accepts, and what its
	// defaults are. Every flag it declares is always passed — `jhp-fpm` starts
	// two workers (or jhp.fpm.max_children) when it is not told otherwise, so an
	// omitted `-w 1` is a silently oversized site.
	args := append([]string{}, p.binary[1:]...)
	args = append(args, compiledFlavor.fpmArgs(p.listenArg(), p.workers, p.root, p.iniPath)...)

	// Deliberately not exec.CommandContext: the caddy.Context that provisions a
	// module is done once provisioning finishes, which would kill every child
	// started later by a watched reload. Children are stopped explicitly.
	cmd := exec.Command(p.binary[0], args...)
	cmd.Env = os.Environ()
	// JHP_ROOT tells the runtime where its own jhp8ts.dll / ext/ live, which is
	// what makes a relocated install work on Windows.
	if len(p.binary) > 0 {
		if exe, err := exec.LookPath(p.binary[0]); err == nil {
			cmd.Env = append(cmd.Env, "JHP_ROOT="+filepath.Dir(exe))
		}
	}
	for key, value := range p.env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Stdout = &logWriter{logger: p.logger, level: "info"}
	cmd.Stderr = &logWriter{logger: p.logger, level: "error"}
	cmd.SysProcAttr = sysProcAttr()
	// Stdout/Stderr are log writers, so exec gives the child a pipe and copies it
	// from a goroutine that Wait() joins. A forked jhp-fpm worker inherits that
	// pipe and keeps writing to it, so Wait would block long after the master is
	// gone. WaitDelay closes the pipe once the child itself has exited.
	cmd.WaitDelay = 5 * time.Second

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting %s: %w", strings.Join(p.binary, " "), err)
	}
	p.cmd = cmd
	p.done = make(chan struct{})
	go func(done chan struct{}, cmd *exec.Cmd) {
		err := cmd.Wait()
		if err != nil {
			p.logger.Error("jhp-fpm exited", zap.Error(err))
		}
		close(done)
	}(p.done, cmd)

	if err := p.waitReady(ctx, 15*time.Second); err != nil {
		// The caller (startInternal) stops and cleans up on failure; doing it
		// here too would double-release the socket directory.
		return err
	}
	p.logger.Info("jhp-fpm is ready", zap.String("listen", p.listenArg()), zap.Int("workers", p.workers))
	return nil
}

// waitReady polls the endpoint until it accepts a connection.
func (p *runtimeProcess) waitReady(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		if time.Now().After(deadline) {
			return fmt.Errorf("%w on %s within %s", errNotListening, p.listenArg(), timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.done:
			return errors.New("jhp-fpm exited before it started listening")
		default:
		}
		conn, err := net.DialTimeout(p.network, p.address, 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (p *runtimeProcess) stopLocked() error {
	if p.cmd == nil {
		p.cleanupSocket()
		return nil
	}
	done := p.done
	_ = terminate(p.cmd)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		// The runtime did not take the hint (jhp-fpm's SIGTERM handler restarts
		// accept(), so it usually does not); take the whole group down.
		_ = killProcess(p.cmd)
		<-done
	}
	p.cmd = nil
	p.done = nil
	p.cleanupSocket()
	return nil
}

func (p *runtimeProcess) cleanupSocket() {
	if p.tempDir != "" {
		_ = os.RemoveAll(p.tempDir)
		p.tempDir = ""
	}
}

// Stop shuts the runtime down.
func (p *runtimeProcess) Stop() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopLocked()
}

// Addr reports the endpoint the runtime is listening on, if any.
func (p *runtimeProcess) Addr() (network, address string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.network, p.address
}

// Reload restarts the runtime, which drops compiled-template caches — the same
// effect FrankenPHP's file watcher has. The replacement is built on a fresh
// endpoint and only then is the old child retired: node's cluster workers cannot
// hand a listener over to a replacement, and stopping first would leave the site
// without a runtime whenever the new process fails to start.
func (p *runtimeProcess) Reload(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	oldCmd, oldDone := p.cmd, p.done
	oldNetwork, oldAddress, oldTempDir := p.network, p.address, p.tempDir
	p.cmd, p.done = nil, nil
	p.network, p.address, p.tempDir = "", "", ""

	if err := p.startInternal(ctx); err != nil {
		// Roll back: the old child was never touched, so it keeps serving.
		p.cmd, p.done = oldCmd, oldDone
		p.network, p.address = oldNetwork, oldAddress
		p.tempDir = oldTempDir
		return err
	}

	p.retire(oldCmd, oldDone, oldTempDir)
	return nil
}

// retire shuts down a child that is no longer serving. The replacement is
// already listening, so a slow exit delays the reload but not the traffic.
func (p *runtimeProcess) retire(cmd *exec.Cmd, done chan struct{}, tempDir string) {
	if cmd != nil && cmd.Process != nil {
		_ = terminate(cmd)
		if done != nil {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		}
	}
	if tempDir != "" {
		_ = os.RemoveAll(tempDir)
	}
}

type logWriter struct {
	logger *zap.Logger
	level  string
	mu     sync.Mutex
	buf    []byte
}

// A child that writes megabytes without a newline (a progress bar using \r, a
// dumped buffer) must not grow this buffer without bound.
const (
	maxLogLine = 64 << 10
	maxLogTail = 4 << 10
)

func (w *logWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for {
		idx := bytes.IndexByte(w.buf, '\n')
		if idx == -1 {
			break
		}
		line := strings.TrimRight(string(w.buf[:idx]), "\r")
		w.buf = w.buf[idx+1:]
		w.emit(line)
	}
	if len(w.buf) > maxLogLine {
		head := string(w.buf[:maxLogTail])
		w.buf = w.buf[:0]
		w.emit(head + " … (truncated, no newline)")
	}
	return len(p), nil
}

func (w *logWriter) emit(line string) {
	if line == "" {
		return
	}
	if w.level == "error" {
		w.logger.Error(line)
		return
	}
	w.logger.Info(line)
}
