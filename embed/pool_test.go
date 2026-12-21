//go:build jhp_embed && cgo && (linux || darwin || windows)

package embed

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// These tests need a real libjhp plus the bundle, which only exist after a
// build. Point them at one with:
//
//	JHP_LIBRARY=../jhp/build/embed/libjhp.so
//	JHP_BUNDLE=../jhp/dist/jhp-embed.cjs
//	JHP_ROOT=../jhp/examples/www
//
// Without JHP_LIBRARY they skip, so `go test ./...` stays usable on a machine
// with no shared libnode.
func testOptions(t *testing.T, workers int) Options {
	t.Helper()
	lib := os.Getenv("JHP_LIBRARY")
	if lib == "" {
		t.Skip("JHP_LIBRARY not set; skipping the embedding tests")
	}
	if _, err := os.Stat(lib); err != nil {
		t.Fatalf("JHP_LIBRARY=%s: %v", lib, err)
	}
	root := os.Getenv("JHP_ROOT")
	if root == "" {
		root = filepath.Join("..", "..", "jhp", "examples", "www")
	}
	bundle := os.Getenv("JHP_BUNDLE")
	if bundle == "" {
		bundle = filepath.Join("..", "..", "jhp", "dist", "jhp-embed.cjs")
	}
	// Load() reads this first, so the test never has to guess a search path.
	if err := os.Setenv("JHP_EMBED_LIBRARY", lib); err != nil {
		t.Fatal(err)
	}
	return Options{Root: root, Bundle: bundle, AppRoot: filepath.Dir(bundle), Workers: workers}
}

func openPool(t *testing.T, workers int) *EnginePool {
	t.Helper()
	runner, err := Open(testOptions(t, workers))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	pool, ok := runner.(*EnginePool)
	if !ok {
		t.Fatalf("Open returned %T", runner)
	}
	t.Cleanup(pool.Close)
	return pool
}

func request(root string) Request { return requestScript(root, "index.jhp") }

func requestScript(root, name string) Request {
	return Request{
		Method:         "GET",
		URI:            "/" + name,
		ScriptFilename: filepath.Join(root, name),
		ScriptName:     "/" + name,
		Protocol:       "HTTP/1.1",
		ServerName:     "localhost",
		ServerPort:     8080,
		RemoteAddr:     "127.0.0.1",
	}
}

// TestWorkersAreThreads checks the property the whole design rests on: N
// workers means N distinct OS threads, each with its own isolate.
func TestWorkersAreThreads(t *testing.T) {
	pool := openPool(t, 3)
	threads := pool.Threads()
	if len(threads) != 3 {
		t.Fatalf("got %d threads, want 3 (%v)", len(threads), threads)
	}
	seen := map[uint64]bool{}
	for _, id := range threads {
		if id == 0 {
			t.Fatalf("worker reported thread id 0: %v", threads)
		}
		if seen[id] {
			t.Fatalf("two workers share thread %d: %v", id, threads)
		}
		seen[id] = true
	}
}

// TestConcurrentRequestsStayCorrect runs requests over every worker at once:
// if an isolate were entered from more than one thread, or two requests shared
// a realm, this is where it would fall over.
func TestConcurrentRequestsStayCorrect(t *testing.T) {
	pool := openPool(t, 4)
	opts := testOptions(t, 4)

	const total = 40
	var wg sync.WaitGroup
	errs := make(chan error, total)
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := pool.Exec(request(opts.Root))
			if err != nil {
				errs <- err
				return
			}
			if resp.Status != 200 {
				errs <- fmt.Errorf("status %d", resp.Status)
				return
			}
			if len(resp.Body) == 0 {
				errs <- fmt.Errorf("empty body")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent request failed: %v", err)
	}
}

// TestCloseWhileIdle makes sure shutting the pool down frees the isolates on
// their own threads and rejects later work instead of hanging.
func TestCloseWhileIdle(t *testing.T) {
	pool := openPool(t, 2)
	pool.Close()
	if _, err := pool.Exec(request(testOptions(t, 2).Root)); err == nil {
		t.Fatal("Exec after Close returned no error")
	}
}

// TestOneWorkerKeepsRequestsApart is the realm half of the guarantee: the same
// worker (one isolate, one thread) must still give every request a clean
// global, the way PHP gives every request a clean process.
func TestOneWorkerKeepsRequestsApart(t *testing.T) {
	dir := t.TempDir()
	source := "<?js globalThis.counter = (globalThis.counter || 0) + 1; js?>" +
		"<?js= globalThis.counter ?>"
	if err := os.WriteFile(filepath.Join(dir, "leak.jhp"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}

	options := testOptions(t, 1)
	options.Root = dir
	runner, err := Open(options)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	pool := runner.(*EnginePool)
	defer pool.Close()

	for i := 0; i < 3; i++ {
		resp, err := pool.Exec(requestScript(dir, "leak.jhp"))
		if err != nil {
			t.Fatalf("request %d: %v", i+1, err)
		}
		// A shared realm renders 1, 2, 3 here.
		if got := string(resp.Body); got != "1" {
			t.Fatalf("request %d: body %q, want \"1\"", i+1, got)
		}
	}
}
