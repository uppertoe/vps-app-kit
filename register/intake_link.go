package register

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var proposalLink = regexp.MustCompile(`(?im)\]\(([^()\s]+)\)|^Proposal:[ \t]*(\S+)[ \t]*\r?$`)
var proposalPath = regexp.MustCompile(`^design-docs/proposals/(?:[a-zA-Z0-9_.-]+/)*[a-zA-Z0-9_.-]+\.md$`)
var pinnedProposal = regexp.MustCompile(`^https://github\.com/([a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+)/blob/([0-9a-f]{40})/(.+)$`)

// CheckIntakeLink adds a condition only for a declared feature impact. Local
// links name committed content. External records must name a catalogue repo
// and an immutable commit. Optional HTTP reads can only retrieve public data.
func CheckIntakeLink(dir, base, body, sourcesFile, checkouts string, allowPublicRead bool) error {
	if !impactRE.MatchString(body) {
		return nil
	}
	var lastErr error
	for _, m := range proposalLink.FindAllStringSubmatch(body, -1) {
		link := m[1]
		if link == "" {
			link = m[2]
		}
		path := strings.TrimPrefix(link, "./")
		var data string
		var err error
		if proposalPath.MatchString(path) && repositoryPath(path) {
			data, err = pinGit(dir, "show", "HEAD:"+path)
		} else if ref := pinnedProposal.FindStringSubmatch(link); ref != nil && proposalPath.MatchString(ref[3]) && repositoryPath(ref[3]) {
			data, err = externalProposal(dir, base, sourcesFile, checkouts, ref[1], ref[2], ref[3], allowPublicRead)
		} else {
			continue
		}
		if err == nil {
			err = ValidateIntake(data)
		}
		if err == nil {
			return nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return fmt.Errorf("linked proposal: %w", lastErr)
	}
	return errors.New("a declared feature impact requires a link to a committed proposal with the original request and its intake search")
}

func externalProposal(dir, base, catalogue, checkouts, ownerRepo, commit, path string, allowPublicRead bool) (string, error) {
	// The base branch's catalogue defines which repositories CI trusts. A PR
	// cannot extend that set through its own catalogue or its Markdown.
	if catalogue == "" || !repositoryPath(catalogue) {
		return "", errors.New("external proposal needs a repository-relative source catalogue")
	}
	text, err := pinGit(dir, "show", base+":"+catalogue)
	if err != nil {
		return "", errors.New("base source catalogue is unavailable")
	}
	sources, err := parseSources([]byte(text))
	if err != nil {
		return "", err
	}
	for _, s := range sources {
		if !strings.EqualFold(s.GitHub, ownerRepo) {
			continue
		}
		if s.Self {
			return pinGit(dir, "show", commit+":"+path)
		}
		if checkouts != "" {
			return pinGit(filepath.Join(checkouts, s.Repo), "show", commit+":"+path)
		}
		if !allowPublicRead {
			return "", errors.New("provide the local component checkout for the external proposal")
		}
		client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Get("https://raw.githubusercontent.com/" + s.GitHub + "/" + commit + "/" + path)
		if err != nil {
			return "", errors.New("public proposal could not be read")
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("public proposal returned HTTP %d", resp.StatusCode)
		}
		const maxRecord = 2 << 20
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxRecord+1))
		if err != nil || len(b) > maxRecord {
			return "", errors.New("public proposal unreadable or too large")
		}
		return string(b), nil
	}
	return "", errors.New("proposal repository is not in the base source catalogue")
}
