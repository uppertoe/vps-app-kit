// Command kitcompat proves that a release's migrations keep the previous
// release working, which is what an app promises when its server bundle
// declares vps-scaffold.deploy.migration: compatible. On that promise the
// server rolls a failed deploy back to the previous image, which then runs
// on the database the new release has already migrated.
//
// kitcompat exports the previous release (the -base git ref) to a
// temporary folder, replaces its migrations with this release's, and runs
// the previous release's own tests there. Those tests create their
// databases, run every migration, now this release's, and exercise the
// previous release's reads and writes against the new schema. A failure
// means the previous release cannot read or write what this release's
// migrations leave: make the change in two releases (add now, remove
// later), or declare incompatible for this release, so the server holds the
// deploy instead of rolling it back.
//
//	kitcompat -base origin/main .
//
// Exit status: 0 when the promise holds or there is nothing to check, 1
// when it is broken, 2 on a usage or setup error.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	labelName  = "vps-scaffold.deploy.migration"
	none       = "none"
	compatible = "compatible"
	incompat   = "incompatible"
)

type result struct {
	Declared string   // none, compatible or incompatible
	Checked  bool     // the previous release's tests ran
	Problems []string // why the promise is broken; empty when it holds
}

func main() {
	base := flag.String("base", "", "the git ref of the previous release, such as origin/main (required)")
	migrations := flag.String("migrations", "internal/store/migrations", "the migrations folder, relative to the app's root")
	teamMigrations := flag.String("team-migrations", "", "the folder of the migrations run on each team's file, for an app whose teams keep their records in files, relative to the app's root")
	flag.Parse()
	dir := "."
	if flag.NArg() > 0 {
		dir = flag.Arg(0)
	}
	if *base == "" {
		fmt.Fprintln(os.Stderr, "kitcompat: -base is required, such as -base origin/main")
		os.Exit(2)
	}
	folders := []string{*migrations}
	if *teamMigrations != "" {
		folders = append(folders, *teamMigrations)
	}
	r, err := checkAll(dir, *base, folders...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kitcompat:", err)
		os.Exit(2)
	}
	if len(r.Problems) > 0 {
		for _, p := range r.Problems {
			fmt.Println("kitcompat:", p)
		}
		os.Exit(1)
	}
}

// labelRe finds the label in a compose file, in map or list form.
var labelRe = regexp.MustCompile(`(?m)^\s*-?\s*["']?` + regexp.QuoteMeta(labelName) + `["']?\s*[:=]\s*["']?([^"'\s#]*)["']?\s*(?:#.*)?$`)

// declared returns the promise the app's server bundle makes, from every
// deploy/apps/*/docker-compose.yml. No label is incompatible, as on the
// server.
func declared(dir string) (string, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "deploy", "apps", "*", "docker-compose.yml"))
	sort.Strings(files)
	value, from := "", ""
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", err
		}
		for _, m := range labelRe.FindAllStringSubmatch(string(b), -1) {
			v := m[1]
			rel, _ := filepath.Rel(dir, f)
			switch v {
			case none, compatible, incompat:
			default:
				return "", fmt.Errorf("%s: %s is %q; write none, compatible or incompatible", rel, labelName, v)
			}
			if value != "" && v != value {
				return "", fmt.Errorf("%s declares %s, but %s declares %s; the app makes one promise", rel, v, from, value)
			}
			value, from = v, rel
		}
	}
	if value == "" {
		return incompat, nil
	}
	return value, nil
}

func check(dir, base, migrations string) (result, error) {
	return checkAll(dir, base, migrations)
}

