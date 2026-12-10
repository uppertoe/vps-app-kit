// Package manifest reads an app's app.yaml: what the app is called, where it
// is served, what class of data it holds, and every connection it makes.
//
// The manifest is the reviewed record of the app's connections. The egress
// client reaches only the hosts it lists, CI generates the app's
// connections page in design-docs from it, and a change to it shows in a
// pull request like any other code.
package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// DataClass is the most sensitive kind of information the app holds.
type DataClass string

const (
	DataNone     DataClass = "none"
	DataPersonal DataClass = "personal"
	DataHealth   DataClass = "health"
)

// Manifest is app.yaml.
type Manifest struct {
	// Name is the folder and service name under apps/ in the server repo.
	Name string `yaml:"name"`
	// Title is the app's name as people see it.
	Title string `yaml:"title"`
	// Site says whether the app has a website. It defaults to true, and
	// false declares an app that receives no requests from the network,
	// such as one that runs only scheduled work. Such an app has no
	// subdomain, port, webhooks, roles, card pages or members, and the
	// server gives it no route. Use HasSite to read it.
	Site *bool `yaml:"site"`
	// Subdomain is the first label of the site address; the generated
	// snippet serves <subdomain>.{$DOMAIN}. It is required with a site and
	// refused without one.
	Subdomain string `yaml:"subdomain"`
	// Port the container listens on. Default 8080 with a site; refused
	// without one.
	Port int `yaml:"port"`
	// DataClass is none, personal or health.
	DataClass DataClass `yaml:"data_class"`
	// HealthAttestation is the repo-relative path of the file recording
	// that the health-information safeguards are in place on the target
	// server. Until it exists, a health app warns and shows a banner.
	HealthAttestation string `yaml:"health_attestation"`
	// Outbound lists every outside service the app calls over HTTPS.
	Outbound []Outbound `yaml:"outbound"`
	// Email describes sending, when the app sends email.
	Email *Email `yaml:"email"`
	// Webhooks lists every service that sends the app signed deliveries.
	Webhooks []Webhook `yaml:"webhooks"`
	// Roles declares the app's roles beyond user, which every app has. The
	// gateway's admin pages show each role by its label and decide who
	// holds it. A route needs a role with access.Role(name).
	Roles []RoleDecl `yaml:"roles"`
	// CardPages are the pages a break-glass card may land on, each chosen
	// when a card is made on the gateway's admin pages. Each must be a GET
	// route registered with access.UserOrNetwork or access.CardRole.
	CardPages []CardPage `yaml:"card_pages"`
	// Members lists the gateway groups whose members the app reads when
	// nobody is signed in, such as for a weekly email to a group. The
	// server's route renderer gives the app a private network to the
	// gateway's members endpoint only when this list is not empty.
	Members []string `yaml:"members"`
	// Libraries lists every third-party Go module the app requires
	// directly, other than vps-app-kit, with what it is for. kitlint all
	// fails on an undeclared one, so a library that brings its own network
	// client or runs programs is seen in review.
	Libraries []Library `yaml:"libraries"`
	// Records lists every table that holds records belonging to people,
	// with who may read and who may change them. Package ownership enforces
	// it, and kitlint warns on SQL that names one of these tables outside a
	// checked function.
	Records []Record `yaml:"records"`
	// Teams, when set, keeps every table under records apart for each
	// team, such as a team: each table names the column that holds
	// its team, and package ownership adds that column's condition to
	// every check, list, count and export. The team comes only from the
	// gateway (gateway.Identity.Team).
	Teams *Teams `yaml:"teams"`
	// Tenancy is the key that Teams replaces. Parse accepts it, moves it to
	// Teams, and sets both, so that code reading either sees the same value;
	// it lists the key in Deprecated.
	//
	// Deprecated: use Teams and the teams key. Removed in v0.30.0.
	Tenancy *Teams `yaml:"tenancy"`
	// Deprecated lists the retired app.yaml keys that Parse found and moved
	// to their new names, such as "tenancy" for teams, so that kitlint can
	// warn about each. It is empty for a manifest that uses the new names.
	Deprecated []string `yaml:"-"`
	// Events lists the noticeboard events the app may emit (package
	// events), from the kit's fixed vocabulary. It needs teams, since
	// every event belongs to a team.
	Events []string `yaml:"events"`
	// Resources maps a resource key to the fixed words a noticeboard line
	// may name it by, such as dinghy: a dinghy. An event names a resource
	// only by its key (events.EmitFor); the words are for the noticeboard.
	Resources map[string]string `yaml:"resources"`
}

// Teams declares that the app keeps its records apart for each team.
type Teams struct {
	// Label names one team in plain words, such as "Team", for the
	// generated records page.
	Label string `yaml:"label"`
	// Storage says where each team's records are kept. "files" keeps every
	// team's records in a SQLite file of its own (package teamstore), so a
	// table has no team column and a table the whole organisation shares says
	// scope: app. "rows" or empty keeps all teams in the app's one database,
	// told apart by a team column on each table, which is the layout before
	// teamstore and is removed in a later release.
	Storage string `yaml:"storage"`
}

