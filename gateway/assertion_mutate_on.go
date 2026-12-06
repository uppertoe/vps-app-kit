//go:build ownership_mutate

// The mutation build. Under the ownership_mutate tag, with
// KIT_ASSERTION_DISABLE=signature, the verifier stops checking the signed
// identity assertion's signature, as though the app had forgotten it, and
// accepts a token signed by anyone for a key the set lists. cmd/kitmutate
// runs an app's tests this way once, and the run must fail its access matrix:
// testkit sends every admitted request again with a forged signature, which
// must be refused.
//
// Each time the check is reached, the verifier appends a line to the file in
// KIT_OWNERSHIP_REPORT, in package ownership's format: "signed identity",
// "signature", "a request", and whether the signature was bad, which is
// whether switching the check off let the request through.

package gateway

import (
	"fmt"
	"os"
	"sync"
	"testing"
)

const (
	envAssertionDisable = "KIT_ASSERTION_DISABLE"
	envMutationReport   = "KIT_OWNERSHIP_REPORT"
)

func signatureSwitchedOff() bool {
	switch v := os.Getenv(envAssertionDisable); v {
	case "":
		return false
	case "signature":
		if !testing.Testing() {
			panic("gateway: this binary was built with the ownership_mutate tag, which switches checks off; it runs only under go test")
		}
		return true
	default:
		panic(fmt.Sprintf("gateway: %s names %q; the only check it switches off is signature", envAssertionDisable, v))
	}
}

var notedSignature sync.Map

func noteSignatureMutation(forged bool) {
	if !signatureSwitchedOff() {
		return
	}
	path := os.Getenv(envMutationReport)
	if path == "" {
		return
	}
	line := fmt.Sprintf("signed identity\tsignature\ta request\t%t\n", forged)
	if _, seen := notedSignature.LoadOrStore(path+"\x00"+line, true); seen {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, "gateway: the mutation report:", err)
		return
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		fmt.Fprintln(os.Stderr, "gateway: the mutation report:", err)
	}
}
