package frankenjhp

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/typeface-cn/frankenjhp/internal/fakefpm"
)

func TestFCGIClientRoundTrip(t *testing.T) {
	srv, err := fakefpm.Start("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("start fake responder: %v", err)
	}
	defer srv.Close()

	client := newFCGIClient("tcp", srv.Addr(), 4, 5*time.Second)
	defer client.Close()

	params := map[string]string{
		"SCRIPT_NAME":     "/index.jhp",
		"SERVER_PROTOCOL": "HTTP/1.1",
		"REQUEST_METHOD":  "GET",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for i := 0; i < 3; i++ { // the second and third requests reuse a pooled conn
		resp, err := client.Do(ctx, params, []byte("payload"))
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if resp.Status != 200 {
			t.Fatalf("request %d: status = %d, want 200", i, resp.Status)
		}
		body := string(resp.Body)
		if !strings.Contains(body, "fake-fpm /index.jhp") {
			t.Fatalf("request %d: unexpected body %q", i, body)
		}
		if !strings.Contains(body, "stdin=7") {
			t.Fatalf("request %d: stdin not forwarded: %q", i, body)
		}
		if got := resp.Headers["X-Fake-Fpm"]; len(got) == 0 && len(resp.Headers["X-Fake-FPM"]) == 0 {
			t.Fatalf("request %d: missing X-Fake-FPM header, got %v", i, resp.Headers)
		}
	}
}

func TestFCGIClientUnavailable(t *testing.T) {
	client := newFCGIClient("tcp", "127.0.0.1:1", 1, 300*time.Millisecond)
	defer client.Close()
	_, err := client.Do(context.Background(), map[string]string{"SCRIPT_NAME": "/x.jhp"}, nil)
	if err == nil {
		t.Fatal("want an error for a closed port")
	}
	if !strings.Contains(err.Error(), "not accepting requests") {
		t.Fatalf("want ErrFPMUnavailable, got %v", err)
	}
}

// TestParseCGIResponse covers the header parsing the runtime sits behind.
func TestParseCGIResponse(t *testing.T) {
	raw := "Status: 201 Created\r\nContent-Type: text/html\r\nX-Multi: a\r\nX-Multi: b\r\n\r\nbody"
	resp := &fcgiResponse{}
	if err := parseCGIResponse([]byte(raw), resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if resp.Status != 201 {
		t.Fatalf("status = %d, want 201", resp.Status)
	}
	if string(resp.Body) != "body" {
		t.Fatalf("body = %q", resp.Body)
	}
	if len(resp.Headers["X-Multi"]) != 2 {
		t.Fatalf("multi-value header lost: %v", resp.Headers)
	}
}

func envOr(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}
