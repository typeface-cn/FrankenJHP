package frankenjhp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The two flavour literals, copied so the table-driven tests can exercise both
// shapes from a single-tag build. Keep them in step with flavor_quickjs.go and
// flavor_v8.go: TestCompiledFlavorMatchesItsFile is what catches drift.
func quickjsLike() runtimeFlavor {
	return runtimeFlavor{
		Name:        "jhp-quickjs",
		ExtDir:      "ext",
		SiblingLibs: []string{"libjhp8ts.so"},
		FPM: fpmFlavor{
			Listen: "-l", Workers: "-w", Ini: "-c",
			UnixWorkers: true,
		},
	}
}

func v8Like() runtimeFlavor {
	return runtimeFlavor{
		Name:        "jhp",
		ExtDir:      "ext",
		Bundle:      true,
		BundleName:  "jhp-embed.cjs",
		BundlePaths: []string{"dist/jhp-embed.cjs", "jhp-embed.cjs"},
		SiblingLibs: []string{"libnode.so.108"},
		FPM: fpmFlavor{
			Listen: "-l", Workers: "-w", Ini: "-c",
			Docroot: "--docroot",
		},
	}
}

// TestFPMArgs pins the argv each runtime actually gets. The flag names are the
// JHP-QuickJS spelling on purpose: one binary must not speak two dialects.
func TestFPMArgs(t *testing.T) {
	cases := []struct {
		name            string
		flavor          runtimeFlavor
		listen          string
		workers         int
		root, ini, want string
	}{
		{
			// No document-root flag exists on QuickJS' jhp-fpm; the root travels
			// in the FastCGI DOCUMENT_ROOT parameter instead. Passing --docroot
			// would be an unknown option.
			name:    "quickjs has no docroot flag",
			flavor:  quickjsLike(),
			listen:  "unix:/run/jhp.sock",
			workers: 3,
			root:    "/srv/site",
			ini:     "/etc/jhp.ini",
			want:    "-l unix:/run/jhp.sock -w 3 -c /etc/jhp.ini",
		},
		{
			name:    "v8 keeps docroot",
			flavor:  v8Like(),
			listen:  "unix:/run/jhp.sock",
			workers: 3,
			root:    "/srv/site",
			ini:     "/etc/jhp.ini",
			want:    "-l unix:/run/jhp.sock -w 3 --docroot /srv/site -c /etc/jhp.ini",
		},
		{
			// The runtime's own default is 2 workers (or jhp.fpm.max_children),
			// so `workers 1` must still be spelled out.
			name:    "one worker is still passed",
			flavor:  quickjsLike(),
			listen:  "127.0.0.1:9000",
			workers: 1,
			want:    "-l 127.0.0.1:9000 -w 1",
		},
		{
			name:    "zero workers becomes one",
			flavor:  quickjsLike(),
			listen:  "127.0.0.1:9000",
			workers: 0,
			want:    "-l 127.0.0.1:9000 -w 1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := strings.Join(tc.flavor.fpmArgs(tc.listen, tc.workers, tc.root, tc.ini), " ")
			if got != tc.want {
				t.Fatalf("fpmArgs = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCompiledFlavorCLI makes sure the binary this test was compiled into
// speaks one consistent dialect, whatever it is.
func TestCompiledFlavorCLI(t *testing.T) {
	f := compiledFlavor
	if f.Name == "" || f.Summary == "" {
		t.Fatalf("flavour must be named: %+v", f)
	}
	if f.FPM.Listen != "-l" || f.FPM.Workers != "-w" || f.FPM.Ini != "-c" {
		t.Fatalf("flavour %s does not use the -l/-w/-c spelling: %+v", f.Name, f.FPM)
	}
	if f.Bundle {
		if f.BundleName == "" || len(f.BundlePaths) == 0 {
			t.Fatalf("a flavour that needs a bundle must say which: %+v", f)
		}
	} else if f.BundleName != "" || len(f.BundlePaths) != 0 {
		t.Fatalf("a flavour without a bundle must not name one: %+v", f)
	}
	// The docroot flag is the one place the two CLIs may still differ, and it
	// must correspond to the flavour, not to a stray literal in process.go.
	if f.Bundle && f.FPM.Docroot == "" {
		t.Errorf("v8 flavour should pass --docroot")
	}
	if !f.Bundle && f.FPM.Docroot != "" {
		t.Errorf("quickjs flavour must not pass a docroot flag, got %q", f.FPM.Docroot)
	}
}

func TestResolveBundle(t *testing.T) {
	if got := quickjsLike().resolveBundle("/srv", "/srv/jhp-embed.cjs"); got != "" {
		t.Fatalf("quickjs must ignore the bundle option, got %q", got)
	}

	v8 := v8Like()
	if got := v8.resolveBundle("/srv", "/explicit/embed.cjs"); got != "/explicit/embed.cjs" {
		t.Fatalf("explicit bundle should win, got %q", got)
	}
	if got := v8.resolveBundle("/srv", ""); got != "" {
		t.Fatalf("nothing on disk should resolve to \"\", got %q", got)
	}

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(root, "dist", "jhp-embed.cjs")
	if err := os.WriteFile(bundle, []byte("//\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := v8.resolveBundle(root, ""); got != bundle {
		t.Fatalf("stock layout should be found, got %q want %q", got, bundle)
	}
}

func TestMissingFiles(t *testing.T) {
	root := t.TempDir()
	// QuickJS needs nothing beyond libjhp, which the bridge itself reports.
	if got := quickjsLike().missingFiles(root, ""); got != nil {
		t.Fatalf("quickjs should require no extra files, got %q", got)
	}
	// V8 without a bundle is a startup failure worth naming up front.
	got := v8Like().missingFiles(root, "")
	if len(got) != 1 || !strings.Contains(got[0], "jhp-embed.cjs") {
		t.Fatalf("v8 should name the bundle, got %q", got)
	}
	// A bundle that was resolved but has since been deleted is also reported.
	if got := v8Like().missingFiles(root, filepath.Join(root, "gone.cjs")); len(got) != 1 {
		t.Fatalf("missing bundle path should be reported, got %q", got)
	}
	// And nothing is reported once it exists.
	f := filepath.Join(root, "jhp-embed.cjs")
	if err := os.WriteFile(f, []byte("//\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := v8Like().missingFiles(root, f); got != nil {
		t.Fatalf("satisfied layout should report nothing, got %q", got)
	}
}

func TestExtAdvisory(t *testing.T) {
	root := t.TempDir()
	if got := quickjsLike().extAdvisory(root); got == "" || !strings.Contains(got, "ext") {
		t.Fatalf("missing ext/ should be advisory, got %q", got)
	}
	if err := os.Mkdir(filepath.Join(root, "ext"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := quickjsLike().extAdvisory(root); got != "" {
		t.Fatalf("present ext/ should be silent, got %q", got)
	}
}

// TestLayoutHint names the runtime it wants, so an operator reading a startup
// error learns which flavour the binary is built for.
func TestLayoutHint(t *testing.T) {
	if got := quickjsLike().layoutHint("/srv"); !strings.Contains(got, "JHP-QuickJS") {
		t.Fatalf("quickjs hint should name JHP-QuickJS, got %q", got)
	}
	if got := v8Like().layoutHint("/srv"); !strings.Contains(got, "Node/V8") {
		t.Fatalf("v8 hint should name Node/V8, got %q", got)
	}
}
