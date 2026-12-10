// Package register derives a feature register from small capability
// manifests and from git, for a repository of any size: an app made from
// vps-app-template, one of Backbar's own components, or all of them at once.
//
// A manifest (capabilities.yaml) names each capability once, with the code,
// tests, decisions and pull requests that belong to it. It holds no status.
// The package reads the repository at a commit and derives five separate
// statuses for each capability (its decision, implementation, verification,
// availability and deployment), and says unknown for any fact it cannot
// read. The output is a pure function of the pinned commits, the manifests
// and an optional snapshot of GitHub state, so the same inputs give the same
// register. The package never writes a manifest or a decision record.
package register

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Cap is one capability in a manifest.
type Cap struct {
	ID          string   `yaml:"id"`
	Name        string   `yaml:"name"`
	Kind        string   `yaml:"kind"`
	Summary     string   `yaml:"summary"`
	Aka         []string `yaml:"aka"`
	Code        []string `yaml:"code"`
	Tests       []string `yaml:"tests"`
	Docs        []string `yaml:"docs"`
	Decision    []string `yaml:"decision"`
	Proposal    []string `yaml:"proposal"`
	PRs         []string `yaml:"prs"`
	DeliveredBy []string `yaml:"delivered_by"`
	Assurance   []string `yaml:"assurance"`
	Parent      string   `yaml:"parent"`
	RenamedFrom []string `yaml:"renamed_from"`
	Retired     *struct {
		On       string `yaml:"on"`
		Reason   string `yaml:"reason"`
		Decision string `yaml:"decision"`
	} `yaml:"retired"`
}

// NotCap marks a unit under a root that is deliberately not a capability.
type NotCap struct {
	Path   string `yaml:"path"`
	Reason string `yaml:"reason"`
}

// Manifest is a component's capabilities.yaml.
type Manifest struct {
	Schema          int      `yaml:"schema"`
	Component       string   `yaml:"component"`
	Slug            string   `yaml:"slug"`
	Roots           []string `yaml:"roots"`
	NotCapabilities []NotCap `yaml:"not_capabilities"`
	// Optional settings that differ between repositories.
	DecisionDirs []string `yaml:"decision_dirs"` // default design-docs/decisions, design-docs/proposals
	NoteDirs     []string `yaml:"note_dirs"`     // release notes; none by default
	RetiredTerms string   `yaml:"retired_terms"` // a JSON file of retired words, when the repository has one
	AssuranceMap string   `yaml:"assurance_map"` // a YAML file naming the assurance components, when it has one
	Capabilities []Cap    `yaml:"capabilities"`
}

// Source is one component the register reads.
type Source struct {
	Name     string `yaml:"name"`
	Repo     string `yaml:"repo"`
	GitHub   string `yaml:"github"`
	Self     bool   `yaml:"self"`
	Ref      string `yaml:"ref"`
	Manifest string `yaml:"manifest"`
	CI       string `yaml:"ci_workflow"`
}

// Component is a source that has been read, or that could not be.
type Component struct {
	Source   Source
	Repo     *Repo
	Manifest *Manifest
	Why      string
}

func (c *Component) Slug() string {
	if c.Manifest != nil && c.Manifest.Slug != "" {
		return c.Manifest.Slug
	}
	return strings.ToLower(c.Source.Name)
}

// LoadSources reads the components. With no sources file, the repository at
// dir is the one component, read at HEAD from its own capabilities.yaml.
func LoadSources(sourcesFile, dir, checkouts string) ([]*Component, error) {
	var srcs []Source
	if sourcesFile == "" {
		repo := filepath.Base(absOr(dir))
		if root, err := git(dir, "rev-parse", "--show-toplevel"); err == nil {
			repo = filepath.Base(strings.TrimSpace(root))
		}
		origin, _ := git(dir, "config", "--get", "remote.origin.url")
		github := githubRepository(origin)
		if github != "" {
			repo = path.Base(github)
		}
		srcs = []Source{{Name: repo, Repo: repo, GitHub: github, Self: true, Ref: "HEAD", Manifest: "capabilities.yaml", CI: "ci.yml"}}
	} else {
		var err error
		srcs, err = readSources(sourcesFile)
		if err != nil {
			return nil, err
		}
	}
	var out []*Component
	for _, s := range srcs {
		c := &Component{Source: s}
		out = append(out, c)
		p := ""
		if s.Self {
			p = dir
		} else if checkouts != "" {
			p = filepath.Join(checkouts, s.Repo)
		}
		if p == "" {
			c.Why = "no checkout of the repository was supplied"
			continue
		}
		if _, err := os.Stat(p); err != nil {
			c.Why = "no checkout of the repository was supplied"
			continue
		}
		ref := s.Ref
		if ref == "" {
			ref = "HEAD"
		}
		repo, err := OpenRepo(s.Repo, p, ref)
		if err != nil {
			c.Why = "the pinned commit cannot be read"
			continue
		}
		c.Repo = repo
		if !repo.Exists(s.Manifest) {
			c.Why = s.Manifest + " does not exist at the pinned commit"
			continue
		}
		m, err := readManifest(repo, s.Manifest)
		if err != nil {
			return nil, err
		}
		c.Manifest = m
		if sourcesFile == "" && m.Component != "" {
			c.Source.Name = m.Component
		}
	}
	return out, nil
}

func readSources(file string) ([]Source, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return parseSources(b)
}