// checkAll is check for an app with more than one folder of migrations: the
// app's database, and, when its teams keep their records in files
// (teams.storage: files), the migrations run on each team's file. The
// previous release runs against each team's file as migrated by this
// release's team migrations, as it runs against the app's database.
func checkAll(dir, base string, folders ...string) (result, error) {
	var r result
	d, err := declared(dir)
	if err != nil {
		return r, err
	}
	r.Declared = d
	root, err := filepath.Abs(dir)
	if err != nil {
		return r, err
	}
	sha, err := gitOut(root, "rev-parse", "--verify", "--quiet", base+"^{commit}")
	if err != nil || sha == "" {
		return r, fmt.Errorf("the base %q is not a commit in %s", base, dir)
	}
	short := sha
	if len(short) > 12 {
		short = short[:12]
	}
	prev, err := os.MkdirTemp("", "kitcompat-")
	if err != nil {
		return r, err
	}
	defer os.RemoveAll(prev)
	if err := exportTree(root, sha, prev); err != nil {
		return r, err
	}

	type folder struct {
		name      string
		now, then map[string][]byte
	}
	var fs []folder
	anyNow, anyThen, changed := false, false, false
	for _, name := range folders {
		now, err := readMigrations(filepath.Join(root, name))
		if err != nil {
			return r, err
		}
		then, err := readMigrations(filepath.Join(prev, name))
		if err != nil {
			return r, err
		}
		fs = append(fs, folder{name, now, then})
		anyNow = anyNow || len(now) > 0
		anyThen = anyThen || then != nil
		changed = changed || len(now) != len(then)
	}
	if anyNow && d == none {
		r.Problems = append(r.Problems, fmt.Sprintf("the app has migrations but declares %s: none, which is for an app that keeps no data; declare compatible or incompatible", labelName))
		return r, nil
	}
	if !anyThen {
		fmt.Printf("kitcompat: %s has no %s; nothing to check\n", base, strings.Join(folders, " or "))
		return r, nil
	}
	for _, f := range fs {
		var names []string
		for n := range f.then {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			b, ok := f.now[n]
			switch {
			case !ok:
				r.Problems = append(r.Problems, fmt.Sprintf("the migration %s/%s, which %s has, is gone; a merged migration is never removed", f.name, n, base))
			case !bytes.Equal(b, f.then[n]):
				r.Problems = append(r.Problems, fmt.Sprintf("the migration %s/%s has changed since %s; a merged migration is never edited, so add a new numbered file instead", f.name, n, base))
			}
		}
	}
	if len(r.Problems) > 0 {
		return r, nil
	}
	if !changed {
		fmt.Printf("kitcompat: no migration since %s; nothing to check\n", base)
		return r, nil
	}
	if d == incompat {
		fmt.Printf("kitcompat: this release declares %s: incompatible, so the previous release is not run against its migrations; a failed deploy will be held, not rolled back\n", labelName)
		return r, nil
	}

	// The previous release, built with this release's migrations.
	for _, f := range fs {
		if len(f.now) == 0 {
			continue
		}
		dst := filepath.Join(prev, f.name)
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return r, err
		}
		for n, b := range f.now {
			if err := os.WriteFile(filepath.Join(dst, n), b, 0o644); err != nil {
				return r, err
			}
		}
	}
	r.Checked = true
	cmd := exec.Command("go", "test", "-tags", "kittest", "-count=1", "./...")
	cmd.Dir = prev
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return r, fmt.Errorf("running the previous release's tests: %v", err)
		}
		fmt.Println(tail(string(out), 200))
		r.Problems = append(r.Problems, fmt.Sprintf("the previous release (%s, %s) fails its tests against this release's migrations, so it cannot read or write what they leave, and a rollback would run it on that data. Make the change in two releases: add what the new code needs now, and remove what the old code needs in a later release. If this release cannot keep the promise, declare %s: incompatible in deploy/apps/*/docker-compose.yml, so the server holds a failed deploy instead of rolling it back", base, short, labelName))
		return r, nil
	}
	fmt.Printf("kitcompat: the previous release (%s, %s) passes its tests against this release's migrations\n", base, short)
	return r, nil
}

// readMigrations reads the *.sql files in dir, or returns nil when dir
// does not exist.
func readMigrations(dir string) (map[string][]byte, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		out[e.Name()] = b
	}
	return out, nil
}

func gitOut(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// exportTree writes the tree at sha into dst, without touching the app's
// working tree or index.
func exportTree(root, sha, dst string) error {
	archive := exec.Command("git", "archive", "--format=tar", sha)
	archive.Dir = root
	var tarball bytes.Buffer
	var stderr bytes.Buffer
	archive.Stdout, archive.Stderr = &tarball, &stderr
	if err := archive.Run(); err != nil {
		return fmt.Errorf("exporting %s: %v: %s", sha, err, strings.TrimSpace(stderr.String()))
	}
	untar := exec.Command("tar", "-x", "-f", "-", "-C", dst)
	untar.Stdin = &tarball
	if out, err := untar.CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking %s: %v: %s", sha, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
