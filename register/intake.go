package register

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// MaxRequestBytes bounds a single conversation request.
const MaxRequestBytes = 128 << 10

const intakeSchema = "kitregister.intake/1"
const requestHeading = "\n## Original request\n\n"
const evidenceHeading = "\n\n## Intake search\n\n```json\n"

type intakeSource struct {
	Name   string `json:"name"`
	Repo   string `json:"repository"`
	Commit string `json:"commit,omitempty"`
}

type intakeHit struct {
	Kind           string `json:"kind"`
	ID             string `json:"id"`
	Title          string `json:"title"`
	Source         string `json:"source"`
	Decision       string `json:"decision,omitempty"`
	Implementation string `json:"implementation,omitempty"`
	FirstRelease   string `json:"first_release"`
	LatestChange   string `json:"latest_change"`
	Deployed       string `json:"deployed,omitempty"`
}

type intakeEvidence struct {
	Schema        string         `json:"schema"`
	RequestSHA256 string         `json:"request_sha256"`
	Sources       []intakeSource `json:"sources"`
	Limit         int            `json:"limit"`
	Controls      bool           `json:"include_controls"`
	Snapshot      string         `json:"snapshot_date,omitempty"`
	Hits          []intakeHit    `json:"hits"`
	Problems      []string       `json:"problems"`
}

// IntakeResult points at the sole proposal draft and the search it records.
type IntakeResult struct {
	Path     string
	Hits     []Hit
	Problems []string
}

// DraftIntake preserves the request and writes the existing retrieval result.
// It creates a new file and never assigns a disposition or acceptance.
func DraftIntake(dir, out string, request []byte, cs []*Component, snap *Snapshot, deployed map[string]string, n int, controls bool, problems []string) (IntakeResult, error) {
	var result IntakeResult
	if len(request) > MaxRequestBytes || !utf8.Valid(request) || bytes.ContainsRune(request, 0) || len(bytes.TrimSpace(request)) == 0 {
		return result, errors.New("expected nonempty UTF-8 request text of at most 128 KiB")
	}
	if n < 1 {
		return result, errors.New("result limit must be positive")
	}
	if snap == nil {
		snap = &Snapshot{}
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(request))
	ev := intakeEvidence{Schema: intakeSchema, RequestSHA256: hash, Limit: n, Controls: controls, Snapshot: snap.Fetched, Hits: []intakeHit{}, Problems: append([]string{}, problems...)}
	for _, c := range cs {
		s := intakeSource{Name: c.Source.Name, Repo: c.Source.Repo}
		if c.Repo != nil {
			s.Commit = c.Repo.SHA
		}
		if c.Manifest == nil || c.Repo == nil {
			ev.Problems = append(ev.Problems, fmt.Sprintf("Source %s was not read: %s", c.Source.Name, c.Why))
		}
		ev.Sources = append(ev.Sources, s)
	}
	if len(cs) == 0 && len(ev.Problems) == 0 {
		ev.Problems = append(ev.Problems, "No sources were available.")
	}
	docs, unread := searchDocuments(cs)
	ev.Problems = append(ev.Problems, unread...)
	result.Hits = findDocuments(cs, snap, deployed, string(request), n, controls, docs)
	for _, h := range result.Hits {
		d := h.Doc
		hit := intakeHit{Kind: d.Kind, ID: d.ID, Title: d.Title, Source: d.Source, Decision: d.PageStatus, FirstRelease: "unknown", LatestChange: "unknown"}
		if s := d.Status; s != nil {
			hit.Decision, hit.Implementation, hit.FirstRelease, hit.LatestChange, hit.Deployed = s.Decision, s.Implementation, s.FirstRelease, s.LatestChange, s.Deployed
		}
		ev.Hits = append(ev.Hits, hit)
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(request)), "\n")
	title := []rune(displayLine(first))
	if len(title) > 100 {
		title = title[:100]
	}
	quoted, _ := json.Marshal(string(title))
	evidence, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		return result, err
	}
	// A request can contain Markdown, including complete fenced blocks. Pick
	// a fence longer than any leading run of tildes in a possible closing line.
	fenceWidth := 3
	for line := range strings.SplitSeq(string(request), "\n") {
		line = strings.TrimLeft(line, " \t")
		count := len(line) - len(strings.TrimLeft(line, "~"))
		if count >= fenceWidth {
			fenceWidth = count + 1
		}
	}
	fence := strings.Repeat("~", fenceWidth)
	var b bytes.Buffer
	fmt.Fprintf(&b, "---\ntitle: %s\nstatus: draft\n---\n%s%stext\n", quoted, requestHeading, fence)
	b.Write(request)
	fmt.Fprintf(&b, "\n%s%s%s\n```\n\nSearch SHA-256: `%x`\n", fence, evidenceHeading, evidence, sha256.Sum256(evidence))
	b.WriteString("\nResults cover the listed local revisions and available observations. Unsearched drafts and unpublished work are unknown. An empty result does not establish absence.\n")
	if out == "" {
		proposals := filepath.Join(dir, "design-docs", "proposals")
		if err := os.MkdirAll(proposals, 0o700); err != nil {
			return result, err
		}
		out = filepath.Join(proposals, "request-"+hash[:16]+".md")
	}
	if err := writeNewFile(out, b.Bytes()); err != nil {
		return result, err
	}
	result.Path, result.Problems = out, ev.Problems
	return result, nil
}

// ValidateIntake checks the committed quote against its recorded digest and
// requires a completed, structured search. An honestly empty hit list is valid.
func ValidateIntake(record string) error {
	_, rest, ok := strings.Cut(record, requestHeading)
	if !ok {
		return errors.New("missing original request")
	}
	opener, body, ok := strings.Cut(rest, "\n")
	fence, ok2 := strings.CutSuffix(opener, "text")
	if !ok || !ok2 || len(fence) < 3 || strings.Trim(fence, "~") != "" {
		return errors.New("invalid original request fence")
	}
	request, rest, ok := strings.Cut(body, "\n"+fence+evidenceHeading)
	if !ok || len(request) > MaxRequestBytes || strings.TrimSpace(request) == "" || !utf8.ValidString(request) || strings.ContainsRune(request, 0) {
		return errors.New("missing original request or intake search")
	}
	payload, tail, ok := strings.Cut(rest, "\n```\n")
	var e intakeEvidence
	if !ok || json.Unmarshal([]byte(payload), &e) != nil || e.Schema != intakeSchema {
		return errors.New("invalid intake evidence")
	}
	if !strings.HasPrefix(tail, fmt.Sprintf("\nSearch SHA-256: `%x`\n", sha256.Sum256([]byte(payload)))) {
		return errors.New("search evidence does not match its SHA-256")
	}
	if fmt.Sprintf("%x", sha256.Sum256([]byte(request))) != e.RequestSHA256 {
		return errors.New("original request does not match its SHA-256")
	}
	if len(e.Sources) == 0 || e.Problems == nil || len(e.Problems) > 0 || e.Limit < 1 || e.Hits == nil || len(e.Hits) > e.Limit {
		return errors.New("intake search is missing or incomplete")
	}
	for _, s := range e.Sources {
		if s.Name == "" || s.Repo == "" || !fullObjectID.MatchString(s.Commit) {
			return errors.New("missing source revision")
		}
	}
	for _, h := range e.Hits {
		if h.Kind == "" || h.ID == "" || h.Title == "" || h.Source == "" || h.FirstRelease == "" || h.LatestChange == "" {
			return errors.New("incomplete search hit")
		}
	}
	return nil
}