func parseSources(b []byte) ([]Source, error) {
	var f struct {
		Schema     int      `yaml:"schema"`
		Components []Source `yaml:"components"`
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("a sources file must contain a single YAML document")
	}
	if f.Schema != 1 || len(f.Components) == 0 {
		return nil, fmt.Errorf("a sources file must use schema 1 and name at least one component")
	}
	names, repos := map[string]bool{}, map[string]bool{}
	self := false
	for _, s := range f.Components {
		if strings.TrimSpace(s.Name) == "" || !sourceRepoRE.MatchString(s.Repo) || s.Repo == "." || s.Repo == ".." {
			return nil, fmt.Errorf("each source needs a name and a repository name without a path")
		}
		if s.Ref == "" || !repositoryPath(s.Manifest) || (s.GitHub != "" && !githubRepoRE.MatchString(s.GitHub)) {
			return nil, fmt.Errorf("source %s needs a ref and a repository-relative manifest path, and its optional GitHub repository must be owner/name", s.Name)
		}
		if names[s.Name] || repos[s.Repo] || (self && s.Self) {
			return nil, fmt.Errorf("duplicate source name, repository or self entry at %s", s.Name)
		}
		names[s.Name], repos[s.Repo] = true, true
		self = self || s.Self
	}
	return f.Components, nil
}

func repositoryPath(p string) bool {
	return p != "" && p != "." && p != ".." && !strings.ContainsAny(p, ":\\") && !path.IsAbs(p) && !strings.HasPrefix(p, "../") && p == path.Clean(p)
}

func githubRepository(remote string) string {
	remote = strings.TrimSpace(remote)
	for _, prefix := range []string{"https://github.com/", "git@github.com:", "ssh://git@github.com/"} {
		if repo, ok := strings.CutPrefix(remote, prefix); ok {
			repo = strings.TrimSuffix(repo, ".git")
			if githubRepoRE.MatchString(repo) {
				return repo
			}
		}
	}
	return ""
}

func absOr(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// ParseManifest refuses a field that is not part of the schema.
func ParseManifest(text string) (*Manifest, error) {
	var m Manifest
	dec := yaml.NewDecoder(strings.NewReader(text))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("a capability manifest must contain a single YAML document")
	}
	if m.Schema != 1 {
		return nil, fmt.Errorf("unsupported manifest schema %d, want 1", m.Schema)
	}
	if strings.TrimSpace(m.Component) == "" || !slugRE.MatchString(m.Slug) {
		return nil, fmt.Errorf("a manifest must name its component and a lowercase hyphenated slug")
	}
	return &m, nil
}

func readManifest(repo *Repo, name string) (*Manifest, error) {
	text, ok := repo.Read(name)
	if !ok {
		return nil, fmt.Errorf("%s cannot be read at %s", name, repo.SHA)
	}
	m, err := ParseManifest(text)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return m, nil
}

func capabilityIDs(m *Manifest) map[string]bool {
	ids := map[string]bool{}
	for _, cap := range m.Capabilities {
		ids[cap.ID] = true
	}
	return ids
}

func repoMap(cs []*Component) map[string]*Repo {
	m := map[string]*Repo{}
	for _, c := range cs {
		if c.Repo != nil {
			m[c.Repo.Name] = c.Repo
		}
	}
	return m
}

var (
	sourceRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	githubRepoRE = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`)
	repoRef      = regexp.MustCompile(`^([a-z0-9][a-z0-9-]*):(.+)$`)
	prRef        = regexp.MustCompile(`^([a-z0-9][a-z0-9-]*)#(\d+)$`)
	slugRE       = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	idRE         = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*\.[a-z0-9]+(-[a-z0-9]+)*$`)
)

// resolve finds the repository a reference points to. A bare path is in the
// home repository, and "repo:path" is in another one, which is nil when that
// repository was not read.
func resolve(ref string, home *Repo, repos map[string]*Repo) (*Repo, string, string) {
	if m := repoRef.FindStringSubmatch(ref); m != nil && !strings.Contains(m[1], "/") {
		return repos[m[1]], m[2], m[1]
	}
	return home, ref, home.Name
}

// Overlaps reports whether one path is, contains or lies within the other.
func Overlaps(unit, p string) bool {
	p = strings.TrimRight(p, "/")
	return unit == p || strings.HasPrefix(unit, p+"/") || strings.HasPrefix(p, unit+"/")
}

// Units lists the units that a root pattern selects. A trailing slash selects directories only.
func Units(r *Repo, pattern string) []string {
	dirsOnly := strings.HasSuffix(pattern, "/")
	segs := strings.Split(strings.TrimRight(pattern, "/"), "/")
	set := map[string]bool{}
	for f := range r.files {
		parts := strings.Split(f, "/")
		if len(parts) < len(segs) || (dirsOnly && len(parts) == len(segs)) {
			continue
		}
		ok := true
		for i, s := range segs {
			if m, _ := path.Match(s, parts[i]); !m {
				ok = false
				break
			}
		}
		if ok {
			set[strings.Join(parts[:len(segs)], "/")] = true
		}
	}
	var out []string
	for u := range set {
		out = append(out, u)
	}
	sort.Strings(out)
	return out
}

// FrontMatter parses the YAML block at the top of a page, or returns nil.
func FrontMatter(text string) map[string]any {
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimRight(lines[0], "\r ") != "---" {
		return nil
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimRight(lines[i], "\r ") == "---" {
			var m map[string]any
			if yaml.Unmarshal([]byte(strings.Join(lines[1:i], "\n")), &m) != nil {
				return nil
			}
			return m
		}
	}
	return nil
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}
