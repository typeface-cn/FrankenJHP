//go:build jhp_embed && cgo && (linux || darwin || windows)

package embed

import (
	"testing"
	"time"
)

// These cover the shutdown paths that do not need libjhp loaded: the pool's
// control flow is the same whether the engine came from a real dlopen or not.

// P2-5: a job already queued on a worker that is shutting down must be failed.
// Exec waits on j.done and nothing else would ever close it.
func TestDrainFailsQueuedJobs(t *testing.T) {
	pool := &EnginePool{}
	w := &worker{jobs: make(chan *job, 2)}
	first := &job{done: make(chan struct{})}
	second := &job{done: make(chan struct{})}
	w.jobs <- first
	w.jobs <- second

	pool.drain(w)

	for i, j := range []*job{first, second} {
		if j.err != ErrClosed {
			t.Fatalf("job %d err = %v, want ErrClosed", i, j.err)
		}
		select {
		case <-j.done:
		default:
			t.Fatalf("job %d: done channel left open", i)
		}
	}
	select {
	case <-w.jobs:
		t.Fatal("drain left a job in the queue")
	default:
	}
}

// P2-5: after Close, Exec must return instead of waiting on a worker that has
// already exited. Before the quit case was added the caller blocked forever.
func TestExecReturnsWhenPoolStops(t *testing.T) {
	pool := &EnginePool{
		workers: []*worker{{jobs: make(chan *job, 1)}},
		idle:    make(chan *worker, 1),
		quit:    make(chan struct{}),
	}
	pool.idle <- pool.workers[0]
	close(pool.quit)

	done := make(chan error, 1)
	go func() {
		_, err := pool.Exec(Request{ScriptName: "/index.jhp"})
		done <- err
	}()

	select {
	case err := <-done:
		if err != ErrClosed {
			t.Fatalf("err = %v, want ErrClosed", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Exec hung after the pool was closed")
	}
}
