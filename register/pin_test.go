package register

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

func pinSources(t *testing.T, dir string, sources []Source) string {
	t.Helper()
	data, err := yaml.Marshal(struct {
		Schema     int      `yaml:"schema"`
		Components []Source `yaml:"components"`
	}{1, sources})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "sources.yaml")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestPinFreezesSelfAndExplicitLocalRefsWithoutChangingInputs(t *testing.T) {
	f, peer := newFixture(t, nil), newFixture(t, nil)
	sh(t, peer.repo, "branch", "selected")
	oldPeer, _ := git(peer.repo, "rev-parse", "selected")
	peer.write(map[string]string{"tools/later.sh": "later"}, "later")
	if err := os.Symlink(peer.repo, filepath.Join(f.dir, "peer")); err != nil {
		t.Fatal(err)
	}
	source := pinSources(t, f.dir, []Source{
		{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"},
		{Name: "Peer", Repo: "peer", Ref: "HEAD", Manifest: "capabilities.yaml"},
	})
	input, _ := os.ReadFile(source)
	one, two := filepath.Join(f.dir, "one.yaml"), filepath.Join(f.dir, "two.yaml")
	for _, out := range []string{one, two} {
		if err := Pin(source, f.repo, f.dir, out, map[string]string{"Peer": "selected"}); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := os.ReadFile(one)
	b, _ := os.ReadFile(two)
	if !bytes.Equal(a, b) {
		t.Fatal("same Git inputs produced different locks")
	}
	if info, err := os.Stat(one); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private mode: %v, %v", info, err)
	}
	unchanged, _ := os.ReadFile(source)
	if !bytes.Equal(input, unchanged) {
		t.Fatal("source catalogue was edited")
	}
	cs, err := LoadSources(one, f.repo, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	oldSelf := cs[0].Repo.SHA
	if cs[1].Repo.SHA != strings.TrimSpace(oldPeer) {
		t.Fatal("explicit ref was not used")
	}
	for _, c := range cs {
		if !fullObjectID.MatchString(c.Source.Ref) {
			t.Fatalf("mutable output ref: %s", c.Source.Ref)
		}
	}
	before := Render(cs, &Snapshot{}, nil)
	f.write(map[string]string{"tools/rollback.sh": "changed"}, "new HEAD")
	sh(t, peer.repo, "branch", "-f", "selected", "HEAD")
	// Worktree-only content must never enter a resolved source.
	if err := os.WriteFile(filepath.Join(f.repo, "capabilities.yaml"), []byte("invalid: worktree"), 0o600); err != nil {
		t.Fatal(err)
	}
	cs, err = LoadSources(one, f.repo, f.dir)
	if err != nil || cs[0].Repo.SHA != oldSelf || Render(cs, &Snapshot{}, nil) != before {
		t.Fatal("branch movement changed frozen replay", err)
	}
}

func TestPinReadsDetachedHEADAndAnnotatedTags(t *testing.T) {
	f := newFixture(t, nil)
	sh(t, f.repo, "tag", "-a", "release", "-m", "release")
	sh(t, f.repo, "checkout", "--detach", "-q")
	for _, ref := range []string{"HEAD", "refs/tags/release"} {
		source := pinSources(t, t.TempDir(), []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: ref, Manifest: "capabilities.yaml"}})
		out := filepath.Join(t.TempDir(), "lock.yaml")
		if err := Pin(source, f.repo, "", out, nil); err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
	}
}

