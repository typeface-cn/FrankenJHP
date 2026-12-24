package frankenjhp

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// runtimeFlavor is the compile-time description of the JHP runtime this binary
// drives. Two upstream runtimes implement the same libjhp C ABI but not the same
// packaging, and the differences are all things the host has to know:
//
//   - typeface-cn/JHP-QuickJS: QuickJS inside libjhp. Self-contained (libjhp plus
//     the JHP runtime library), extensions in ext/, and no JavaScript bundle —
//     its jhp_engine_new() ignores the "bundle" option entirely.
//   - typeface-cn/JHP: the Node/V8 build. libjhp only starts with libnode and the
//     compiled `jhp-embed.cjs` bundle next to it, and its jhp-fpm/kernel layout
//     differs.
//
// Pick one when building; the default is JHP-QuickJS:
//
//	go build -tags jhp_embed              # typeface-cn/JHP-QuickJS
//	go build -tags jhp_embed,jhp_v8       # typeface-cn/JHP (Node/V8)
//
// Both flavours speak the same `jhp-fpm` CLI (`-l`, `-w`, `-c`): that is the
// JHP-QuickJS spelling, and typeface-cn/JHP is being aligned to it. The
// per-flavour table below is the only place that knows about a CLI or a file
// layout, so a future divergence is a one-line change here instead of a hunt
// through process.go.
type runtimeFlavor struct {
	// Name and Summary are what `frankenjhp version` and the startup log call
	// this runtime, so an operator can tell which one a binary was built for.
	Name    string
	Summary string

	// LibNames are the shared library file names the embedding bridge looks for.
	LibNames []string

	// ExtDir is where this runtime keeps extensions, relative to app_root.
	ExtDir string

	// Bundle says whether libjhp cannot start without a JavaScript bundle, and
	// where to look for it under app_root. False for JHP-QuickJS, which compiles
	// templates itself.
	Bundle      bool
	BundleName  string
	BundlePaths []string

	// SiblingLibs are files that must sit next to libjhp for it to load. Purely
	// advisory: a missing one is reported as a hint, because dlopen() failure
	// messages ("libnode.so.108: cannot open shared object file") point at the
	// library rather than at the file the operator forgot to copy.
	SiblingLibs []string

	// FPM is how the supervised `jhp-fpm` is invoked. An empty field means the
	// runtime does not have that flag, and the host must not invent one.
	FPM fpmFlavor
}

// fpmFlavor maps the supervisor's needs onto one runtime's CLI.
type fpmFlavor struct {
	Listen  string // endpoint: "unix:/path" or "host:port"
	Workers string // worker count
	Ini     string // jhp.ini path
	Docroot string // document root; "" when the runtime has no such flag

	// UnixWorkers says the runtime shares one unix-socket listener across
	// workers by inheriting the descriptor from the master (fork), so a socket
	// path is safe even with workers > 1. Runtimes whose workers each bind their
	// own listener need loopback TCP for that case; otherwise every worker would
	// sit on its own socket and the master would serve nothing.
	UnixWorkers bool
}

// fpmArgs builds the `jhp-fpm` argv for one launch.
//
// Workers is always passed, even for 1: the runtime's own default is 2 (or
// jhp.fpm.max_children from the ini), so omitting the flag silently gives the
// site more processes than it asked for.
func (f runtimeFlavor) fpmArgs(listen string, workers int, root, ini string) []string {
	var args []string
	if f.FPM.Listen != "" && listen != "" {
		args = append(args, f.FPM.Listen, listen)
	}
	if f.FPM.Workers != "" {
		if workers < 1 {
			workers = 1
		}
		args = append(args, f.FPM.Workers, strconv.Itoa(workers))
	}
	if f.FPM.Docroot != "" && root != "" {
		args = append(args, f.FPM.Docroot, root)
	}
	if f.FPM.Ini != "" && ini != "" {
		args = append(args, f.FPM.Ini, ini)
	}
	return args
}

// resolveBundle answers "which JS bundle should this engine load" for the
// current flavour. QuickJS has none, always returning "". The V8 runtime needs
// one; an explicit `bundle` wins, otherwise the stock locations under app_root
// are tried so a release tarball works without extra configuration.
func (f runtimeFlavor) resolveBundle(appRoot, explicit string) string {
	if !f.Bundle {
		return ""
	}
	if explicit != "" {
		return explicit
	}
	for _, rel := range f.BundlePaths {
		candidate := filepath.Join(appRoot, filepath.FromSlash(rel))
		if isFile(candidate) {
			return candidate
		}
	}
	return ""
}

// missingFiles reports the files without which the embedded engine cannot work.
// Only required files: a missing ext/ directory just means no extensions, which
// JHP runs fine without, so it is a separate advisory (extAdvisory).
func (f runtimeFlavor) missingFiles(appRoot, bundle string) []string {
	if !f.Bundle {
		return nil
	}
	if bundle == "" {
		if len(f.BundlePaths) == 0 {
			return []string{f.BundleName}
		}
		return []string{fmt.Sprintf("%s (looked in %s)",
			f.BundleName, filepath.Join(appRoot, filepath.FromSlash(f.BundlePaths[0])))}
	}
	if !isFile(bundle) {
		return []string{bundle}
	}
	return nil
}

// extAdvisory reports a missing extension directory, or "" when it is there.
// Not fatal: JHP without extensions is a working runtime.
func (f runtimeFlavor) extAdvisory(appRoot string) string {
	if f.ExtDir == "" || appRoot == "" {
		return ""
	}
	dir := filepath.Join(appRoot, f.ExtDir)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return fmt.Sprintf("%s not found in %s: the site will run without extensions", f.ExtDir, appRoot)
	}
	return ""
}

// layoutHint explains, in one sentence and for the current flavour, what the
// operator is supposed to have in appRoot. Used in errors so an operator does
// not have to read the source to learn which runtime this binary wants.
func (f runtimeFlavor) layoutHint(appRoot string) string {
	if f.Bundle {
		return fmt.Sprintf("%s expects typeface-cn/JHP (Node/V8) in %s: libjhp, %s, %s and %s/",
			f.Name, appRoot, strings.Join(f.SiblingLibs, ", "), f.BundleName, f.ExtDir)
	}
	return fmt.Sprintf("%s expects typeface-cn/JHP-QuickJS in %s: libjhp%s and %s/ (no JS bundle)",
		f.Name, appRoot, libSuffix(), f.ExtDir)
}

// libSuffix is the platform's shared library extension, for messages only.
func libSuffix() string {
	switch runtime.GOOS {
	case "windows":
		return ".dll"
	case "darwin":
		return ".dylib"
	default:
		return ".so"
	}
}

// Runtime names the JHP runtime this binary was compiled against, and how it is
// packaged, in one line. It is a build-time constant: `version` prints it so an
// operator (or a bug report) never has to guess which flavour is installed.
func Runtime() (name, summary string) {
	return compiledFlavor.Name, compiledFlavor.Summary
}
