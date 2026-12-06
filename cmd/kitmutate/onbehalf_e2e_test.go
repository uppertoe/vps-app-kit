package main

import (
	"bytes"
	"testing"
)

// A table whose records an administrator adds for someone else
// (create: on_behalf:admin) must have the role in that mode caught when it
// is switched off, as any other create check is.
func TestMutationCatchesOnBehalf(t *testing.T) {
	e2e(t)
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/onbehalfexample/app.yaml", pkg: "./testkit/onbehalfexample/", run: "^TestOnBehalf$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	for name, want := range map[string]outcome{
		"loans": caught, "loans create": caught, "loans role": caught, "loans list": caught,
		"categories": caught, "categories create": caught,
	} {
		if got[name] != want {
			t.Errorf("%s was %s, want %s", name, got[name], want)
		}
	}
	for name, o := range got {
		if o == missed {
			t.Errorf("%s was missed", name)
		}
	}
}
