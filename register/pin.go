package register

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

var fullObjectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Pin resolves the selected local sources into a new, private sources file.
// Overrides use the exact component names in sourcesFile. Every output ref,
// including self HEAD, is a full commit ID. It neither fetches nor alters Git
// refs, the input catalogue, manifests or decisions. The output must not exist.
func Pin(sourcesFile, dir, checkouts, out string, overrides map[string]string) error {
	if sourcesFile == "" || out == "" {
		return fmt.Errorf("pin needs -sources and a new -out file")
	}
	if _, err := os.Lstat(out); err == nil {
		return fmt.Errorf("pin output already exists: %s; choose a new file", out)
	} else if !os.IsNotExist(err) {
		return err
	}
	sources, err := readSources(sourcesFile)
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, s := range sources {
		names[s.Name] = true
	}
	// Sort map keys so that a failed invocation has a repeatable diagnostic.
	keys := make([]string, 0, len(overrides))
	for name := range overrides {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		if !names[name] {
			return fmt.Errorf("pin: unknown component %q", name)
		}
	}
	for i := range sources {
		s := &sources[i]
		checkout := ""
		if s.Self {
			checkout = dir
		} else if checkouts != "" {
			checkout = filepath.Join(checkouts, s.Repo)
		}
		if checkout == "" {
			return fmt.Errorf("pin %s: no local checkout supplied", s.Name)
		}
		if err := pinCheckoutRoot(checkout); err != nil {
			return fmt.Errorf("pin %s: %w", s.Name, err)
		}
		ref := s.Ref
		if replacement, ok := overrides[s.Name]; ok {
			ref = replacement
		}
		// A promisor remote may make an ordinary Git read fetch missing objects.
		// Keep this command offline even on Git versions predating NO_LAZY_FETCH.
		config, err := pinGit(checkout, "config", "--get-regexp", `^(extensions\.partialclone|remote\..*\.(promisor|partialclonefilter))$`)
		var exitErr *exec.ExitError
		if err != nil && !(errors.As(err, &exitErr) && exitErr.ExitCode() == 1) {
			return fmt.Errorf("pin %s: cannot inspect local Git configuration: %w", s.Name, err)
		}
		if strings.TrimSpace(config) != "" {
			return fmt.Errorf("pin %s: partial/promisor checkouts are not supported; supply a full local checkout", s.Name)
		}
		selected, err := unambiguousRef(checkout, ref)
		if err != nil {
			return fmt.Errorf("pin %s: %w", s.Name, err)
		}
		sha, err := pinGit(checkout, "rev-parse", "--verify", "--end-of-options", selected+"^{commit}")
		if err != nil {
			return fmt.Errorf("pin %s: %w", s.Name, err)
		}
		sha = strings.TrimSpace(sha)
		manifest, err := pinGit(checkout, "show", sha+":"+s.Manifest)
		if err != nil {
			return fmt.Errorf("pin %s: manifest %s cannot be read: %w", s.Name, s.Manifest, err)
		}
		if _, err := ParseManifest(manifest); err != nil {
			return fmt.Errorf("pin %s: invalid manifest %s: %w", s.Name, s.Manifest, err)
		}
		s.Ref = sha
	}
	data, err := yaml.Marshal(struct {
		Schema     int      `yaml:"schema"`
		Components []Source `yaml:"components"`
	}{Schema: 1, Components: sources})
	if err != nil {
		return err
	}
	return writeNewPin(out, data)
}

// A short ref must identify one branch or tag. Revision expressions and
// abbreviated object IDs are intentionally excluded from this small interface.
// Git returns no symbolic name for an ambiguous short ref, even on exit 0.
func unambiguousRef(checkout, ref string) (string, error) {
	if ref == "" || strings.TrimSpace(ref) != ref || strings.HasPrefix(ref, "-") {
		return "", fmt.Errorf("invalid ref %q: use HEAD, a full commit ID or an unambiguous branch/tag", ref)
	}
	if fullObjectID.MatchString(ref) || ref == "HEAD" {
		return ref, nil
	}
	if _, err := pinGit(checkout, "check-ref-format", "--allow-onelevel", ref); err != nil {
		return "", fmt.Errorf("invalid ref %q: use HEAD, a full commit ID or an unambiguous branch/tag", ref)
	}
	name, err := pinGit(checkout, "-c", "core.warnAmbiguousRefs=true", "rev-parse", "--symbolic-full-name", "--verify", "--end-of-options", ref)
	name = strings.TrimSpace(name)
	if err != nil || !strings.HasPrefix(name, "refs/") {
		return "", fmt.Errorf("ref %q is missing or ambiguous; use its full refs/heads/ or refs/tags/ name, or a full commit ID", ref)
	}
	// Resolve the qualified name, not the short spelling again: another ref
	// appearing between these reads cannot change which branch/tag was selected.
	return name, nil
}

// Require the supplied directory itself to be a worktree root. Git otherwise
// searches parent directories, which can silently bind an absent component to
// another repository. Resolve symlinks on both sides to support checkout aliases
// and Git linked worktrees without relying on a .git directory layout.
func pinCheckoutRoot(dir string) error {
	root, err := pinGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	want, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	want, err = filepath.EvalSymlinks(want)
	if err != nil {
		return err
	}
	got, err := filepath.EvalSymlinks(strings.TrimSpace(root))
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("supplied checkout is not its repository worktree root: %s", dir)
	}
	return nil
}

func pinGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = pinGitEnv()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("local git %s: %s: %w", strings.Join(args, " "), strings.TrimSpace(errb.String()), err)
	}
	return out.String(), nil
}

// Inherited Git settings must not select another repository, object store or
// configuration. Preserve ordinary process settings, then forbid every transport
// as well as lazy fetches and prompts. The protocol restriction also applies on
// Git versions that do not recognise GIT_NO_LAZY_FETCH.
func pinGitEnv() []string {
	env := make([]string, 0, len(os.Environ())+3)
	for _, setting := range os.Environ() {
		if !strings.HasPrefix(setting, "GIT_") {
			env = append(env, setting)
		}
	}
	return append(env, "GIT_ALLOW_PROTOCOL=", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
}

// Publish only complete bytes, and never replace a file that another invocation
// has created. The temporary file and output share a filesystem. Link is atomic
// and fails if the destination exists, including a symbolic link.
func writeNewPin(out string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(out), ".kitregister-pin-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Link(f.Name(), out); err != nil {
		return fmt.Errorf("cannot create new pin output %s: %w", out, err)
	}
	return nil
}
