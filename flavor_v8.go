//go:build jhp_v8

package frankenjhp

// compiledFlavor selects typeface-cn/JHP, the Node/V8 runtime, when built with
// -tags jhp_v8. Two things make it unlike the QuickJS flavour:
//
//   - libjhp is not self-contained: it needs libnode (shipped as jhp8ts.dll /
//     jhp8ts.so / libnode.so.108) and the compiled `jhp-embed.cjs` bundle, and
//     its jhp_engine_new() fails without the bundle.
//   - its jhp-fpm keeps a --docroot flag, so the supervised process can be told
//     the site root on the command line as well.
//
// The CLI naming follows JHP-QuickJS (-l / -w / -c) on purpose: typeface-cn/JHP
// is being aligned to that spelling, and one FrankenJHP binary should never have
// to guess which of two flag dialects a runtime speaks. A JHP build older than
// that change will reject these flags loudly instead of silently ignoring them,
// which is the failure mode we want.
var compiledFlavor = runtimeFlavor{
	Name:    "jhp",
	Summary: "typeface-cn/JHP (Node/V8: libjhp + libnode + jhp-embed.cjs)",
	LibNames: []string{
		"libjhp.so", "libjhp.dylib", "libjhp.dll",
	},
	ExtDir:      "ext",
	Bundle:      true,
	BundleName:  "jhp-embed.cjs",
	BundlePaths: []string{"dist/jhp-embed.cjs", "jhp-embed.cjs"},
	SiblingLibs: []string{"jhp8ts.dll", "libnode.so.108", "jhp-runtime.cjs"},
	FPM: fpmFlavor{
		Listen:      "-l",
		Workers:     "-w",
		Ini:         "-c",
		Docroot:     "--docroot",
		UnixWorkers: false,
	},
}
