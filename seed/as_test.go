package seed_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A program that refers to seed.As builds only with the kitseed tag (or
// kittest): without it the name does not exist, so no image built without the
// tag can contain the constructor.
func TestAsDoesNotExistWithoutTheTag(t *testing.T) {
	build := func(tags string) (string, error) {
		args := []string{"build", "-o", "/dev/null"}
		if tags != "" {
			args = append(args, "-tags", tags)
		}
		args = append(args, "./seed/testdata/prodcall")
		cmd := exec.Command("go", args...)
		cmd.Dir = "../"
		cmd.Env = append(os.Environ(), "GOFLAGS=")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := build(""); err == nil || !strings.Contains(out, "undefined: seed.As") {
		t.Fatalf("a production build that refers to seed.As compiled, or failed for another reason (%v):\n%s", err, out)
	}
	for _, tags := range []string{"kitseed", "kittest"} {
		if out, err := build(tags); err != nil {
			t.Errorf("-tags %s: %v\n%s", tags, err, out)
		}
	}
}
