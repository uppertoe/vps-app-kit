// Command kitmutate proves that an app's access matrix would catch a
// missing ownership check.
//
// It runs the app's tests in the ownership_mutate build, first with every
// check in place, which must pass, and then once for each table declared
// under records in app.yaml, with package ownership's checks on that table
// switched off (KIT_OWNERSHIP_DISABLE). Each of those runs must fail with at
// least one "access matrix:" failure from package testkit. A run that passes
// means the matrix would not notice if the app forgot its checks on that
// table, and kitmutate fails.
//
// A table that is public for both reading and changing, and is not a child
// table, has no check to
// switch off, and is skipped.
//
// kitmutate also runs the tests once with
// the signature check on the gateway's signed identity assertion switched
// off (KIT_ASSERTION_DISABLE=signature), so that the verifier accepts a token
// anyone signed. A matrix run with testkit.SignedIdentity sends every
// admitted request again with a forged signature, so it must fail. A matrix
// that runs on the identity headers alone never reaches the check, and the
// run is reported as unused.
//
// With -ops, kitmutate also switches off each operation on each table in
// turn, so that a matrix which catches a whole table switched off, but not
// a missing check on one page, is caught as well:
//
//	read    showing one record (ownership.Check with Read)
//	edit    changing or deleting one record (ownership.Check with Edit)
//	create  adding a record (ownership.Create)
//	list    a list, a count or an export (ownership.Visible)
//	role    the role in a role: or managed: mode, which every signed-in
//	        person then counts as holding
//	parent  a child table's link to its parent (child_of in app.yaml), so
//	        that a child record is reached under its own rule alone,
//	        whoever may reach the record it belongs to
//	team  the team condition, on a table of an app that declares
//	        teams, so that every person reaches every team's records;
//	        for an app whose teams keep their records in files, the
//	        file the lookup opens, which becomes the first team's whatever
//	        team asks
//
// A child table that leaves a mode to its parent has no check of its own
// for that mode, so only its parent link is switched off for it. A table of
// an app that declares teams always has a check to switch off, the team
// condition, even when it is public for reading and changing.
//
// Each run ends in one of five ways:
//
//	caught   the matrix failed, as it should
//	guarded  the checks were reached, but switching them off let nobody
//	         reach a record they would have refused, because the route's
//	         guard had already refused everyone they would refuse; there was
//	         nothing for the matrix to catch, and the run passes
//	guarded by parent
//	         a child table's list, read through ownership.VisibleUnder with
//	         the Grant from Check on its parent record, would have widened
//	         over the whole table but not under that parent record, so the
//	         parent's check is what confines it; the run passes only when
//	         switching off that check of the parent's is caught (or is
//	         itself guarded by its own parent's), and is MISSED otherwise
//	unused   with -ops, no test reached that operation's check, which is
//	         right when the app has no page that does it; the run passes
//	MISSED   the matrix passed although switching the checks off let
//	         someone reach a record they would have refused, or the tests
//	         never reached the table's checks at all; the run fails
//
//	go run github.com/uppertoe/vps-app-kit/cmd/kitmutate@<version> [-ops] [-pkg ./...] [-run REGEXP] [dir]
//
// The reusable workflow app-mutation.yml runs it weekly and on each release,
// rather than on every push, because it runs the tests once per table.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// Tag is the build tag under which package ownership can switch its checks
// off.
const Tag = "ownership_mutate"

// marker begins every failure package testkit reports against the matrix.
const marker = "access matrix: "

// Ops are the operations -ops switches off one at a time, in order.
var Ops = []string{"read", "list", "edit", "create", "role", "parent", "team", "assignee", "assignee-role", "edit-own"}

type options struct {
	dir, manifest, pkg, run string
	ops                     bool
}

// mutation is one run: every check on a table, or one operation on it, or
// the signature check on the signed identity assertion.
type mutation struct {
	table, op string
	signature bool
}

// signatureMutation switches off the assertion's signature check.
var signatureMutation = mutation{table: "signed identity", op: "signature", signature: true}

