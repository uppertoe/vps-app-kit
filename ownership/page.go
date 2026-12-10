package ownership

import (
	"strings"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// Page renders design-docs/records.md: who may read and who may change each
// kind of record the app declares, and every reason the code gives for
// reading across everyone's records. An app's `-records` flag prints it, and
// make generate writes it.
func Page(m *manifest.Manifest) string {
	var b strings.Builder
	w := func(s string) { b.WriteString(s + "\n") }
	cell := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "|", "/") }
	label := map[string]string{"user": "user"}
	for _, r := range m.Roles {
		label[r.Name] = r.Label
	}
	who := func(mode string) string {
		kind, role, _ := manifest.ParseMode(mode)
		name := label[role]
		if name == "" {
			name = role
		}
		switch kind {
		case manifest.ModePrivate:
			return "Only the person who added the record"
		case manifest.ModePublic:
			return "Everyone who can open the page"
		case manifest.ModeRole:
			return "Everyone who holds the " + name + " role"
		case manifest.ModeManaged:
			return "The person who added the record, and everyone who holds the " + name + " role"
		case manifest.ModeOnBehalf:
			plural := name + "s"
			for _, rd := range m.Roles {
				if rd.Name == role {
					plural = rd.Plural()
				}
			}
			return plural + ", on behalf of the person they name"
		}
		return "Nobody"
	}
	w("---")
	w("title: Records")
	w("summary: Who can read and who can change each kind of record the app keeps.")
	w("---")
	w("")
	w("This page is generated from the app's manifest (`app.yaml`) and its code. Do not edit it by hand.")
	w("")
	if len(m.Records) == 0 {
		w("The app declares no records that belong to people.")
		return b.String()
	}
	// The column for adding records appears only when some table says who
	// may add them, so an app that never does keeps its page unchanged.
	adds := false
	for _, r := range m.Records {
		adds = adds || r.Create != ""
	}
	if adds {
		w("| Records | Who can read them | Who can change them | Who can add them |")
		w("|---|---|---|---|")
	} else {
		w("| Records | Who can read them | Who can change them |")
		w("|---|---|---|")
	}
	// under says who may read or change a child record: whoever may do so
	// to its parent, narrowed by the child's own mode when it has one.
	under := func(r manifest.Record, mode, verb, said string) string {
		if !r.IsChild() {
			return said
		}
		parent := r.ChildOf
		if pr, ok := m.RecordFor(r.ChildOf); ok {
			parent = cell(pr.Singular())
		}
		if r.Inherited(mode) {
			return "Everyone who can " + verb + " its " + parent
		}
		return said + ", if they can also " + verb + " its " + parent
	}
	for _, r := range m.Records {
		read := under(r, r.Read, "read", who(r.Read))
		change := under(r, r.Change, "change", who(r.Change))
		if r.Assignee != nil {
			_, manager, _ := manifest.ParseMode(r.Read)
			read = "Everyone with the " + cell(label[manager]) + " role. Others with the " + cell(label[r.Assignee.Role]) + " role see only records assigned to them. Other members see their own."
			change = "The same people who may read the record. A sender-only action applies to the person who submitted it."
		}
		if r.ReadFlag != "" {
			read += ", and everyone who can open the page once the record's `" + r.ReadFlag + "` column is set"
		}
		line := "| " + cell(r.Label) + " (`" + r.Table + "`) | " + read + " | " + change + " |"
		if adds {
			add := who(r.CreateMode())
			if kind, _, _ := manifest.ParseMode(r.CreateMode()); kind == manifest.ModePrivate || kind == manifest.ModeManaged {
				add = "Everyone who is signed in"
			}
			line += " " + under(r, r.CreateMode(), "change", add) + " |"
		}
		w(line)
	}
	for _, r := range m.Records {
		if r.OnBehalf() {
			w("")
			w("Each " + cell(r.Singular()) + " records who added it (`" + r.RecordedBy + "`) as well as whom it belongs to.")
		}
	}
	w("")
	w("A break-glass card and a device on the organisation's network name nobody, so they never reach records kept for one person.")
	if m.TeamScoped() {
		// The wording was approved by the owner on 2026-12-07 (STRINGS.md),
		// with the teams label in place of "team" and the app's
		// record names in place of "Resources".
		label := strings.ToLower(cell(m.Teams.Label))
		w("")
		w("## Records kept apart for each " + label)
		w("")
		w("Every kind of record above belongs to one " + label + ". Nobody reaches the records of another " + label + ", whatever role they hold, except where the app reads across everyone's records, as listed below.")
		var shared []string
		for _, r := range m.Records {
			if r.Baseline {
				shared = append(shared, cell(r.Label))
			}
		}
		if len(shared) > 0 {
			w("")
			w("These records also hold a shared baseline that every " + label + " can read and none can change: " + strings.Join(shared, ", ") + ".")
		}
	}
	var reasons []string
	for _, r := range m.Records {
		if r.Read == manifest.ModePublic || r.Change == manifest.ModePublic || r.Create == manifest.ModePublic || r.ReadFlag != "" {
			reasons = append(reasons, "| "+cell(r.Label)+" | "+cell(r.Reason)+" |")
		}
	}
	if len(reasons) > 0 {
		w("")
		w("## Records open to everyone who can open the page")
		w("")
		w("| Records | Reason |")
		w("|---|---|")
		for _, l := range reasons {
			w(l)
		}
	}
	w("")
	w("## Reading across everyone's records")
	w("")
	us := Reasons()
	if len(us) == 0 {
		w("The app's code never reads across everyone's records.")
		return b.String()
	}
	w("The app's code reads every person's records in these places, for the reasons given.")
	w("")
	w("| Records | Reason |")
	w("|---|---|")
	for _, u := range us {
		name := u.Table
		if r, ok := m.RecordFor(u.Table); ok {
			name = cell(r.Label)
		}
		w("| " + name + " | " + cell(u.Reason) + " |")
	}
	return b.String()
}
