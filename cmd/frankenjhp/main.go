// Command frankenjhp is a Caddy distribution that serves JHP templates the way
// FrankenPHP serves PHP: a single binary is the web server, the HTTP/1-2-3
// stack, automatic HTTPS, and the supervisor for the JHP runtime.
package main

import (
	"fmt"
	"os"

	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"

	// Standard Caddy modules: http, tls, automatic HTTPS, file_server, encode,
	// reverse_proxy, the admin API, logging and the Caddyfile adapter.
	_ "github.com/caddyserver/caddy/v2/modules/standard"

	"github.com/typeface-cn/frankenjhp"
	"github.com/typeface-cn/frankenjhp/embed"
)

func main() {
	// `version` has to name the thing the operator installed, not the library it
	// is built on; the Caddy build string still follows.
	switch args := os.Args; {
	case len(args) == 2 && (args[1] == "version" || args[1] == "-v" || args[1] == "--version"):
		caddyVersion, _ := caddy.Version()
		fmt.Printf("frankenjhp %s (caddy %s)\n", frankenjhp.Version, caddyVersion)
		// Say out loud whether this binary was compiled with the dlopen()
		// bridge: a build tag is invisible at run time, and "engine embedded"
		// silently falling back to the supervised runtime is exactly the
		// confusion this line prevents.
		if embed.Available() {
			fmt.Println("embed support: yes (-tags jhp_embed, libjhp dlopen()ed at run time)")
		} else {
			fmt.Println("embed support: no (built without -tags jhp_embed; engine auto = supervised jhp-fpm)")
		}
		// Which upstream runtime this binary is paired with is also a build tag,
		// and getting it wrong is a link/startup failure deep inside dlopen().
		name, summary := frankenjhp.Runtime()
		fmt.Printf("jhp runtime: %s (%s)\n", name, summary)
		return
	}
	caddycmd.Main()
}
