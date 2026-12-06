//go:build ownership_mutate

// The mutation build. Under the ownership_mutate tag, Check and Visible stop
// restricting the table named in KIT_OWNERSHIP_DISABLE, as though the app
// had forgotten its checks there. cmd/kitmutate runs an app's tests once per
// declared table in this build, and each run must fail its access matrix,
// which proves the matrix would catch a missing check on that table.

package ownership

import (
	"os"
	"testing"
)

func disabled(table string) bool { return os.Getenv("KIT_OWNERSHIP_DISABLE") == table }

// guardMutation stops a program built with the tag from running outside a
// test, so that a binary without its checks can never serve.
func guardMutation() {
	if !testing.Testing() {
		panic("ownership: this binary was built with the ownership_mutate tag, which switches checks off; it runs only under go test")
	}
}
