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
)

func main() {
	// `version` has to name the thing the operator installed, not the library it
	// is built on; the Caddy build string still follows.
	switch args := os.Args; {
	case len(args) == 2 && (args[1] == "version" || args[1] == "-v" || args[1] == "--version"):
		caddyVersion, _ := caddy.Version()
		fmt.Printf("frankenjhp %s (caddy %s)\n", frankenjhp.Version, caddyVersion)
		return
	}
	caddycmd.Main()
}
