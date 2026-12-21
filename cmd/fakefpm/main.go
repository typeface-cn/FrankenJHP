// Command fakefpm is a stand-in for `jhp-fpm` used by CI smoke runs: same CLI
// surface for the flags FrankenJHP passes, but it answers FastCGI itself
// instead of starting Node.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/typeface-cn/frankenjhp/internal/fakefpm"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:9000", "listen address (`unix:/path` or `host:port`)")
	flag.Int("workers", 1, "accepted for compatibility, ignored")
	flag.String("docroot", "", "accepted for compatibility, ignored")
	flag.String("config", "", "accepted for compatibility, ignored")
	flag.Parse()

	network, address, err := fakefpm.ListenArg(*listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakefpm:", err)
		os.Exit(2)
	}
	srv, err := fakefpm.Start(network, address)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakefpm: listen:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "fakefpm listening on %s %s\n", network, srv.Addr())

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	_ = srv.Close()
}
