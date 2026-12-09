package ownership_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// An app cannot name a team by writing Go: each of these programs must
// fail to compile, for the reason given.
func TestTeamHandleCannotBeForgedInGo(t *testing.T) {
	if testing.Short() {
		t.Skip("builds programs")
	}
	repo, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	gomod, _ := os.ReadFile(filepath.Join(repo, "go.mod"))
	gosum, _ := os.ReadFile(filepath.Join(repo, "go.sum"))
	for name, c := range map[string]struct{ src, want string }{
		"a handle naming its own team": {`package main
import "github.com/uppertoe/vps-app-kit/ownership"
func main() { _ = ownership.Team{} ; _ = &ownership.Team{p: nil, id: "ws-b"} }`, "unexported field"},
		"marking a context as verified": {`package main
import ("context"; "github.com/uppertoe/vps-app-kit/internal/verified")
func main() { _ = verified.Mark(context.Background(), "ws-b") }`, "internal"},
		"a method that takes a team": {`package main
import ("context"; "github.com/uppertoe/vps-app-kit/ownership")
func main() { var w *ownership.Team; _, _ = w.Rows(context.Background(), "SELECT 1", ownership.Team{}.ID()) }`, "ID"},
		"the policy's database": {`package main
import "github.com/uppertoe/vps-app-kit/ownership"
func main() { var p *ownership.Policy; _ = p.db }`, "p.db"},
		"the tenant of a handle": {`package main
import "github.com/uppertoe/vps-app-kit/ownership"
func main() { var w *ownership.Team; _ = w.id }`, "w.id"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			mod := strings.Replace(string(gomod), "module github.com/uppertoe/vps-app-kit", "module probe", 1)
			mod += "\nrequire github.com/uppertoe/vps-app-kit v0.0.0\nreplace github.com/uppertoe/vps-app-kit => " + repo + "\n"
			for f, b := range map[string]string{"go.mod": mod, "go.sum": string(gosum), "main.go": c.src} {
				if err := os.WriteFile(filepath.Join(dir, f), []byte(b), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("go", "build", "-o", os.DevNull, ".")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off")
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatal("the program compiled")
			}
			if !strings.Contains(string(out), c.want) {
				t.Fatalf("it failed, but not as expected (%q):\n%s", c.want, out)
			}
		})
	}
}
