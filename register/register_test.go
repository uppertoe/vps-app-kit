package register

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const manifest = `schema: 1
component: Toy
slug: toy
roots: ["tools/*"]
retired_terms: scripts/retired-terms.json
capabilities:
  - id: toy.rollback
    name: Automatic rollback
    kind: capability
    summary: A failed deploy goes back to the previous release.
    aka: [revert, undo]
    code: [tools/rollback.sh]
    tests: [tests/test_rollback.sh]
    decision: [design-docs/decisions/rollback.md]
  - id: toy.rings
    name: Release rings
    kind: capability
    summary: A release moves through ring branches.
    code: [tools/rings.sh]
    tests: []
`

const decision = "---\ntitle: Rollback\nstatus: accepted\nsummary: A failed deploy rolls back.\n---\nBody.\n"
const workflow = "jobs:\n  t:\n    steps:\n      - run: bash tests/test_rollback.sh\n"

type fixture struct {
	t    *testing.T
	dir  string
	repo string
}

func sh(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
}

func newFixture(t *testing.T, files map[string]string) *fixture {
	t.Helper()
	f := &fixture{t: t, dir: t.TempDir()}
	f.repo = filepath.Join(f.dir, "toy")
	_ = os.MkdirAll(f.repo, 0o755)
	sh(t, f.repo, "init", "-q", "-b", "main")
	base := map[string]string{
		"capabilities.yaml": manifest, "tools/rollback.sh": "echo r\n", "tools/rings.sh": "echo g\n",
		"tests/test_rollback.sh": "echo t\n", "design-docs/decisions/rollback.md": decision,
		".github/workflows/ci.yml": workflow, "scripts/retired-terms.json": `{"terms":[{"term":"tenant","paths":["**"]}]}`, // retired-term-ok
	}
	for k, v := range files {
		base[k] = v
	}
	f.write(base, "first (#1)")
	sh(t, f.repo, "tag", "v2026.01.01")
	return f
}

