package manifest_test

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// KitTables must be exactly the tables the kit's own packages create, so
// that no prefix rule is needed and a table the kit adds is not forgotten.
func TestKitTablesAreExactlyWhatTheKitCreates(t *testing.T) {
	re := regexp.MustCompile("(?i)CREATE TABLE IF NOT EXISTS ((?:kit|sched)_[a-z_]+)")
	found := map[string]bool{}
	err := filepath.Walk("..", func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() && (info.Name() == ".git" || info.Name() == "internal" || info.Name() == "testkit") {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			found[strings.ToLower(m[1])] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for n := range found {
		got = append(got, n)
	}
	sort.Strings(got)
	want := append([]string(nil), manifest.KitTables...)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("the kit creates %v, but KitTables lists %v", got, want)
	}
	for _, n := range []string{"sched_shifts", "kit_notes", "kit_jobs_extra", "requests"} {
		if manifest.IsKitTable(n) {
			t.Fatalf("%s is not one of the kit's tables", n)
		}
	}
	for _, n := range want {
		if !manifest.IsKitTable(n) {
			t.Fatalf("%s is", n)
		}
	}
}
