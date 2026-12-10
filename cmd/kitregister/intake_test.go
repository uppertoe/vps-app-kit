package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntakeFileAndStdinKeepUnsearchedOriginal(t *testing.T) {
	dir := t.TempDir()
	request := []byte("A synthetic request.\r\n")
	input := filepath.Join(dir, "request.txt")
	if err := os.WriteFile(input, request, 0600); err != nil {
		t.Fatal(err)
	}
	for _, fromFile := range []bool{false, true} {
		output := filepath.Join(t.TempDir(), "draft.md")
		args := []string{"intake", "-dir", dir, "-out", output}
		in := bytes.NewReader(request)
		if fromFile {
			args = append(args, "-request", input)
			in = bytes.NewReader(nil)
		}
		var stdout, stderr bytes.Buffer
		if code := run(args, in, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "not read") {
			t.Fatalf("expected incomplete: %d %s", code, stderr.String())
		}
		raw, err := os.ReadFile(output)
		if err != nil || !bytes.Contains(raw, request) {
			t.Fatal("missing preserved request")
		}
	}
}
