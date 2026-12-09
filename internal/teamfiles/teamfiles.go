// Package teamfiles holds the store of team files that the app's policy
// started with, so that the router, which is built before the policy, can
// create a verified team's file and bind its writes to the team without the
// app passing it anything. Like gateway.RequireTeams it is set once for the
// process by ownership.NewWithStore.
package teamfiles

import (
	"sync/atomic"

	"github.com/uppertoe/vps-app-kit/teamstore"
)

var store atomic.Pointer[teamstore.Store]

// Set records the store. ownership.NewWithStore calls it once its checks pass.
func Set(s *teamstore.Store) { store.Store(s) }

// Store returns the store, or nil when the app's teams keep their records in
// rows, or when the policy has not started.
func Store() *teamstore.Store { return store.Load() }

// On reports whether the app's teams keep their records in files.
func On() bool { return store.Load() != nil }

// Clear forgets the store, for a test.
func Clear() { store.Store(nil) }
