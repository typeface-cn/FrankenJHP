package frankenjhp

import (
	"context"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// TestManagedProcess drives the supervisor against the bundled fake responder,
// so it runs anywhere Go does — no Node, no JHP checkout.
func TestManagedProcess(t *testing.T) {
	for _, workers := range []int{1, 2} {
		p := &runtimeProcess{
			binary:  []string{fakefpmBinary(t)},
			workers: workers,
			env:     map[string]string{},
			logger:  zap.NewNop(),
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if err := p.start(ctx); err != nil {
			cancel()
			t.Fatalf("workers=%d start: %v", workers, err)
		}
		network, address := p.Addr()
		conn, err := net.DialTimeout(network, address, 2*time.Second)
		if err != nil {
			t.Fatalf("workers=%d dial %s %s: %v", workers, network, address, err)
		}
		_ = conn.Close()
		t.Logf("workers=%d ok: %s %s", workers, network, address)

		if err := p.Reload(ctx); err != nil {
			t.Fatalf("workers=%d reload: %v", workers, err)
		}
		newNetwork, newAddress := p.Addr()
		if newAddress == address && newNetwork == network {
			t.Fatalf("workers=%d reload kept the old endpoint %s", workers, address)
		}
		conn, err = net.DialTimeout(newNetwork, newAddress, 2*time.Second)
		if err != nil {
			t.Fatalf("workers=%d dial after reload: %v", workers, err)
		}
		_ = conn.Close()
		_ = p.Stop()
		cancel()
	}
}

// TestRealRuntime is opt-in: it exercises the real `jhp-fpm`, which needs Node
// and a JHP checkout. Point JHP_FPM at it (e.g. "node ../jhp/bin/jhp-fpm").
func TestRealRuntime(t *testing.T) {
	cmdline := strings.TrimSpace(jhpFPMCommand())
	if cmdline == "" {
		t.Skip("set JHP_FPM to run against the real jhp-fpm")
	}
	parts := strings.Fields(cmdline)
	p := &runtimeProcess{
		binary:  parts,
		workers: 1,
		env:     map[string]string{},
		logger:  zap.NewNop(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer p.Stop()
	network, address := p.Addr()
	conn, err := net.DialTimeout(network, address, 2*time.Second)
	if err != nil {
		t.Fatalf("dial %s %s: %v", network, address, err)
	}
	_ = conn.Close()
	t.Logf("real runtime ok: %s %s", network, address)
}

// fakefpmBinary builds cmd/fakefpm once per test run and returns its path.
func fakefpmBinary(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	out := filepath.Join(dir, "fakefpm"+exeSuffix())
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not in PATH")
	}
	build := exec.Command("go", "build", "-o", out, "./cmd/fakefpm")
	if msg, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building fakefpm: %v\n%s", err, msg)
	}
	return out
}

// exeSuffix is ".exe" on Windows and empty elsewhere; a bare "fakefpm" is not
// an executable there, which is exactly how this test failed on the Windows
// runner before.
func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

func jhpFPMCommand() string {
	return envOr("JHP_FPM", "")
}
