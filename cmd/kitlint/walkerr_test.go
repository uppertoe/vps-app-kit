package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A directory kitlint cannot read must stop the run with an error. Before
// the walkers returned their errors, an unreadable directory left the
// findings short and the linter reported a pass.
func TestUnreadableDirectoryIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read any directory")
	}
	root := t.TempDir()
	write(t, root, "main.go", "package main\n")
	write(t, root, "design-docs/_index.md", "---\ntitle: Demo\n---\n")
	write(t, root, "internal/web/templates/a.html", "<p>hi</p>")
	for _, dir := range []string{"design-docs", "internal"} {
		p := filepath.Join(root, dir)
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
	}
	checks := map[string]func() error{
		"lint":                  func() error { _, err := lint(root); return err },
		"checkDocs":             func() error { _, err := checkDocs(root, demo()); return err },
		"checkPolls":            func() error { _, err := checkPolls(root); return err },
		"checkOwnership":        func() error { _, err := checkOwnership(root, recordsManifest()); return err },
		"checkOwnershipCode":    func() error { _, err := checkOwnershipCode(root, recordsManifest()); return err },
		"checkOwnerFromRequest": func() error { _, err := checkOwnerFromRequest(root, recordsManifest()); return err },
	}
	for name, run := range checks {
		if err := run(); err == nil {
			t.Errorf("%s returned no error for an unreadable directory", name)
		}
	}
}

func TestDeclarationWithoutSchemaNumberIsAFinding(t *testing.T) {
	root, req := machineApp(t, "v0.28.0", `{"schema":"one"}`)
	f, w := checkMachine(root, req)
	for _, x := range append(f, w...) {
		if x.rule == "machine" {
			return
		}
	}
	t.Fatal("a declaration whose schema is not a number gave no machine finding")
}