// env is the run's settings for the test binary.
func (m mutation) env() []string {
	switch {
	case m.signature:
		return []string{"KIT_OWNERSHIP_DISABLE=", "KIT_ASSERTION_DISABLE=signature"}
	case m.op == "":
		return []string{"KIT_OWNERSHIP_DISABLE=" + m.table, "KIT_ASSERTION_DISABLE="}
	}
	return []string{"KIT_OWNERSHIP_DISABLE=" + m.table + ":" + m.op, "KIT_ASSERTION_DISABLE="}
}

func (m mutation) String() string {
	if m.op == "" {
		return m.table
	}
	return m.table + " " + m.op
}

// it is the pronoun for what, and its verb's ending.
func (m mutation) it() (string, string) {
	if m.op == "" {
		return "them", "they"
	}
	return "it", "it"
}

// what names the checks a mutation switches off, for a message.
func (m mutation) what() string {
	if m.signature {
		return "the signature check on the signed identity assertion"
	}
	if m.op == "" {
		return "the checks on " + m.table
	}
	return "the " + m.op + " check on " + m.table
}

type outcome int

const (
	caught outcome = iota
	guarded
	unused
	missed
	guardedByParent
)

func (o outcome) String() string {
	return [...]string{"caught", "guarded", "unused", "MISSED", "guarded by parent"}[o]
}

type result struct {
	mutation
	outcome  outcome
	failures []string
	// widened lists who reached a record the switched-off check would
	// have refused.
	widened []string
	// under lists the parents, as "table:action", whose check confined a
	// list that switching this check off would otherwise have widened; the
	// outcome waits on those parents' runs (resolve).
	under   []string
	message string
}

func main() {
	var o options
	flag.StringVar(&o.pkg, "pkg", "./...", "the packages whose tests hold the access matrix")
	flag.StringVar(&o.run, "run", "", "run only the tests matching this regular expression, as go test -run does")
	flag.StringVar(&o.manifest, "manifest", "app.yaml", "the manifest, relative to the app's directory")
	flag.BoolVar(&o.ops, "ops", false, "also switch off each operation on each table in turn: "+strings.Join(Ops, ", "))
	flag.Parse()
	o.dir = "."
	if flag.NArg() > 0 {
		o.dir = flag.Arg(0)
	}
	results, err := mutate(o, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kitmutate:", err)
		os.Exit(1)
	}
	for _, r := range results {
		if r.outcome == missed {
			os.Exit(1)
		}
	}
}

// tables lists the declared tables that have a check to switch off.
func tables(m *manifest.Manifest) []string {
	var out []string
	for _, r := range m.Records {
		if r.IsChild() || r.Read != manifest.ModePublic || r.Change != manifest.ModePublic || r.Team != "" || (m.TeamFiles() && !r.AppScope()) {
			out = append(out, r.Table)
		}
	}
	return out
}

// mutations lists the runs: each table with a check, and with ops each
// operation that has a check to switch off on that table.
func mutations(m *manifest.Manifest, ops bool) []mutation {
	var out []mutation
	for _, table := range tables(m) {
		out = append(out, mutation{table: table})
		if !ops {
			continue
		}
		r, _ := m.RecordFor(table)
		// A mode a child table leaves to its parent has no check of its
		// own, and reads here as public.
		kind := func(mode string) string {
			if r.Inherited(mode) {
				return manifest.ModePublic
			}
			k, _, _ := manifest.ParseMode(mode)
			return k
		}
		rk, ck, nk := kind(r.Read), kind(r.Change), kind(r.CreateMode())
		roles := func(k string) bool {
			return k == manifest.ModeRole || k == manifest.ModeManaged || k == manifest.ModeOnBehalf
		}
		for _, op := range Ops {
			has := false
			switch op {
			case "read", "list":
				has = rk != manifest.ModePublic
			case "edit":
				has = ck != manifest.ModePublic
			case "create":
				has = nk != manifest.ModePublic
			case "role":
				has = roles(rk) || roles(ck) || roles(nk)
			case "assignee", "assignee-role", "edit-own":
				has = r.Assignee != nil
			case "parent":
				has = r.IsChild()
			case "team":
				// With teams in files there is no team column: the arm is the
				// file the lookup is handed.
				has = r.Team != "" || (m.TeamFiles() && !r.AppScope())
			}
			if has {
				out = append(out, mutation{table: table, op: op})
			}
		}
	}
	return out
}

