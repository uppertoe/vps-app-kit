package register

import (
	"encoding/json"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// Snapshot is GitHub state that git cannot give: pull request states and the
// last CI result. `kitregister refresh` writes it, and it is optional.
type Snapshot struct {
	Fetched string             `json:"fetched"`
	PRs     map[string]PRState `json:"prs"`
	CI      map[string]CIState `json:"ci"`
}

type PRState struct {
	State  string `json:"state"`
	Merged bool   `json:"merged"`
	Title  string `json:"title"`
}

type CIState struct {
	Conclusion string `json:"conclusion"`
	HeadSHA    string `json:"headSha"`
}

func LoadSnapshot(file string) *Snapshot {
	s := &Snapshot{PRs: map[string]PRState{}, CI: map[string]CIState{}}
	if file == "" {
		return s
	}
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, s)
	}
	return s
}

// Status is everything derived about one capability.
type Status struct {
	Decision       string
	Implementation string
	Verification   string
	FirstRelease   string
	LatestChange   string
	Deployed       string
	LastChanged    string
	PRs            map[string]string
	availCommit    string
}

// PRStateOf is merged, open, closed or unknown.
func PRStateOf(ref string, repos map[string]*Repo, snap *Snapshot) string {
	m := prRef.FindStringSubmatch(ref)
	if m == nil {
		return "unknown"
	}
	if s, ok := snap.PRs[ref]; ok {
		if s.Merged {
			return "merged"
		}
		return strings.ToLower(s.State)
	}
	n, _ := strconv.Atoi(m[2])
	if r := repos[m[1]]; r != nil && r.MergedPRs()[n] {
		return "merged"
	}
	return "unknown"
}

var globRE = regexp.MustCompile(`[\w./-]*test[\w./-]*\*[\w./-]*`)

// TestWired reports whether a workflow refers to the test. A Go test counts
// when a workflow runs go test or calls the reusable app-ci workflow, and a
// shell glob in a workflow counts when it matches the path.
func TestWired(r *Repo, test string) bool {
	flows := r.Workflows()
	globs := globRE.FindAllString(flows, -1)
	for _, p := range r.FilesUnder(test) {
		if strings.Contains(flows, p) || strings.Contains(flows, path.Base(p)) {
			return true
		}
		if strings.HasSuffix(p, "_test.go") && (strings.Contains(flows, "go test") || strings.Contains(flows, "app-ci.yml")) {
			return true
		}
		if strings.HasPrefix(p, "molecule/") && strings.Contains(flows, "molecule") {
			return true
		}
		for _, g := range globs {
			if ok, _ := path.Match(g, p); ok {
				return true
			}
		}
	}
	return false
}

func decisionDirs(m *Manifest) []string {
	if len(m.DecisionDirs) > 0 {
		return m.DecisionDirs
	}
	return []string{"design-docs/decisions", "design-docs/proposals"}
}

