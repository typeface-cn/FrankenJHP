//go:build jhp_embed && cgo && (linux || darwin || windows)

// libjhp binding: dlopen() + the C ABI from jhp/native/embed/jhp_embed.h.

package embed

/*
#cgo linux LDFLAGS: -ldl
#cgo darwin LDFLAGS: -ldl

#include <stddef.h>
#include <stdio.h>
#include <stdlib.h>

#ifdef _WIN32
#include <windows.h>
#else
#include <dlfcn.h>
#endif

typedef struct jhp_engine jhp_engine;

typedef struct {
	int status;
	char* headers;
	size_t headers_len;
	char* body;
	size_t body_len;
	char* error;
} jhp_result;

typedef jhp_engine* (*jhp_new_fn)(const char*, char*, size_t);
typedef int (*jhp_exec_fn)(jhp_engine*, const char*, jhp_result*);
typedef void (*jhp_free_engine_fn)(jhp_engine*);
typedef void (*jhp_free_result_fn)(jhp_result*);
typedef const char* (*jhp_version_fn)(void);

// Both platforms go through the same three entry points so the Go side never
// has to know which loader it is talking to.
#ifdef _WIN32
static void* jhp_dlopen(const char* path) {
	HMODULE handle = LoadLibraryA(path);
	if (handle != NULL) return (void*)handle;
	const DWORD plain = GetLastError();
	// 126 means a dependency is missing, not the file. Retry with the library's
	// own directory as the search base, so jhp8ts.dll is found beside
	// libjhp.dll even when that directory is not on PATH.
	handle = LoadLibraryExA(path, NULL, LOAD_WITH_ALTERED_SEARCH_PATH);
	if (handle == NULL) {
		const DWORD altered = GetLastError();
		SetLastError(altered != 0 ? altered : plain);
	}
	return (void*)handle;
}
static void* jhp_dlsym(void* handle, const char* name) {
	return (void*)GetProcAddress((HMODULE)handle, name);
}
static void jhp_dlclose(void* handle) {
	FreeLibrary((HMODULE)handle);
}
// One buffer per thread: two goroutines can fail to load at once (a test suite
// building several libraries in parallel), and a shared buffer lets one
// overwrite the other's message before it is copied out.
#ifdef _MSC_VER
#define JHP_THREAD_LOCAL __declspec(thread)
#else
#define JHP_THREAD_LOCAL _Thread_local
#endif
static char* jhp_last_error(void) {
	static JHP_THREAD_LOCAL char buffer[512];
	DWORD code = GetLastError();
	buffer[0] = 0;
	if (code == 0) return buffer;
	if (!FormatMessageA(FORMAT_MESSAGE_FROM_SYSTEM | FORMAT_MESSAGE_IGNORE_INSERTS,
	                    NULL, code, MAKELANGID(LANG_NEUTRAL, SUBLANG_DEFAULT),
	                    buffer, (DWORD)sizeof(buffer), NULL)) {
		snprintf(buffer, sizeof(buffer), "Windows error %lu", (unsigned long)code);
	}
	return buffer;
}
#else
static void* jhp_dlopen(const char* path) { return dlopen(path, RTLD_NOW | RTLD_GLOBAL); }
static void* jhp_dlsym(void* handle, const char* name) { return dlsym(handle, name); }
static void jhp_dlclose(void* handle) { dlclose(handle); }
static char* jhp_last_error(void) { return dlerror(); }
#endif

static jhp_engine* jhp_call_new(void* fn, const char* options, char* err, size_t err_len) {
	return ((jhp_new_fn)fn)(options, err, err_len);
}
static int jhp_call_exec(void* fn, jhp_engine* engine, const char* request, jhp_result* out) {
	return ((jhp_exec_fn)fn)(engine, request, out);
}
static void jhp_call_free_engine(void* fn, jhp_engine* engine) {
	((jhp_free_engine_fn)fn)(engine);
}
static void jhp_call_free_result(void* fn, jhp_result* result) {
	((jhp_free_result_fn)fn)(result);
}
static const char* jhp_call_version(void* fn) {
	return ((jhp_version_fn)fn)();
}
*/
import "C"

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unsafe"
)

