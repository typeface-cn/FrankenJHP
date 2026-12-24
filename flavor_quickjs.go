//go:build !jhp_v8

package frankenjhp

// compiledFlavor selects typeface-cn/JHP-QuickJS, the default runtime: QuickJS
// is linked into libjhp, so there is no JS bundle to load and the library is
// self-contained apart from the JHP runtime library and ext/.
//
// Build the V8 flavour with -tags jhp_v8 to target typeface-cn/JHP instead.
var compiledFlavor = runtimeFlavor{
	Name:    "jhp-quickjs",
	Summary: "typeface-cn/JHP-QuickJS (QuickJS inside libjhp; no JS bundle)",
	LibNames: []string{
		"libjhp.so", "libjhp.dylib", "libjhp.dll",
	},
	ExtDir: "ext",
	Bundle: false,
	// Named exactly as the builds produce them (ldd on libjhp.so shows
	// libjhp8ts.so); the Windows release uses the bare jhp8ts.dll.
	SiblingLibs: []string{"libjhp8ts.so", "libjhp8ts.dylib", "jhp8ts.dll"},
	FPM: fpmFlavor{
		Listen:      "-l",
		Workers:     "-w",
		Ini:         "-c",
		UnixWorkers: true,
		// jhp-fpm has no document-root flag: the root travels per request in the
		// FastCGI DOCUMENT_ROOT parameter, which is the one the SAPI actually
		// reads. Passing a flag it does not know would be ignored (today) or
		// rejected (once its argument parser stops forgiving unknown options).
		Docroot: "",
	},
}