// Record declares one table of records that belong to people.
//
// Read and Change each take one of four modes:
//
//	private        the record's owner only
//	public         everyone who may open the page; Reason says why
//	role:<name>    every signed-in holder of the app role, on every record
//	managed:<name> the owner, and every signed-in holder of the app role
//
// Sharing with a group is a role that the gateway's administrator gives to
// that group, so the decision stays in the gateway.
//
// ReadFlag shares single records: a record whose flag column holds 1 may be
// read by everyone who may open the page, whatever the read mode says, and
// the change mode is unaffected. A recipe its author has shared, or a
// suggestion a moderator has published, is such a record.
//
// ChildOf declares records that belong to a record of another table, such as
// the comments on a request: whoever may read the parent may read its
// children, and whoever may change the parent may add, change and delete
// them. A child's own Read, Change and Create are optional, and when given
// they narrow that further; they never widen it.
type Record struct {
	// Table is the SQLite table's name.
	Table string `yaml:"table"`
	// Label names the records in plain words, such as "Saved drinks", for
	// the generated records page.
	Label string `yaml:"label"`
	// LabelSingular names one record in plain words, such as "saved drink",
	// for the records page of a child table ("Everyone who can read its
	// saved drink"). Optional: Singular derives it from Label.
	LabelSingular string `yaml:"label_singular"`
	// ID is the primary key column. Default "id".
	ID string `yaml:"id"`
	// Owner is the column holding the owner's address, as gateway.From
	// gives it. It is required unless neither mode is private or managed.
	Owner  string `yaml:"owner"`
	Read   string `yaml:"read"`
	Change string `yaml:"change"`
	// ReadFlag is the column that marks a record as open to everyone who
	// may open the page, such as shared or published. A record is flagged
	// when the column holds exactly 1; anything else, NULL included, leaves
	// it under the read mode. Optional.
	ReadFlag string `yaml:"read_flag"`
	// Assignee identifies the person doing the work, independently of its owner.
	Assignee *Assignee `yaml:"assignee,omitempty"`
	// Create is who may add a record, in the same four modes, when it
	// differs from Change. public lets everyone who may open the page add
	// one, a visitor who is not signed in included, such as a suggestion
	// box whose suggestions only moderators read; Reason says why. private
	// and managed need a signed-in person. Default: the Change mode.
	//
	// Create alone may also be on_behalf:<role>: every holder of the role
	// may add a record owned by a person they name, such as a loan an
	// administrator records for a member, and RecordedBy names the column
	// that keeps the address of the person who added it.
	Create string `yaml:"create"`
	// RecordedBy is the column that holds the address of the person who
	// added the record, required with create: on_behalf:<role>, where the
	// owner is someone else.
	RecordedBy string `yaml:"recorded_by"`
	// Reason is required when any mode is public or a read flag is
	// declared, and is published on the records page.
	Reason string `yaml:"reason"`
	// ChildOf is the declared table whose records this table's records
	// belong to. Optional.
	ChildOf string `yaml:"child_of"`
	// Parent is the column holding the key of the parent record, required
	// with ChildOf.
	Parent string `yaml:"parent"`
	// Team is the column holding the team a record belongs to. It is
	// required on every table when the app declares teams, and refused
	// otherwise.
	Team string `yaml:"team"`
	// Tenant is the key that Team replaces. Parse accepts it, moves it to
	// Team, and sets both.
	//
	// Deprecated: use Team and the team key. Removed in v0.30.0.
	Tenant string `yaml:"tenant"`
	// Baseline makes the rows whose team column is NULL a shared
	// baseline: every team may read them, under the read mode, and
	// nobody may change them through a grant. Seed data that every team
	// starts from, such as the resources a booking app offers, is such a
	// baseline. Optional; needs Team.
	Baseline bool `yaml:"baseline"`
	// Scope is where the table lives when teams keep their records in files
	// (teams.storage: files). "team", or empty, means each team's file, and is
	// what a records table is unless it says otherwise. "app" means the
	// app's one database, shared by every team, and needs a Reason. It is
	// refused when the app keeps teams in rows.
	Scope string `yaml:"scope"`
}

// Storage values for Teams.Storage.
const (
	StorageRows  = "rows"
	StorageFiles = "files"
)

// Scope values for Record.Scope.
const (
	ScopeTeam = "team"
	ScopeApp  = "app"
)

// TeamFiles reports whether each team's records are kept in a file of its
// own.
func (m *Manifest) TeamFiles() bool {
	return m.Teams != nil && m.Teams.Storage == StorageFiles
}

// AppScope reports whether the table is declared scope: app, which is only
// ever so when teams keep their records in files.
func (r Record) AppScope() bool { return r.Scope == ScopeApp }

// ScopeOf returns the scope of the declared table: ScopeTeam or ScopeApp when
// teams keep their records in files, and "" otherwise, or when the table is
// not declared.
func (m *Manifest) ScopeOf(table string) string {
	if !m.TeamFiles() {
		return ""
	}
	for _, r := range m.Records {
		if r.Table == table {
			if r.Scope == ScopeApp {
				return ScopeApp
			}
			return ScopeTeam
		}
	}
	return ""
}

