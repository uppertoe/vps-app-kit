//go:build !ownership_mutate

package ownership

import (
	"context"

	"github.com/uppertoe/vps-app-kit/gateway"
)

// mutationBuild is true only in the mutation build.
const mutationBuild = false

// switchedOff reports whether the mutation run has switched off one of the
// table's checks. Outside that build it never has.
func switchedOff(string, string) bool { return false }

// noteMutation records, in the mutation build, that a switched-off check was
// reached. Outside that build it does nothing.
func noteMutation(string, string, gateway.Identity, bool) {}

// noteMutationUnder is noteMutation for a list read through VisibleUnder.
func noteMutationUnder(string, string, gateway.Identity, bool, string) {}

func guardMutation() {}

// mutateFile returns ctx unchanged outside the mutation build.
func (p *Policy) mutateFile(ctx context.Context, _ table) context.Context { return ctx }
