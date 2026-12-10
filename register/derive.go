package register

import (
	"encoding/json"
	"fmt"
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

func LoadSnapshot(file string) (*Snapshot, error) {
	s := &Snapshot{}
	if file == "" {
		return s, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", file, err)
	}
	if s == nil {
		return nil, fmt.Errorf("snapshot %s must be a JSON object", file)
	}
	return s, nil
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
	availability   []string
}

// PRStateOf is merged, open, closed or unknown.
func PRStateOf(ref string, repos map[string]*Repo, snap *Snapshot) string {
	m := prRef.FindStringSubmatch(ref)
	if m == nil {
		return "unknown"
	}
	n, _ := strconv.Atoi(m[2])
	if r := repos[m[1]]; r != nil && r.MergedPRs()[n] {
		return "merged"
	}
	if snap != nil {
		if s, ok := snap.PRs[ref]; ok {
			switch strings.ToLower(s.State) {
			case "merged":
				return "merged"
			case "closed", "open":
				if !s.Merged {
					return strings.ToLower(s.State)
				}
			}
			if s.Merged {
				return "merged"
			}
		}
	}
	return "unknown"
}

var globRE = regexp.MustCompile(`[\w./-]*test[\w./-]*\*[\w./-]*`)

// TestWired infers wiring from workflow run steps or a known reusable app
// workflow. It cannot prove that a step executes or that a test passes.
func TestWired(r *Repo, test string) bool {
	r.readWorkflows()
	for _, p := range r.FilesUnder(test) {
		if strings.HasSuffix(p, "_test.go") && r.reusesAppCI {
			return true
		}
		for _, run := range r.workflowRuns {
			for _, line := range strings.Split(strings.ReplaceAll(run.Run, "\\\n", " "), "\n") {
				if testInCommand(p, run.Dir, line) {
					return true
				}
			}
		}
	}
	return false
}

func testInCommand(test, dir, line string) bool {
	args := strings.Fields(line)
	if len(args) == 0 || strings.HasPrefix(args[0], "#") || args[0] == "echo" || args[0] == "printf" {
		return false
	}
	for i, arg := range args {
		if strings.HasPrefix(arg, "#") {
			args = args[:i]
			break
		}
		if path.Join(dir, strings.Trim(arg, "'\";")) == test {
			return true
		}
	}
	for _, glob := range globRE.FindAllString(strings.Join(args, " "), -1) {
		if ok, _ := path.Match(path.Join(dir, glob), test); ok {
			return true
		}
	}
	if len(args) < 2 || args[1] != "test" {
		return false
	}
	switch args[0] {
	case "go":
		if !strings.HasSuffix(test, "_test.go") {
			return false
		}
		pkg := path.Dir(test)
		var packages []string
		for _, arg := range args[2:] {
			if arg == "-run" || strings.HasPrefix(arg, "-run=") || arg == "-skip" || strings.HasPrefix(arg, "-skip=") || arg == "-fuzz" || strings.HasPrefix(arg, "-fuzz=") {
				return false
			}
			if arg == "." || strings.HasPrefix(arg, "./") {
				packages = append(packages, path.Join(dir, arg))
			}
		}
		if len(packages) == 0 {
			return pkg == path.Clean(dir)
		}
		for _, target := range packages {
			if strings.HasSuffix(target, "/...") || target == "..." {
				root := strings.TrimSuffix(target, "...")
				if root == "" || strings.HasPrefix(pkg+"/", root) {
					return true
				}
			} else if target == pkg {
				return true
			}
		}
	case "molecule":
		scenario := "default"
		for i := 2; i < len(args)-1; i++ {
			if args[i] == "-s" || args[i] == "--scenario-name" {
				scenario = args[i+1]
			}
		}
		return strings.HasPrefix(test, path.Join(dir, "molecule", scenario)+"/")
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
	tag := deployed[c.Source.Name]
	deployment := repo.openTag(tag)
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
		present, unread := 0, 0
		for _, ref := range cap.Code {
			r, p, _ := resolve(ref, repo, repos)
			if r == nil {
				unread++
			} else if r.Exists(p) {
				present++
			}
		}
		switch {
		case cap.Retired != nil:
			s.Implementation = "retired"
		case unread > 0:
			s.Implementation = "unknown"
		case len(cap.Code) > 0 && present == len(cap.Code):
			s.Implementation = "present"
		case present > 0:
			s.Implementation = "partial"
		case open:
			s.Implementation = "in flight"
		default:
			s.Implementation = "absent"
		}
		// verification
		switch {
		case len(cap.Tests) == 0:
			s.Verification = "none declared"
		default:
			all, some, missing, unknown := true, false, false, false
			for _, ref := range cap.Tests {
				r, t, _ := resolve(ref, repo, repos)
				if r == nil {
					unknown = true
					continue
				}
				if !r.Exists(t) {
					missing = true
					continue
				}
				if TestWired(r, t) {
					some = true
				} else {
					all = false
				}
			}
			switch {
			case missing:
				s.Verification = "missing"
			case unknown:
				s.Verification = "unknown"
			case all:
				s.Verification = "wired in CI"
			case some:
				s.Verification = "partly wired"
			default:
				s.Verification = "exists, CI wiring not detected"
			}
		}
		// freshness and release
		var evidence []string
		for _, p := range append(append([]string{}, cap.Code...), cap.Tests...) {
			evidence = append(evidence, repo.FilesUnder(p)...)
		}
		var latest stamp
		for _, f := range evidence {
			if h, ok := hist.last[f]; ok && (latest.SHA == "" || h.Time > latest.Time) {
				latest = h
			}
		}
		if len(latest.Date) >= 10 {
			s.LastChanged = latest.Date[:10]
		}
		s.FirstRelease, s.LatestChange = "unknown", "unknown"
		switch s.Implementation {
		case "absent", "in flight", "retired":
			s.FirstRelease, s.LatestChange = "not in a release", "n/a"
		case "present":
			if repo.shallow {
				break
			}
			s.availability = releaseCommits(repo, cap)
			if len(s.availability) > 0 {
				s.FirstRelease = orStr(repo.firstTag(s.availability, cap.Code), "unreleased")
			}
			if latest.SHA != "" {
				s.LatestChange = orStr(repo.FirstTag(latest.SHA), "unreleased")
			}
		}

		// deployment
		s.Deployed = "unknown"
		if deployment != nil && len(cap.Code) > 0 && localReferences(cap.Code) {
			switch {
			case !allPathsExist(deployment, cap.Code):
				s.Deployed = "no, not in " + tag
			case len(s.availability) > 0 && !repo.shallow:
				if repo.tagContains(tag, s.availability) {
					s.Deployed = "yes, as of " + tag
				} else {
					s.Deployed = "no, not in " + tag
				}
			}
		}
	}
	return out
}

func localReferences(refs []string) bool {
	for _, ref := range refs {
		if repoRef.MatchString(ref) {
			return false
		}
	}
	return true
}

func allPathsExist(repo *Repo, paths []string) bool {
	for _, p := range paths {
		if !repo.Exists(p) {
			return false
		}
	}
	return true
}

// releaseCommits returns the commits a release must contain. For a directory
// reference, use the first file in its observed history. An explicit delivery
// reference is stronger evidence for behavior added to older paths.
func releaseCommits(repo *Repo, cap Cap) []string {
	var commits []string
	for _, ref := range cap.DeliveredBy {
		m := prRef.FindStringSubmatch(ref)
		if m == nil || m[1] != repo.Name {
			return nil
		}
		n, _ := strconv.Atoi(m[2])
		commit := repo.MergeCommit(n)
		if commit == "" {
			return nil
		}
		commits = append(commits, commit)
	}
	if len(commits) > 0 {
		return commits
	}
	hist := repo.History()
	for _, p := range cap.Code {
		var first stamp
		for _, f := range repo.FilesUnder(p) {
			if h, ok := hist.first[f]; ok && (first.SHA == "" || h.Time < first.Time) {
				first = h
			}
		}
		if first.SHA == "" {
			return nil
		}
		commits = append(commits, first.SHA)
	}
	return commits
}

func orStr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}