func (f *fixture) write(files map[string]string, msg string) {
	f.t.Helper()
	for p, text := range files {
		full := filepath.Join(f.repo, p)
		if text == "<delete>" {
			_ = os.Remove(full)
			continue
		}
		_ = os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	sh(f.t, f.repo, "add", "-A")
	sh(f.t, f.repo, "commit", "-q", "-m", msg)
}

func (f *fixture) comps() []*Component {
	f.t.Helper()
	cs, err := LoadSources("", f.repo, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return cs
}

func (f *fixture) errors(snap *Snapshot) []string {
	cs := f.comps()
	if snap == nil {
		snap = &Snapshot{}
	}
	var out []string
	for _, x := range Check(cs[0], cs, snap, nil) {
		if x.Severity == "error" {
			out = append(out, x.Rule)
		}
	}
	return out
}

func (f *fixture) warned(rule string) bool {
	cs := f.comps()
	for _, x := range Check(cs[0], cs, &Snapshot{}, nil) {
		if x.Rule == rule {
			return true
		}
	}
	return false
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestStatusesAreDerivedFromTheRepository(t *testing.T) {
	f := newFixture(t, nil)
	cs := f.comps()
	s := Derive(cs[0], cs, &Snapshot{}, nil, nil)["toy.rollback"]
	want := Status{Decision: "accepted", Implementation: "present", Verification: "wired in CI", FirstRelease: "v2026.01.01", Deployed: "unknown"}
	if s.Decision != want.Decision || s.Implementation != want.Implementation || s.Verification != want.Verification || s.FirstRelease != want.FirstRelease || s.Deployed != want.Deployed {
		t.Fatalf("got %+v", s)
	}
	r := Derive(cs[0], cs, &Snapshot{}, nil, nil)["toy.rings"]
	if r.Decision != "none recorded" || r.Verification != "none declared" {
		t.Fatalf("got %+v", r)
	}
}

func TestAChangeAfterTheLastTagReadsUnreleasedAndDeploymentComesFromAManifest(t *testing.T) {
	f := newFixture(t, nil)
	f.write(map[string]string{"tools/rollback.sh": "echo changed\n"}, "fix (#2)")
	cs := f.comps()
	s := Derive(cs[0], cs, &Snapshot{}, map[string]string{"Toy": "v2026.01.01"}, nil)["toy.rollback"]
	if s.FirstRelease != "v2026.01.01" || s.LatestChange != "unreleased" || !strings.HasPrefix(s.Deployed, "yes") {
		t.Fatalf("got %+v", s)
	}
}

func TestTheRegisterIsIdenticalOnEveryRunAndShowsAnUnreadableComponentAsUnknown(t *testing.T) {
	f := newFixture(t, nil)
	a, b := Render(f.comps(), &Snapshot{}, nil), Render(f.comps(), &Snapshot{}, nil)
	if a != b || strings.Contains(strings.ToLower(a), "generated at") {
		t.Fatal("the register is not reproducible")
	}
	src := filepath.Join(f.dir, "sources.yaml")
	_ = os.WriteFile(src, []byte("schema: 1\ncomponents:\n  - {name: Toy, repo: toy, ref: HEAD, manifest: capabilities.yaml}\n"), 0o644)
	cs, err := LoadSources(src, f.dir, filepath.Join(f.dir, "nowhere"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(Render(cs, &Snapshot{}, nil), "no: no checkout") {
		t.Fatal("an unreadable component must read as unknown")
	}
	if got := Check(cs[0], cs, &Snapshot{}, nil); len(got) != 1 || got[0].Rule != "unknown-source" {
		t.Fatalf("got %v", got)
	}
}

func TestMechanicalChecks(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		rule  string
	}{
		{"a clean manifest", nil, ""},
		{"a stale code reference", map[string]string{"capabilities.yaml": strings.Replace(manifest, "code: [tools/rollback.sh]", "code: [tools/gone.sh]", 1)}, "code-missing"},
		{"removed implementation", map[string]string{"tools/rollback.sh": "<delete>"}, "implementation-removed"},
		{"a missing test", map[string]string{"tests/test_rollback.sh": "<delete>"}, "tests-missing"},
		{"a decision with no status", map[string]string{"design-docs/decisions/rollback.md": "---\ntitle: x\n---\n"}, "decision-shape"},
		{"a bad id", map[string]string{"capabilities.yaml": strings.Replace(manifest, "toy.rollback", "Toy_Rollback", 1)}, "id-format"},
		{"a retired term", map[string]string{"capabilities.yaml": strings.Replace(manifest, "A failed deploy goes back to the previous release.", "A tenant sees its own deploys.", 1)}, "retired-term"}, // retired-term-ok
		{"an unknown merged-by pull request", map[string]string{"capabilities.yaml": strings.Replace(manifest, "    tests: [tests/test_rollback.sh]", "    tests: [tests/test_rollback.sh]\n    delivered_by: [toy#77]", 1)}, "delivered-by-unknown"},
	}
	for _, c := range cases {
		errs := newFixture(t, c.files).errors(nil)
		if c.rule == "" && len(errs) != 0 || c.rule != "" && !contains(errs, c.rule) {
			t.Errorf("%s: got %v, want %q", c.name, errs, c.rule)
		}
	}
}

func TestDuplicateIDIsAnError(t *testing.T) {
	dup := manifest + "  - id: toy.rollback\n    name: Again\n    kind: capability\n    summary: Again.\n    code: [tools/rings.sh]\n    tests: []\n"
	if !contains(newFixture(t, map[string]string{"capabilities.yaml": dup}).errors(nil), "id-duplicate") {
		t.Fatal("a duplicate id must be an error")
	}
}

func TestAClosedUnmergedPullRequestNeedsASnapshotToBeSeen(t *testing.T) {
	m := strings.Replace(manifest, "    tests: [tests/test_rollback.sh]", "    tests: [tests/test_rollback.sh]\n    prs: [toy#9]", 1)
	f := newFixture(t, map[string]string{"capabilities.yaml": m})
	if contains(f.errors(nil), "pr-closed") {
		t.Fatal("without a snapshot a pull request is unknown, not closed")
	}
	snap := &Snapshot{PRs: map[string]PRState{"toy#9": {State: "CLOSED"}}, CI: map[string]CIState{}}
	if !contains(f.errors(snap), "pr-closed") {
		t.Fatal("a closed unmerged pull request must be an error")
	}
}

func TestAMergedPullRequestLeftInPRsIsAWarning(t *testing.T) {
	m := strings.Replace(manifest, "    tests: [tests/test_rollback.sh]", "    tests: [tests/test_rollback.sh]\n    prs: [toy#1]", 1)
	if !newFixture(t, map[string]string{"capabilities.yaml": m}).warned("pr-merged") {
		t.Fatal("expected pr-merged")
	}
}

func TestWiringWarnsWhenNoWorkflowRunsATestAndAcceptsAGlobAndTheAppWorkflow(t *testing.T) {
	if !newFixture(t, map[string]string{".github/workflows/ci.yml": "run: echo nothing\n"}).warned("test-not-in-ci") {
		t.Fatal("expected test-not-in-ci")
	}
	if newFixture(t, map[string]string{".github/workflows/ci.yml": "jobs:\n  t:\n    steps:\n      - run: for t in tests/test_*.sh; do bash $t; done\n"}).warned("test-not-in-ci") {
		t.Fatal("a glob that matches counts as wired")
	}
	goMan := strings.Replace(manifest, "tests/test_rollback.sh", "tools/rollback_test.go", 1)
	f := newFixture(t, map[string]string{"capabilities.yaml": goMan, "tools/rollback_test.go": "package x\n", ".github/workflows/ci.yml": "jobs:\n  ci:\n    uses: uppertoe/vps-app-kit/.github/workflows/app-ci.yml@v1\n"})
	if f.warned("test-not-in-ci") {
		t.Fatal("an app that calls the reusable app-ci workflow runs its Go tests")
	}
}

func TestUnclaimedUnitsDuplicatesAndRemovedIDs(t *testing.T) {
	if !newFixture(t, map[string]string{"tools/newthing.sh": "echo\n"}).warned("unclaimed") {
		t.Fatal("expected unclaimed")
	}
	dup := manifest + "  - id: toy.revert\n    name: Revert a deploy\n    kind: capability\n    summary: Same code.\n    code: [tools/rollback.sh]\n    tests: []\n"
	if !newFixture(t, map[string]string{"capabilities.yaml": dup}).warned("duplicate") {
		t.Fatal("expected duplicate")
	}
	f := newFixture(t, nil)
	cs := f.comps()
	found := false
	for _, x := range Check(cs[0], cs, &Snapshot{}, map[string]bool{"toy.rollback": true, "toy.rings": true, "toy.gone": true}) {
		found = found || x.Rule == "id-removed"
	}
	if !found {
		t.Fatal("expected id-removed")
	}
}

func TestSearchFindsASynonymAndADecisionAndNothingForAnUnrelatedQuery(t *testing.T) {
	cs := newFixture(t, nil).comps()
	docs := Documents(cs)
	hits := Search(docs, "undo a failed deploy", 5)
	if len(hits) == 0 || hits[0].Doc.ID != "toy.rollback" {
		t.Fatalf("got %v", hits)
	}
	kindsSeen := map[string]bool{}
	for _, h := range hits {
		kindsSeen[h.Doc.Kind] = true
	}
	if !kindsSeen["decision"] {
		t.Fatal("a decision record should be found too")
	}
	if len(Search(docs, "quantum teleportation", 5)) != 0 {
		t.Fatal("an unrelated query finds nothing")
	}
}

func TestImpact(t *testing.T) {
	cases := []struct {
		name   string
		files  map[string]string
		body   string
		failed bool
		want   string
	}{
		{"a routine fix", map[string]string{"tools/rollback.sh": "echo fixed\n"}, "", false, "toy.rollback"},
		{"a new unit with no entry", map[string]string{"tools/newthing.sh": "echo\n"}, "", true, "tools/newthing.sh"},
		{"a new unit and an unrelated manifest edit", map[string]string{"tools/newthing.sh": "echo\n", "capabilities.yaml": manifest + "# edit\n"}, "", true, "tools/newthing.sh"},
		{"a new unit and an unrelated declaration", map[string]string{"tools/newthing.sh": "echo\n"}, "Feature impact: changes toy.rings", true, "tools/newthing.sh"},
		{"a new unit and an empty declaration", map[string]string{"tools/newthing.sh": "echo\n"}, "Feature impact:\nThis is the body.", true, "tools/newthing.sh"},
		{"a new unit declared none without a reason", map[string]string{"tools/newthing.sh": "echo\n"}, "Feature impact: none.", true, "tools/newthing.sh"},
		{"a new unit with a Git-quoted filename", map[string]string{"tools/with a \"quote\".sh": "echo\n"}, "", true, `tools/with a "quote".sh`},
		{"removing the manifest", map[string]string{"capabilities.yaml": "<delete>"}, "", true, "capabilities.yaml cannot be read"},
		{"a new unit declared none", map[string]string{"tools/newthing.sh": "echo\n"}, "Feature impact: none, a helper", false, ""},
		{"an unknown id", map[string]string{"README": "x\n"}, "Feature impact: changes toy.nope", true, "toy.nope"},
		{"adds an id that exists", map[string]string{"README": "x\n"}, "Feature impact: adds toy.rings", true, "already exists"},
	}
	for _, c := range cases {
		f := newFixture(t, nil)
		sh(t, f.repo, "tag", "base")
		f.write(c.files, "change (#2)")
		msgs, failed := Impact(f.repo, "base", c.body)
		if failed != c.failed || !strings.Contains(strings.Join(msgs, "\n"), c.want) {
			t.Errorf("%s: failed=%v msgs=%v", c.name, failed, msgs)
		}
	}
	f := newFixture(t, nil)
	sh(t, f.repo, "tag", "base")
	m := manifest + "  - id: toy.new\n    name: New\n    kind: capability\n    summary: New.\n    code: [tools/newthing.sh]\n    tests: []\n"
	f.write(map[string]string{"tools/newthing.sh": "echo\n", "capabilities.yaml": m}, "add (#2)")
	if _, failed := Impact(f.repo, "base", "Feature impact: adds toy.new"); failed {
		t.Fatal("a new unit with its manifest entry passes")
	}
}

func TestAManifestWithAnUnknownFieldIsRefused(t *testing.T) {
	if _, err := ParseManifest("schema: 1\ncomponent: X\nslug: x\nstatus: built\ncapabilities: []\n"); err == nil {
		t.Fatal("a status field must be refused: status is derived, never written")
	}
}

func TestImpactUsesCommittedTreesAndRequiresAReadableBase(t *testing.T) {
	f := newFixture(t, map[string]string{"tools/existing/main.go": "package existing\n"})
	sh(t, f.repo, "tag", "base")
	f.write(map[string]string{"tools/existing/helper.go": "package existing\n"}, "add helper")
	if msgs, failed := Impact(f.repo, "base", ""); failed {
		t.Fatalf("a helper inside an existing unit needs no declaration: %v", msgs)
	}
	f.write(map[string]string{"tools/new/main.go": "package new\n"}, "add new unit")
	if err := os.WriteFile(filepath.Join(f.repo, "capabilities.yaml"), []byte(manifest+"not_capabilities: [{path: tools/new, reason: Helper}]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if msgs, failed := Impact(f.repo, "base", ""); !failed || !strings.Contains(strings.Join(msgs, "\n"), "tools/new") {
		t.Fatalf("a worktree edit cannot claim a committed change: %v", msgs)
	}
	if msgs, failed := Impact(f.repo, "bad-ref", ""); !failed || !strings.Contains(strings.Join(msgs, "\n"), "bad-ref") {
		t.Fatalf("an unreadable base must fail: %v", msgs)
	}
}

func TestAllCitedCodeMustReachARelease(t *testing.T) {
	m := strings.Replace(manifest, "code: [tools/rollback.sh]", "code: [tools/rollback.sh, tools/new.sh]", 1)
	f := newFixture(t, nil)
	f.write(map[string]string{"tools/new.sh": "echo new\n", "capabilities.yaml": m}, "second part (#2)")
	sh(t, f.repo, "tag", "v2026.01.02")
	cs := f.comps()
	s := Derive(cs[0], cs, &Snapshot{}, map[string]string{"Toy": "v2026.01.01"}, nil)["toy.rollback"]
	if s.FirstRelease != "v2026.01.02" || !strings.HasPrefix(s.Deployed, "no") {
		t.Fatalf("got %+v", s)
	}
	s = Derive(cs[0], cs, &Snapshot{}, map[string]string{"Toy": "missing-tag"}, nil)["toy.rollback"]
	if s.Deployed != "unknown" {
		t.Fatalf("unavailable deployment tag: got %+v", s)
	}
	s = Derive(cs[0], cs, &Snapshot{}, map[string]string{"Toy": "v2026.01.02~0"}, nil)["toy.rollback"]
	if s.Deployed != "unknown" {
		t.Fatalf("a revision expression is not a deployment tag: got %+v", s)
	}
}

func TestSearchFindsAnAcceptedDecisionWithoutAManifestEntry(t *testing.T) {
	f := newFixture(t, map[string]string{
		"design-docs/decisions/drill-image-build-cache.md": "---\ntitle: Drill images are cached by their build inputs\nstatus: accepted\nsummary: The drill image build cache is approved and awaiting implementation.\n---\n",
	})
	cs := f.comps()
	hits := Find(cs, &Snapshot{}, nil, "image build cache", 5, false)
	if len(hits) == 0 || hits[0].Doc.Kind != "decision" || hits[0].Doc.PageStatus != "accepted" || !strings.Contains(hits[0].Doc.Text, "awaiting implementation") {
		t.Fatalf("got %+v", hits)
	}
}

func TestControlsAreOptInForFind(t *testing.T) {
	m := strings.Replace(manifest, "kind: capability", "kind: control", 1)
	cs := newFixture(t, map[string]string{"capabilities.yaml": m}).comps()
	for _, include := range []bool{false, true} {
		hits := Find(cs, &Snapshot{}, nil, "automatic rollback", 5, include)
		found := false
		for _, hit := range hits {
			found = found || hit.Doc.ID == "toy.rollback"
		}
		if found != include {
			t.Fatalf("control found=%v, include=%v", found, include)
		}
	}
}

func TestRenamedIDsSurviveFutureChanges(t *testing.T) {
	renamed := strings.Replace(manifest, "id: toy.rollback", "id: toy.revert\n    renamed_from: [toy.rollback]", 1)
	f := newFixture(t, map[string]string{"capabilities.yaml": renamed})
	f.write(map[string]string{"capabilities.yaml": strings.ReplaceAll(renamed, "    renamed_from: [toy.rollback]\n", "")}, "drop alias")
	cs := f.comps()
	base, err := BaseIDs(cs[0], "v2026.01.01")
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range Check(cs[0], cs, &Snapshot{}, base) {
		if finding.Rule == "id-removed" && finding.Cap == "toy.rollback" {
			return
		}
	}
	t.Fatal("a previously renamed id must remain searchable")
}

func TestOnlyRelevantGoWorkflowStepsCountAsWiring(t *testing.T) {
	m := strings.Replace(manifest, "tests/test_rollback.sh", "tools/rollback_test.go", 1)
	for _, run := range []string{"echo go test ./...", "go test ./other/...", "go test -run '^$' ./..."} {
		flow := "jobs:\n  test:\n    steps:\n      - name: go test ./...\n        run: " + run + "\n"
		f := newFixture(t, map[string]string{"capabilities.yaml": m, "tools/rollback_test.go": "package tools\n", ".github/workflows/ci.yml": flow})
		if !f.warned("test-not-in-ci") {
			t.Errorf("workflow step %q is not evidence that this test is run", run)
		}
	}
}

func TestSourcesRefuseAnEmptyListOrCheckoutPath(t *testing.T) {
	f := newFixture(t, nil)
	p := filepath.Join(f.dir, "sources.yaml")
	for _, text := range []string{
		"schema: 1\ncomponents: []\n",
		"schema: 1\ncomponents: [{name: Toy, repo: ../toy, ref: HEAD, manifest: capabilities.yaml}]\n",
		"schema: 1\ncomponents: [{name: Toy, repo: toy, ref: HEAD, manifest: 'staged:../manifest.yaml'}]\n",
	} {
		if err := os.WriteFile(p, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSources(p, f.repo, f.dir); err == nil {
			t.Fatalf("accepted invalid sources: %s", text)
		}
	}
}

func TestAShallowCheckoutLeavesReleaseAndDeploymentUnknown(t *testing.T) {
	f := newFixture(t, nil)
	f.write(map[string]string{"tools/rollback.sh": "echo changed\n"}, "modify rollback")
	dir := filepath.Join(f.dir, "shallow")
	sh(t, f.dir, "clone", "-q", "--depth=1", "file://"+f.repo, dir)
	cs, err := LoadSources("", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	s := Derive(cs[0], cs, &Snapshot{}, map[string]string{"Toy": "v2026.01.01"}, nil)["toy.rollback"]
	if s.Implementation != "present" || s.FirstRelease != "unknown" || s.LatestChange != "unknown" || s.Deployed != "unknown" {
		t.Fatalf("got %+v", s)
	}
}

func TestTheGitHubOriginIdentifiesAnArbitrarilyNamedCheckout(t *testing.T) {
	m := strings.Replace(manifest, "code: [tools/rollback.sh]", "code: [tools/rollback.sh]\n    delivered_by: [another-name#1]", 1)
	f := newFixture(t, map[string]string{"capabilities.yaml": m})
	sh(t, f.repo, "remote", "add", "origin", "git@github.com:example/another-name.git")
	cs := f.comps()
	s := Derive(cs[0], cs, &Snapshot{}, nil, nil)["toy.rollback"]
	if s.FirstRelease != "v2026.01.01" || cs[0].Repo.Name != "another-name" {
		t.Fatalf("got %+v from repo %s", s, cs[0].Repo.Name)
	}
}

func TestDeploymentRequiresEvidenceInTheTagsTree(t *testing.T) {
	f := newFixture(t, nil)
	f.write(map[string]string{"tools/rollback.sh": "<delete>"}, "remove rollback")
	sh(t, f.repo, "tag", "v2026.01.02")
	f.write(map[string]string{"tools/rollback.sh": "echo back\n"}, "restore rollback")
	cs := f.comps()
	s := Derive(cs[0], cs, &Snapshot{}, map[string]string{"Toy": "v2026.01.02"}, nil)["toy.rollback"]
	if s.FirstRelease != "v2026.01.01" || !strings.HasPrefix(s.Deployed, "no") {
		t.Fatalf("the deployed tag removed the capability: %+v", s)
	}
}

func TestRefreshPreservesAnExistingSnapshotOnTotalFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	gh := filepath.Join(dir, "gh")
	out := filepath.Join(dir, "snapshot.json")
	previous := `{"fetched":"previous","prs":{}}`
	if err := os.WriteFile(out, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cs := []*Component{{
		Source:   Source{Name: "Toy", Repo: "toy", GitHub: "example/toy", CI: "ci.yml"},
		Manifest: &Manifest{Capabilities: []Cap{{PRs: []string{"toy#1", "unknown#2"}}}},
	}}
	if unavailable, err := Refresh(cs, out); err == nil || len(unavailable) != 3 {
		t.Fatalf("unavailable=%v error=%v", unavailable, err)
	}
	data, err := os.ReadFile(out)
	if err != nil || string(data) != previous {
		t.Fatalf("previous snapshot changed: %s, %v", data, err)
	}
	if err := os.WriteFile(gh, []byte(`#!/bin/sh
if [ "$1" = pr ]; then
    printf '%s\n' '{"state":"OPEN","mergedAt":null,"title":"Build it"}'
    exit 0
fi
exit 7
`), 0700); err != nil {
		t.Fatal(err)
	}
	unavailable, err := Refresh(cs, out)
	if err != nil || len(unavailable) != 2 {
		t.Fatalf("partial refresh unavailable=%v error=%v", unavailable, err)
	}
	snap, err := LoadSnapshot(out)
	if err != nil || snap.PRs["toy#1"].State != "OPEN" || len(snap.PRs) != 1 || len(snap.CI) != 0 {
		t.Fatalf("partial snapshot %+v, %v", snap, err)
	}
}
