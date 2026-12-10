// prepare-register-sources fetches public Git objects for Circuit's CI check.
// It runs no code from those repositories. kitregister pin and check remain
// separate steps and keep their existing offline and validation behaviour.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/register"
)

var commitID = regexp.MustCompile(`^[a-f0-9]{40}$`)

type fetcher func(context.Context, string, string) error

func main() {
	dir := flag.String("dir", ".", "Circuit checkout")
	out := flag.String("out", "", "new temporary directory for external checkouts")
	flag.Parse()
	if *out == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: prepare-register-sources -dir CIRCUIT -out NEW_DIRECTORY")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := prepare(ctx, *dir, *out, fetchPublic); err != nil {
		fmt.Fprintln(os.Stderr, "register sources:", err)
		os.Exit(1)
	}
}

func prepare(ctx context.Context, dir, out string, fetch fetcher) error {
	sources := filepath.Join(dir, "features", "sources.yaml")
	components, err := register.LoadSources(sources, dir, "")
	if err != nil {
		return err
	}
	if err := checkManager(dir, sources, components); err != nil {
		return err
	}
	if err := os.Mkdir(out, 0o700); err != nil {
		return err
	}
	for _, c := range components {
		if c.Source.Self {
			continue
		}
		url := "https://github.com/" + c.Source.GitHub + ".git"
		if err := fetch(ctx, url, filepath.Join(out, c.Source.Repo)); err != nil {
			return fmt.Errorf("%s: %w", c.Source.Name, err)
		}
	}
	return nil
}

// Check the actual manager against every external row before any fetch. A
// catalogue reformat or new component must not silently escape Renovate.
func checkManager(dir, sources string, cs []*register.Component) error {
	b, err := os.ReadFile(filepath.Join(dir, "renovate.json"))
	if err != nil {
		return err
	}
	var config struct {
		Managers []struct {
			Files      []string `json:"managerFilePatterns"`
			Matches    []string `json:"matchStrings"`
			Datasource string   `json:"datasourceTemplate"`
			Value      string   `json:"currentValueTemplate"`
			Package    string   `json:"packageNameTemplate"`
		} `json:"customManagers"`
	}
	if err := json.Unmarshal(b, &config); err != nil {
		return err
	}
	text, err := os.ReadFile(sources)
	if err != nil {
		return err
	}
	found := map[string]string{}
	for _, m := range config.Managers {
		if len(m.Files) != 1 || m.Files[0] != `/^features/sources\.yaml$/` {
			continue
		}
		if m.Datasource != "git-refs" || m.Value != "" || m.Package != "https://github.com/{{{depName}}}" {
			return fmt.Errorf("register manager must use a digest-only GitHub dependency to follow remote HEAD")
		}
		for _, pattern := range m.Matches {
			re, err := regexp.Compile(pattern)
			if err != nil {
				return err
			}
			name, digest := re.SubexpIndex("depName"), re.SubexpIndex("currentDigest")
			if name < 0 || digest < 0 {
				return fmt.Errorf("register manager needs depName and currentDigest captures")
			}
			for _, match := range re.FindAllStringSubmatch(string(text), -1) {
				if _, exists := found[match[name]]; exists {
					return fmt.Errorf("duplicate register match for %s", match[name])
				}
				found[match[name]] = match[digest]
			}
		}
	}
	for _, c := range cs {
		s := c.Source
		if s.Self {
			if _, ok := found[s.GitHub]; ok {
				return fmt.Errorf("renovate must not update the self source")
			}
			continue
		}
		if s.GitHub == "" || !commitID.MatchString(s.Ref) {
			return fmt.Errorf("%s needs a GitHub repository and a full commit SHA", s.Name)
		}
		if found[s.GitHub] != s.Ref {
			return fmt.Errorf("%s's full ref is not matched by the register Renovate manager", s.Name)
		}
		delete(found, s.GitHub)
	}
	if len(found) != 0 {
		return fmt.Errorf("register Renovate manager matched a row outside the external sources")
	}
	return nil
}

func fetchPublic(ctx context.Context, url, dir string) error {
	// Read only public HTTPS objects into a fresh local directory. Do not
	// inherit credential helpers, URL rewrites or repository-selection flags.
	cmd := exec.CommandContext(ctx, "git", "-c", "credential.helper=", "clone", "--no-checkout", "--", url, dir)
	for _, setting := range os.Environ() {
		if !strings.HasPrefix(setting, "GIT_") {
			cmd.Env = append(cmd.Env, setting)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_ALLOW_PROTOCOL=https", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
