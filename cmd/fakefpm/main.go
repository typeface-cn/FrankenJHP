// Command fakefpm is a stand-in for `jhp-fpm` used by CI smoke runs: same CLI
// surface for the flags FrankenJHP passes, but it answers FastCGI itself
// instead of starting a JHP runtime.
//
// The short spellings are the ones JHP-QuickJS accepts (`-l`, `-w`, `-c`) and
// therefore the ones FrankenJHP passes; the long ones are kept so an operator
// can drive this by hand the way older docs spelled it.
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
	var listen, config string
	var workers int
	flag.StringVar(&listen, "l", "127.0.0.1:9000", "listen endpoint (`unix:/path` or `host:port`)")
	flag.StringVar(&listen, "listen", "127.0.0.1:9000", "alias of -l")
	flag.IntVar(&workers, "w", 1, "worker count; accepted for compatibility, ignored")
	flag.IntVar(&workers, "workers", 1, "alias of -w")
	flag.StringVar(&config, "c", "", "jhp.ini path; accepted for compatibility, ignored")
	flag.StringVar(&config, "config", "", "alias of -c")
	flag.Parse()

	network, address, err := fakefpm.ListenArg(listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakefpm:", err)
		os.Exit(2)
	}
	srv, err := fakefpm.Start(network, address)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakefpm: listen:", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "fakefpm listening on %s %s (%d worker(s))\n", network, srv.Addr(), workers)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	_ = srv.Close()
}
