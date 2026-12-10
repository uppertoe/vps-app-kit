package register

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntakeSearchAndBytePreservation(t *testing.T) {
	f := newFixture(t, map[string]string{"design-docs/proposals/rollback.md": "---\ntitle: Rollback plan\nstatus: proposed\nsummary: Rollback scheduling.\n---\n"})
	sh(t, f.repo, "tag", "v1.0.0")
	request := []byte("Rollback\r\n  café and a fenced example\n~~~~~\n```json\n{}\n```\n\tlast line ")
	result, err := DraftIntake(f.repo, "", request, f.comps(), nil, nil, 6, false, nil)
	if err != nil || len(result.Problems) != 0 {
		t.Fatalf("intake: %v %v", err, result.Problems)
	}
	record, err := os.ReadFile(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateIntake(string(record)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(record, request) || !bytes.Contains(record, []byte(fmt.Sprintf("%x", sha256.Sum256(request)))) {
		t.Fatal("request not preserved")
	}
	if !bytes.Contains(record, []byte(`"first_release": "v1.0.0"`)) || !bytes.Contains(record, []byte(`"kind": "proposal"`)) {
		t.Fatalf("missing status or proposal: %s", record)
	}
	if _, err := DraftIntake(f.repo, "", request, f.comps(), nil, nil, 6, false, nil); err == nil {
		t.Fatal("existing request overwritten")
	}
	for _, change := range []string{
		strings.Replace(string(record), "café", "cafe", 1),
		strings.Replace(string(record), `"first_release": "v1.0.0"`, `"first_release": ""`, 1),
		strings.Replace(string(record), `"hits": [`, `"unrelated": [`, 1),
		strings.Replace(string(record), `"first_release": "v1.0.0"`, `"first_release": "unknown"`, 1),
	} {
		if ValidateIntake(change) == nil {
			t.Fatal("accepted altered evidence")
		}
	}
	info, _ := os.Stat(result.Path)
	if info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
}

func TestIntakeExplicitEmptyAndIncomplete(t *testing.T) {
	f := newFixture(t, nil)
	for _, tc := range []struct {
		name   string
		broken bool
	}{{"empty", false}, {"unread", true}} {
		t.Run(tc.name, func(t *testing.T) {
			cs := f.comps()
			if tc.broken {
				cs = append(cs, &Component{Source: Source{Name: "Other", Repo: "other"}, Why: "no checkout"})
			}
			result, err := DraftIntake(f.repo, filepath.Join(t.TempDir(), "draft.md"), []byte("xyzzyq\n"), cs, nil, nil, 3, false, nil)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(result.Path)
			if len(result.Hits) != 0 || (len(result.Problems) > 0) != tc.broken || (ValidateIntake(string(data)) != nil) != tc.broken {
				t.Fatal(string(data))
			}
			if !bytes.Contains(data, []byte(`"hits": []`)) {
				t.Fatal("empty result missing")
			}
		})
	}
}

func TestImpactProposalAtCommittedRevision(t *testing.T) {
	f := newFixture(t, nil)
	sh(t, f.repo, "tag", "base")
	path := "design-docs/proposals/example.md"
	out := filepath.Join(f.repo, path)
	if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := DraftIntake(f.repo, out, []byte("rollback"), f.comps(), nil, nil, 5, false, nil); err != nil {
		t.Fatal(err)
	}
	sh(t, f.repo, "add", path)
	sh(t, f.repo, "commit", "-qm", "Draft proposal")
	if err := os.WriteFile(out, []byte("uncommitted changes"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body string
		pass bool
	}{
		{"Routine maintenance", true}, {"Feature impact: none, helper", false},
		{"Feature impact: changes toy.rollback\n[Proposal](" + path + ")", true},
		{"**Feature impact:** changes toy.rollback\nProposal: " + path, true},
		{"Feature impact: changes toy.rollback\n[Proposal](design-docs/proposals/../../example.md)", false},
		{"Feature impact: changes toy.rollback\n[Proposal](https://github.com/example/toy/blob/main/" + path + ")", false},
	} {
		if err := CheckIntakeLink(f.repo, "base", tc.body, "", "", false); (err == nil) != tc.pass {
			t.Errorf("%q: %v", tc.body, err)
		}
	}
	// Recognize the authoritative external record through its immutable link
	// and the trusted base catalogue, without contacting any remote.
	g := newFixture(t, nil)
	cat := "features/sources.yaml"
	g.write(map[string]string{cat: "schema: 1\ncomponents: [{name: Other, repo: toy, github: example/toy, ref: HEAD, manifest: capabilities.yaml}]\n"}, "catalogue")
	sha, _ := pinGit(f.repo, "rev-parse", "HEAD")
	link := "Feature impact: changes toy.rollback\n[Proposal](https://github.com/example/toy/blob/" + strings.TrimSpace(sha) + "/" + path + ")"
	if err := CheckIntakeLink(g.repo, "HEAD", link, cat, f.dir, false); err != nil {
		t.Fatal(err)
	}
	if err := CheckIntakeLink(g.repo, "HEAD", strings.Replace(link, "example/toy", "elsewhere/toy", 1), cat, f.dir, false); err == nil {
		t.Fatal("uncatalogued source accepted")
	}
}

// Keep the generated evidence usable by ordinary JSON tools.
func TestIntakeRequestBoundary(t *testing.T) {
	f := newFixture(t, nil)
	for _, req := range [][]byte{nil, []byte(" \n"), {0xff}, {'x', 0}, bytes.Repeat([]byte("x"), MaxRequestBytes+1)} {
		out := filepath.Join(t.TempDir(), "p.md")
		if _, e := DraftIntake(f.repo, out, req, nil, nil, nil, 4, false, nil); e == nil {
			t.Fatal("invalid request accepted")
		}
		if _, e := os.Stat(out); !os.IsNotExist(e) {
			t.Fatal("invalid request left a record")
		}
	}
	res, err := DraftIntake(f.repo, "", []byte("x\r\n\r\n"), f.comps(), nil, nil, 1, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(res.Path)
	_, suffix, _ := strings.Cut(string(raw), evidenceHeading)
	payload, _, _ := strings.Cut(suffix, "\n```\n")
	if !json.Valid([]byte(payload)) || !bytes.Contains(raw, []byte("x\r\n\r\n\n~~~")) {
		t.Fatal("request ending or evidence changed")
	}
}
