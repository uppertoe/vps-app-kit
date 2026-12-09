// Package ownership decides which records a person may read or change
// within a page.
//
// The router decides who may open a page. Within the page, a person who may
// open it must still reach only the records the app means them to: their
// own drafts, not another person's. Each table that holds people's records
// is declared once in app.yaml under records, with a read mode and a change
// mode (see manifest.Record), and the app reaches those records only through
// three calls:
//
//	p.Check(ctx, "drafts", id, ownership.Edit)  one record, before showing or changing it
//	p.Visible(ctx, "drafts")                    the WHERE clause for a list or an export
//	ownership.Unrestricted("drafts", reason)    everyone's records, with the reason published
//
// Check returns a Grant and Visible a Scope. The store's functions that
// read or change an owned table take one of them as a parameter, so a
// handler cannot call them without having checked first: the missing check
// is a compile error, not a lint finding.
//
// A store function that changes a record builds its WHERE clause with
// Grant.Where, which repeats the check's rule inside the statement, so a
// record that changes hands between the check and the write is not
// changed; ownership.Changed then answers ErrNotFound.
//
// This is a safeguard in the application, not row-level security in the
// database: SQLite enforces nothing about owners, and a query that bypasses
// this package reaches every row.
//
// The person always comes from gateway.From, never from the request. A
// break-glass card and a request admitted by a network name nobody, so they
// can never satisfy private or managed, and reach owned records only where a
// mode is public or names a card role.
//
// # Tenants
//
// An app whose app.yaml declares tenancy keeps every declared table apart
// for each tenant, such as a workspace. Each table names the column that
// holds its tenant, and every condition this package builds, for Check,
// Create, CreateUnder, CreateOnBehalf, Visible and Grant.Where, is confined
// to the tenant that gateway.From names, before the owner and role rules
// apply. The tenant comes only from the gateway's signed assertion. A record
// of another tenant answers ErrNotFound, exactly as a missing record does,
// to an administrator as to anyone else. A person the gateway names no
// tenant for reaches no tenant's records. Rows whose tenant column is NULL
// are a shared baseline when the table declares baseline: every tenant
// reads them, and no grant changes them. A child table keeps its own tenant
// column, and its condition confines both the child and every parent up the
// chain. Unrestricted is the only way across tenants, and its reason is
// published.
//
// A record that is absent and a record that belongs to someone else give
// the same answer, ErrNotFound, from the same single query, so a handler
// that answers ErrNotFound with 404 cannot tell anyone whether the record
// exists.
package ownership

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
)

// Action is what a Grant allows.
type Action int

const (
	// Read allows showing one record, under the table's read mode.
	Read Action = iota + 1
	// Edit allows changing or deleting one record, under the table's change
	// mode.
	Edit
	// create is the action of a Grant from Create, which allows adding a
	// record owned by the person.
	create
)

func (a Action) String() string {
	switch a {
	case Read:
		return "read"
	case Edit:
		return "edit"
	case create:
		return "create"
	}
	return "invalid"
}

var (
	// ErrNotFound means the record is absent or the person may not reach
	// it. Answer it with 404, the same page whichever it was.
	ErrNotFound = errors.New("ownership: no such record")
	// ErrNoGrant means a store function was given a Grant or Scope for
	// another table or action, or the zero value. It is a programming
	// error: answer it as any other failure.
	ErrNoGrant = errors.New("ownership: the grant or scope is not for this table and action")
	// ErrUndeclared means the table is not listed under records in
	// app.yaml.
	ErrUndeclared = errors.New("ownership: the table is not declared under records in app.yaml")
	// ErrNoTenant means a Grant to add a record to a tenanted table would
	// name no tenant, so the record cannot be stored.
	ErrNoTenant = errors.New("ownership: the table keeps records apart for each tenant, and the grant names no tenant")
)

type rule struct{ kind, role string }

type table struct {
	name, id, owner string
	read, change    rule
	// flag is the read_flag column, or "".
	flag string
	// create is the rule for adding a record: app.yaml's create, or the
	// change rule.
	create rule
	// parent is the table a child table's records belong to, and
	// parentCol the column holding the parent's key; both "" otherwise.
	parent, parentCol string
	// recordedBy is the column that keeps who added a record, for a table
	// whose create mode is on_behalf:<role>, or "".
	recordedBy string
	// tenant is the tenant column, or "" when the app declares no tenancy.
	tenant string
	// baseline is true when rows with a NULL tenant are a shared baseline
	// every tenant may read.
	baseline bool
}

// inherit is the rule of a child table's mode that app.yaml leaves to the
// parent: it adds nothing to the parent's condition.
var inherit = rule{kind: manifest.ModePublic}

// Policy holds the app's records declarations and its database.
type Policy struct {
	db        *sql.DB
	tables    map[string]table
	cardRoles map[string]bool
	// expireMu serialises Usage and Expire; hooks are run by Expire.
	expireMu sync.Mutex
	hookMu   sync.Mutex
	hooks    []func(ctx context.Context, tenant string) error
}

// SettingTenant names the server setting that an app declaring tenancy
// needs, set to "true", before New accepts its manifest. It means that the
// server's gateway signs a tenant claim for this app. The app must also
// enforce the signed assertion (gateway.EnvAssertion set to enforce), since
// the tenant comes only from the verified claim: in off or warn mode an
// unverified request would name no tenant at all, or one nobody signed.
// A forgotten change on the server is therefore a refused start rather than
// an open one. Tests need both too: testkit.SignedIdentity sets them.
const SettingTenant = "GATEWAY_SENDS_TENANT"

// tenancySettings refuses to start an app that declares tenancy unless the
// server confirms both settings.
func tenancySettings() error {
	if os.Getenv(SettingTenant) != "true" {
		return fmt.Errorf("ownership: app.yaml declares tenancy, so the app starts only once the server confirms that its gateway signs a tenant claim for this app; then set %s=true", SettingTenant)
	}
	if mode, err := gateway.ParseAssertionMode(os.Getenv(gateway.EnvAssertion)); err != nil || mode != gateway.AssertionEnforce {
		return fmt.Errorf("ownership: app.yaml declares tenancy, and the tenant comes only from the verified assertion, so the app starts only with %s=enforce", gateway.EnvAssertion)
	}
	return nil
}

