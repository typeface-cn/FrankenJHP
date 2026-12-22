package frankenjhp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/typeface-cn/frankenjhp/internal/fakefpm"
)

// CODE-REVIEW-0.1.3 regression tests. One per finding that can be reproduced
// without Node, libjhp or a JHP checkout.

// P1: a Caddyfile that sets `fpm` never creates a runtimeProcess, so reading
// Addr() unconditionally panicked inside the request goroutine and Caddy turned
// it into an empty reply.
func TestNoRuntimeProcessDoesNotPanic(t *testing.T) {
	f := &FrankenJHP{logger: zap.NewNop(), MaxBody: 1 << 20, Engine: "fpm"}
	r := httptest.NewRequest(http.MethodGet, "/index.jhp", nil)
	w := httptest.NewRecorder()

	defer func() {
		if v := recover(); v != nil {
			t.Fatalf("serveScript panicked: %v", v)
		}
	}()

	err := f.serveScript(w, r, t.TempDir(), filepath.Join(t.TempDir(), "index.jhp"))
	if err == nil {
		t.Fatalf("expected an error with no runtime configured, got status %d", w.Code)
	}
	handlerErr, ok := err.(caddyhttp.HandlerError)
	if !ok {
		t.Fatalf("expected a caddyhttp.Error with a status, got %T: %v", err, err)
	}
	if handlerErr.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", handlerErr.StatusCode)
	}
}

// P2-2: the runtime closes idle keep-alive connections. A pooled connection that
// died between requests made the next request fail with a bare EOF, because the
// client only retried when the dial itself failed.
func TestDeadPooledConnectionIsRetried(t *testing.T) {
	srv, err := fakefpm.Start("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("starting fakefpm: %v", err)
	}
	defer srv.Close()

	network, address, err := splitTCP(srv.Addr())
	if err != nil {
		t.Fatalf("address %q: %v", srv.Addr(), err)
	}
	client := newFCGIClient(network, address, 1, 5*time.Second)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	params := map[string]string{"SCRIPT_NAME": "/index.jhp", "REQUEST_METHOD": "GET"}
	if _, err := client.Do(ctx, params, nil); err != nil {
		t.Fatalf("first request: %v", err)
	}

	client.mu.Lock()
	pooled := len(client.idle)
	for _, conn := range client.idle {
		_ = conn.Close()
	}
	client.mu.Unlock()
	if pooled == 0 {
		t.Fatal("the first request left no pooled connection, so the retry path was not exercised")
	}

	resp, err := client.Do(ctx, params, nil)
	if err != nil {
		t.Fatalf("second request on a dead pooled connection: %v", err)
	}
	if resp.Status != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.Status)
	}
}

