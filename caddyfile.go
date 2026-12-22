package frankenjhp

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
)

// parseCaddyfile wires the directive into the HTTP app.
func parseCaddyfile(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var f FrankenJHP
	if err := f.UnmarshalCaddyfile(h.Dispenser); err != nil {
		return nil, err
	}
	return &f, nil
}

// UnmarshalCaddyfile parses:
//
//	jhp_server [<matcher>] {
//	    root            <dir>
//	    index           <name...>
//	    fpm             <address>
//	    binary          <command...>
//	    workers         <n>
//	    ini             <path>
//	    env             <KEY=VALUE...>
//	    early_hints
//	    watch
//	    max_body        <size>
//	}
func (f *FrankenJHP) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next() // consume the directive name
	if d.NextArg() {
		return d.ArgErr()
	}

	for d.NextBlock(0) {
		switch d.Val() {
		case "root":
			if !d.NextArg() {
				return d.ArgErr()
			}
			f.Root = d.Val()
			if d.NextArg() {
				return d.ArgErr()
			}

		case "index":
			args := d.RemainingArgs()
			if len(args) == 0 {
				return d.ArgErr()
			}
			f.Index = append(f.Index, args...)

		case "fpm":
			if !d.NextArg() {
				return d.ArgErr()
			}
			f.FPM = d.Val()
			if d.NextArg() {
				return d.ArgErr()
			}

		case "binary":
			args := d.RemainingArgs()
			if len(args) == 0 {
				return d.ArgErr()
			}
			f.Binary = strings.Join(args, " ")

		case "engine":
			if !d.NextArg() {
				return d.ArgErr()
			}
			f.Engine = d.Val()
			if d.NextArg() {
				return d.ArgErr()
			}
		case "app_root":
			if !d.NextArg() {
				return d.ArgErr()
			}
			f.AppRoot = d.Val()
			if d.NextArg() {
				return d.ArgErr()
			}
		case "bundle":
			if !d.NextArg() {
				return d.ArgErr()
			}
			f.Bundle = d.Val()
			if d.NextArg() {
				return d.ArgErr()
			}
		case "workers":
			if !d.NextArg() {
				return d.ArgErr()
			}
			n, err := strconv.Atoi(d.Val())
			if err != nil || n < 1 {
				return d.Errf("workers must be a positive integer, got %q", d.Val())
			}
			f.Workers = n

		case "ini":
			if !d.NextArg() {
				return d.ArgErr()
			}
			f.Ini = d.Val()
			if d.NextArg() {
				return d.ArgErr()
			}

		case "env":
			args := d.RemainingArgs()
			if len(args) == 0 {
				return d.ArgErr()
			}
			if f.Env == nil {
				f.Env = map[string]string{}
			}
			for _, pair := range args {
				key, value, ok := strings.Cut(pair, "=")
				if !ok || key == "" {
					return d.Errf("env expects KEY=VALUE, got %q", pair)
				}
				f.Env[key] = value
			}

		case "early_hints":
			if d.NextArg() {
				return d.ArgErr()
			}
			f.EarlyHints = true

		case "watch":
			if d.NextArg() {
				return d.ArgErr()
			}
			f.Watch = true

		case "max_body":
			if !d.NextArg() {
				return d.ArgErr()
			}
			size, err := parseSize(d.Val())
			if err != nil {
				return d.Errf("max_body: %v", err)
			}
			f.MaxBody = size
			if d.NextArg() {
				return d.ArgErr()
			}

		default:
			return d.Errf("unrecognized jhp_server option %q", d.Val())
		}
	}
	return nil
}

// parseSize accepts plain bytes and the usual suffixes: 1K, 1KB, 1KiB, 8M, 1G.
func parseSize(value string) (int64, error) {
	text := strings.ToUpper(strings.TrimSpace(value))
	// Drop the byte suffix before looking for the multiplier; "1KB" is what
	// people write, and reading K first made it fail on the leftover "B".
	text = strings.TrimSuffix(text, "B")
	text = strings.TrimSuffix(text, "I")
	multiplier := int64(1)
	switch {
	case strings.HasSuffix(text, "K"):
		multiplier, text = 1<<10, strings.TrimSuffix(text, "K")
	case strings.HasSuffix(text, "M"):
		multiplier, text = 1<<20, strings.TrimSuffix(text, "M")
	case strings.HasSuffix(text, "G"):
		multiplier, text = 1<<30, strings.TrimSuffix(text, "G")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid size %q", value)
	}
	if n > (1<<62)/multiplier {
		return 0, fmt.Errorf("size %q is too large", value)
	}
	return n * multiplier, nil
}
