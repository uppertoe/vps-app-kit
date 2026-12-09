// Package main exercises RunWith on ephemeral ports supplied by the test.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/uppertoe/vps-app-kit/serve"
)

func main() {
	public := listen(os.Args[1])
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	opts := serve.Options{Listener: public, Handler: h, DrainDelay: -1}
	if os.Args[2] != "" {
		opts.InternalListener = listen(os.Args[2])
		opts.Internal = h
	}

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		err := probe("public", public)
		if err == nil && opts.InternalListener != nil {
			err = probe("internal", opts.InternalListener)
		}
		result <- err
		cancel()
	}()
	if err := serve.RunWith(ctx, opts); err != nil {
		log.Fatal(err)
	}
	if err := <-result; err != nil {
		log.Fatal(err)
	}
}

func listen(addr string) net.Listener {
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		log.Fatal(err)
	}
	return ln
}

// Always connect locally, including when the listener was bound to a wildcard.
func probe(name string, ln net.Listener) error {
	client := http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/", ln.Addr().(*net.TCPAddr).Port))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("%s returned %s", name, resp.Status)
	}
	fmt.Printf("%s HTTP %d\n", name, resp.StatusCode)
	return nil
}
