// Command kitregister derives a feature register for a repository, so that
// an agent or a person can ask what already exists before proposing it.
//
// An app made from vps-app-template, one of Backbar's own components and a
// group of components all use it the same way. Each repository keeps a small
// capabilities.yaml that names its capabilities and the code, tests and
// decisions that belong to each; kitregister reads the repository at a
// commit and derives the status of every capability. It writes no status,
// no manifest and no decision record. Intake writes a new proposal draft.
//
//	kitregister generate [-out FILE]      write the register as Markdown
//	kitregister check [-base REF]         reconcile manifest and repository
//	kitregister find WORDS...             search capabilities, decisions and notes
//	kitregister intake [-request FILE] [-out FILE]  draft a proposal from the request
//	kitregister impact [-base REF]        judge a change (PR body on standard input)
//	kitregister pin -sources FILE -out NEW_FILE [-ref COMPONENT=REF]
//	                                     freeze explicitly selected local refs
//	kitregister refresh [-out FILE]       snapshot pull request and CI state with gh
//
// Common flags: -dir (the repository, default .), -sources FILE (several
// components, each pinned to a commit), -checkouts DIR (a folder holding one
// checkout for each repository), -snapshot FILE, -deployed COMPONENT=TAG.
//
// Exit status: 0 when nothing is wrong, 1 when check finds an error (or a
// warning with -strict), intake records an incomplete search or impact finds
// an invalid declaration or proposal link, 2 on a usage
// or setup error.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/uppertoe/vps-app-kit/register"
)

type multi map[string]string

func (m multi) String() string { return "" }
func (m multi) Set(v string) error {
	k, t, ok := strings.Cut(v, "=")
	if !ok {
		return fmt.Errorf("want COMPONENT=TAG")
	}
	m[k] = t
	return nil
}

type pinRefs map[string]string

