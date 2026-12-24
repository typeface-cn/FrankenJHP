//go:build jhp_v8 && jhp_quickjs

package frankenjhp

// A binary targets exactly one JHP runtime. Building with both tags lands here
// on purpose: the identifier below is undefined, so the compiler stops with a
// message that names the mistake instead of a pile of redeclaration errors in
// other files.
var _ = pick_one_runtime_flavour__jhp_v8__or_none_for_jhp_quickjs__not_both