// New builds the policy from app.yaml's records and checks it against the
// database: every declared table and column must exist, and every table an
// Unrestricted value names must be declared. Call it after the migrations
// have run, so that a misspelt name stops the app at start-up.
func New(ctx context.Context, db *sql.DB, m *manifest.Manifest) (*Policy, error) {
	guardMutation()
	if db == nil || m == nil {
		return nil, errors.New("ownership: New needs the database and the manifest")
	}
	if m.Tenanted() {
		if err := tenancySettings(); err != nil {
			return nil, err
		}
	}
	p := &Policy{db: db, tables: map[string]table{}, cardRoles: map[string]bool{}}
	for _, r := range m.Roles {
		if r.Card {
			p.cardRoles[r.Name] = true
		}
	}
	var errs []error
	for _, r := range m.Records {
		mode := func(s string) (rule, bool) {
			if r.Inherited(s) {
				return inherit, true
			}
			k, role, ok := manifest.ParseMode(s)
			return rule{k, role}, ok
		}
		read, ok1 := mode(r.Read)
		change, ok2 := mode(r.Change)
		create, ok3 := mode(r.CreateMode())
		if !ok1 || !ok2 || !ok3 {
			errs = append(errs, fmt.Errorf("ownership: %s has an invalid mode; load app.yaml with manifest.Parse", r.Table))
			continue
		}
		t := table{name: r.Table, id: r.IDColumn(), owner: r.Owner, read: read, change: change, flag: r.ReadFlag, create: create,
			parent: r.ChildOf, parentCol: r.Parent, recordedBy: r.RecordedBy, tenant: r.Tenant, baseline: r.Baseline}
		if m.Tenanted() != (t.tenant != "") || (t.baseline && t.tenant == "") {
			errs = append(errs, fmt.Errorf("ownership: %s must name a tenant column exactly when the app declares tenancy; load app.yaml with manifest.Parse", r.Table))
			continue
		}
		// The names are quoted into SQL. manifest.Parse has checked them;
		// a manifest built in code has not, so check them again here.
		if !manifest.SQLiteName.MatchString(t.name) || !manifest.SQLiteName.MatchString(t.id) ||
			(r.HasOwner() && !manifest.SQLiteName.MatchString(t.owner)) ||
			(t.flag != "" && !manifest.SQLiteName.MatchString(t.flag)) ||
			(t.recordedBy != "" && !manifest.SQLiteName.MatchString(t.recordedBy)) ||
			(t.tenant != "" && (!manifest.SQLiteName.MatchString(t.tenant) || t.tenant == t.id || t.tenant == t.owner || t.tenant == t.flag || t.tenant == t.parentCol || t.tenant == t.recordedBy)) ||
			(t.parent != "" && (!manifest.SQLiteName.MatchString(t.parent) || !manifest.SQLiteName.MatchString(t.parentCol) || t.parent == t.name)) {
			errs = append(errs, fmt.Errorf("ownership: records names %q with a table or column that is not a plain lower-case SQLite name", r.Table))
			continue
		}
		if t.create.kind == manifest.ModeOnBehalf {
			switch {
			case t.create.role == "" || t.create.role == "user" || p.cardRoles[t.create.role]:
				errs = append(errs, fmt.Errorf("ownership: %s takes create: on_behalf:%s, which must name a role held by named people, other than user", t.name, t.create.role))
				continue
			case t.parent != "":
				errs = append(errs, fmt.Errorf("ownership: %s is a child table, which cannot take create: on_behalf:<role>", t.name))
				continue
			case t.recordedBy == "" || t.recordedBy == t.owner || t.recordedBy == t.id || t.recordedBy == t.flag:
				errs = append(errs, fmt.Errorf("ownership: %s takes create: on_behalf:<role>, which needs recorded_by, a column of its own", t.name))
				continue
			}
		}
		cols := []string{t.id}
		if r.HasOwner() {
			cols = append(cols, t.owner)
		}
		if t.flag != "" {
			cols = append(cols, t.flag)
		}
		if t.parentCol != "" {
			cols = append(cols, t.parentCol)
		}
		if t.recordedBy != "" {
			cols = append(cols, t.recordedBy)
		}
		if t.tenant != "" {
			cols = append(cols, t.tenant)
		}
		if types, err := columnTypes(ctx, db, t.name, cols); err != nil {
			errs = append(errs, err)
		} else if t.tenant != "" && !textAffinity(types[t.tenant]) {
			errs = append(errs, fmt.Errorf("ownership: %s.%s holds the tenant, so it must be declared TEXT (its type is %q): with numeric affinity SQLite would store tenants such as 100 and 0100 as the same value", t.name, t.tenant, types[t.tenant]))
		} else if t.tenant != "" {
			if err := plainTenantColumn(ctx, db, t.name, t.tenant); err != nil {
				errs = append(errs, err)
			}
		}
		p.tables[t.name] = t
		idColumns.Store(t.name, t.id)
		tenantColumns.Store(t.name, t.tenant)
		if t.baseline {
			baselineColumns.Store(t.name, t.tenant)
		} else {
			baselineColumns.Delete(t.name)
		}
	}
	for _, t := range p.tables {
		if t.parent == "" {
			continue
		}
		pt, ok := p.tables[t.parent]
		if !ok {
			errs = append(errs, fmt.Errorf("ownership: %s is declared a child of %s, which records in app.yaml does not declare", t.name, t.parent))
			continue
		}
		if err := foreignKey(ctx, db, t, pt); err != nil {
			errs = append(errs, err)
		}
		parentTables.Store(t.name, t.parent)
		seen := map[string]bool{t.name: true}
		for at := p.tables[t.parent]; at.parent != ""; at = p.tables[at.parent] {
			if seen[at.name] {
				errs = append(errs, fmt.Errorf("ownership: child_of makes a loop through %s", at.name))
				break
			}
			seen[at.name] = true
		}
	}
	for _, u := range unrestricted() {
		if _, ok := p.tables[u.Table]; !ok {
			errs = append(errs, fmt.Errorf("ownership: Unrestricted names %s, which records in app.yaml does not declare", u.Table))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if m.Tenanted() {
		// From now on the router takes the tenant from the verified
		// assertion on every gated route, and refuses any other mode.
		gateway.RequireTenancy()
	}
	return p, nil
}

// foreignKey requires the child table's parent column to reference the
// parent's key. Without it, a child left behind when its parent is deleted
// would belong to the next record given that key, which SQLite reuses.
func foreignKey(ctx context.Context, db *sql.DB, t, pt table) error {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_list(?) WHERE "from" = ? AND "table" = ? AND ("to" = ? OR "to" IS NULL)`,
		t.name, t.parentCol, pt.name, pt.id).Scan(&n)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("ownership: %s.%s must reference %s(%s), such as %s INTEGER NOT NULL REFERENCES %s(%s) ON DELETE CASCADE, so that a deleted %s record never leaves its children to the next record given its key",
			t.name, t.parentCol, pt.name, pt.id, t.parentCol, pt.name, pt.id, pt.name)
	}
	return nil
}

// columnTypes checks that the table and every named column exist, and
// returns each column's declared type.
func columnTypes(ctx context.Context, db *sql.DB, tbl string, cols []string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, type FROM pragma_table_info(?)`, tbl)
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	for rows.Next() {
		var n, typ string
		if err := rows.Scan(&n, &typ); err != nil {
			rows.Close()
			return nil, err
		}
		have[n] = typ
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(have) == 0 {
		return nil, fmt.Errorf("ownership: records declares %s, but the database has no such table", tbl)
	}
	for _, c := range cols {
		if _, ok := have[c]; !ok {
			return nil, fmt.Errorf("ownership: records declares %s.%s, but the table has no such column", tbl, c)
		}
	}
	return have, nil
}

// plainTenantColumn refuses a tenant column that compares with a collation
// other than BINARY, under which two different tenants could compare equal
// (NOCASE makes Alpha equal alpha, RTRIM makes "alpha " equal alpha), and a
// generated or hidden column, whose value could be computed from a column
// a request writes. The collation is asked of SQLite itself, through an
// index built inside a transaction that is always rolled back, so nothing
// in the table's CREATE statement, comments included, can mislead it.
func plainTenantColumn(ctx context.Context, db *sql.DB, tbl, col string) error {
	var hidden int
	if err := db.QueryRowContext(ctx, `SELECT hidden FROM pragma_table_xinfo(?) WHERE name = ?`, tbl, col).Scan(&hidden); err != nil {
		return err
	}
	if hidden != 0 {
		return fmt.Errorf("ownership: %s.%s holds the tenant, so it must be an ordinary column, not a generated or hidden one", tbl, col)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // the probe is never kept
	const probe = "kit_tenant_collation_probe"
	// WHERE 0 makes the index partial and empty: SQLite still scans the
	// table to evaluate it, but sorts and writes no entries, so the write
	// lock is held only briefly, even on a large table while another
	// release shares the database.
	if _, err := tx.ExecContext(ctx, `CREATE INDEX `+q(probe)+` ON `+q(tbl)+`(`+q(col)+`) WHERE 0`); err != nil {
		return fmt.Errorf("ownership: checking the collation of %s.%s: %w", tbl, col, err)
	}
	var coll string
	if err := tx.QueryRowContext(ctx, `SELECT coll FROM pragma_index_xinfo(?) WHERE name = ?`, probe, col).Scan(&coll); err != nil {
		return fmt.Errorf("ownership: checking the collation of %s.%s: %w", tbl, col, err)
	}
	if !strings.EqualFold(coll, "BINARY") {
		return fmt.Errorf("ownership: %s.%s holds the tenant, so it must compare exactly (its collation is %s): under another collation two different tenants could compare as equal", tbl, col, coll)
	}
	return nil
}

// textAffinity reports whether a column declared with this type has TEXT
// affinity, by SQLite's rules: a type containing INT has INTEGER affinity,
// and otherwise one containing CHAR, CLOB or TEXT has TEXT affinity.
func textAffinity(declared string) bool {
	t := strings.ToUpper(declared)
	if strings.Contains(t, "INT") {
		return false
	}
	return strings.Contains(t, "CHAR") || strings.Contains(t, "CLOB") || strings.Contains(t, "TEXT")
}

func q(name string) string { return `"` + name + `"` }

func (p *Policy) table(name string) (table, error) {
	if p == nil {
		return table{}, errors.New("ownership: the policy is nil; build it with ownership.New")
	}
	t, ok := p.tables[name]
	if !ok {
		return table{}, fmt.Errorf("%w: %s", ErrUndeclared, name)
	}
	return t, nil
}

// reach is how far a person reaches into a table under one rule.
type reach int

const (
	none reach = iota
	own
	all
)

// holds reports whether the identity holds role for the purposes of a
// record mode. A person must be signed in. A break-glass card holds a role
// only when the role is one of the app's card roles and is the card's one
// role, so a card never passes on the user role or a person's role.
func (p *Policy) holds(id gateway.Identity, role string) bool {
	if id.IsCard() {
		return p.cardRoles[role] && len(id.Roles) == 1 && id.Roles[0] == role
	}
	return id.Named() && id.HasRole(role)
}

func (p *Policy) reach(r rule, id gateway.Identity) reach {
	switch r.kind {
	case manifest.ModePublic:
		return all
	case manifest.ModeRole, manifest.ModeOnBehalf:
		if p.holds(id, r.role) {
			return all
		}
	case manifest.ModeManaged:
		if p.holds(id, r.role) {
			return all
		}
		if id.Named() {
			return own
		}
	case manifest.ModePrivate:
		if id.Named() {
			return own
		}
	}
	return none
}

// The operations the mutation build can switch off one at a time, by the
// names cmd/kitmutate gives them. Read and Edit are Action.String.
const (
	opCreate = "create"
	opList   = "list"
	opRole   = "role"
	// opParent is a child table's link to its parent: switched off, a
	// child record is reached under its own rule alone, whoever may reach
	// the record it belongs to.
	opParent = "parent"
	// opTenant switches off only the tenant condition, on every operation
	// and every parent up a child table's chain.
	opTenant = "tenant"
)

// decide returns how far the person reaches under the rule, and how far the
// mutation build lets them reach instead. Outside that build the two are
// always the same. Switching off the role check lets every signed-in person
// reach as a holder of the role would.
func (p *Policy) decide(t table, op string, r rule, who gateway.Identity) (held, used reach) {
	held = p.reach(r, who)
	used = held
	switch {
	case switchedOff(t.name, op):
		used = all
	case switchedOff(t.name, opRole) && who.Named() && (r.kind == manifest.ModeRole || r.kind == manifest.ModeManaged):
		used = all
	}
	return held, used
}

// scoped reports whether the tenant condition applies to an operation:
// always outside the mutation build, and in it unless the run switched off
// the tenant condition, the operation, or every check on the table, as an
// app that forgot the check would.
func scoped(t table, op string) bool {
	return t.tenant == "" || !(switchedOff(t.name, opTenant) || switchedOff(t.name, op))
}

// linked reports whether a child table's link to its parent applies: always
// outside the mutation build, and in it unless the run switched off the link
// or every check on the table.
func linked(t table) bool {
	return t.parent == "" || !switchedOff(t.name, opParent)
}

// widened reports, in the mutation build only, whether a record matching
// where is reachable under the condition used but not under the condition
// held: that is, whether switching the check off changed what the person
// could reach. The two conditions are the check's own, so a flagged record
// that the reader may see anyway is never counted. COALESCE treats a NULL
// flag as not flagged, as the check does.
func (p *Policy) widened(ctx context.Context, t table, used, held cond, where string, whereArgs ...any) bool {
	uc, rc := used.on(q(t.name)), held.on(q(t.name))
	args := append(append(append([]any(nil), whereArgs...), used.args...), held.args...)
	var n int
	err := p.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+q(t.name)+" WHERE "+where+
		" AND COALESCE(("+uc+"), 0) AND NOT COALESCE(("+rc+"), 0))", args...).Scan(&n)
	// An error counts as widened, so that kitmutate never calls a check
	// redundant because it could not tell.
	return err != nil || n == 1
}

// identity is the gateway's identity, or the zero Identity on a public or
// webhook route, which names nobody and holds no role. Its tenant is the
// team the kit verified (package verified) and never the Tenant field the
// context's identity carries: gateway.WithIdentity is public, so that field
// can be set to anything. An identity that names a tenant the context has
// not verified, or one that is not a tenant identifier, names no team, and
// so it can never match a row stored under a team.
func identity(ctx context.Context) gateway.Identity {
	id, _ := gateway.From(ctx)
	// The person comes from the verified value as well: an identity built
	// by app code names an address and roles that nothing checked.
	id.Email, id.Roles = "", nil
	if email, roles, ok := verified.Person(ctx); ok {
		id.Email, id.Roles = email, roles
	}
	team, ok := verified.Team(ctx)
	switch {
	case !ok || !gateway.ValidTenant(team):
		id.Tenant = ""
	case id.Tenant != "" && id.Tenant != team:
		id.Tenant = ""
	default:
		id.Tenant = team
	}
	return id
}

// self stands for the name the statement gives the table a condition is
// for. Every condition is built with it, and Where and WhereAs put in the
// table's name or the statement's alias. No name app.yaml declares can hold
// it, because manifest.SQLiteName allows lower-case letters, digits and the
// underscore only.
const self = "\x00self\x00"

// cond is an SQL condition with its arguments. Column names are validated
// by the manifest and quoted. The table the condition is for is written as
// self; a parent table, inside the condition's EXISTS, by its own name.
type cond struct {
	sql  string
	args []any
	// chain lists the parent tables the condition names, which a statement
	// must not use as the table's alias.
	chain []string
}

// on returns the condition with the table written as qual.
func (c cond) on(qual string) string { return strings.ReplaceAll(c.sql, self, qual) }

// condition is the SQL condition for a reach on the table's own columns.
func condition(t table, r reach, email string) cond {
	switch r {
	case all:
		return cond{sql: "1"}
	case own:
		return cond{sql: self + "." + q(t.owner) + " = ?", args: []any{email}}
	}
	return cond{sql: "0"}
}

// readCondition is the condition for reading under the table's read mode:
// the reach, widened to every flagged record when the table declares a
// read flag. Only the exact value 1 flags a record, so NULL, 0 and any text
// leave it under the read mode.
func readCondition(t table, r reach, email string) cond {
	c := condition(t, r, email)
	if t.flag == "" || r == all {
		return c
	}
	c.sql = "(" + c.sql + " OR " + self + "." + q(t.flag) + " = 1)"
	return c
}

// reachCondition is readCondition for reading and condition for changing.
func reachCondition(t table, read bool, r reach, email string) cond {
	if read {
		return readCondition(t, r, email)
	}
	return condition(t, r, email)
}

// tenantCondition confines a table's rows to the person's tenant, and on
// reading to the shared baseline as well when the table declares one. A
// person with no tenant reaches only the baseline, on reading, and nothing
// else. Its sql is "" for a table without tenancy.
func tenantCondition(t table, read bool, tenant string) cond {
	if t.tenant == "" {
		return cond{}
	}
	col := self + "." + q(t.tenant)
	switch {
	case tenant != "" && read && t.baseline:
		return cond{sql: "(" + col + " = ? OR " + col + " IS NULL)", args: []any{tenant}}
	case tenant != "":
		return cond{sql: col + " = ?", args: []any{tenant}}
	case read && t.baseline:
		return cond{sql: col + " IS NULL"}
	}
	return cond{sql: "0"}
}

// fullCondition is the condition for reading or changing the table's
// records: the reach on its own columns, and for a child table, while link
// holds, a parent record that the person may read (to read the child) or
// change (to change it), decided by the parent's own rules all the way up.
// While inTenant holds, the whole condition is confined to the person's
// tenant, at every level of the chain; the tenant condition comes first and
// is joined with AND inside one outer pair of parentheses, so neither a
// read flag nor a role reaches past it. A table without tenancy gets the
// same condition, byte for byte, as an app that declares none.
func (p *Policy) fullCondition(t table, read bool, r reach, who gateway.Identity, link, inTenant bool) cond {
	c := p.linkedCondition(t, read, r, who, link, inTenant)
	if !inTenant {
		return c
	}
	tc := tenantCondition(t, read, who.Tenant)
	if tc.sql == "" {
		return c
	}
	return cond{sql: "(" + tc.sql + " AND (" + c.sql + "))", args: append(tc.args, c.args...), chain: c.chain}
}

// linkedCondition is fullCondition without the table's own tenant
// condition.
func (p *Policy) linkedCondition(t table, read bool, r reach, who gateway.Identity, link, inTenant bool) cond {
	c := reachCondition(t, read, r, who.Email)
	if t.parent == "" || !link {
		return c
	}
	pt := p.tables[t.parent]
	pc := p.fullCondition(pt, read, p.reach(pt.rule(actionFor(read)), who), who, true, inTenant)
	pq := q(pt.name)
	c.sql = "(" + c.sql + ") AND EXISTS (SELECT 1 FROM " + pq + " WHERE " + pq + "." + q(pt.id) + " = " + self + "." + q(t.parentCol) +
		" AND (" + pc.on(pq) + "))"
	c.args = append(append([]any(nil), c.args...), pc.args...)
	c.chain = append([]string{pt.name}, pc.chain...)
	return c
}

func actionFor(read bool) Action {
	if read {
		return Read
	}
	return Edit
}

func (t table) rule(a Action) rule {
	if a == Read {
		return t.read
	}
	return t.change
}

// Check decides whether the signed-in person may take action on the record
// whose primary key is id, and returns a Grant for it. It answers
// ErrNotFound when the record is absent and when the person may not reach
// it, from the same single query, so the two cannot be told apart.
//
// On a child table (child_of in app.yaml) the person must also be able to
// read the record's parent, to read the record, or change the parent, to
// change it; the same single query checks both.
//
// The Grant carries the record's key as the database holds it; the store
// uses that, never the value from the request.
func (p *Policy) Check(ctx context.Context, tableName string, id any, a Action) (Grant, error) {
	if a != Read && a != Edit {
		return Grant{}, fmt.Errorf("ownership: Check takes ownership.Read or ownership.Edit, not %v", a)
	}
	t, err := p.table(tableName)
	if err != nil {
		return Grant{}, err
	}
	who := identity(ctx)
	op := a.String()
	held, used := p.decide(t, op, t.rule(a), who)
	link, inTenant := linked(t), scoped(t, op)
	c := p.fullCondition(t, a == Read, used, who, link, inTenant)
	idCond := q(t.name) + "." + q(t.id) + " = ?"
	query := "SELECT " + q(t.name) + "." + q(t.id) + " FROM " + q(t.name) +
		" WHERE " + idCond + " AND (" + c.on(q(t.name)) + ") LIMIT 1"
	var key any
	err = p.db.QueryRowContext(ctx, query, append([]any{id}, c.args...)...).Scan(&key)
	p.note(ctx, t, op, who, held, used, link, inTenant, a == Read, idCond, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	return Grant{table: t.name, idCol: t.id, id: key, action: a, cond: c, checked: true}, nil
}

// note tells the mutation build that a check was reached, and whether
// switching it off let the person reach a record the check would have
// refused. A child table's link to its parent is noted as its own operation.
// Outside the mutation build it does nothing.
func (p *Policy) note(ctx context.Context, t table, op string, who gateway.Identity, held, used reach, link, inTenant, read bool, where string, whereArgs ...any) {
	p.noteUnder(ctx, t, op, who, held, used, link, inTenant, read, nil, where, whereArgs...)
}

// noteUnder is note for a list read through VisibleUnder, when under is
// the parent's Grant: each check is then judged twice, over the records
// under the parent the Grant names, which is what the person reaches, and
// over the whole table. A check whose switching off widened the person's
// reach over the whole table only is noted with the parent, and
// cmd/kitmutate reports it as guarded by the parent's own check.
func (p *Policy) noteUnder(ctx context.Context, t table, op string, who gateway.Identity, held, used reach, link, inTenant, read bool, under *Grant, where string, whereArgs ...any) {
	if !mutationBuild {
		return
	}
	full := p.fullCondition(t, read, held, who, true, true)
	judge := func(off bool, c cond) (bool, string) {
		if !off {
			return false, ""
		}
		if under == nil {
			return p.widened(ctx, t, c, full, where, whereArgs...), ""
		}
		if p.widened(ctx, t, c, full, q(t.name)+"."+q(t.parentCol)+" = ?", under.id) {
			return true, ""
		}
		if p.widened(ctx, t, c, full, where, whereArgs...) {
			return false, under.table + ":" + under.action.String()
		}
		return false, ""
	}
	w, pg := judge(held != used || !inTenant, p.fullCondition(t, read, used, who, true, inTenant))
	noteMutationUnder(t.name, op, who, w, pg)
	if t.parent != "" {
		w, pg := judge(!link, p.fullCondition(t, read, used, who, false, true))
		noteMutationUnder(t.name, opParent, who, w, pg)
	}
	if t.tenant != "" {
		w, pg := judge(!inTenant, p.fullCondition(t, read, used, who, link, false))
		noteMutationUnder(t.name, opTenant, who, w, pg)
	}
}

// Create decides whether the person may add a record to the table, under
// its create mode (app.yaml's create, or its change mode), and returns a
// Grant whose Owner is the person's address. The store stores that address
// as the owner, never one from the request. It answers ErrNotFound when the
// person may not add one: private and managed need a signed-in person.
//
// Under create: public anyone who may open the page may add a record, and
// the Grant's Owner is "" for a visitor who is not signed in, a device on the
// network or a break-glass card. A suggestion box whose suggestions only
// moderators read declares create: public with read and change
// role:moderator, and needs no Unrestricted.
//
// A record of a child table is added with CreateUnder, which also checks
// the parent; Create refuses a child table.
func (p *Policy) Create(ctx context.Context, tableName string) (Grant, error) {
	t, err := p.table(tableName)
	if err != nil {
		return Grant{}, err
	}
	if t.parent != "" {
		return Grant{}, fmt.Errorf("ownership: %s is a child of %s; add its records with CreateUnder, which checks the %s record they belong to", t.name, t.parent, t.parent)
	}
	return p.create(ctx, t)
}

// create decides the table's own create rule.
func (p *Policy) create(ctx context.Context, t table) (Grant, error) {
	who := identity(ctx)
	ok := false
	switch t.create.kind {
	case manifest.ModePublic:
		ok = true
	case manifest.ModeRole, manifest.ModeOnBehalf:
		ok = p.holds(who, t.create.role)
	case manifest.ModePrivate, manifest.ModeManaged:
		ok = who.Named()
	}
	used := ok || switchedOff(t.name, opCreate) ||
		(switchedOff(t.name, opRole) && (t.create.kind == manifest.ModeRole || t.create.kind == manifest.ModeOnBehalf) && who.Named())
	noteMutation(t.name, opCreate, who, used && !ok)
	if !used {
		return Grant{}, ErrNotFound
	}
	if err := p.inTenant(t, opCreate, who); err != nil {
		return Grant{}, err
	}
	return createGrant(t, who.Email, who.Email, who.Tenant, nil), nil
}

// inTenant refuses to add a record to a tenanted table for a person the
// gateway names no tenant for, with ErrNotFound: the record would belong to
// no tenant, or on a baseline table to every tenant. The mutation build
// lets it through when the run switched off the tenant condition or the
// create check.
func (p *Policy) inTenant(t table, op string, who gateway.Identity) error {
	if t.tenant == "" || who.Tenant != "" {
		return nil
	}
	off := !scoped(t, op)
	noteMutation(t.name, opTenant, who, off)
	if off {
		return nil
	}
	return ErrNotFound
}

// CreateUnder decides whether the person may add a record to a child table
// under the parent record whose key is parentID, and returns a Grant whose
// Owner is the person's address and whose Parent is the parent's key as the
// database holds it. The person must be able to change the parent record,
// and must pass the child table's own create mode when app.yaml gives one.
// It answers ErrNotFound when the parent is absent or the person may not
// add to it, from the same single query, so the two cannot be told apart.
//
// The store stores Parent as the record's parent, never a key from the
// request. To check the parent again in the statement that adds the record,
// build it from Under:
//
//	under, args, err := g.Under("comments")
//	res, err := db.ExecContext(ctx, `INSERT INTO comments(request_id, author_email, body)
//		SELECT requests.id, ?, ? FROM requests WHERE `+under, append([]any{owner, body}, args...)...)
//	err = ownership.Changed(res, err)
func (p *Policy) CreateUnder(ctx context.Context, tableName string, parentID any) (Grant, error) {
	t, err := p.table(tableName)
	if err != nil {
		return Grant{}, err
	}
	if t.parent == "" {
		return Grant{}, fmt.Errorf("ownership: %s is not a child table; add its records with Create", t.name)
	}
	pt := p.tables[t.parent]
	who := identity(ctx)
	parent, perr := p.Check(ctx, pt.name, parentID, Edit)
	if perr != nil && !errors.Is(perr, ErrNotFound) {
		return Grant{}, perr
	}
	// In the mutation build, with the link switched off, the record is
	// added under whichever parent the request names, if it exists.
	bypassed := false
	if perr != nil && switchedOff(t.name, opParent) {
		var key any
		if err := p.db.QueryRowContext(ctx, "SELECT "+q(pt.id)+" FROM "+q(pt.name)+" WHERE "+q(pt.id)+" = ?", parentID).Scan(&key); err == nil {
			parent, perr, bypassed = Everyone{table: pt.name}.Grant(key, Edit), nil, true
			parent.idCol = pt.id
		}
	}
	if perr != nil {
		noteMutation(t.name, opParent, who, false)
		return Grant{}, perr
	}
	g, err := p.create(ctx, t)
	noteMutation(t.name, opParent, who, bypassed && err == nil)
	if err != nil {
		return Grant{}, err
	}
	g.under = &parent
	return g, nil
}

// Visible returns the Scope of the table's records the signed-in person may
// read, for a list, a count or an export. Pass it to the store, which adds
// its condition to the query's WHERE clause. On a child table the scope
// holds only records whose parent the person may read.
func (p *Policy) Visible(ctx context.Context, tableName string) (Scope, error) {
	t, err := p.table(tableName)
	if err != nil {
		return Scope{}, err
	}
	who := identity(ctx)
	held, used := p.decide(t, opList, t.read, who)
	link, inTenant := linked(t), scoped(t, opList)
	c := p.fullCondition(t, true, used, who, link, inTenant)
	p.note(ctx, t, opList, who, held, used, link, inTenant, true, "1")
	return Scope{table: t.name, cond: c}, nil
}

// VisibleUnder returns the Scope of a child table's records under one
// parent record that the person may read: Visible's scope, narrowed in its
// own condition to the records whose parent column holds the key of the
// record parent names. parent must be a Grant from Check on the child's
// parent table, with Read or Edit; any other Grant, including one from
// Unrestricted, Create or CreateUnder, is refused with an error. Use it for
// a parent's page that lists the records under it:
//
//	g, err := own.Check(ctx, "requests", id, ownership.Read)
//	comments, err := own.VisibleUnder(ctx, "comments", g)
//	cond, args, err := comments.Where("comments")
//	rows, err := db.QueryContext(ctx, `SELECT body FROM comments WHERE `+cond+` ORDER BY id`, args...)
//
// Because the parent's key is part of the scope, cmd/kitmutate can prove
// that the parent's check confines the list, and reports a child's check
// that the parent's grant already covers as guarded by the parent rather
// than missed, provided switching off the parent's own check is caught. A
// list built from Visible with the app's own "AND request_id = ?" cannot be
// proved this way.
func (p *Policy) VisibleUnder(ctx context.Context, tableName string, parent Grant) (Scope, error) {
	t, err := p.table(tableName)
	if err != nil {
		return Scope{}, err
	}
	if t.parent == "" {
		return Scope{}, fmt.Errorf("ownership: %s is not a child table; list its records with Visible", t.name)
	}
	if parent.table != t.parent || !parent.checked || (parent.action != Read && parent.action != Edit) {
		return Scope{}, fmt.Errorf("ownership: VisibleUnder(%q) needs the Grant from Check on the %s record, with ownership.Read or ownership.Edit", t.name, t.parent)
	}
	who := identity(ctx)
	held, used := p.decide(t, opList, t.read, who)
	link, inTenant := linked(t), scoped(t, opList)
	c := p.fullCondition(t, true, used, who, link, inTenant)
	c = cond{sql: "(" + c.sql + ") AND " + self + "." + q(t.parentCol) + " = ?", args: append(append([]any(nil), c.args...), parent.id), chain: c.chain}
	p.noteUnder(ctx, t, opList, who, held, used, link, inTenant, true, &parent, "1")
	return Scope{table: t.name, cond: c}, nil
}

// Grant is the proof that a person may take one action on one record, or
// add one record. Only Check, Create, CreateUnder and an Unrestricted value
// make a valid Grant; the zero Grant allows nothing.
type Grant struct {
	table  string
	idCol  string
	id     any
	action Action
	owner  string
	// cond is the reach condition Check decided the grant under, which
	// Where repeats inside the statement that uses it.
	cond cond
	// under is the Grant to change the parent record, for a Grant from
	// CreateUnder.
	under *Grant
	// by is the address of the person who asked to add the record, for a
	// Grant from Create, CreateUnder or CreateOnBehalf; "" from
	// Unrestricted.
	by string
	// tenant is the tenant to store in a new record, for a Grant that adds
	// one to a tenanted table. noTenant marks a Grant from CreateFor or
	// CreateUnderFor on a tenanted table, which names no tenant and so
	// allows nothing: every accessor answers ErrNoTenant.
	tenant   string
	noTenant bool
	// checked marks a Grant from Check, the only kind VisibleUnder takes.
	checked bool
}

// Record returns the key of the record the Grant allows, provided the Grant
// is for this table and action. A store function that only reads may use the
// key in its SQL. A function that changes the record uses Where instead,
// which also repeats the ownership rule inside the statement.
func (g Grant) Record(tableName string, need Action) (any, error) {
	if g.table == "" || g.table != tableName || g.action != need || need == create {
		return nil, ErrNoGrant
	}
	return g.id, nil
}

// Where returns the condition for the statement that reads or changes the
// record the Grant allows, with its arguments, provided the Grant is for
// this table and action. The condition names the record's key and repeats
// the rule Check decided under, so the database applies both in the same
// statement:
//
//	cond, args, err := g.Where("drafts", ownership.Edit)
//	res, err := db.ExecContext(ctx, `UPDATE drafts SET body = ? WHERE `+cond, append([]any{body}, args...)...)
//	err = ownership.Changed(res, err)
//
// A record whose owner changed after Check, or which was deleted, then
// matches no row, and Changed answers ErrNotFound, as Check would have. Use
// Where for every change. Record alone leaves a gap between the check and
// the write in which the record can pass to someone else.
//
// The condition names the table's columns as "table"."column". A statement
// that gives the table another name, such as FROM drafts d, uses WhereAs.
func (g Grant) Where(tableName string, need Action) (string, []any, error) {
	return g.WhereAs(tableName, need, tableName)
}

// WhereAs is Where for a statement that gives the table another name, such
// as FROM drafts d or UPDATE drafts AS d: the condition names the table's
// columns as "d"."column". alias must be a plain lower-case name, and not
// the name of a parent table the condition reaches.
func (g Grant) WhereAs(tableName string, need Action, alias string) (string, []any, error) {
	if _, err := g.Record(tableName, need); err != nil {
		return "", nil, err
	}
	if err := checkAlias(tableName, alias, g.cond.chain); err != nil {
		return "", nil, err
	}
	idCol := g.idCol
	if idCol == "" {
		v, ok := idColumns.Load(g.table)
		if !ok {
			return "", nil, fmt.Errorf("ownership: %s is not declared in a policy; build the policy with ownership.New before using the grant", g.table)
		}
		idCol = v.(string)
	}
	c := g.cond
	if c.sql == "" || switchedOff(g.table, g.action.String()) {
		c = cond{sql: "1"}
	}
	where := q(alias) + "." + q(idCol) + " = ? AND (" + c.on(q(alias)) + ")"
	return where, append([]any{g.id}, c.args...), nil
}

// createGrant builds every Grant that adds a record, so that what such a
// Grant carries is decided in one place. tenant is stored only for a
// tenanted table.
func createGrant(t table, owner, by, tenant string, under *Grant) Grant {
	if t.tenant == "" {
		tenant = ""
	}
	return Grant{table: t.name, action: create, owner: owner, by: by, under: under, tenant: tenant}
}

// checkAlias refuses an alias that is not a plain name, or that names a
// parent table the condition reaches inside its EXISTS, where it would be
// read as that table.
func checkAlias(tableName, alias string, chain []string) error {
	if !manifest.SQLiteName.MatchString(alias) {
		return fmt.Errorf("ownership: the alias %q for %s is not a plain lower-case name", alias, tableName)
	}
	for _, c := range chain {
		if c == alias {
			return fmt.Errorf("ownership: the alias %q for %s is the name of its parent table; choose another", alias, tableName)
		}
	}
	return nil
}

// Changed turns the result of a statement built with Grant.Where into the
// answer for the handler: the statement's own error, or ErrNotFound when it
// changed no row because the record had gone or passed to someone else.
func Changed(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Owner returns the address to store as a new record's owner, provided the
// Grant came from Create, CreateUnder, CreateOnBehalf, or Unrestricted's
// CreateFor or CreateUnderFor, for this table. From CreateOnBehalf it is the
// person named, not the person signed in. It is "" when the table's change mode is public or names a role and
// nobody is named, such as for a break-glass card.
func (g Grant) Owner(tableName string) (string, error) {
	if g.table == "" || g.table != tableName || g.action != create {
		return "", ErrNoGrant
	}
	if g.noTenant {
		return "", ErrNoTenant
	}
	return g.owner, nil
}

// Tenant returns the tenant to store in a new record's tenant column,
// provided the Grant adds a record to this table. It is the person's tenant
// as the gateway's signed assertion named it, never one from the request,
// and "" for a table without tenancy, whose store writes no tenant. Store it
// with the owner in the same INSERT. On a tenanted table it is never "": a
// Grant that would name no tenant answers ErrNoTenant, so a record can never
// be added to no tenant, or to a table's shared baseline, through a Grant.
func (g Grant) Tenant(tableName string) (string, error) {
	if _, err := g.Owner(tableName); err != nil {
		return "", err
	}
	col, ok := tenantColumns.Load(g.table)
	if !ok {
		return "", fmt.Errorf("ownership: %s is not declared in a policy; build the policy with ownership.New before using the grant", g.table)
	}
	if col.(string) == "" {
		return "", nil
	}
	if g.tenant == "" || !gateway.ValidTenant(g.tenant) {
		return "", ErrNoTenant
	}
	return g.tenant, nil
}

// Parent returns the key of the parent record to store with a new child
// record, as the database holds it, provided the Grant came from
// CreateUnder for this table.
func (g Grant) Parent(tableName string) (any, error) {
	if _, err := g.Owner(tableName); err != nil {
		return nil, err
	}
	if g.under == nil {
		return nil, ErrNoGrant
	}
	return g.under.id, nil
}

// Under returns the condition that checks the parent record again, with its
// arguments, provided the Grant came from CreateUnder for this table. It
// names the parent table by its own name, for an INSERT ... SELECT from the
// parent table (see CreateUnder); when the parent has passed to someone the
// person may not add under, the statement adds nothing and Changed answers
// ErrNotFound.
func (g Grant) Under(tableName string) (string, []any, error) {
	if _, err := g.Parent(tableName); err != nil {
		return "", nil, err
	}
	return g.under.Where(g.under.table, Edit)
}

// Scope is the part of a table a person may read. The zero Scope allows
// nothing.
//
// A Scope is for reading only: a list, a count or an export. Never build an
// UPDATE or DELETE from it. Its condition admits the records a person may
// read, which include another person's under a role and, on a table with a
// baseline, the shared baseline rows that no grant may change. Change one
// record with a Grant from Check(..., Edit) and Grant.Where. kitlint warns
// about a function that takes a Scope and changes rows.
type Scope struct {
	table string
	cond  cond
}

// Where returns the condition to add to a query's WHERE clause, with its
// arguments, provided the Scope is for this table. The condition names the
// table's columns as "table"."column":
//
//	cond, args, err := scope.Where("drafts")
//	rows, err := db.QueryContext(ctx, `SELECT id, body FROM drafts WHERE `+cond+` ORDER BY id DESC`, args...)
//
// A query that gives the table another name, such as FROM drafts d, uses
// WhereAs.
func (s Scope) Where(tableName string) (string, []any, error) {
	return s.WhereAs(tableName, tableName)
}

// WhereAs is Where for a query that gives the table another name, such as
// FROM drafts d JOIN people p ON ...: the condition names the table's
// columns as "d"."column". alias must be a plain lower-case name, and not
// the name of a parent table the condition reaches.
func (s Scope) WhereAs(tableName, alias string) (string, []any, error) {
	if s.table == "" || s.table != tableName || s.cond.sql == "" {
		return "", nil, ErrNoGrant
	}
	if err := checkAlias(tableName, alias, s.cond.chain); err != nil {
		return "", nil, err
	}
	return s.cond.on(q(alias)), append([]any(nil), s.cond.args...), nil
}

// Everyone is the right to reach every record in one table, for a stated
// reason. Unrestricted makes one.
type Everyone struct {
	table string
}

// Reason is one use of Unrestricted, for the generated records page.
type Reason struct {
	Table  string
	Reason string
}

var (
	regMu    sync.Mutex
	registry []Reason
	// idColumns maps each declared table to its key column, recorded by
	// New, so that a Grant from Unrestricted can build its Where.
	idColumns sync.Map
	// parentTables maps each child table to its parent, recorded by New,
	// for CreateUnderFor.
	parentTables sync.Map
	// tenantColumns maps each declared table to its tenant column, or ""
	// for a table without tenancy, recorded by New.
	tenantColumns sync.Map
	// baselineColumns maps each table with a shared baseline to its tenant
	// column, recorded by New.
	baselineColumns sync.Map
)

// Unrestricted returns the right to reach every record in the table, for
// work that genuinely reads across everyone, such as statistics or a
// scheduled email. On a tenanted table it reaches every tenant's records
// too, so its reason must say why the work crosses tenants. The reason is
// printed on the app's generated records
// page, so declare each one as a package-level variable, where it is
// registered when the program starts:
//
//	var allDrinks = ownership.Unrestricted("saveddrink", "The statistics page counts every saved drink, without names")
//
// kitlint warns about a call inside a function, whose reason the page
// would miss.
func Unrestricted(tableName, reason string) Everyone {
	reason = strings.TrimSpace(reason)
	if !manifest.SQLiteName.MatchString(tableName) {
		panic(fmt.Sprintf("ownership: Unrestricted: %q is not a table name", tableName))
	}
	if reason == "" || strings.ContainsAny(reason, "|\r\n") {
		panic("ownership: Unrestricted needs a one-line reason, which the records page publishes")
	}
	regMu.Lock()
	registry = append(registry, Reason{Table: tableName, Reason: reason})
	regMu.Unlock()
	return Everyone{table: tableName}
}

func unrestricted() []Reason {
	regMu.Lock()
	defer regMu.Unlock()
	out := append([]Reason(nil), registry...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Table < out[j].Table })
	return out
}

// Reasons returns every Unrestricted reason registered so far, sorted by
// table, for the records page.
func Reasons() []Reason { return unrestricted() }

// Scope returns a Scope covering every record in the table.
func (e Everyone) Scope() Scope {
	if e.table == "" {
		return Scope{}
	}
	return Scope{table: e.table, cond: cond{sql: "1"}}
}

// Grant returns a Grant for one record, whoever owns it, in any tenant. On
// a table with a shared baseline, a Grant to change a record never reaches
// a baseline row: the baseline changes only through the app's migrations
// or seed data.
func (e Everyone) Grant(id any, a Action) Grant {
	if e.table == "" || (a != Read && a != Edit) {
		return Grant{}
	}
	g := Grant{table: e.table, id: id, action: a}
	if a == Edit {
		if col, _ := baselineColumns.Load(e.table); col != nil && col.(string) != "" {
			g.cond = cond{sql: self + "." + q(col.(string)) + " IS NOT NULL"}
		}
	}
	return g
}

// ScopeIn returns a Scope covering every record of one tenant in the table,
// and on a table with a shared baseline the baseline too, for work done for
// one tenant outside a request, such as a job (jobs.Job.Tenant). Unlike
// Scope, it never reaches another tenant's records. A tenant that is not a
// tenant identifier gives a Scope that admits nothing. On a table without
// tenancy it is Scope.
func (e Everyone) ScopeIn(tenant string) Scope {
	if e.table == "" {
		return Scope{}
	}
	c, ok := e.inTenant(tenant, true)
	if !ok {
		return Scope{table: e.table, cond: cond{sql: "0"}}
	}
	return Scope{table: e.table, cond: c}
}

// GrantIn returns a Grant for one record of one tenant, whoever owns it, for
// work done for that tenant outside a request. A record of another tenant
// is never reached, and a Grant to change a record never reaches the shared
// baseline. A tenant that is not a tenant identifier gives a Grant that
// reaches nothing. On a table without tenancy it is Grant.
func (e Everyone) GrantIn(id any, a Action, tenant string) Grant {
	g := e.Grant(id, a)
	if g.table == "" {
		return g
	}
	c, ok := e.inTenant(tenant, a == Read)
	if !ok {
		g.cond = cond{sql: "0"}
		return g
	}
	if c.sql != "1" {
		g.cond = c
	}
	return g
}

// inTenant is the condition confining the table to tenant: "1" on a table
// without tenancy, and false when the tenant is not a tenant identifier.
func (e Everyone) inTenant(tenant string, read bool) (cond, bool) {
	col, _ := tenantColumns.Load(e.table)
	c, _ := col.(string)
	if c == "" {
		return cond{sql: "1"}, col != nil
	}
	if !gateway.ValidTenant(tenant) {
		return cond{}, false
	}
	_, baseline := baselineColumns.Load(e.table)
	return tenantCondition(table{tenant: c, baseline: baseline}, read, tenant), true
}

// CreateFor returns a Grant to add a record owned by owner, such as one a
// webhook or a scheduled job adds for a named person. owner must be an
// address the gateway gave, never one from a form: a person who adds a
// record in someone else's name, such as an administrator recording a loan
// to a member, takes the Grant from Policy.CreateOnBehalf, under a table
// whose create mode is on_behalf:<role>. kitlint warns when CreateFor is
// given a value from the request. On such a table, the Grant's RecordedBy is
// "", because nobody in particular asked for the record; store a value that
// says so, such as the job's name, if the column must not be empty. An empty owner, or one
// with spaces or control characters, gives the zero Grant, which allows
// nothing: a record added by nobody in particular, such as an anonymous
// submission, comes from Create on a table whose create mode is public.
func (e Everyone) CreateFor(owner string) Grant {
	owner = strings.ToLower(strings.TrimSpace(owner))
	if e.table == "" || owner == "" || strings.IndexFunc(owner, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return Grant{}
	}
	return e.createGrant(owner, "", nil, false)
}

// CreateForTenant is CreateFor for a tenanted table: the Grant's Tenant is
// tenant, which must be a tenant identifier the app holds from its own
// data, such as the tenant a job ran for, never one from a request. A
// tenant that is not an identifier gives a Grant whose accessors answer
// ErrNoTenant. On a table without tenancy, tenant is ignored.
func (e Everyone) CreateForTenant(owner, tenant string) Grant {
	owner = strings.ToLower(strings.TrimSpace(owner))
	if e.table == "" || owner == "" || strings.IndexFunc(owner, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return Grant{}
	}
	return e.createGrant(owner, tenant, nil, true)
}

// createGrant builds an Unrestricted value's Grant to add a record. On a
// tenanted table a Grant without a valid tenant allows nothing, so a
// webhook or a command can never add a record that belongs to no tenant,
// or, on a baseline table, one every tenant would read.
func (e Everyone) createGrant(owner, tenant string, under *Grant, withTenant bool) Grant {
	g := Grant{table: e.table, action: create, owner: owner, under: under}
	col, _ := tenantColumns.Load(e.table)
	if c, _ := col.(string); c != "" {
		if withTenant && gateway.ValidTenant(tenant) {
			g.tenant = tenant
		} else {
			g.noTenant = true
		}
	}
	return g
}

// CreateUnderFor returns a Grant to add a record to a child table under the
// parent record whose key is parentKey, owned by owner, such as a comment a
// webhook or a scheduled job adds. parentKey must come from the app's own
// data, never from a request. owner follows CreateFor's rules, except that
// it may be "" when the child table has no owner column. The Grant's Under
// checks that the parent still exists. It is the zero Grant, which allows
// nothing, when the table is not a child table of a policy built by New.
// CreateFor on a child table gives a Grant without a parent, whose Parent
// and Under answer ErrNoGrant.
func (e Everyone) CreateUnderFor(parentKey any, owner string) Grant {
	owner = strings.ToLower(strings.TrimSpace(owner))
	pv, ok := parentTables.Load(e.table)
	if e.table == "" || !ok || parentKey == nil || strings.IndexFunc(owner, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return Grant{}
	}
	parent := Everyone{table: pv.(string)}.Grant(parentKey, Edit)
	return e.createGrant(owner, "", &parent, false)
}

// CreateUnderForTenant is CreateUnderFor for a tenanted child table: the
// Grant's Tenant is tenant, under CreateForTenant's rules, and its Under
// checks that the parent still exists and belongs to the same tenant.
func (e Everyone) CreateUnderForTenant(parentKey any, owner, tenant string) Grant {
	owner = strings.ToLower(strings.TrimSpace(owner))
	pv, ok := parentTables.Load(e.table)
	if e.table == "" || !ok || parentKey == nil || strings.IndexFunc(owner, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return Grant{}
	}
	parent := Everyone{table: pv.(string)}.Grant(parentKey, Edit)
	g := e.createGrant(owner, tenant, &parent, true)
	if pc, _ := tenantColumns.Load(parent.table); pc != nil && pc.(string) != "" && g.tenant != "" {
		parent.cond = cond{sql: self + "." + q(pc.(string)) + " = ?", args: []any{g.tenant}}
		g.under = &parent
	}
	return g
}
