// Package embed runs JHP templates inside the host process through libjhp,
// the shared-library build of JHP. It is the FrankenPHP model: a worker is a
// V8 isolate on a thread, a request is a function call, and there is no child
// process and no FastCGI socket.
//
// The implementation lives behind the `jhp_embed` build tag (it needs cgo and a
// libnode built with --shared); without the tag the package still compiles and
// reports that embedding is unavailable, so the FastCGI backend keeps working.
package embed

import (
	"errors"
	"net/http"
)

// ErrUnsupported means this binary was built without embedding support.
var ErrUnsupported = errors.New(
	"this FrankerJHP build has no JHP embedding: rebuild with `-tags jhp_embed` " +
		"against libjhp, or use the FastCGI backend (`engine fpm`)")

// ErrClosed means the pool was shut down while a request was waiting for a
// worker.
var ErrClosed = errors.New("embedded JHP engine pool is closed")

// Options configures the pool.
type Options struct {
	Root    string            // document root
	Ini     string            // optional jhp.ini
	AppRoot string            // where ext/ and jhp-embed.cjs live
	Bundle  string            // override for jhp-embed.cjs
	Values  map[string]string // ini overrides
	Workers int               // isolates to start
}

// Request is one HTTP request handed to an engine.
type Request struct {
	Method         string
	URI            string
	Query          string
	ScriptFilename string
	ScriptName     string
	PathInfo       string
	Headers        http.Header
	Body           []byte
	Protocol       string
	ServerName     string
	ServerPort     int
	RemoteAddr     string
	HTTPS          bool
	ServerSoftware string
}

// Response is what the engine produced.
type Response struct {
	Status  int
	Headers http.Header
	Body    []byte
}

// Runner is a pool of engines; it is what module.go talks to.
type Runner interface {
	Exec(Request) (*Response, error)
	Size() int
	Version() string
	Close()
}
