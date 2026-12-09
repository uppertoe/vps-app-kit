// Package main starts the kit's server on a loopback address, so that a test
// can build it with and without a tag and see whether it serves.
package main

import (
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/uppertoe/vps-app-kit/serve"
)

func main() {
	go func() {
		time.Sleep(1500 * time.Millisecond)
		fmt.Println("serving")
		os.Exit(0)
	}()
	if err := serve.Run(nil, "127.0.0.1:0", http.NotFoundHandler()); err != nil {
		fmt.Println(err)
		os.Exit(3)
	}
}