// Singular names one record in plain words: LabelSingular, or Label with its
// first letter in lower case and a plural ending taken off ("Requests" gives
// "request", "Diary entries" gives "diary entry", "Classes" gives "class"). Set label_singular when
// the derived word is wrong.
func (r Record) Singular() string {
	if v := strings.TrimSpace(r.LabelSingular); v != "" {
		return v
	}
	v := strings.TrimSpace(r.Label)
	if v == "" {
		return r.Table
	}
	lower := strings.ToLower(v)
	switch {
	case strings.HasSuffix(lower, "ies") && len(v) > 4:
		v = v[:len(v)-3] + "y"
	case strings.HasSuffix(lower, "sses") || strings.HasSuffix(lower, "xes") || strings.HasSuffix(lower, "ches") || strings.HasSuffix(lower, "shes"):
		v = v[:len(v)-2]
	case strings.HasSuffix(lower, "s") && !strings.HasSuffix(lower, "ss") && len(v) > 1:
		v = v[:len(v)-1]
	}
	// Lower-case the first letter only when the second is not a capital,
	// so that an abbreviation such as "CPD records" keeps its capitals.
	if len(v) > 1 && v[0] >= 'A' && v[0] <= 'Z' && !(v[1] >= 'A' && v[1] <= 'Z') {
		v = strings.ToLower(v[:1]) + v[1:]
	}
	return v
}

// IsChild reports whether the table's records belong to records of another
// table.
func (r Record) IsChild() bool { return r.ChildOf != "" }

// Record modes, as written in app.yaml before any role name.
const (
	ModePrivate = "private"
	ModePublic  = "public"
	ModeRole    = "role"
	ModeManaged = "managed"
	// ModeOnBehalf is a create mode only: on_behalf:<role> lets every
	// holder of the role add a record owned by a person they name.
	ModeOnBehalf = "on_behalf"
)

// ParseMode splits a mode such as "managed:admin" into its kind and role.
// ok is false for anything that is not one of the four modes, or
// on_behalf:<role>, which is valid only as a create mode.
func ParseMode(s string) (kind, role string, ok bool) {
	kind, role, hasRole := strings.Cut(strings.TrimSpace(s), ":")
	switch kind {
	case ModePrivate, ModePublic:
		return kind, "", !hasRole
	case ModeRole, ModeManaged, ModeOnBehalf:
		return kind, role, hasRole && roleNameRe.MatchString(role)
	}
	return "", "", false
}

// CreateMode is the mode that decides who may add a record: Create, or
// Change when Create is empty.
func (r Record) CreateMode() string {
	if strings.TrimSpace(r.Create) == "" {
		return r.Change
	}
	return r.Create
}

// Inherited reports whether a child table leaves mode to its parent alone:
// the mode is empty and the table is a child.
func (r Record) Inherited(mode string) bool {
	return r.IsChild() && strings.TrimSpace(mode) == ""
}

// HasOwner reports whether either mode depends on who owns a record, or
// the create mode adds records on someone else's behalf.
func (r Record) HasOwner() bool {
	for _, m := range []string{r.Read, r.Change} {
		if k, _, _ := ParseMode(m); k == ModePrivate || k == ModeManaged {
			return true
		}
	}
	return r.OnBehalf()
}

// OnBehalf reports whether the create mode is on_behalf:<role>.
func (r Record) OnBehalf() bool {
	k, _, _ := ParseMode(r.Create)
	return k == ModeOnBehalf
}

// IDColumn is the primary key column, "id" unless the manifest names one.
func (r Record) IDColumn() string {
	if r.ID == "" {
		return "id"
	}
	return r.ID
}

// RecordFor returns the declaration of table, or false.
func (m *Manifest) RecordFor(table string) (Record, bool) {
	for _, r := range m.Records {
		if r.Table == table {
			return r, true
		}
	}
	return Record{}, false
}

// RoleDecl is one role the app declares.
type RoleDecl struct {
	Name  string `yaml:"name"`
	Label string `yaml:"label"`
	// LabelPlural names the role's holders, such as "Administrators", for
	// the generated records page. Optional: Plural derives it from Label.
	LabelPlural string `yaml:"label_plural"`
	// Card marks a card role, which the gateway gives only to break-glass
	// cards; routes need it with access.CardRole.
	Card bool `yaml:"card"`
}

// Plural names the role's holders in plain words: LabelPlural, or Label
// with a plural ending ("Administrator" gives "Administrators", "Deputy"
// gives "Deputies", "Coach" gives "Coaches"). Set label_plural when the
// derived word is wrong.
func (r RoleDecl) Plural() string {
	if v := strings.TrimSpace(r.LabelPlural); v != "" {
		return v
	}
	v := strings.TrimSpace(r.Label)
	if v == "" {
		v = r.Name
	}
	lower := strings.ToLower(v)
	switch {
	case lower == "":
		return v
	case strings.HasSuffix(lower, "y") && len(v) > 1 && !strings.ContainsRune("aeiou", rune(lower[len(lower)-2])):
		return v[:len(v)-1] + "ies"
	case strings.HasSuffix(lower, "s") || strings.HasSuffix(lower, "x") || strings.HasSuffix(lower, "ch") || strings.HasSuffix(lower, "sh"):
		return v + "es"
	}
	return v + "s"
}

// CardPage is one page a break-glass card may land on.
type CardPage struct {
	Path  string `yaml:"path"`
	Label string `yaml:"label"`
}

// Library is one direct third-party dependency.
type Library struct {
	Module  string `yaml:"module"`
	Purpose string `yaml:"purpose"`
}

// Outbound is one outside HTTPS service.
type Outbound struct {
	Host    string `yaml:"host"`
	Purpose string `yaml:"purpose"`
	// Data says what information the service receives.
	Data string `yaml:"data"`
}

// Email is the app's sending.
type Email struct {
	SMTPHost string `yaml:"smtp_host"`
	Purpose  string `yaml:"purpose"`
	Data     string `yaml:"data"`
}