// Derive computes the status of each capability (or only those in only).
func Derive(c *Component, all []*Component, snap *Snapshot, deployed map[string]string, only map[string]bool) map[string]*Status {
	repos := repoMap(all)
	repo := c.Repo
	hist := repo.History()
	out := map[string]*Status{}
	for _, cap := range c.Manifest.Capabilities {
		if only != nil && !only[cap.ID] {
			continue
		}
		s := &Status{PRs: map[string]string{}}
		out[cap.ID] = s
		// decision
		var labels []string
		for _, ref := range append(append([]string{}, cap.Decision...), cap.Proposal...) {
			r, p, _ := resolve(ref, repo, repos)
			if r == nil {
				labels = append(labels, "unknown")
				continue
			}
			text, _ := r.Read(p)
			st := strings.ToLower(str(FrontMatter(text)["status"]))
			if st == "" {
				st = "unknown"
			}
			labels = append(labels, st)
		}
		has := func(x string) bool {
			for _, l := range labels {
				if l == x {
					return true
				}
			}
			return false
		}
		switch {
		case cap.Retired != nil:
			s.Decision = "retired"
		case len(labels) == 0:
			s.Decision = "none recorded"
		case has("superseded"):
			s.Decision = "superseded"
		case has("accepted"):
			s.Decision = "accepted"
		default:
			s.Decision = "unknown"
			for _, l := range labels {
				if l != "unknown" {
					s.Decision = l
					break
				}
			}
		}
		open := false
		for _, ref := range cap.PRs {
			st := PRStateOf(ref, repos, snap)
			s.PRs[ref] = st
			open = open || st == "open"
		}
		// implementation
		var found []string
		for _, p := range cap.Code {
			if repo.Exists(p) {
				found = append(found, p)
			}
		}
		switch {
		case len(cap.Code) > 0 && len(found) == len(cap.Code):
			s.Implementation = "present"
		case len(found) > 0:
			s.Implementation = "partial"
		case open:
			s.Implementation = "in flight"
		case cap.Retired != nil:
			s.Implementation = "retired"
		default:
			s.Implementation = "absent"
		}
		// verification
		switch {
		case len(cap.Tests) == 0:
			s.Verification = "none declared"
		default:
			all, some, missing := true, false, false
			for _, t := range cap.Tests {
				if !repo.Exists(t) {
					missing = true
					continue
				}
				if TestWired(repo, t) {
					some = true
				} else {
					all = false
				}
			}
			switch {
			case missing:
				s.Verification = "missing"
			case all:
				s.Verification = "wired in CI"
			case some:
				s.Verification = "partly wired"
			default:
				s.Verification = "exists, not in CI"
			}
		}
		// freshness and release
		var evidence []string
		for _, p := range append(append([]string{}, cap.Code...), cap.Tests...) {
			evidence = append(evidence, repo.FilesUnder(p)...)
		}
		var lastest stamp
		for _, f := range evidence {
			if h, ok := hist.last[f]; ok && h.Date > lastest.Date {
				lastest = h
			}
		}
		if len(lastest.Date) >= 10 {
			s.LastChanged = lastest.Date[:10]
		}
		var first *stamp
		for _, p := range cap.Code {
			for _, f := range repo.FilesUnder(p) {
				if h, ok := hist.first[f]; ok && (first == nil || h.Date < first.Date) {
					h := h
					first = &h
				}
			}
		}
		switch {
		case s.Implementation == "absent" || s.Implementation == "in flight" || s.Implementation == "retired" || first == nil:
			s.FirstRelease, s.LatestChange = "not in a release", "n/a"
		default:
			commit := first.SHA
			var del []string
			for _, ref := range cap.DeliveredBy {
				if m := prRef.FindStringSubmatch(ref); m != nil && m[1] == repo.Name {
					n, _ := strconv.Atoi(m[2])
					if mc := repo.MergeCommit(n); mc != "" {
						del = append(del, mc)
					}
				}
			}
			if len(del) == len(cap.DeliveredBy) && len(del) > 0 {
				commit = del[0]
				for _, d := range del[1:] {
					if repo.CommitDate(d) < repo.CommitDate(commit) {
						commit = d
					}
				}
			}
			s.FirstRelease = orStr(repo.FirstTag(commit), "unreleased")
			s.availCommit = commit
			s.LatestChange = "unknown"
			if lastest.SHA != "" {
				s.LatestChange = orStr(repo.FirstTag(lastest.SHA), "unreleased")
			}
		}
		// deployment
		tag := deployed[c.Source.Name]
		switch {
		case s.FirstRelease == "not in a release" || s.FirstRelease == "unreleased":
			s.Deployed = "unknown"
			if tag != "" {
				s.Deployed = "no"
			}
		case tag == "":
			s.Deployed = "unknown"
		case repo.TagReached(tag, s.availCommit):
			s.Deployed = "yes, as of " + tag
		default:
			s.Deployed = "no, not in " + tag
		}
	}
	return out
}

func orStr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}
