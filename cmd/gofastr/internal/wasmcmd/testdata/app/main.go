// Command app calls one thing of each kind the check names.
package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"plugin"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

var dialer = net.Dialer{KeepAlive: 1}

func listen() (net.Listener, error) { return net.Listen("tcp", ":0") }

func lock() error { return filelock.Lock(os.Stdout) }

func guarded() http.RoundTripper { return netguard.GuardedTransport(false, "app") }

func load() error {
	_, err := plugin.Open("x.so")
	return err
}

func serve(ln net.Listener) error { return (&http.Server{}).Serve(ln) }

func serveTLS() error { return (*http.Server).ListenAndServeTLS(&http.Server{}, "cert", "key") }

func main() {
	ln, err := listen()
	fmt.Println(dialer.KeepAlive, err, lock(), guarded(), load(), serve(ln), serveTLS())
}
