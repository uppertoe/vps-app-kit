package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinCLIProducesExistingSchemaAndRefusesInvalidFlags(t *testing.T) {
	dir := t.TempDir()
	manifest := "schema: 1\ncomponent: Toy\nslug: toy\ncapabilities: []\n"
	if err := os.WriteFile(filepath.Join(dir, "capabilities.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, a := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "-m", "fixture"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, a...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	source := filepath.Join(dir, "sources.yaml")
	if err := os.WriteFile(source, []byte("schema: 1\ncomponents: [{name: Toy, repo: toy, self: true, ref: HEAD, manifest: capabilities.yaml}]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outFile := filepath.Join(dir, "locked.yaml")
	var out, errs bytes.Buffer
	args := []string{"pin", "-dir", dir, "-sources", source, "-out", outFile, "-ref", "Toy=refs/heads/main"}
	if code := run(args, nil, &out, &errs); code != 0 {
		t.Fatalf("pin exit %d: %s", code, errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := run([]string{"generate", "-dir", dir, "-sources", outFile}, nil, &out, &errs); code != 0 || !strings.Contains(out.String(), "| Toy |") {
		t.Fatalf("round trip: %d %s %s", code, out.String(), errs.String())
	}
	for _, bad := range [][]string{
		{"pin", "-dir", dir, "-sources", source},
		{"pin", "-dir", dir, "-out", filepath.Join(dir, "missing-sources.yaml")},
		{"pin", "-sources", source, "-out", outFile},
		{"pin", "-sources", source, "-out", filepath.Join(dir, "duplicate.yaml"), "-ref", "Toy=HEAD", "-ref", "Toy=main"},
		{"pin", "-sources", source, "-out", filepath.Join(dir, "empty.yaml"), "-ref", "Toy="},
		{"pin", "-sources", source, "-out", filepath.Join(dir, "argument.yaml"), "unexpected"},
	} {
		if code := run(bad, nil, &out, &errs); code != 2 {
			t.Fatalf("invalid invocation %v: exit %d", bad, code)
		}
	}
}