// Webhook is one service that sends deliveries.
type Webhook struct {
	Path    string `yaml:"path"`
	From    string `yaml:"from"`
	Purpose string `yaml:"purpose"`
}

var (
	nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	// SQLiteName is the shape of a table or column name in records. It is
	// deliberately narrow, because package ownership quotes these names
	// into SQL.
	SQLiteName = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
	roleNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	hostRe     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
	// The docs-site contract refuses secret-shaped setting names and GUIDs;
	// manifest text is published there, so it is refused here first.
	secretNameRe = regexp.MustCompile(`[A-Z0-9_]*_(TOKEN|SECRET|PASSWORD|PASS|KEY)\b`)
	guidRe       = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
)

// Load reads and validates app.yaml. Unknown fields are an error, so a
// misspelt key is not silently ignored.
func Load(path string) (*Manifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b)
}

// Parse validates a manifest's bytes.
func Parse(b []byte) (*Manifest, error) {
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("app.yaml: %w", err)
	}
	if err := m.moveRetiredKeys(); err != nil {
		return nil, err
	}
	if m.Port == 0 && m.HasSite() {
		m.Port = 8080
	}
	// yaml.v3 drops a null item from a []string, so events: [x, ~] would
	// pass as [x]. Read the list again with pointers to see the nulls.
	var raw struct {
		Events    []*string `yaml:"events"`
		Resources yaml.Node `yaml:"resources"`
	}
	if err := yaml.Unmarshal(b, &raw); err == nil {
		for i, e := range raw.Events {
			if e == nil {
				return nil, fmt.Errorf("app.yaml: events[%d] is empty; name an event or remove the line", i)
			}
		}
		// A null key (~ or null) would be dropped from the map, so look at
		// the keys as YAML wrote them.
		if raw.Resources.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(raw.Resources.Content); i += 2 {
				k := raw.Resources.Content[i]
				if k.Tag == "!!null" || k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
					return nil, fmt.Errorf("app.yaml: resources has a key %q that is not a plain name", k.Value)
				}
			}
		}
	}
	return &m, m.validate()
}

// moveRetiredKeys moves the keys that the rename from tenant to team
// retired, tenancy and a record's tenant, to teams and team, records each in
// Deprecated, and sets both names so that code written for either reads the
// same value. A manifest that holds a key under both its names is refused.
func (m *Manifest) moveRetiredKeys() error {
	if m.Tenancy != nil && m.Teams != nil {
		return errors.New("app.yaml: teams and tenancy are both declared; tenancy is the old name of teams, so keep teams only")
	}
	for i, r := range m.Records {
		if r.Tenant != "" && r.Team != "" {
			return fmt.Errorf("app.yaml: records[%d]: team and tenant are both declared; tenant is the old name of team, so keep team only", i)
		}
	}
	return m.Resolve()
}

// Resolve moves the retired keys, Tenancy and a record's Tenant, to Teams and
// Team, as Parse does, and sets both names. It is safe to call again, and
// ownership.New calls it, so a manifest built in Go with the old fields
// behaves as one parsed from app.yaml. A manifest that holds a key under
// both names is refused.
func (m *Manifest) Resolve() error {
	if m.Tenancy != nil && m.Teams != nil && m.Tenancy != m.Teams && *m.Tenancy != *m.Teams {
		return errors.New("manifest: Teams and Tenancy differ; Tenancy is the old name of Teams, so set Teams only")
	}
	if m.Teams == nil && m.Tenancy != nil {
		m.Teams = m.Tenancy
		m.Deprecated = appendOnce(m.Deprecated, "tenancy")
	}
	if m.Teams != nil {
		m.Tenancy = m.Teams
	}
	for i := range m.Records {
		r := &m.Records[i]
		if r.Tenant != "" && r.Team != "" && r.Tenant != r.Team {
			return fmt.Errorf("manifest: records[%d]: Team and Tenant differ; Tenant is the old name of Team, so set Team only", i)
		}
		if r.Team == "" && r.Tenant != "" {
			r.Team = r.Tenant
			m.Deprecated = appendOnce(m.Deprecated, "tenant")
		}
		r.Tenant = r.Team
	}
	return nil
}

func appendOnce(l []string, s string) []string {
	for _, x := range l {
		if x == s {
			return l
		}
	}
	return append(l, s)
}

