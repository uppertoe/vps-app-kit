package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSeedAsOnlyUnderCmdSeedOrTests(t *testing.T) {
	root := t.TempDir()
	put := func(rel, src string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	use := "package x\nimport (\n\t\"context\"\n\t\"github.com/uppertoe/vps-app-kit/seed\"\n)\nvar _ = seed.As(context.Background(), struct{}{})\n"
	aliased := strings.Replace(strings.Replace(use, `"github.com/uppertoe/vps-app-kit/seed"`, `sd "github.com/uppertoe/vps-app-kit/seed"`, 1), "seed.As", "sd.As", 1)
	put("cmd/seed/main.go", use)
	put("cmd/other/main.go", use)
	dot := "package x\nimport . \"github.com/uppertoe/vps-app-kit/seed\"\nvar _ = As\n"
	put("cmd/other/dot.go", dot)
	put("cmd/seed/allowed.go", dot)
	put("internal/store/allowed_test.go", dot)
	put("internal/store/seed_test.go", use)
	put("internal/store/store.go", use)
	put("internal/web/web.go", aliased)
	put("internal/ok/ok.go", "package ok\nimport \"github.com/uppertoe/vps-app-kit/seed\"\nvar _ = seed.Plan{}\n")
	got := checkSeedAs(root, nil)
	var files []string
	for _, f := range got {
		files = append(files, strings.SplitN(f.pos, ":", 2)[0])
	}
	want := []string{"cmd/other/dot.go", "cmd/other/main.go", "internal/store/store.go", "internal/web/web.go"}
	if !slices.Equal(files, want) {
		t.Errorf("findings: %v", got)
	}
}

func TestKitseedTagRefusedWhereAnImageIsBuilt(t *testing.T) {
	for name, c := range map[string]struct {
		text   string
		strict bool
		bad    bool
	}{
		"go run in a Makefile":    {"seed:\n\tgo run -tags perf,kitseed ./cmd/seed\n", false, false},
		"go test in a Makefile":   {"test:\n\tgo test -tags kitseed ./...\n", false, false},
		"go build in a Makefile":  {"build:\n\tgo build -tags kitseed ./cmd/server\n", false, true},
		"go install":              {"i:\n\tgo install -tags kitseed ./cmd/server\n", false, true},
		"beside GOFLAGS":          {"seed:\n\tGOFLAGS=-tags=kitseed go run ./cmd/seed\n", false, true},
		"go run with -exec":       {"seed:\n\tgo run -exec foo -tags kitseed ./cmd/seed\n", false, true},
		"in the Dockerfile":       {"RUN go run -tags kitseed ./cmd/seed\n", true, true},
		"a Dockerfile without it": {"RUN go build ./cmd/server\n", true, false},
		"a workflow go run":       {"      - run: go run -tags kitseed ./cmd/seed\n", false, false},
		"a workflow go build":     {"      - run: go build -tags kitseed ./...\n", false, true},
	} {
		got := kitseedFindings("f", "r", c.text, c.strict)
		if (len(got) > 0) != c.bad {
			t.Errorf("%s: findings %v, want bad=%v", name, got, c.bad)
		}
	}
}