// Available reports whether this binary can embed JHP.
func Available() bool { return true }

// Library is one loaded libjhp.
type Library struct {
	handle  unsafe.Pointer
	newFn   unsafe.Pointer
	execFn  unsafe.Pointer
	freeFn  unsafe.Pointer
	freeRes unsafe.Pointer
	verFn   unsafe.Pointer
	path    string
}

// Path returns the file the library was loaded from.
func (l *Library) Path() string { return l.path }

// Version reports the engine version of the library itself.
func (l *Library) Version() string {
	if l.verFn == nil {
		return ""
	}
	value := C.jhp_call_version(l.verFn)
	if value == nil {
		return ""
	}
	return C.GoString(value)
}

var (
	libOnce sync.Once
	libRef  *Library
	libErr  error
)

// Load returns the process-wide library, trying $JHP_EMBED_LIBRARY, the
// executable's directory, then the loader path.
func Load() (*Library, error) {
	libOnce.Do(func() {
		for _, candidate := range Candidates() {
			library, err := OpenLibrary(candidate)
			if err == nil {
				libRef = library
				return
			}
			// Keep the first failure: it belongs to the highest-priority
			// candidate, which is the one the operator actually pointed at. The
			// last error is usually just "libjhp.so: cannot open shared object
			// file" from the bare loader path, which explains nothing.
			if libErr == nil {
				libErr = err
			}
		}
		if libErr == nil {
			libErr = ErrUnsupported
		}
	})
	return libRef, libErr
}

// Candidates lists what Load() tries, in order.
func Candidates() []string {
	var out []string
	if explicit := os.Getenv("JHP_EMBED_LIBRARY"); explicit != "" {
		out = append(out, explicit)
	}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		out = append(out, filepath.Join(dir, libName()), filepath.Join(dir, "ext", libName()))
	}
	return append(out, libName())
}

func libName() string {
	switch runtime.GOOS {
	case "windows":
		return "libjhp.dll"
	case "darwin":
		return "libjhp.dylib"
	default:
		return "libjhp.so"
	}
}

// OpenLibrary dlopen()s one file and resolves the ABI.
func OpenLibrary(path string) (*Library, error) {
	cPath := C.CString(path)
	defer C.free(unsafe.Pointer(cPath))

	handle := C.jhp_dlopen(cPath)
	if handle == nil {
		return nil, fmt.Errorf("dlopen %s: %s", path, dlError())
	}
	library := &Library{handle: handle, path: path}
	for _, symbol := range []struct {
		name string
		slot *unsafe.Pointer
	}{
		{"jhp_engine_new", &library.newFn},
		{"jhp_engine_exec", &library.execFn},
		{"jhp_engine_free", &library.freeFn},
		{"jhp_result_free", &library.freeRes},
		{"jhp_engine_version", &library.verFn},
	} {
		cName := C.CString(symbol.name)
		resolved := C.jhp_dlsym(handle, cName)
		C.free(unsafe.Pointer(cName))
		if resolved == nil {
			// Release the handle: keeping it would pin a broken library for the
			// life of the process, and the caller may still load a good one.
			C.jhp_dlclose(handle)
			return nil, fmt.Errorf("%s: missing symbol %s", path, symbol.name)
		}
		*symbol.slot = resolved
	}
	return library, nil
}

func dlError() string {
	message := C.jhp_last_error()
	if message == nil {
		return "unknown error"
	}
	return C.GoString(message)
}

// Engine is one worker: a V8 isolate running jhp-embed.cjs.
type Engine struct {
	lib *Library
	mu  sync.Mutex
	ptr *C.jhp_engine
}

