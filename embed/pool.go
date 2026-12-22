//go:build jhp_embed && cgo && (linux || darwin || windows)

package embed

import (
	"fmt"
	"runtime"
	"sync"
)

// This file is the workers half of the embedded engine.
//
// FrankenPHP runs num_workers PHP threads inside one process; this is the same
// shape for JHP. Two properties make that work for a V8 runtime:
//
//  1. Each worker owns an OS thread (runtime.LockOSThread). A goroutine can be
//     rescheduled onto another thread at any safepoint, and a V8 isolate is
//     thread-affine — it has to be entered from the thread that created it, for
//     the whole life of the isolate, not just for one call.
//  2. Each worker owns one isolate running jhp-embed.cjs, and JHP gives every
//     request inside it a fresh realm, so a request cannot observe another
//     request's globals even when they share the worker.

// job is one request in flight on a worker.
type job struct {
	request  Request
	response *Response
	err      error
	done     chan struct{}
}

// worker is one isolate pinned to one thread.
type worker struct {
	engine  *Engine
	jobs    chan *job
	started chan error
	thread  uint64
}

// EnginePool spreads requests over a fixed set of worker threads.
type EnginePool struct {
	library *Library
	options Options
	workers []*worker
	idle    chan *worker
	quit    chan struct{}
	wg      sync.WaitGroup
	once    sync.Once
}

// Open loads libjhp and starts `options.Workers` worker threads.
func Open(options Options) (Runner, error) {
	library, err := Load()
	if err != nil {
		return nil, err
	}
	count := options.Workers
	if count < 1 {
		count = 1
	}
	pool := &EnginePool{
		library: library,
		options: options,
		idle:    make(chan *worker, count),
		quit:    make(chan struct{}),
	}
	for i := 0; i < count; i++ {
		w := &worker{jobs: make(chan *job, 1), started: make(chan error, 1)}
		pool.start(w)
		if err := <-w.started; err != nil {
			pool.Close()
			return nil, fmt.Errorf("worker %d: %w", i+1, err)
		}
		pool.workers = append(pool.workers, w)
		pool.idle <- w
	}
	return pool, nil
}

// start launches one worker and waits for its isolate to come up.
func (p *EnginePool) start(w *worker) {
	p.wg.Add(1)
	go func() {
		defer p.wg.Done()

		// Pin first: the isolate is created, entered and destroyed below, and
		// all of that has to happen on this same thread.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		w.thread = currentThreadID()
		engine, err := p.library.newEngine(p.options)
		if err != nil {
			w.started <- err
			return
		}
		w.engine = engine
		w.started <- nil

		for {
			select {
			case <-p.quit:
				// Anything already queued has to be failed here: Exec waits on
				// j.done, and nothing else would ever close it.
				p.drain(w)
				// Freed on the thread that owns it, before it is unpinned.
				engine.close()
				return
			case j := <-w.jobs:
				if j == nil {
					continue
				}
				j.response, j.err = engine.exec(j.request)
				close(j.done)
			}
		}
	}()
}

// drain fails every job already handed to a worker that is shutting down.
func (p *EnginePool) drain(w *worker) {
	for {
		select {
		case j := <-w.jobs:
			if j != nil {
				j.err = ErrClosed
				close(j.done)
			}
		default:
			return
		}
	}
}

// Exec runs one request on a free worker thread.
func (p *EnginePool) Exec(request Request) (*Response, error) {
	if p == nil || len(p.workers) == 0 {
		return nil, ErrUnsupported
	}

	var w *worker
	select {
	case w = <-p.idle:
	case <-p.quit:
		return nil, ErrClosed
	}

	j := &job{request: request, done: make(chan struct{})}
	select {
	case w.jobs <- j:
	case <-p.quit:
		p.idle <- w
		return nil, ErrClosed
	}

	select {
	case <-j.done:
		p.idle <- w
		return j.response, j.err
	case <-p.quit:
		// The worker may have exited between the send and its select, so drain
		// cannot promise this job is answered. Report the shutdown instead of
		// blocking the caller forever. The worker is not handed back: the pool is
		// closing and no one will ask for it.
		return nil, ErrClosed
	}
}

// Size reports the number of worker threads.
func (p *EnginePool) Size() int {
	if p == nil {
		return 0
	}
	return len(p.workers)
}

// Threads reports the OS thread id of every worker, in start order. It exists
// to make "these really are threads" checkable from a test or a log line.
func (p *EnginePool) Threads() []uint64 {
	if p == nil {
		return nil
	}
	out := make([]uint64, 0, len(p.workers))
	for _, w := range p.workers {
		out = append(out, w.thread)
	}
	return out
}

// Version reports the engine version of the loaded library.
func (p *EnginePool) Version() string {
	if p == nil || p.library == nil {
		return ""
	}
	return p.library.Version()
}

// Close stops every worker. A request already inside engine.exec finishes; one
// still queued on a worker gets ErrClosed rather than waiting forever; new ones
// get ErrClosed.
func (p *EnginePool) Close() {
	if p == nil {
		return
	}
	p.once.Do(func() {
		close(p.quit)
		p.wg.Wait()
	})
}
