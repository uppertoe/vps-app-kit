package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnAppReadsItsOwnManifestWithNoSourcesFile(t *testing.T) {
	dir := t.TempDir()
	write := func(p, s string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("capabilities.yaml", "schema: 1\ncomponent: Rota\nslug: rota\nroots: [\"internal/*\"]\ncapabilities:\n  - id: rota.swap\n    name: Shift swaps\n    kind: capability\n    summary: A person can offer a shift and a colleague can take it.\n    aka: [trade a shift]\n    code: [internal/swap]\n    tests: [internal/swap/swap_test.go]\n")
	write("internal/swap/swap.go", "package swap\n")
	write("internal/swap/swap_test.go", "package swap\n")
	write(".github/workflows/ci.yml", "jobs:\n  ci:\n    uses: uppertoe/vps-app-kit/.github/workflows/app-ci.yml@v1\n")
	for _, a := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "first (#1)"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"check", "-dir", dir}, nil, &out, &errb); code != 0 {
		t.Fatalf("check exit %d: %s%s", code, out.String(), errb.String())
	}
	out.Reset()
	if code := run([]string{"find", "-dir", dir, "trade", "a", "shift"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "rota.swap") {
		t.Fatalf("find exit %d: %s", code, out.String())
	}
	out.Reset()
	if code := run([]string{"generate", "-dir", dir}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "`rota.swap`") || !strings.Contains(out.String(), "wired in CI") {
		t.Fatalf("generate exit %d: %s", code, out.String())
	}
	for _, args := range [][]string{
		{"find", "-dir", dir, "-n", "-1", "swaps"},
		{"generate", "-dir", dir, "-snapshot", filepath.Join(dir, "missing.json")},
	} {
		if code := run(args, nil, &out, &errb); code != 2 {
			t.Fatalf("invalid invocation %v must exit 2, got %d", args, code)
		}
	}

	write("sources.yaml", "schema: 1\ncomponents: [{name: Unavailable, repo: missing, ref: HEAD, manifest: capabilities.yaml}]\n")
	out.Reset()
	errb.Reset()
	if code := run([]string{"find", "-dir", dir, "-sources", filepath.Join(dir, "sources.yaml"), "-checkouts", dir, "-json", "swaps"}, nil, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "[]" || !strings.Contains(errb.String(), "sources not read: Unavailable") {
		t.Fatalf("an incomplete JSON search must disclose the unavailable source: %d, %q, %q", code, out.String(), errb.String())
	}

	if code := run([]string{"bogus"}, nil, &out, &errb); code != 2 {
		t.Fatalf("an unknown command must exit 2, got %d", code)
	}
}
