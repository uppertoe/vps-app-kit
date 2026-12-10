package register

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Finding is one result of Check. Severity is "error" or "warning".
type Finding struct{ Severity, Rule, Cap, Message string }

func (f Finding) String() string {
	where := ""
	if f.Cap != "" {
		where = " " + f.Cap
	}
	return fmt.Sprintf("%s %s%s: %s", strings.ToUpper(f.Severity), f.Rule, where, f.Message)
}

var kinds = map[string]bool{"capability": true, "feature": true, "control": true}

var stop = map[string]bool{}

func init() {
	for _, w := range strings.Fields("a an and are as at be by can for from has have how in is it its of on or that the to we with will") {
		stop[w] = true
	}
}

var wordRE = regexp.MustCompile(`[a-z0-9]+`)

// Tokens lowercases, drops stop words and strips a plural or tense ending.
func Tokens(s string) []string {
	var out []string
	for _, w := range wordRE.FindAllString(strings.ToLower(s), -1) {
		if stop[w] {
			continue
		}
		for _, suf := range []string{"ing", "ed", "es", "s"} {
			if strings.HasSuffix(w, suf) && len(w)-len(suf) >= 4 {
				w = w[:len(w)-len(suf)]
				break
			}
		}
		out = append(out, w)
	}
	return out
}

func jaccard(a, b []string) float64 {
	sa, sb := map[string]bool{}, map[string]bool{}
	for _, x := range a {
		sa[x] = true
	}
	for _, x := range b {
		sb[x] = true
	}
	inter := 0
	for x := range sa {
		if sb[x] {
			inter++
		}
	}
	union := len(sa) + len(sb) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}

// BaseIDs reads the ids a manifest held at a base ref, for the removal check.
func BaseIDs(c *Component, base string) (map[string]bool, error) {
	if base == "" || c.Repo == nil {
		return nil, nil
	}
	repo, err := OpenRepo(c.Repo.Name, c.Repo.Path, base)
	if err != nil {
		return nil, err
	}
	if !repo.Exists(c.Source.Manifest) {
		return nil, nil
	}
	m, err := readManifest(repo, c.Source.Manifest)
	if err != nil {
		return nil, err
	}
	ids := capabilityIDs(m)
	for _, cp := range m.Capabilities {
		for _, oldID := range cp.RenamedFrom {
			ids[oldID] = true
		}
	}
	return ids, nil
}