func (p pinRefs) String() string { return "" }
func (p pinRefs) Set(v string) error {
	name, ref, ok := strings.Cut(v, "=")
	if !ok || strings.TrimSpace(name) == "" || strings.TrimSpace(ref) == "" {
		return fmt.Errorf("want COMPONENT=REF")
	}
	if _, exists := p[name]; exists {
		return fmt.Errorf("component %q has more than one -ref", name)
	}
	p[name] = ref
	return nil
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: kitregister generate|check|find|intake|impact|refresh|pin [flags] [words]")
		return 2
	}
	cmd := args[0]
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", ".", "the repository")
	sources := fs.String("sources", "", "a sources file naming several pinned components")
	checkouts := fs.String("checkouts", "", "a folder holding one checkout for each repository")
	snapFile := fs.String("snapshot", "", "a snapshot written by refresh")
	base := fs.String("base", "", "the base ref (check, impact)")
	out := fs.String("out", "", "a file to write")
	strict := fs.Bool("strict", false, "treat a warning as an error")
	asJSON := fs.Bool("json", false, "print find results as JSON")
	controls := fs.Bool("controls", false, "include supporting controls in find results")
	n := fs.Int("n", 6, "how many results find prints")
	deployed := multi{}
	fs.Var(deployed, "deployed", "COMPONENT=TAG from a server's version manifest")
	var requestFile string
	var publicProposal bool
	if cmd == "impact" {
		fs.BoolVar(&publicProposal, "public-proposal", false, "allow a read-only HTTPS lookup of an immutable proposal in a base-catalogued public repository")
	}
	if cmd == "intake" {
		fs.StringVar(&requestFile, "request", "", "read the request from a UTF-8 text file instead of stdin")
	}
	refs := pinRefs{}
	if cmd == "pin" {
		fs.Var(refs, "ref", "COMPONENT=REF to resolve from a local checkout")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if cmd == "pin" {
		if fs.NArg() != 0 {
			fmt.Fprintln(stderr, "kitregister: pin takes flags only")
			return 2
		}
		if err := register.Pin(*sources, *dir, *checkouts, *out, refs); err != nil {
			fmt.Fprintln(stderr, "kitregister:", err)
			return 2
		}
		fmt.Fprintln(stdout, "Pinned local source commits in", *out)
		return 0
	}
	if cmd == "intake" {
		if fs.NArg() != 0 || *n < 1 {
			fmt.Fprintln(stderr, "kitregister: intake takes flags only and -n must be positive")
			return 2
		}
		return intake(*dir, *sources, *checkouts, *snapFile, deployed, requestFile, *out, *n, *controls, stdin, stdout, stderr)
	}
	if cmd == "impact" {
		body, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintln(stderr, "kitregister: cannot read PR body:", err)
			return 2
		}
		b := *base
		if b == "" {
			b = "origin/main"
		}
		msgs, failed := register.Impact(*dir, b, string(body))
		if err := register.CheckIntakeLink(*dir, b, string(body), *sources, *checkouts, publicProposal); err != nil {
			msgs = append(msgs, "error: "+err.Error())
			failed = true
		}
		if len(msgs) == 0 {
			msgs = []string{"info: no capability is touched"}
		}
		fmt.Fprintln(stdout, strings.Join(msgs, "\n"))
		if failed {
			return 1
		}
		return 0
	}
	cs, err := register.LoadSources(*sources, *dir, *checkouts)
	if err != nil {
		fmt.Fprintln(stderr, "kitregister:", err)
		return 2
	}
	snap, err := register.LoadSnapshot(*snapFile)
	if err != nil {
		fmt.Fprintln(stderr, "kitregister:", err)
		return 2
	}
	switch cmd {
	case "refresh":
		o := *out
		if o == "" {
			o = "feature-register-snapshot.json"
		}
		unavailable, err := register.Refresh(cs, o)
		for _, observation := range unavailable {
			fmt.Fprintln(stderr, "kitregister: unable to refresh", observation)
		}
		if err != nil {
			fmt.Fprintln(stderr, "kitregister:", err)
			return 2
		}
	case "generate":
		text := register.Render(cs, snap, deployed)
		if *out == "" {
			fmt.Fprint(stdout, text)
		} else if err := os.WriteFile(*out, []byte(text), 0o644); err != nil {
			fmt.Fprintln(stderr, "kitregister:", err)
			return 2
		}
	case "find":
		if *n < 1 {
			fmt.Fprintln(stderr, "kitregister: -n must be positive")
			return 2
		}
		hits := register.Find(cs, snap, deployed, strings.Join(fs.Args(), " "), *n, *controls)
		var unread []string
		for _, c := range cs {
			if c.Manifest == nil {
				unread = append(unread, c.Source.Name)
			}
		}
		if *asJSON {
			if len(unread) > 0 {
				fmt.Fprintln(stderr, "kitregister: sources not read:", strings.Join(unread, ", "))
			}
			rows := make([]map[string]any, 0, len(hits))
			for _, h := range hits {
				row := map[string]any{"score": h.Score, "kind": h.Doc.Kind, "id": h.Doc.ID, "title": h.Doc.Title, "text": h.Doc.Text, "source": h.Doc.Source}
				if h.Doc.Status != nil {
					row["status"] = h.Doc.Status
				} else {
					row["status"] = map[string]string{"status": h.Doc.PageStatus, "date": h.Doc.PageDate}
				}
				rows = append(rows, row)
			}
			b, _ := json.MarshalIndent(rows, "", " ")
			fmt.Fprintln(stdout, string(b))
			break
		}
		for i, h := range hits {
			fmt.Fprint(stdout, register.FormatHit(i+1, h.Doc))
		}
		msg := "\nA search that finds nothing is not proof that nothing exists: read the code as well."
		if len(unread) > 0 {
			msg += " Not read: " + strings.Join(unread, ", ") + "."
		}
		fmt.Fprintln(stdout, msg)
	case "check":
		errs, warns := 0, 0
		for _, c := range cs {
			baseRef := ""
			if c.Source.Self {
				baseRef = *base
			}
			baseIDs, err := register.BaseIDs(c, baseRef)
			if err != nil {
				fmt.Fprintln(stderr, "kitregister:", err)
				return 2
			}
			for _, f := range register.Check(c, cs, snap, baseIDs) {
				fmt.Fprintln(stdout, f)
				if f.Severity == "error" {
					errs++
				} else {
					warns++
				}
			}
		}
		fmt.Fprintf(stderr, "%d errors, %d warnings\n", errs, warns)
		if errs > 0 || (*strict && warns > 0) {
			return 1
		}
	default:
		fmt.Fprintln(stderr, "kitregister: unknown command", cmd)
		return 2
	}
	return 0
}