func TestPinRefusesIncompleteSourcesAndDoesNotPublishPartialOutput(t *testing.T) {
	for _, tc := range []struct {
		name, ref, manifest string
		override            map[string]string
	}{
		{"missing ref", "absent", "capabilities.yaml", nil},
		{"revision expression", "HEAD~1", "capabilities.yaml", nil},
		{"missing manifest", "HEAD", "absent.yaml", nil},
		{"wrong schema", "HEAD", "invalid.yaml", nil},
		{"unknown override", "HEAD", "capabilities.yaml", map[string]string{"Typo": "HEAD"}},
		{"empty override", "HEAD", "capabilities.yaml", map[string]string{"Toy": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, map[string]string{"invalid.yaml": "schema: 1\ncomponent: Toy\nslug: toy\nunrecognised: true\n"})
			source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: tc.ref, Manifest: tc.manifest}})
			out := filepath.Join(f.dir, "lock.yaml")
			if err := Pin(source, f.repo, "", out, tc.override); err == nil {
				t.Fatal("invalid input accepted")
			}
			if _, err := os.Lstat(out); !os.IsNotExist(err) {
				t.Fatal("failed pin left output", err)
			}
			left, _ := filepath.Glob(filepath.Join(f.dir, ".kitregister-pin-*"))
			if len(left) != 0 {
				t.Fatal("temporary files leaked", left)
			}
		})
	}
	f := newFixture(t, nil)
	source := pinSources(t, f.dir, []Source{
		{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"},
		{Name: "Absent", Repo: "absent", Ref: "HEAD", Manifest: "capabilities.yaml"},
	})
	out := filepath.Join(f.dir, "partial.yaml")
	if err := Pin(source, f.repo, f.dir, out, nil); err == nil {
		t.Fatal("missing later checkout accepted")
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatal("partial output published")
	}
}

func TestPinRefusesAnAmbiguousBranchAndTag(t *testing.T) {
	f := newFixture(t, nil)
	sh(t, f.repo, "tag", "main")
	sh(t, f.repo, "config", "core.warnAmbiguousRefs", "false")
	source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: "main", Manifest: "capabilities.yaml"}})
	if err := Pin(source, f.repo, "", filepath.Join(f.dir, "ambiguous.yaml"), nil); err == nil {
		t.Fatal("ambiguous short ref accepted")
	}
	if err := Pin(source, f.repo, "", filepath.Join(f.dir, "explicit.yaml"), map[string]string{"Toy": "refs/heads/main"}); err != nil {
		t.Fatal(err)
	}
}

func TestPinNeverOverwritesFilesOrSymlinks(t *testing.T) {
	f := newFixture(t, nil)
	source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"}})
	for _, kind := range []string{"file", "symlink", "dangling"} {
		out := filepath.Join(f.dir, kind)
		if kind == "file" {
			_ = os.WriteFile(out, []byte("keep"), 0o600)
		} else {
			target := source
			if kind == "dangling" {
				target = filepath.Join(f.dir, "missing-target")
			}
			if err := os.Symlink(target, out); err != nil {
				t.Fatal(err)
			}
		}
		before, _ := os.Lstat(out)
		if err := Pin(source, f.repo, "", out, nil); err == nil {
			t.Fatal("existing output accepted", kind)
		}
		after, _ := os.Lstat(out)
		if !os.SameFile(before, after) {
			t.Fatal("existing path replaced", kind)
		}
	}
	got, _ := os.ReadFile(filepath.Join(f.dir, "file"))
	if string(got) != "keep" {
		t.Fatal("output modified")
	}
}

func TestPinPublicationHasOneWinnerAndCompleteBytes(t *testing.T) {
	out := filepath.Join(t.TempDir(), "winner.yaml")
	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, s := range []string{strings.Repeat("a", 4096), strings.Repeat("b", 8192)} {
		wg.Add(1)
		go func(s string) { defer wg.Done(); <-start; results <- writeNewFile(out, []byte(s)) }(s)
	}
	close(start)
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		if err == nil {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("got %d successful writers", wins)
	}
	data, err := os.ReadFile(out)
	if err != nil || (string(data) != strings.Repeat("a", 4096) && string(data) != strings.Repeat("b", 8192)) {
		t.Fatal("incomplete or mixed output", err)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(out), ".kitregister-pin-*"))
	if len(left) != 0 {
		t.Fatal("temporary files leaked")
	}
}

