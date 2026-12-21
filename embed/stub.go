//go:build !jhp_embed || !cgo

package embed

// Available reports whether this binary can embed JHP.
func Available() bool { return false }

// Open always fails without the jhp_embed build tag.
func Open(Options) (Runner, error) { return nil, ErrUnsupported }