// P2-4: Reload stopped the old child first, so a broken runtime binary left the
// site with nothing to serve. The old child now keeps running when the
// replacement fails to start.
func TestFailedReloadKeepsOldRuntime(t *testing.T) {
	p := &runtimeProcess{
		binary:  []string{fakefpmBinary(t)},
		workers: 1,
		env:     map[string]string{},
		logger:  zap.NewNop(),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := p.start(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer p.Stop()

	oldNetwork, oldAddress := p.Addr()
	p.binary = []string{filepath.Join(t.TempDir(), "definitely-missing")}

	if err := p.Reload(ctx); err == nil {
		t.Fatal("reload with a missing binary should fail")
	}

	network, address := p.Addr()
	if network != oldNetwork || address != oldAddress {
		t.Fatalf("rollback moved the endpoint to %s %s, want %s %s", network, address, oldNetwork, oldAddress)
	}
	conn, err := net.DialTimeout(oldNetwork, oldAddress, 2*time.Second)
	if err != nil {
		t.Fatalf("the old runtime stopped serving after a failed reload: %v", err)
	}
	_ = conn.Close()
}

// P3-11: Close() waited on every connection handler, so a client holding an idle
// keep-alive connection kept it from ever returning.
func TestFakeFPMCloseEndsIdleConnections(t *testing.T) {
	srv, err := fakefpm.Start("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("starting fakefpm: %v", err)
	}
	conn, err := net.Dial("tcp", srv.Addr())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	done := make(chan error, 1)
	go func() { done <- srv.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("close: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocked on an idle keep-alive connection")
	}
}

// P3-12: parseSize looked for K/M/G before stripping the B, so "1KB" failed.
func TestParseSize(t *testing.T) {
	cases := map[string]int64{
		"1024":   1024,
		"1K":     1 << 10,
		"1KB":    1 << 10,
		"1KiB":   1 << 10,
		"512MB":  512 << 20,
		"8M":     8 << 20,
		"1G":     1 << 30,
		" 2 kb ": 2 << 10,
	}
	for input, want := range cases {
		got, err := parseSize(input)
		if err != nil {
			t.Fatalf("parseSize(%q): %v", input, err)
		}
		if got != want {
			t.Fatalf("parseSize(%q) = %d, want %d", input, got, want)
		}
	}
	for _, bad := range []string{"", "0", "-1", "abc", "1X"} {
		if _, err := parseSize(bad); err == nil {
			t.Fatalf("parseSize(%q) should fail", bad)
		}
	}
}

// P3-17: END_REQUEST carries an application status. JHP sends status 1 along
// with a complete 500 response, so the status must not override the response —
// otherwise a template error would surface as 502 with no body.
func TestEndRequestWithBodyKeepsResponse(t *testing.T) {
	payload := []byte("Status: 500 Internal Server Error\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Length: 4\r\n\r\nboom")
	addr := responderWithEndStatus(t, payload, 1)

	network, address, err := splitTCP(addr)
	if err != nil {
		t.Fatalf("address %q: %v", addr, err)
	}
	client := newFCGIClient(network, address, 1, 5*time.Second)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.Do(ctx, map[string]string{"SCRIPT_NAME": "/index.jhp"}, nil)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if resp.Status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.Status)
	}
	if string(resp.Body) != "boom" {
		t.Fatalf("body = %q, want %q", resp.Body, "boom")
	}
}

// The other half of P3-17: an application status with no response at all means
// the runtime died before answering, which must not become an empty 200.
func TestEndRequestWithoutBodyIsAnError(t *testing.T) {
	addr := responderWithEndStatus(t, nil, 1)

	network, address, err := splitTCP(addr)
	if err != nil {
		t.Fatalf("address %q: %v", addr, err)
	}
	client := newFCGIClient(network, address, 1, 5*time.Second)
	defer client.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := client.Do(ctx, map[string]string{"SCRIPT_NAME": "/index.jhp"}, nil); err == nil {
		t.Fatal("a request that produced no response must fail")
	}
}

// responderWithEndStatus accepts one connection, reads until the request body is
// complete, then writes the given STDOUT payload followed by an END_REQUEST
// carrying appStatus.
func responderWithEndStatus(t *testing.T, payload []byte, appStatus uint32) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		br := bufio.NewReader(conn)
		for {
			typ, _, content, err := readRecord(br)
			if err != nil {
				return
			}
			if typ == fcgiStdin && len(content) == 0 {
				break
			}
		}

		var buf bytes.Buffer
		if len(payload) > 0 {
			_ = writeRecord(&buf, fcgiStdout, 1, payload)
		}
		_ = writeRecord(&buf, fcgiStdout, 1, nil)
		end := make([]byte, 5)
		binary.BigEndian.PutUint32(end[0:4], appStatus)
		end[4] = fcgiRequestComplete
		_ = writeRecord(&buf, fcgiEndRequest, 1, end)
		_, _ = conn.Write(buf.Bytes())
	}()
	return ln.Addr().String()
}

func splitTCP(addr string) (network, address string, err error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", "", err
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if port == "" {
		return "", "", errors.New("missing port")
	}
	return "tcp", net.JoinHostPort(host, port), nil
}