func (m *Manifest) validate() error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf("app.yaml: "+format, a...)) }
	if !nameRe.MatchString(m.Name) {
		bad("name %q must be lower-case letters, digits and hyphens", m.Name)
	}
	if m.HasSite() {
		if !nameRe.MatchString(m.Subdomain) {
			bad("subdomain %q must be one lower-case label", m.Subdomain)
		}
	} else {
		if m.Subdomain != "" {
			bad("subdomain must be left out when site is false, because the app has no website")
		}
		if m.Port != 0 {
			bad("port must be left out when site is false, because the app listens for nobody")
		}
		for _, c := range []struct {
			what string
			n    int
		}{{"webhooks", len(m.Webhooks)}, {"roles", len(m.Roles)}, {"card_pages", len(m.CardPages)}, {"members", len(m.Members)},
			// Records belong to signed-in people, teams comes from the
			// gateway's identity, and events and their resources need
			// teams, so none has meaning for an app nobody can reach.
			{"records", len(m.Records)}, {"events", len(m.Events)}, {"resources", len(m.Resources)}} {
			if c.n > 0 {
				bad("%s must be left out when site is false, because nobody can reach the app to use them", c.what)
			}
		}
		if m.Teams != nil {
			bad("teams must be left out when site is false, because the team comes from a signed-in person")
		}
	}
	if strings.TrimSpace(m.Title) == "" {
		bad("title is required")
	}
	if strings.ContainsAny(m.Title, "\"{}\r\n") {
		bad("title must be one line without quotes or braces, since the Caddy snippet carries it")
	}
	seenRole := map[string]bool{}
	for i, r := range m.Roles {
		switch {
		case !roleNameRe.MatchString(r.Name):
			bad("roles[%d]: name %q must be lower-case letters, digits, - and _", i, r.Name)
		case r.Name == "user":
			bad("roles[%d]: every app has the user role; declare only the others", i)
		case seenRole[r.Name]:
			bad("roles[%d]: %q is declared twice", i, r.Name)
		}
		seenRole[r.Name] = true
		if strings.TrimSpace(r.Label) == "" || strings.ContainsAny(r.Label, "\"{}\r\n") {
			bad("roles[%d]: label %q must be one line without quotes or braces", i, r.Label)
		}
		if strings.ContainsAny(r.LabelPlural, "\"{}|\r\n") {
			bad("roles[%d]: label_plural %q must be one line without quotes, braces or bars", i, r.LabelPlural)
		}
	}
	seenPage := map[string]bool{}
	for i, p := range m.CardPages {
		switch {
		case !strings.HasPrefix(p.Path, "/") || strings.ContainsAny(p.Path, " \t\r\n\"{}*?#"):
			bad("card_pages[%d]: path %q must start with / and hold no spaces, quotes, braces, wildcards or query", i, p.Path)
		case seenPage[p.Path]:
			bad("card_pages[%d]: %q is listed twice", i, p.Path)
		}
		seenPage[p.Path] = true
		if strings.TrimSpace(p.Label) == "" || strings.ContainsAny(p.Label, "\"{}\t\r\n") {
			bad("card_pages[%d]: label %q must be one line without quotes, braces or tabs", i, p.Label)
		}
	}
	switch m.DataClass {
	case DataNone, DataPersonal, DataHealth:
	default:
		bad("data_class must be none, personal or health, not %q", m.DataClass)
	}
	text := func(where, s string) {
		if strings.TrimSpace(s) == "" {
			bad("%s is required", where)
		}
		if secretNameRe.MatchString(s) || guidRe.MatchString(s) {
			bad("%s must not name a secret setting or contain an identifier: it is published in the design docs", where)
		}
	}
	seen := map[string]bool{}
	for i, o := range m.Outbound {
		h := strings.ToLower(o.Host)
		if !hostRe.MatchString(h) {
			bad("outbound[%d].host %q must be a bare host name", i, o.Host)
		}
		if seen[h] {
			bad("outbound host %s is listed twice", h)
		}
		seen[h] = true
		text(fmt.Sprintf("outbound[%d].purpose", i), o.Purpose)
		text(fmt.Sprintf("outbound[%d].data", i), o.Data)
	}
	if m.Email != nil {
		if !hostRe.MatchString(strings.ToLower(m.Email.SMTPHost)) {
			bad("email.smtp_host %q must be a bare host name", m.Email.SMTPHost)
		}
		text("email.purpose", m.Email.Purpose)
		text("email.data", m.Email.Data)
	}
	for i, w := range m.Webhooks {
		if !strings.HasPrefix(w.Path, "/") {
			bad("webhooks[%d].path must start with /", i)
		}
		text(fmt.Sprintf("webhooks[%d].from", i), w.From)
		text(fmt.Sprintf("webhooks[%d].purpose", i), w.Purpose)
	}
	modRe := regexp.MustCompile(`^[a-z0-9.-]+\.[a-z]{2,}(/[A-Za-z0-9._~-]+)+$`)
	for i, l := range m.Libraries {
		if !modRe.MatchString(l.Module) {
			bad("libraries[%d].module %q must be a Go module path", i, l.Module)
		}
		text(fmt.Sprintf("libraries[%d].purpose", i), l.Purpose)
	}
	groupRe := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	seenGroup := map[string]bool{}
	for i, g := range m.Members {
		if !groupRe.MatchString(g) || g == "admin" || g == "user" || g == "guest" {
			bad("members[%d] %q must be a gateway group name, not a role", i, g)
		}
		if seenGroup[g] {
			bad("members lists %s twice", g)
		}
		seenGroup[g] = true
	}
	m.validateRecords(bad, seenRole, text)
	m.validateTeams(bad)
	m.validateEvents(bad)
	return errors.Join(errs...)
}