func goTest(o options, env []string, report string) (string, error) {
	args := []string{"test", "-tags", Tag + ",kittest", "-count=1"}
	if o.run != "" {
		args = append(args, "-run", o.run)
	}
	args = append(args, o.pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = o.dir
	cmd.Env = append(append(os.Environ(), env...), "KIT_OWNERSHIP_REPORT="+report)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.String(), err
}

// reached is one line of package ownership's mutation report.
type reached struct {
	op, who string
	widened bool
	// parent is "table:action" when the check was reached through
	// ownership.VisibleUnder and the parent's key confined what switching
	// it off would have widened; "" otherwise.
	parent string
	// malformed is the fifth field of a line whose fifth field is not a
	// parent in its exact form; the run is then MISSED.
	malformed string
}

// parentField is the exact form of a report line's fifth field.
var parentField = regexp.MustCompile(`^parent:([a-z][a-z0-9_]*:(?:read|edit))$`)

func readReport(path string) ([]reached, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []reached
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 4 && len(f) != 5 {
			continue
		}
		rp := reached{op: f[1], who: f[2], widened: f[3] == "true"}
		// A fifth field names the parent only in its exact form. Any other
		// is kept, and makes the run MISSED: a report kitmutate cannot read
		// never excuses a check.
		if len(f) == 5 {
			if m := parentField.FindStringSubmatch(f[4]); m != nil {
				rp.parent = m[1]
			} else {
				rp.malformed = f[4]
			}
		}
		out = append(out, rp)
	}
	return out, nil
}

// classify decides a run's outcome from the test's error, its output and
// package ownership's report of the checks it reached.
func classify(m mutation, testErr error, out string, report []reached) result {
	r := result{mutation: m}
	for _, line := range strings.Split(out, "\n") {
		if i := strings.Index(line, marker); i >= 0 {
			r.failures = append(r.failures, strings.TrimSpace(line[i:]))
		}
	}
	seen, under := map[string]bool{}, map[string]bool{}
	malformed := ""
	for _, rp := range report {
		if rp.malformed != "" && malformed == "" {
			malformed = rp.malformed
		}
		if rp.widened && !seen[rp.who] {
			seen[rp.who] = true
			r.widened = append(r.widened, rp.who)
		}
		if rp.parent != "" && !under[rp.parent] {
			under[rp.parent] = true
			r.under = append(r.under, rp.parent)
		}
	}
	switch {
	case testErr != nil && len(r.failures) > 0:
		r.outcome = caught
		r.message = fmt.Sprintf("%d matrix failures with %s switched off, such as\n         %s", len(r.failures), m.what(), r.failures[0])
	case testErr != nil:
		r.outcome = missed
		r.message = outsideMatrix(m, out)
	case malformed != "":
		r.outcome = missed
		r.message = fmt.Sprintf("package ownership's report for %s has a line whose last field, %q, is not a parent in the form parent:<table>:<read|edit>, so kitmutate cannot tell what the check did; build the tests with the same kit version as kitmutate", m.what(), malformed)
	case len(report) == 0 && m.signature:
		r.outcome = unused
		r.message = "no test checked a signed identity assertion, so the matrix proves nothing about the signature check; build the app's router after testkit.SignedIdentity and pass the signer to testkit.Run"
	case len(report) == 0 && m.op != "":
		r.outcome = unused
		r.message = fmt.Sprintf("no test reached %s; that is right when the app has no page that does it, and otherwise the page needs its row in the access matrix", m.what())
	case len(report) == 0:
		r.outcome = missed
		r.message = fmt.Sprintf("no test reached %s, so the access matrix proves nothing about them; register an Action for every page that reads or changes %s", m.what(), m.table)
	case len(r.widened) == 0 && len(r.under) > 0:
		// Decided by resolve, once the parents' runs are known.
		r.outcome = guardedByParent
	case len(r.widened) == 0:
		obj, subj := m.it()
		r.outcome = guarded
		r.message = fmt.Sprintf("the tests reached %s, but switching %s off let nobody reach a record %s would have refused, because the route's guard already refuses everyone %s would. There is nothing for the matrix to catch, and the check stays as a second line behind the guard", m.what(), obj, subj, subj)
	default:
		_, subj := m.it()
		r.outcome = missed
		r.message = fmt.Sprintf("with %s switched off, %s reached records %s would have refused, and the access matrix still passed. Check the rows for the pages that reach %s: each cell for those identities should say no or own, and a page without a row needs one", m.what(), strings.Join(r.widened, ", "), subj, m.table)
	}
	return r
}