func TestPinRefusesPromisorRepositoriesBeforeReadingObjects(t *testing.T) {
	f := newFixture(t, nil)
	sh(t, f.repo, "config", "remote.origin.promisor", "true")
	source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"}})
	out := filepath.Join(f.dir, "lock.yaml")
	err := Pin(source, f.repo, "", out, nil)
	if err == nil || !strings.Contains(err.Error(), "partial/promisor") {
		t.Fatalf("promisor checkout was not explicitly refused: %v", err)
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		t.Fatal("output published for promisor checkout")
	}
}

func TestPinBindsCheckoutRootAndIgnoresInheritedRepositoryEnvironment(t *testing.T) {
	f, other := newFixture(t, nil), newFixture(t, nil)
	other.write(map[string]string{"other.txt": "other"}, "different repository")
	source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"}})
	child := filepath.Join(f.repo, "empty-child")
	if err := os.Mkdir(child, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Pin(source, child, "", filepath.Join(f.dir, "child.yaml"), nil); err == nil {
		t.Error("empty child directory silently selected its parent repository")
	}
	want, _ := git(f.repo, "rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(other.repo, ".git"))
	t.Setenv("GIT_WORK_TREE", other.repo)
	out := filepath.Join(f.dir, "environment.yaml")
	if err := Pin(source, f.repo, "", out, nil); err != nil {
		t.Fatal(err)
	}
	data, err := readSources(out)
	if err != nil || data[0].Ref != strings.TrimSpace(want) {
		t.Errorf("inherited repository environment changed selected checkout: %v", err)
	}
}

func TestPinAcceptsLinkedWorktreeAndSymlinkRoot(t *testing.T) {
	f := newFixture(t, nil)
	linked := filepath.Join(f.dir, "linked")
	sh(t, f.repo, "worktree", "add", "--detach", linked, "HEAD")
	alias := filepath.Join(f.dir, "alias")
	if err := os.Symlink(linked, alias); err != nil {
		t.Fatal(err)
	}
	source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"}})
	for i, dir := range []string{linked, alias} {
		if err := Pin(source, dir, "", filepath.Join(t.TempDir(), "lock.yaml"), nil); err != nil {
			t.Fatalf("checkout %d: %v", i, err)
		}
	}
}

func TestPinRefusesPartialCloneFilterAndBrokenConfig(t *testing.T) {
	for _, kind := range []string{"filter", "broken"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t, nil)
			if kind == "filter" {
				sh(t, f.repo, "config", "remote.origin.partialclonefilter", "blob:none")
			} else {
				if err := os.WriteFile(filepath.Join(f.repo, ".git", "config"), []byte("[broken\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"}})
			out := filepath.Join(f.dir, "lock.yaml")
			if err := Pin(source, f.repo, "", out, nil); err == nil {
				t.Fatal("unsupported checkout accepted")
			}
			if _, err := os.Lstat(out); !os.IsNotExist(err) {
				t.Fatal("output published")
			}
		})
	}
}

func TestPinGitDisablesTransportsAndInheritedConfig(t *testing.T) {
	f := newFixture(t, nil)
	// A local-path Git transport is enough to verify the restriction; no network
	// service or missing objects are involved in this regression.
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "remote.inherited.promisor")
	t.Setenv("GIT_CONFIG_VALUE_0", "true")
	source := pinSources(t, f.dir, []Source{{Name: "Toy", Repo: "toy", Self: true, Ref: "HEAD", Manifest: "capabilities.yaml"}})
	if err := Pin(source, f.repo, "", filepath.Join(f.dir, "lock.yaml"), nil); err != nil {
		t.Fatalf("inherited config changed checkout selection: %v", err)
	}
	if _, err := pinGit(f.repo, "ls-remote", f.repo); err == nil || !strings.Contains(err.Error(), "transport 'file' not allowed") {
		t.Fatalf("Git transport restriction not enforced: %v", err)
	}
}