func (m *Manifest) validateTeams(bad func(string, ...any)) {
	if m.Teams != nil {
		if l := strings.TrimSpace(m.Teams.Label); l == "" || strings.ContainsAny(l, "|\"{}\r\n") {
			bad("teams.label must name one team in plain words, such as Team, on one line")
		}
		if len(m.Records) == 0 {
			bad("teams is declared, but records declares no table to keep apart")
		}
		switch m.Teams.Storage {
		case "", StorageRows, StorageFiles:
		default:
			bad("teams.storage must be files or rows, not %q", m.Teams.Storage)
		}
	}
	for i, r := range m.Records {
		where := fmt.Sprintf("records[%d]", i)
		switch {
		case r.Scope != "" && r.Scope != ScopeTeam && r.Scope != ScopeApp:
			bad("%s: scope must be team or app, not %q", where, r.Scope)
			continue
		case r.Scope != "" && !m.TeamFiles():
			bad("%s: scope needs teams with storage: files, where each team's records are kept in a file of its own", where)
			continue
		case m.TeamFiles() && r.Scope == ScopeApp && strings.TrimSpace(r.Reason) == "":
			bad("%s: %s is scope: app, so it is kept in the app's one database for every team to share; reason says why, and is published on the records page", where, r.Table)
			continue
		case m.TeamFiles() && r.Scope == ScopeApp && ownedByPerson(r):
			bad("%s: %s is scope: app, so every team shares it, and a private, managed or on_behalf rule keys a record on the person's address alone, which is the same address in every team and would show one team's records to another; use public or role:<name> in an app table, or keep the table in each team's file", where, r.Table)
			continue
		case m.TeamFiles() && (r.Team != "" || r.Baseline):
			bad("%s: teams keep their records in files, so %s has no team column and no baseline: the file is the team. Remove team and baseline; a table every team shares is scope: app with a reason, and rows every team reads are such a table", where, r.Table)
			continue
		case m.TeamFiles():
			if r.ChildOf != "" && m.ScopeOf(r.ChildOf) != m.ScopeOf(r.Table) && m.ScopeOf(r.ChildOf) != "" {
				bad("%s: %s is a child of %s, which is in another scope, and a key cannot cross from one database file to another", where, r.Table, r.ChildOf)
			}
			continue
		}
		switch {
		case m.Teams == nil && r.Team != "":
			bad("%s: team names a column, but the app declares no teams", where)
		case m.Teams == nil && r.Baseline:
			bad("%s: baseline needs teams and a team column", where)
		case m.Teams == nil:
		case r.Team == "":
			bad("%s: the app declares teams, so the table must name the column that holds its team; a table every team shares is read through ownership.Unrestricted, whose reason is published", where)
		case !SQLiteName.MatchString(r.Team):
			bad("%s: team %q must be a lower-case SQLite name", where, r.Team)
		case r.Team == r.IDColumn() || r.Team == r.Owner || r.Team == r.ReadFlag || r.Team == r.Parent || r.Team == r.RecordedBy:
			bad("%s: team must name its own column, not the id, the owner, the read flag, the parent or recorded_by", where)
		}
	}
}

// KitTables are the tables the kit creates for its own use, as an exact list.
// Nothing outside the manifest tests calls it yet: the per-team-file storage
// work (design-docs/decisions/team-storage.md in Machine) will use it to say
// which tables belong in each team's file and which in the shared one.
// A check that exempts the kit's tables names these and no prefix, so an
// app's own table called sched_shifts is never mistaken for one of them.
var KitTables = []string{"kit_jobs", "kit_leases", "kit_migrations", "kit_team", "kit_team_stats", "kit_team_tombstone", "kit_webhook_deliveries", "sched_run", "sched_state"}

// IsKitTable reports whether name is one of KitTables.
func IsKitTable(name string) bool {
	for _, k := range KitTables {
		if name == k {
			return true
		}
	}
	return false
}

// TeamScoped reports whether the app keeps its records apart for each team.
// It reads the deprecated Tenancy too, so a manifest built in Go with the old
// field is still team-scoped and never fails open.
func (m *Manifest) TeamScoped() bool { return m.Teams != nil || m.Tenancy != nil }