// Check reconciles a component's manifest with the repository, using only
// facts that can be read mechanically. What it cannot judge (whether a
// summary is true, whether a test exercises the code) is for a reviewer.
func Check(c *Component, all []*Component, snap *Snapshot, baseIDs map[string]bool) []Finding {
	var f []Finding
	add := func(sev, rule, cap, msg string, a ...any) {
		f = append(f, Finding{sev, rule, cap, fmt.Sprintf(msg, a...)})
	}
	if c.Repo == nil || c.Manifest == nil {
		severity := "warning"
		if c.Source.Self {
			severity = "error"
		}
		add(severity, "unknown-source", "", "%s was not read: %s", c.Source.Name, c.Why)
		return f
	}
	repo, m := c.Repo, c.Manifest
	repos := repoMap(all)
	var terms []struct {
		term string
		rx   *regexp.Regexp
	}
	if m.RetiredTerms != "" {
		text, ok := repo.Read(m.RetiredTerms)
		if !ok {
			add("error", "retired-terms-input", "", "%s cannot be read", m.RetiredTerms)
		} else {
			var d struct {
				Terms []struct {
					Term  string   `json:"term"`
					Paths []string `json:"paths"`
				} `json:"terms"`
			}
			if err := json.Unmarshal([]byte(text), &d); err != nil || d.Terms == nil {
				add("error", "retired-terms-input", "", "%s must contain a JSON terms list", m.RetiredTerms)
			} else {
				for _, t := range d.Terms {
					for _, p := range t.Paths {
						if p == "**" {
							terms = append(terms, struct {
								term string
								rx   *regexp.Regexp
							}{t.Term, regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(t.Term) + `\b`)})
						}
					}
				}
			}
		}
	}
	assurance := map[string]bool{}
	if m.AssuranceMap != "" {
		text, ok := repo.Read(m.AssuranceMap)
		if !ok {
			add("error", "assurance-input", "", "%s cannot be read", m.AssuranceMap)
		} else {
			var d struct {
				Components []struct {
					Name string `yaml:"name"`
				} `yaml:"components"`
			}
			if err := yaml.Unmarshal([]byte(text), &d); err != nil || d.Components == nil {
				add("error", "assurance-input", "", "%s must contain a YAML components list", m.AssuranceMap)
			} else {
				for _, x := range d.Components {
					assurance[x.Name] = true
				}
			}
		}
	}
	for _, excluded := range m.NotCapabilities {
		if !repositoryPath(excluded.Path) || strings.TrimSpace(excluded.Reason) == "" {
			add("error", "exclusion", "", "each not_capabilities entry needs a repository-relative path and a reason")
		}
	}
	seen := map[string]Cap{}
	ids := capabilityIDs(m)
	renamed := map[string]bool{}
	for _, cp := range m.Capabilities {
		id := cp.ID
		for _, req := range []struct{ name, v string }{{"id", cp.ID}, {"name", cp.Name}, {"kind", cp.Kind}, {"summary", cp.Summary}} {
			if req.v == "" {
				add("error", "schema", id, "the field '%s' is missing", req.name)
			}
		}
		if !idRE.MatchString(id) {
			add("error", "id-format", id, "an id is a component slug, a dot and a lowercase hyphenated name")
			continue
		}
		if !strings.HasPrefix(id, c.Slug()+".") {
			add("error", "id-format", id, "an id in this manifest starts with '%s.'", c.Slug())
		}
		if _, dup := seen[id]; dup {
			add("error", "id-duplicate", id, "the id appears twice")
		}
		seen[id] = cp
		for _, oldID := range cp.RenamedFrom {
			if !idRE.MatchString(oldID) || !strings.HasPrefix(oldID, c.Slug()+".") || ids[oldID] || renamed[oldID] {
				add("error", "id-alias", id, "renamed_from id %s must be valid and used only once", oldID)
			}
			renamed[oldID] = true
		}
		if !kinds[cp.Kind] {
			add("error", "schema", id, "kind is capability, feature or control")
		}
		if len(cp.Summary) > 260 || !strings.HasSuffix(cp.Summary, ".") {
			add("warning", "summary-shape", id, "a summary is one full sentence of at most 260 characters")
		}
		for _, t := range terms {
			if t.rx.MatchString(cp.Name) || t.rx.MatchString(cp.Summary) {
				add("error", "retired-term", id, "'%s' is a retired term", t.term)
			}
		}
		retirementDecision := []string{}
		if cp.Retired != nil {
			if strings.TrimSpace(cp.Retired.Reason) == "" || cp.Retired.Decision == "" {
				add("error", "retirement", id, "a retired capability must carry a reason and a decision")
			} else {
				retirementDecision = append(retirementDecision, cp.Retired.Decision)
			}
		}
		fields := []struct {
			name string
			refs []string
		}{{"code", cp.Code}, {"tests", cp.Tests}, {"docs", cp.Docs}, {"decision", cp.Decision}, {"decision", retirementDecision}, {"proposal", cp.Proposal}}
		for _, fl := range fields {
			for _, ref := range fl.refs {
				r, p, rn := resolve(ref, repo, repos)
				switch {
				case r == nil:
					add("warning", "unknown-source", id, "%s was not checked, as %s was not read", ref, rn)
				case !r.Exists(p):
					add("error", fl.name+"-missing", id, "%s does not exist at %s %s", ref, rn, r.SHA[:7])
				case fl.name == "decision" || fl.name == "proposal":
					text, _ := r.Read(p)
					if str(FrontMatter(text)["status"]) == "" {
						add("error", "decision-shape", id, "%s carries no status in its front matter", ref)
					}
				}
			}
		}
		for _, a := range cp.Assurance {
			if len(assurance) > 0 && !assurance[a] {
				add("error", "assurance-unknown", id, "'%s' is not a component in %s", a, m.AssuranceMap)
			}
		}
		anyOpen := false
		for _, ref := range cp.PRs {
			st := PRStateOf(ref, repos, snap)
			switch {
			case !prRef.MatchString(ref):
				add("error", "pr-format", id, "'%s' is not repository#number", ref)
			case st == "closed":
				add("error", "pr-closed", id, "%s was closed without merging", ref)
			case st == "merged":
				add("warning", "pr-merged", id, "%s has merged, so the entry's prs list is stale", ref)
			case st == "unknown":
				add("warning", "pr-unknown", id, "%s has no known state (run refresh)", ref)
			case st == "open":
				anyOpen = true
			}
		}
		for _, ref := range cp.DeliveredBy {
			mm := prRef.FindStringSubmatch(ref)
			if mm == nil || mm[1] != repo.Name || (!repo.shallow && !repo.MergedPRs()[atoi(mm[2])]) {
				add("error", "delivered-by-unknown", id, "%s is not a pull request merged into %s at the pinned commit", ref, repo.Name)
			}
		}
		if len(cp.Code) == 0 && len(cp.Decision) == 0 && len(cp.Proposal) == 0 && len(cp.PRs) == 0 && cp.Retired == nil {
			add("error", "empty-entry", id, "an entry with no code, decision, proposal or pull request describes nothing")
		}
		present := 0
		for _, ref := range cp.Code {
			r, p, _ := resolve(ref, repo, repos)
			if r == nil || r.Exists(p) {
				present++
			}
		}
		if len(cp.Code) > 0 && present == 0 && !anyOpen && cp.Retired == nil {
			add("error", "implementation-removed", id, "none of its code exists and no open pull request supplies it")
		}
		if cp.Kind == "capability" && len(cp.Tests) == 0 && cp.Retired == nil {
			add("warning", "no-test", id, "a capability declares no test")
		}
		for _, ref := range cp.Tests {
			r, p, _ := resolve(ref, repo, repos)
			if r != nil && r.Exists(p) && !TestWired(r, p) {
				add("warning", "test-not-in-ci", id, "%s is not referenced by any workflow", ref)
			}
		}
		if cp.Parent != "" && !ids[cp.Parent] {
			add("error", "parent-missing", id, "parent %s is not in this manifest", cp.Parent)
		}
	}
	// weak or duplicated evidence
	users := map[string][]string{}
	for _, cp := range m.Capabilities {
		for _, t := range cp.Tests {
			users[t] = append(users[t], cp.ID)
		}
	}
	var tk []string
	for t := range users {
		tk = append(tk, t)
	}
	sort.Strings(tk)
	for _, t := range tk {
		if len(users[t]) > 4 {
			add("warning", "shared-test", users[t][0], "%s is cited by %d capabilities; check that it covers each claim", t, len(users[t]))
		}
	}
	for i, a := range m.Capabilities {
		for _, b := range m.Capabilities[i+1:] {
			if a.Parent == b.ID || b.Parent == a.ID {
				continue
			}
			ca, cb := a.Code, b.Code
			if len(ca) > 0 && len(cb) > 0 && jaccard(ca, cb) >= 0.5 {
				add("warning", "duplicate", a.ID, "shares most of its code with %s", b.ID)
			}
			if jaccard(Tokens(a.Name), Tokens(b.Name)) >= 0.8 {
				add("warning", "duplicate", a.ID, "has almost the same name as %s", b.ID)
			}
		}
	}
	// undocumented capabilities
	var claimed []string
	for _, cp := range m.Capabilities {
		claimed = append(claimed, cp.Code...)
	}
	for _, n := range m.NotCapabilities {
		claimed = append(claimed, n.Path)
	}
	for _, pat := range m.Roots {
		for _, u := range Units(repo, pat) {
			ok := false
			for _, p := range claimed {
				if Overlaps(u, p) {
					ok = true
					break
				}
			}
			if !ok {
				add("warning", "unclaimed", "", "%s is under a capability root and no capability claims it", u)
			}
		}
	}
	if baseIDs != nil {
		var gone []string
		for id := range baseIDs {
			if !ids[id] && !renamed[id] {
				gone = append(gone, id)
			}
		}
		sort.Strings(gone)
		for _, id := range gone {
			add("error", "id-removed", id, "the id was in the base manifest and is gone; retire it with a reason instead")
		}
	}
	return f
}

func atoi(s string) int {
	n := 0
	fmt.Sscanf(s, "%d", &n)
	return n
}
