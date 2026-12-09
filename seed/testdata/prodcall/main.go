// Package main refers to seed.As, to prove that a build without the kitseed
// tag cannot.
package main

import (
	"context"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/seed"
)

func main() {
	_ = seed.As(context.Background(), gateway.Identity{Email: "a@b.example", Roles: []string{"user"}, Team: "ws-a"})
}