func (m *Manifest) validateRecords(bad func(string, ...any), roles map[string]bool, text func(string, string)) {
	cardRole := map[string]bool{}
	for _, r := range m.Roles {
		if r.Card {
			cardRole[r.Name] = true
		}
	}
	seen := map[string]bool{}
	for i, r := range m.Records {
		where := fmt.Sprintf("records[%d]", i)
		switch {
		case !SQLiteName.MatchString(r.Table):
			bad("%s: table %q must be a lower-case SQLite name", where, r.Table)
		case seen[r.Table]:
			bad("%s: %s is declared twice", where, r.Table)
		}
		seen[r.Table] = true
		if strings.TrimSpace(r.Label) == "" || strings.ContainsAny(r.Label, "|\r\n") {
			bad("%s: label must say in plain words what the records are, on one line", where)
		}
		if strings.ContainsAny(r.LabelSingular, "|\r\n") {
			bad("%s: label_singular must name one record in plain words, on one line", where)
		}
		if r.ID != "" && !SQLiteName.MatchString(r.ID) {
			bad("%s: id %q must be a lower-case SQLite name", where, r.ID)
		}
		public := false
		modes := []struct{ name, mode string }{{"read", r.Read}, {"change", r.Change}}
		if r.Create != "" {
			modes = append(modes, struct{ name, mode string }{"create", r.Create})
		}
		for _, f := range modes {
			if r.Inherited(f.mode) {
				continue
			}
			kind, role, ok := ParseMode(f.mode)
			switch {
			case !ok:
				bad("%s: %s must be private, public, role:<name> or managed:<name>, or for create also on_behalf:<name>, not %q", where, f.name, f.mode)
			case kind == ModeOnBehalf && f.name != "create":
				bad("%s: %s may not be %s; on_behalf says who may add a record for someone else, so it belongs under create", where, f.name, f.mode)
			case kind == ModeOnBehalf && (role == "user" || cardRole[role]):
				bad("%s: create %s must name a role held by named people, other than user, because its holders add records in other people's names", where, f.mode)
			case kind == ModePublic:
				public = true
			case kind == ModeManaged && (role == "user" || cardRole[role]):
				bad("%s: %s %s must name a role held by people, other than user", where, f.name, f.mode)
			case (kind == ModeRole || kind == ModeManaged || kind == ModeOnBehalf) && role != "user" && !roles[role]:
				bad("%s: %s %s names a role that roles does not declare", where, f.name, f.mode)
			}
		}
		if err := m.ValidateAssignee(r); err != nil {
			bad("%s: %v", where, err)
		}
		if r.HasOwner() {
			if !SQLiteName.MatchString(r.Owner) {
				bad("%s: owner must name the column that holds the owner's address", where)
			}
		} else if r.Owner != "" && !SQLiteName.MatchString(r.Owner) {
			bad("%s: owner %q must be a lower-case SQLite name", where, r.Owner)
		}
		switch {
		case r.OnBehalf() && r.IsChild():
			bad("%s: a child table cannot take create: %s; its records are added under the %s record they belong to", where, r.Create, r.ChildOf)
		case r.OnBehalf() && !SQLiteName.MatchString(r.RecordedBy):
			bad("%s: create: %s needs recorded_by, the column that keeps the address of the person who added each record", where, r.Create)
		case r.OnBehalf() && (r.RecordedBy == r.IDColumn() || r.RecordedBy == r.Owner || r.RecordedBy == r.ReadFlag):
			bad("%s: recorded_by must name its own column, not the id, the owner or the read flag", where)
		case !r.OnBehalf() && r.RecordedBy != "":
			bad("%s: recorded_by goes with create: on_behalf:<role>; remove it, or declare who may add records for someone else", where)
		}
		if r.ReadFlag != "" {
			kind, _, _ := ParseMode(r.Read)
			switch {
			case !SQLiteName.MatchString(r.ReadFlag):
				bad("%s: read_flag %q must be a lower-case SQLite name", where, r.ReadFlag)
			case r.ReadFlag == r.IDColumn() || r.ReadFlag == r.Owner:
				bad("%s: read_flag must name its own column, not the id or the owner", where)
			case kind == ModePublic:
				bad("%s: read_flag has no effect when read is public; remove one of them", where)
			}
			public = true
		}
		if r.IsChild() || r.Parent != "" {
			switch {
			case !SQLiteName.MatchString(r.ChildOf):
				bad("%s: parent %q needs child_of, the table whose records these belong to", where, r.Parent)
			case r.ChildOf == r.Table:
				bad("%s: child_of must name another table, not %s itself", where, r.Table)
			case !SQLiteName.MatchString(r.Parent):
				bad("%s: child_of needs parent, the column holding the key of the %s record each record belongs to", where, r.ChildOf)
			case r.Parent == r.IDColumn() || r.Parent == r.Owner || r.Parent == r.ReadFlag:
				bad("%s: parent must name its own column, not the id, the owner or the read flag", where)
			case r.ReadFlag != "":
				bad("%s: a child table cannot have a read_flag; its records are read by whoever may read the %s record they belong to", where, r.ChildOf)
			}
		}
		if public {
			text(where+".reason", r.Reason)
			if strings.ContainsAny(r.Reason, "|\r\n") {
				bad("%s: reason must be one line", where)
			}
		}
	}
	for i, r := range m.Records {
		if !r.IsChild() || r.ChildOf == r.Table {
			continue
		}
		if !seen[r.ChildOf] {
			bad("records[%d]: child_of names %s, which records does not declare", i, r.ChildOf)
			continue
		}
		// Follow the parents up; a table met twice is a loop.
		met := map[string]bool{r.Table: true}
		for at, ok := m.RecordFor(r.ChildOf); ok && at.IsChild(); at, ok = m.RecordFor(at.ChildOf) {
			if met[at.Table] {
				bad("records[%d]: child_of makes a loop through %s", i, at.Table)
				break
			}
			met[at.Table] = true
		}
	}
}

// Hosts returns the outbound hosts, for egress.New.
func (m *Manifest) Hosts() []string {
	var hs []string
	for _, o := range m.Outbound {
		hs = append(hs, strings.ToLower(o.Host))
	}
	return hs
}

// HasSite reports whether the app has a website. It is true unless app.yaml
// says site: false.
func (m *Manifest) HasSite() bool { return m.Site == nil || *m.Site }

// SiteHost is the site address for the generated Caddy snippet, or "" for an
// app with no site.
func (m *Manifest) SiteHost() string {
	if !m.HasSite() {
		return ""
	}
	return m.Subdomain + ".{$DOMAIN}"
}

// HealthUnattested reports whether the app holds health information and the
// attestation file named in the manifest does not exist under repoRoot.
func (m *Manifest) HealthUnattested(repoRoot string) bool {
	if m.DataClass != DataHealth {
		return false
	}
	if m.HealthAttestation == "" {
		return true
	}
	_, err := os.Stat(filepath.Join(repoRoot, filepath.Clean(m.HealthAttestation)))
	return err != nil
}

