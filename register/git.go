package register

import (
	"bytes"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Repo is one repository read at one commit. Nothing is read from the
// working tree, so the same commit always gives the same answer.
type Repo struct {
	Name, Path, SHA, Date string
	shallow               bool
	files                 map[string]bool
	dirs                  map[string]bool
	hist                  *history
	subjects              map[int]bool
	workflowRuns          []workflowRun
	reusesAppCI           bool
	flowsRead             bool
	tags                  map[string]string
	releaseTags           map[string][]string
	tagTrees              map[string]*Repo
}

type stamp struct {
	SHA, Date string
	Time      int64
}

type history struct{ first, last map[string]stamp }

var tagRE = regexp.MustCompile(`^v(\d{4}\.\d{2}\.\d{2}(\.\d+)?|\d+\.\d+\.\d+)$`)

func git(path string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// OpenRepo reads the tree at ref.
func OpenRepo(name, path, ref string) (*Repo, error) {
	sha, err := git(path, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	r := &Repo{Name: name, Path: path, SHA: strings.TrimSpace(sha), files: map[string]bool{}, dirs: map[string]bool{}, tags: map[string]string{}, releaseTags: map[string][]string{}, tagTrees: map[string]*Repo{}}
	shallow, err := git(path, "rev-parse", "--is-shallow-repository")
	if err != nil {
		return nil, err
	}
	r.shallow = strings.TrimSpace(shallow) == "true"
	d, _ := git(path, "show", "-s", "--format=%cI", r.SHA)
	r.Date = strings.TrimSpace(d)
	list, err := git(path, "ls-tree", "-rz", "--name-only", r.SHA)
	if err != nil {
		return nil, err
	}
	for _, f := range strings.Split(strings.TrimSuffix(list, "\x00"), "\x00") {
		if f == "" {
			continue
		}
		r.files[f] = true
		for i := 0; i < len(f); i++ {
			if f[i] == '/' {
				r.dirs[f[:i]] = true
			}
		}
	}
	return r, nil
}

// Exists reports whether a file or a directory exists at the commit.
func (r *Repo) Exists(p string) bool {
	p = strings.TrimRight(p, "/")
	return r.files[p] || r.dirs[p]
}

// FilesUnder lists the files at or below p, sorted.
func (r *Repo) FilesUnder(p string) []string {
	p = strings.TrimRight(p, "/")
	if r.files[p] {
		return []string{p}
	}
	var out []string
	for f := range r.files {
		if strings.HasPrefix(f, p+"/") {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

// Read returns a file's text, or false when it does not exist.
func (r *Repo) Read(p string) (string, bool) {
	if !r.files[p] {
		return "", false
	}
	s, err := git(r.Path, "show", r.SHA+":"+p)
	return s, err == nil
}

// ReadMany reads many files with one git process.
func (r *Repo) ReadMany(paths []string) map[string]string {
	out := map[string]string{}
	var batch []string
	for _, p := range paths {
		if strings.ContainsRune(p, '\n') {
			if text, ok := r.Read(p); ok {
				out[p] = text
			}
			continue
		}
		batch = append(batch, p)
	}
	if len(batch) == 0 {
		return out
	}
	cmd := exec.Command("git", "-C", r.Path, "cat-file", "--batch")
	var in strings.Builder
	for _, p := range batch {
		in.WriteString(r.SHA + ":" + p + "\n")
	}
	cmd.Stdin = strings.NewReader(in.String())
	data, err := cmd.Output()
	if err != nil {
		return out
	}
	i := 0
	for _, p := range batch {
		j := bytes.IndexByte(data[i:], '\n')
		if j < 0 {
			break
		}
		head := strings.Fields(string(data[i : i+j]))
		i += j + 1
		if len(head) >= 3 && head[len(head)-1] != "missing" {
			size, err := strconv.Atoi(head[len(head)-1])
			if err != nil || size < 0 || size >= len(data)-i {
				break
			}
			if head[len(head)-2] == "blob" {
				out[p] = string(data[i : i+size])
			}
			i += size + 1
		}
	}
	return out
}

func (r *Repo) History() *history {
	if r.hist != nil {
		return r.hist
	}
	h := &history{first: map[string]stamp{}, last: map[string]stamp{}}
	r.hist = h
	if r.shallow {
		return h
	}
	out, err := git(r.Path, "log", r.SHA, "--no-renames", "--name-status", "-z", "--format=%x00%H %ct %cs")
	if err != nil {
		return h
	}
	parts := strings.Split(out, "\x00")
	var cur stamp
	for i := 0; i+1 < len(parts); i += 2 {
		status, data := strings.TrimSpace(parts[i]), parts[i+1]
		if status == "" {
			header := strings.Fields(data)
			if len(header) != 3 {
				break
			}
			timestamp, _ := strconv.ParseInt(header[1], 10, 64)
			cur = stamp{SHA: header[0], Date: header[2], Time: timestamp}
			continue
		}
		if _, ok := h.last[data]; !ok {
			h.last[data] = cur
		}
		if status == "A" {
			h.first[data] = cur
		}
	}
	return h
}

var prSubject = regexp.MustCompile(`(?:\(#(\d+)\)$|^Merge pull request #(\d+) from )`)

// MergedPRs lists the pull requests whose merge appears in a commit subject.
func (r *Repo) MergedPRs() map[int]bool {
	if r.subjects == nil {
		r.subjects = map[int]bool{}
		out, _ := git(r.Path, "log", r.SHA, "--format=%s")
		for _, subject := range strings.Split(out, "\n") {
			if m := prSubject.FindStringSubmatch(subject); m != nil {
				n, _ := strconv.Atoi(m[1] + m[2])
				r.subjects[n] = true
			}
		}
	}
	return r.subjects
}

func (r *Repo) MergeCommit(n int) string {
	out, _ := git(r.Path, "log", r.SHA, "--format=%H %s")
	want := strconv.Itoa(n)
	for _, line := range strings.Split(out, "\n") {
		sha, subject, _ := strings.Cut(line, " ")
		if m := prSubject.FindStringSubmatch(subject); m != nil && m[1]+m[2] == want {
			return sha
		}
	}
	return ""
}

// FirstTag is the earliest release tag reachable from the commit that contains c.
func (r *Repo) FirstTag(c string) string {
	return r.firstTag([]string{c}, nil)
}

func (r *Repo) firstTag(commits, paths []string) string {
	key := strings.Join(commits, " ") + "\x00" + strings.Join(paths, "\x00")
	if t, ok := r.tags[key]; ok {
		return t
	}
	tags := r.releaseTagsContaining(commits[0])
	for _, commit := range commits[1:] {
		containing := map[string]bool{}
		for _, tag := range r.releaseTagsContaining(commit) {
			containing[tag] = true
		}
		var shared []string
		for _, tag := range tags {
			if containing[tag] {
				shared = append(shared, tag)
			}
		}
		tags = shared
		if len(tags) == 0 {
			break
		}
	}
	for _, tag := range tags {
		if len(paths) > 0 {
			tree := r.openTag(tag)
			if tree == nil || !allPathsExist(tree, paths) {
				continue
			}
		}
		r.tags[key] = tag
		return tag
	}
	r.tags[key] = ""
	return ""
}

func (r *Repo) releaseTagsContaining(commit string) []string {
	if tags, ok := r.releaseTags[commit]; ok {
		return tags
	}
	out, _ := git(r.Path, "tag", "--contains", commit, "--merged", r.SHA, "--sort=version:refname", "--sort=creatordate")
	var tags []string
	for _, tag := range strings.Fields(out) {
		if tagRE.MatchString(tag) {
			tags = append(tags, tag)
		}
	}
	r.releaseTags[commit] = tags
	return tags
}

func (r *Repo) openTag(tag string) *Repo {
	if tag == "" {
		return nil
	}
	if tree, ok := r.tagTrees[tag]; ok {
		return tree
	}
	var tree *Repo
	if id, err := git(r.Path, "show-ref", "--verify", "--hash", "--", "refs/tags/"+tag); err == nil {
		tree, _ = OpenRepo(r.Name, r.Path, strings.TrimSpace(id))
	}
	r.tagTrees[tag] = tree
	return tree
}

func (r *Repo) tagContains(tag string, commits []string) bool {
	for _, commit := range commits {
		if exec.Command("git", "-C", r.Path, "merge-base", "--is-ancestor", commit, "refs/tags/"+tag+"^{commit}").Run() != nil {
			return false
		}
	}
	return true
}

type workflowRun struct {
	Run string
	Dir string `yaml:"working-directory"`
}

type workflowDefaults struct {
	Run workflowRun
}

func (r *Repo) readWorkflows() {
	if r.flowsRead {
		return
	}
	r.flowsRead = true
	var names []string
	for f := range r.files {
		if strings.HasPrefix(f, ".github/workflows/") && (strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml")) {
			names = append(names, f)
		}
	}
	for _, text := range r.ReadMany(names) {
		var workflow struct {
			Defaults workflowDefaults
			Jobs     map[string]struct {
				Uses     string
				Defaults workflowDefaults
				Steps    []workflowRun
			}
		}
		if yaml.Unmarshal([]byte(text), &workflow) != nil {
			continue
		}
		for _, job := range workflow.Jobs {
			if strings.HasPrefix(job.Uses, "uppertoe/vps-app-kit/.github/workflows/app-ci.yml@") {
				r.reusesAppCI = true
			}
			for _, step := range job.Steps {
				if step.Run == "" {
					continue
				}
				step.Dir = orStr(step.Dir, orStr(job.Defaults.Run.Dir, workflow.Defaults.Run.Dir))
				r.workflowRuns = append(r.workflowRuns, step)
			}
		}
	}
}
