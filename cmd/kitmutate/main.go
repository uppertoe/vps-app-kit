// Command kitmutate proves that an app's access matrix would catch a
// missing ownership check.
//
// It runs the app's tests in the ownership_mutate build, first with every
// check in place, which must pass, and then once for each table declared
// under records in app.yaml, with package ownership's checks on that table
// switched off (KIT_OWNERSHIP_DISABLE). Each of those runs must fail with at
// least one "access matrix:" failure from package testkit. A run that passes
// means the matrix would not notice if the app forgot its checks on that
// table, and kitmutate fails.
//
// A table that is public for both reading and changing has no check to
// switch off, and is skipped.
//
//	go run github.com/uppertoe/vps-app-kit/cmd/kitmutate@<version> [-pkg ./...] [-run REGEXP] [dir]
//
// The reusable workflow app-mutation.yml runs it weekly and on each release,
// rather than on every push, because it runs the tests once per table.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// Tag is the build tag under which package ownership can switch its checks
// off.
const Tag = "ownership_mutate"

// marker begins every failure package testkit reports against the matrix.
const marker = "access matrix: "

type options struct {
	dir, manifest, pkg, run string
}

type result struct {
	table    string
	caught   bool
	failures []string
}

func main() {
	var o options
	flag.StringVar(&o.pkg, "pkg", "./...", "the packages whose tests hold the access matrix")
	flag.StringVar(&o.run, "run", "", "run only the tests matching this regular expression, as go test -run does")
	flag.StringVar(&o.manifest, "manifest", "app.yaml", "the manifest, relative to the app's directory")
	flag.Parse()
	o.dir = "."
	if flag.NArg() > 0 {
		o.dir = flag.Arg(0)
	}
	results, err := mutate(o, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kitmutate:", err)
		os.Exit(1)
	}
	missed := 0
	for _, r := range results {
		if !r.caught {
			missed++
		}
	}
	if missed > 0 {
		os.Exit(1)
	}
}

// tables lists the declared tables that have a check to switch off.
func tables(m *manifest.Manifest) []string {
	var out []string
	for _, r := range m.Records {
		if r.Read != manifest.ModePublic || r.Change != manifest.ModePublic {
			out = append(out, r.Table)
		}
	}
	return out
}

func goTest(o options, disable string) (string, error) {
	args := []string{"test", "-tags", Tag, "-count=1"}
	if o.run != "" {
		args = append(args, "-run", o.run)
	}
	args = append(args, o.pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = o.dir
	cmd.Env = append(os.Environ(), "KIT_OWNERSHIP_DISABLE="+disable)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

func mutate(o options, w io.Writer) ([]result, error) {
	m, err := manifest.Load(filepath.Join(o.dir, o.manifest))
	if err != nil {
		return nil, err
	}
	list := tables(m)
	if len(list) == 0 {
		fmt.Fprintln(w, "kitmutate: app.yaml declares no records with a check to switch off; nothing to do")
		return nil, nil
	}
	out, err := goTest(o, "")
	if err != nil {
		return nil, fmt.Errorf("the tests fail in the %s build with every check in place, so a failure under mutation would prove nothing:\n%s", Tag, out)
	}
	if !strings.Contains(out, "ok") {
		return nil, errors.New("the tests ran nothing:\n" + out)
	}
	fmt.Fprintf(w, "kitmutate: the tests pass with every check in place\n")
	var results []result
	for _, table := range list {
		out, err := goTest(o, table)
		r := result{table: table}
		for _, line := range strings.Split(out, "\n") {
			if i := strings.Index(line, marker); i >= 0 {
				r.failures = append(r.failures, strings.TrimSpace(line[i:]))
			}
		}
		r.caught = err != nil && len(r.failures) > 0
		results = append(results, r)
		if r.caught {
			fmt.Fprintf(w, "caught   %s: %d matrix failures with its checks switched off, such as\n         %s\n", table, len(r.failures), r.failures[0])
			continue
		}
		msg := fmt.Sprintf("the access matrix passes with the checks on %s switched off, so it would not notice if the app forgot them; add rows that another person, a card or the network must be refused", table)
		fmt.Fprintf(w, "MISSED   %s: %s\n", table, msg)
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			fmt.Fprintf(w, "::error file=access-matrix.md,title=kitmutate %s::%s\n", table, msg)
		}
		if err != nil {
			fmt.Fprintf(w, "         the tests failed, but not on the matrix:\n%s\n", indent(out))
		}
	}
	return results, nil
}

func indent(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 20 {
		lines = append(lines[:20], "...")
	}
	return "         " + strings.Join(lines, "\n         ")
}