func (l *Library) newEngine(options Options) (*Engine, error) {
	payload := map[string]any{"root": options.Root}
	if options.Ini != "" {
		payload["ini"] = options.Ini
	}
	if options.AppRoot != "" {
		payload["appRoot"] = options.AppRoot
	}
	if options.Bundle != "" {
		payload["bundle"] = options.Bundle
	}
	if len(options.Values) > 0 {
		payload["values"] = options.Values
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	cOptions := C.CString(string(encoded))
	defer C.free(unsafe.Pointer(cOptions))

	const errSize = 1024
	buffer := C.malloc(errSize)
	if buffer == nil {
		return nil, fmt.Errorf("out of memory")
	}
	defer C.free(buffer)
	errText := (*C.char)(buffer)
	errTextPtr := unsafe.Pointer(buffer)
	for i := 0; i < errSize; i++ {
		*(*byte)(unsafe.Pointer(uintptr(errTextPtr) + uintptr(i))) = 0
	}

	engine := C.jhp_call_new(l.newFn, cOptions, errText, errSize)
	if engine == nil {
		return nil, fmt.Errorf("jhp_engine_new: %s", C.GoString(errText))
	}
	return &Engine{lib: l, ptr: engine}, nil
}

func (e *Engine) exec(request Request) (*Response, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ptr == nil {
		return nil, fmt.Errorf("engine is closed")
	}

	headers := map[string]string{}
	for name, values := range request.Headers {
		if len(values) > 0 {
			headers[name] = strings.Join(values, ", ")
		}
	}
	port := request.ServerPort
	if port == 0 {
		if request.HTTPS {
			port = 443
		} else {
			port = 80
		}
	}
	payload := map[string]any{
		"method":         request.Method,
		"uri":            request.URI,
		"query":          request.Query,
		"scriptFilename": request.ScriptFilename,
		"scriptName":     request.ScriptName,
		"pathInfo":       request.PathInfo,
		"headers":        headers,
		"body":           base64.StdEncoding.EncodeToString(request.Body),
		"protocol":       request.Protocol,
		"serverName":     request.ServerName,
		"serverPort":     port,
		"remoteAddr":     request.RemoteAddr,
		"https":          request.HTTPS,
		"serverSoftware": request.ServerSoftware,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	cRequest := C.CString(string(encoded))
	defer C.free(unsafe.Pointer(cRequest))

	var result C.jhp_result
	if code := C.jhp_call_exec(e.lib.execFn, e.ptr, cRequest, &result); code != 0 {
		message := "request failed"
		if result.error != nil {
			message = C.GoString(result.error)
		}
		C.jhp_call_free_result(e.lib.freeRes, &result)
		return nil, fmt.Errorf("%s", message)
	}
	if result.body == nil {
		C.jhp_call_free_result(e.lib.freeRes, &result)
		return nil, fmt.Errorf("engine returned no payload")
	}
	raw := C.GoString(result.body)
	C.jhp_call_free_result(e.lib.freeRes, &result)

	var envelope struct {
		Status  int    `json:"status"`
		Headers string `json:"headers"`
		Body    string `json:"body"`
	}
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return nil, fmt.Errorf("decoding engine payload: %w", err)
	}
	body, err := base64.StdEncoding.DecodeString(envelope.Body)
	if err != nil {
		return nil, fmt.Errorf("decoding engine body: %w", err)
	}

	response := &Response{Status: envelope.Status, Headers: http.Header{}, Body: body}
	for _, line := range strings.Split(envelope.Headers, "\r\n") {
		if line == "" {
			continue
		}
		name, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		response.Headers.Add(strings.TrimSpace(name), strings.TrimSpace(value))
	}
	if response.Status == 0 {
		response.Status = 200
	}
	return response, nil
}

func (e *Engine) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ptr == nil {
		return
	}
	C.jhp_call_free_engine(e.lib.freeFn, e.ptr)
	e.ptr = nil
}
