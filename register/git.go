package register

import (
	"bytes"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Repo is one repository read at one commit. Nothing is read from the
// working tree, so the same commit always gives the same answer.
type Repo struct {
	Name, Path, SHA, Date string
	files                 map[string]bool
	dirs                  map[string]bool
	hist                  *history
	subjects              map[int]bool
	flows                 string
	flowsRead             bool
	tags                  map[string]string
}

type stamp struct{ SHA, Date string }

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
	sha, err := git(path, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return nil, err
	}
	r := &Repo{Name: name, Path: path, SHA: strings.TrimSpace(sha), files: map[string]bool{}, dirs: map[string]bool{}, tags: map[string]string{}}
	d, _ := git(path, "show", "-s", "--format=%cI", r.SHA)
	r.Date = strings.TrimSpace(d)
	list, err := git(path, "ls-tree", "-r", "--name-only", r.SHA)
	if err != nil {
		return nil, err
	}
	for _, f := range strings.Split(strings.TrimSpace(list), "\n") {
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
	if len(paths) == 0 {
		return out
	}
	cmd := exec.Command("git", "-C", r.Path, "cat-file", "--batch")
	var in strings.Builder
	for _, p := range paths {
		in.WriteString(r.SHA + ":" + p + "\n")
	}
	cmd.Stdin = strings.NewReader(in.String())
	data, err := cmd.Output()
	if err != nil {
		return out
	}
	i := 0
	for _, p := range paths {
		j := bytes.IndexByte(data[i:], '\n')
		if j < 0 {
			break
		}
		head := strings.Fields(string(data[i : i+j]))
		if len(head) == 3 {
			size, _ := strconv.Atoi(head[2])
			out[p] = string(data[i+j+1 : i+j+1+size])
			i += j + 1 + size + 1
		} else {
			i += j + 1
		}
	}
	return out
}

func (r *Repo) History() *history {
	if r.hist != nil {
		return r.hist
	}
	h := &history{first: map[string]stamp{}, last: map[string]stamp{}}
	out, _ := git(r.Path, "log", r.SHA, "--no-renames", "--name-status", "--format=@@C@@%H %cI")
	var cur stamp
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "@@C@@") {
			f := strings.SplitN(line[5:], " ", 2)
			cur = stamp{f[0], f[1]}
		} else if line != "" {
			st, p, _ := strings.Cut(line, "\t")
			if _, ok := h.last[p]; !ok {
				h.last[p] = cur
			}
			if st == "A" {
				h.first[p] = cur
			}
		}
	}
	r.hist = h
	return h
}

var prSubject = regexp.MustCompile(`\(#(\d+)\)`)

// MergedPRs lists the pull requests whose merge appears in a commit subject.
func (r *Repo) MergedPRs() map[int]bool {
	if r.subjects == nil {
		r.subjects = map[int]bool{}
		out, _ := git(r.Path, "log", r.SHA, "--format=%s")
		for _, m := range prSubject.FindAllStringSubmatch(out, -1) {
			n, _ := strconv.Atoi(m[1])
			r.subjects[n] = true
		}
	}
	return r.subjects
}

func (r *Repo) MergeCommit(n int) string {
	out, _ := git(r.Path, "log", r.SHA, "--grep", fmt.Sprintf(`(#%d)$`, n), "-1", "--format=%H")
	return strings.TrimSpace(out)
}

func (r *Repo) CommitDate(c string) string {
	out, _ := git(r.Path, "show", "-s", "--format=%cI", c)
	return strings.TrimSpace(out)
}

// FirstTag is the earliest release tag reachable from the commit that contains c.
func (r *Repo) FirstTag(c string) string {
	if t, ok := r.tags[c]; ok {
		return t
	}
	out, _ := git(r.Path, "tag", "--contains", c, "--merged", r.SHA, "--sort=creatordate")
	t := ""
	for _, x := range strings.Fields(out) {
		if tagRE.MatchString(x) {
			t = x
			break
		}
	}
	r.tags[c] = t
	return t
}

// TagReached reports whether commit c is an ancestor of the tag.
func (r *Repo) TagReached(tag, c string) bool {
	return exec.Command("git", "-C", r.Path, "merge-base", "--is-ancestor", c, tag+"^{commit}").Run() == nil
}

// Workflows returns the text of every GitHub workflow file.
func (r *Repo) Workflows() string {
	if !r.flowsRead {
		var names []string
		for f := range r.files {
			if strings.HasPrefix(f, ".github/workflows/") && (strings.HasSuffix(f, ".yml") || strings.HasSuffix(f, ".yaml")) {
				names = append(names, f)
			}
		}
		sort.Strings(names)
		m := r.ReadMany(names)
		var b strings.Builder
		for _, n := range names {
			b.WriteString(m[n] + "\n")
		}
		r.flows, r.flowsRead = b.String(), true
	}
	return r.flows
}
