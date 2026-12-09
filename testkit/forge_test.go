package testkit_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The independent review forged team B by importing testkit into a program
// that was not a test. Outside a test binary testkit now marks nothing, so
// the job queue refuses the identity it builds.
func TestTestkitCannotMarkATeamOutsideATest(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	repo, _ := filepath.Abs("..")
	gomod, _ := os.ReadFile(filepath.Join(repo, "go.mod"))
	gosum, _ := os.ReadFile(filepath.Join(repo, "go.sum"))
	src := `package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/testkit"
)

func main() {
	dir, _ := os.MkdirTemp("", "p")
	db, err := sqlitex.Open(filepath.Join(dir, "t.db"))
	if err != nil { panic(err) }
	q, err := jobs.New(context.Background(), db, jobs.Options{})
	if err != nil { panic(err) }
	ctx := testkit.Identity{Email: "x@example.org", Tenant: "ws-b"}.Context(context.Background())
	_, _, err = q.Enqueue(ctx, "peek", nil)
	fmt.Println("refused:", errors.Is(err, jobs.ErrInvalid))
}
`
	dir := t.TempDir()
	mod := strings.Replace(string(gomod), "module github.com/uppertoe/vps-app-kit", "module probe", 1)
	mod += "\nrequire github.com/uppertoe/vps-app-kit v0.0.0\nreplace github.com/uppertoe/vps-app-kit => " + repo + "\n"
	for f, b := range map[string]string{"go.mod": mod, "go.sum": string(gosum), "main.go": src} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "refused: true") {
		t.Fatalf("%v:\n%s", err, out)
	}
}