// parentRuns names the runs of a parent's checks that must be caught for a
// child's run to be guarded by that parent: the run of every check on the
// parent, the run of the check that made the Grant (read or edit), and,
// when the child's team condition was switched off, the parent's team
// run. A run that is not in the list is left out, so without -ops only the
// run of every check on the parent counts.
func parentRuns(m mutation, under string, listed map[string]bool) []string {
	table, action, _ := strings.Cut(under, ":")
	out := []string{table}
	for _, name := range []string{table + " " + action, table + " " + opTeamName} {
		if name == table+" "+opTeamName && m.op != "" && m.op != opTeamName {
			continue
		}
		if listed[name] {
			out = append(out, name)
		}
	}
	return out
}

// checkParent makes a run MISSED when a report line names a parent other
// than the one app.yaml declares for the table (child_of): only the
// table's own parent's check can confine its list, and ownership never
// notes another, so such a line is not to be trusted.
func checkParent(r *result, m *manifest.Manifest) {
	want := ""
	if rec, ok := m.RecordFor(r.table); ok {
		want = rec.ChildOf
	}
	for _, under := range r.under {
		table, _, _ := strings.Cut(under, ":")
		if want == "" || table != want {
			declared := "no parent for " + r.table
			if want != "" {
				declared = "its parent as " + want
			}
			r.outcome = missed
			r.message = fmt.Sprintf("the report says %s was confined by a %s record, but app.yaml declares %s", r.what(), table, declared)
			return
		}
	}
}

// opTeamName is the team operation's name, as Ops spells it.
const opTeamName = "team"

// resolve decides a run that waits on its parents' runs: guarded by parent
// when every parent run it needs was caught, or was itself guarded by its
// own parent, and MISSED otherwise. It reports false when a run it needs
// has not been decided yet.
func resolve(r *result, done map[string]result, listed map[string]bool) bool {
	var short []string
	for _, under := range r.under {
		for _, name := range parentRuns(r.mutation, under, listed) {
			pr, ok := done[name]
			if !ok {
				if listed[name] {
					return false
				}
				short = append(short, name+" (never run)")
				continue
			}
			if pr.outcome != caught && pr.outcome != guardedByParent {
				short = append(short, name+" ("+pr.outcome.String()+")")
			}
		}
	}
	parents := make([]string, len(r.under))
	for i, u := range r.under {
		parents[i], _, _ = strings.Cut(u, ":")
	}
	if len(short) > 0 {
		r.outcome = missed
		r.message = fmt.Sprintf("the tests reached %s only through ownership.VisibleUnder, under a %s record whose check confines the list, but switching that check off was not caught: %s. Fix the parent's rows in the access matrix first, and this run follows", r.what(), strings.Join(parents, ", "), strings.Join(short, ", "))
		return true
	}
	r.outcome = guardedByParent
	obj, _ := r.it()
	r.message = fmt.Sprintf("switching %s off would have widened the %s list over the whole table, but the list is read through ownership.VisibleUnder under one %s record, whose own check the matrix catches, so nobody reached a record they would have been refused", obj, r.table, strings.Join(parents, ", "))
	return true
}

// docsOutside is the kit's explanation of tests outside the matrix in the
// mutation run.
const docsOutside = "https://github.com/uppertoe/vps-app-kit#tests-outside-the-matrix-in-the-mutation-run"

var failRe = regexp.MustCompile(`(?m)^\s*--- FAIL: (\S+)`)