// ConnectionsPage renders design-docs/connections.md. It names hosts and
// what each receives, never a setting's name.
func (m *Manifest) ConnectionsPage() string {
	var b strings.Builder
	w := func(s string) { b.WriteString(s + "\n") }
	cell := func(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "|", "/") }
	w("---")
	w("title: Connections")
	w("summary: Every service that sends information to the app, and every service the app sends information to.")
	w("---")
	w("")
	w("This page is generated from the app's manifest (`app.yaml`). Do not edit it by hand.")
	w("")
	w("## What reaches the app")
	w("")
	if !m.HasSite() {
		w("Nobody reaches the app over the network, because it has no website.")
	} else {
		w("People reach the app only through the platform's sign-in gateway, except on the routes the app declares public.")
	}
	if len(m.Webhooks) > 0 {
		w("")
		w("| Path | Sent by | Purpose |")
		w("|---|---|---|")
		for _, x := range m.Webhooks {
			w("| `" + cell(x.Path) + "` | " + cell(x.From) + " | " + cell(x.Purpose) + " |")
		}
		w("")
		w("Each delivery is admitted only with a valid signature from its sender.")
	}
	if len(m.Members) > 0 {
		w("")
		w("The app reads the members of these groups from the sign-in service, inside the server, when it needs them: " +
			"`" + strings.Join(m.Members, "`, `") + "`. It keeps no copy of the members.")
	}
	if len(m.Libraries) > 0 {
		w("")
		w("The app is built with these third-party libraries, besides the platform's own kit:")
		w("")
		w("| Library | What it is for |")
		w("|---|---|")
		for _, l := range m.Libraries {
			w("| `" + cell(l.Module) + "` | " + cell(l.Purpose) + " |")
		}
	}
	w("")
	w("## What leaves the server")
	w("")
	if len(m.Outbound) == 0 && m.Email == nil {
		w("The app sends information to no outside service.")
	} else {
		w("| Service | Purpose | Information it receives |")
		w("|---|---|---|")
		for _, o := range m.Outbound {
			w("| `" + cell(o.Host) + "` | " + cell(o.Purpose) + " | " + cell(o.Data) + " |")
		}
		if m.Email != nil {
			w("| Email through `" + cell(m.Email.SMTPHost) + "` | " + cell(m.Email.Purpose) + " | " + cell(m.Email.Data) + " |")
		}
		w("")
		w("The app's HTTP client refuses any host not listed here, and the server's firewall allows outbound connections only on a short list of ports.")
	}
	return b.String()
}

// eventVocabulary is the fixed vocabulary of noticeboard events. Package
// events defines a value for each; app.yaml may declare only these. It is
// unexported, and read through EventVocabulary and KnownEvent, so no app can
// widen it.
var eventVocabulary = [...]string{"booking.made", "booking.cancelled", "request.submitted", "request.resolved", "access.refused", "loan.made"}

// EventVocabulary returns a copy of the noticeboard's vocabulary.
func EventVocabulary() []string { return append([]string(nil), eventVocabulary[:]...) }

// KnownEvent reports whether name is in the vocabulary.
func KnownEvent(name string) bool {
	for _, e := range eventVocabulary {
		if e == name {
			return true
		}
	}
	return false
}

// CheckEvents applies the events rules to a manifest built or changed in
// code, as Parse does to app.yaml.
func (m *Manifest) CheckEvents() error {
	var errs []error
	m.validateEvents(func(format string, a ...any) { errs = append(errs, fmt.Errorf("app.yaml: "+format, a...)) })
	return errors.Join(errs...)
}

var resourceKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// MaxResources caps the resources an app declares.
const MaxResources = 32

// ResourceKey reports whether key is a resource the manifest declares.
func (m *Manifest) ResourceKey(key string) bool {
	if m == nil || !resourceKeyRe.MatchString(key) {
		return false
	}
	_, ok := m.Resources[key]
	return ok
}

func (m *Manifest) validateResources(bad func(string, ...any)) {
	if len(m.Resources) == 0 {
		return
	}
	if len(m.Events) == 0 {
		bad("resources names the words a noticeboard event may use, so it needs events")
	}
	if len(m.Resources) > MaxResources {
		bad("resources lists %d; at most %d", len(m.Resources), MaxResources)
	}
	for k, w := range m.Resources {
		switch {
		case !resourceKeyRe.MatchString(k):
			bad("resources: the key %q must be a lower-case identifier of at most 32 characters", k)
		case strings.TrimSpace(w) == "" || len([]rune(w)) > 40:
			bad("resources.%s: the words must be 1 to 40 characters", k)
		case strings.ContainsAny(w, "{}<>&\"`") || strings.IndexFunc(w, func(r rune) bool { return r != ' ' && !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) }) >= 0:
			bad("resources.%s: the words may not hold braces, markup, quotes, line breaks, or control, format or invisible characters", k)
		}
	}
}

func (m *Manifest) validateEvents(bad func(string, ...any)) {
	m.validateResources(bad)
	if len(m.Events) == 0 {
		return
	}
	if m.Teams == nil {
		bad("events needs teams: every noticeboard event belongs to a team")
	}
	seen := map[string]bool{}
	for i, e := range m.Events {
		switch {
		case !KnownEvent(e):
			bad("events[%d]: %q is not in the noticeboard's vocabulary (%s)", i, e, strings.Join(EventVocabulary(), ", "))
		case seen[e]:
			bad("events[%d]: %q is listed twice", i, e)
		}
		seen[e] = true
	}
}

// ownedByPerson reports whether any of the table's modes ties a record to the
// person who added it: private, managed:<role> or on_behalf:<role>.
func ownedByPerson(r Record) bool {
	for _, mode := range []string{r.Read, r.Change, r.CreateMode()} {
		switch kind, _, _ := ParseMode(mode); kind {
		case ModePrivate, ModeManaged, ModeOnBehalf:
			return true
		}
	}
	return false
}