// outsideMatrix explains a run whose tests failed without a matrix failure.
// The usual cause is a test of the app's own that checks package
// ownership's answers itself, such as a store test that expects a refusal:
// with the check switched off it fails, as it should, but that proves
// nothing about the matrix.
func outsideMatrix(m mutation, out string) string {
	var names []string
	seen := map[string]bool{}
	for _, mm := range failRe.FindAllStringSubmatch(out, -1) {
		// A subtest's parent fails with it; name the parent once.
		name, _, _ := strings.Cut(mm[1], "/")
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
	}
	which := "some tests"
	if len(names) > 0 {
		which = strings.Join(names, ", ")
	}
	return fmt.Sprintf("with %s switched off, %s failed, but not on the access matrix, so the run proves nothing about the matrix. "+
		"The likely cause is a test outside the matrix that checks package ownership's answers itself, such as a store test that expects a refusal or ErrNoGrant: "+
		"with the check switched off it fails, as it should. Only the access matrix may exercise the ownership checks in the %s build. "+
		"Call testkit.SkipInMutationRun(t) at the start of each such test, or give its file the build constraint //go:build !%s, then run kitmutate again. See %s",
		m.what(), which, Tag, Tag, docsOutside)
}

func mutate(o options, w io.Writer) ([]result, error) {
	m, err := manifest.Load(filepath.Join(o.dir, o.manifest))
	if err != nil {
		return nil, err
	}
	list := append(mutations(m, o.ops), signatureMutation)
	if len(list) == 1 {
		fmt.Fprintln(w, "kitmutate: app.yaml declares no records with a check to switch off, so only the signature check is switched off")
	}
	tmp, err := os.MkdirTemp("", "kitmutate-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	out, err := goTest(o, mutation{}.env(), filepath.Join(tmp, "baseline"))
	if err != nil {
		return nil, fmt.Errorf("the tests fail in the %s build with every check in place, so a failure under mutation would prove nothing:\n%s", Tag, out)
	}
	if !strings.Contains(out, "ok") {
		return nil, errors.New("the tests ran nothing:\n" + out)
	}
	fmt.Fprintf(w, "kitmutate: the tests pass with every check in place\n")
	listed := map[string]bool{}
	for _, mu := range list {
		listed[mu.String()] = true
	}
	var results []result
	done := map[string]result{}
	var waiting []int
	report := func(r result, out string, testErr error) {
		fmt.Fprintf(w, "%-8s %s: %s\n", r.outcome, r.mutation, r.message)
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			switch r.outcome {
			case missed:
				fmt.Fprintf(w, "::error file=design-docs/access-matrix.md,title=kitmutate %s::%s\n", r.mutation, annotation(r.message))
			case guarded, guardedByParent:
				fmt.Fprintf(w, "::notice title=kitmutate %s::%s\n", r.mutation, annotation(r.message))
			}
		}
		if r.outcome == missed && testErr != nil {
			fmt.Fprintf(w, "%s\n", indent(out))
		}
	}
	// settle decides every waiting run whose parents' runs are known, until
	// none changes.
	settle := func() {
		for changed := true; changed; {
			changed = false
			var still []int
			for _, i := range waiting {
				if resolve(&results[i], done, listed) {
					done[results[i].mutation.String()] = results[i]
					report(results[i], "", nil)
					changed = true
				} else {
					still = append(still, i)
				}
			}
			waiting = still
		}
	}
	for i, mu := range list {
		path := filepath.Join(tmp, fmt.Sprintf("report-%d", i))
		out, testErr := goTest(o, mu.env(), path)
		lines, err := readReport(path)
		if err != nil {
			return nil, err
		}
		r := classify(mu, testErr, out, lines)
		if r.outcome == guardedByParent {
			checkParent(&r, m)
		}
		results = append(results, r)
		if r.outcome == guardedByParent {
			waiting = append(waiting, i)
		} else {
			done[mu.String()] = r
			report(r, out, testErr)
		}
		settle()
	}
	// Whatever still waits names a parent run that never ends, which cannot
	// happen with an acyclic chain of parents; it is MISSED rather than
	// excused.
	for _, i := range waiting {
		results[i].outcome = missed
		results[i].message = fmt.Sprintf("the tests reached %s only through ownership.VisibleUnder, but the parent's run could not be decided", results[i].what())
		report(results[i], "", nil)
	}
	return results, nil
}

// annotation keeps a message on one line, as a workflow command needs.
func annotation(s string) string {
	return strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(s)
}

func indent(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 20 {
		lines = append(lines[:20], "...")
	}
	return "         " + strings.Join(lines, "\n         ")
}
