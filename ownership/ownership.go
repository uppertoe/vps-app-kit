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
// Create, Visible and Grant.Where, is confined to the tenant that
// gateway.From names, before the owner and role rules apply. A record of
// another tenant answers ErrNotFound, exactly as a missing record does, to
// an administrator as to anyone else. A person the gateway names no tenant
// for reaches no tenant's records. Rows whose tenant column is NULL are a
// shared baseline when the table declares baseline: every tenant reads
// them, and no grant changes them. Unrestricted is the only way across
// tenants, and its reason is published.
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
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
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
	// tenant is the tenant column, or "" when the app declares no tenancy.
	tenant string
	// baseline is true when rows with a NULL tenant are a shared baseline
	// every tenant may read.
	baseline bool
}

// Policy holds the app's records declarations and its database.
type Policy struct {
	db        *sql.DB
	tables    map[string]table
	cardRoles map[string]bool
}

// SettingTenant names the server setting that an app declaring tenancy
// needs, set to "true", before New accepts its manifest. Set it only once
// the server's gateway sends Remote-Tenant and its guard snippets delete
// the copy a client sends: until then a client could name any tenant, so a
// forgotten change on the server is a refused start rather than an open
// one. Tests do not need it.
const SettingTenant = "GATEWAY_SENDS_TENANT"

// inTest reports whether the program is a test, which needs no setting.
var inTest = testing.Testing

// New builds the policy from app.yaml's records and checks it against the
// database: every declared table and column must exist, every tenant column
// must have TEXT affinity, and every table an Unrestricted value names must
// be declared. Call it after the migrations have run, so that a misspelt
// name stops the app at start-up. An app that declares tenancy also needs
// the SettingTenant setting, and New then tells the router to read the
// tenant (gateway.RequireTenancy), so the app has nothing else to set.
func New(ctx context.Context, db *sql.DB, m *manifest.Manifest) (*Policy, error) {
	guardMutation()
	if db == nil || m == nil {
		return nil, errors.New("ownership: New needs the database and the manifest")
	}
	if m.Tenanted() && !inTest() && os.Getenv(SettingTenant) != "true" {
		return nil, fmt.Errorf("ownership: app.yaml declares tenancy, so the app starts only once the server confirms that its gateway sends Remote-Tenant and its guard snippets delete the copy a client sends; then set %s=true", SettingTenant)
	}
	p := &Policy{db: db, tables: map[string]table{}, cardRoles: map[string]bool{}}
	for _, r := range m.Roles {
		if r.Card {
			p.cardRoles[r.Name] = true
		}
	}
	var errs []error
	for _, r := range m.Records {
		rk, rr, ok1 := manifest.ParseMode(r.Read)
		ck, cr, ok2 := manifest.ParseMode(r.Change)
		nk, nr, ok3 := manifest.ParseMode(r.CreateMode())
		if !ok1 || !ok2 || !ok3 {
			errs = append(errs, fmt.Errorf("ownership: %s has an invalid mode; load app.yaml with manifest.Parse", r.Table))
			continue
		}
		t := table{name: r.Table, id: r.IDColumn(), owner: r.Owner, read: rule{rk, rr}, change: rule{ck, cr}, flag: r.ReadFlag, create: rule{nk, nr},
			tenant: r.Tenant, baseline: r.Baseline}
		if m.Tenanted() != (t.tenant != "") {
			errs = append(errs, fmt.Errorf("ownership: %s must name a tenant column exactly when the app declares tenancy; load app.yaml with manifest.Parse", r.Table))
			continue
		}
		// The names are quoted into SQL. manifest.Parse has checked them;
		// a manifest built in code has not, so check them again here.
		if !manifest.SQLiteName.MatchString(t.name) || !manifest.SQLiteName.MatchString(t.id) ||
			(r.HasOwner() && !manifest.SQLiteName.MatchString(t.owner)) ||
			(t.flag != "" && !manifest.SQLiteName.MatchString(t.flag)) ||
			(t.tenant != "" && !manifest.SQLiteName.MatchString(t.tenant)) {
			errs = append(errs, fmt.Errorf("ownership: records names %q with a table or column that is not a plain lower-case SQLite name", r.Table))
			continue
		}
		cols := []string{t.id}
		if r.HasOwner() {
			cols = append(cols, t.owner)
		}
		if t.flag != "" {
			cols = append(cols, t.flag)
		}
		if t.tenant != "" {
			cols = append(cols, t.tenant)
		}
		types, err := columnTypes(ctx, db, t.name, cols)
		if err != nil {
			errs = append(errs, err)
		} else if t.tenant != "" && !textAffinity(types[t.tenant]) {
			errs = append(errs, fmt.Errorf("ownership: %s.%s holds the tenant, so it must be declared TEXT (its type is %q): with numeric affinity SQLite would store tenants such as 100 and 0100 as the same value", t.name, t.tenant, types[t.tenant]))
		}
		p.tables[t.name] = t
		idColumns.Store(t.name, t.id)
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
		// From now on the router reads the tenant on every gated route.
		gateway.RequireTenancy()
	}
	return p, nil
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
	case manifest.ModeRole:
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
	// opTenant switches off only the tenant condition, on every operation.
	opTenant = "tenant"
)

// decide returns how far the person reaches under the rule, and how far the
// mutation build lets them reach instead, with whether the tenant condition
// still applies. Outside that build the two are always the same and the
// tenant condition always applies. Switching off the role check lets every
// signed-in person reach as a holder of the role would. Switching off an
// operation drops its tenant condition too, as an app that forgot the check
// would; switching off the tenant check drops only that.
func (p *Policy) decide(t table, op string, r rule, who gateway.Identity) (held, used reach, scoped bool) {
	held = p.reach(r, who)
	used = held
	scoped = true
	switch {
	case switchedOff(t.name, op):
		used = all
		scoped = false
	case switchedOff(t.name, opRole) && who.Named() && (r.kind == manifest.ModeRole || r.kind == manifest.ModeManaged):
		used = all
	}
	if switchedOff(t.name, opTenant) {
		scoped = false
	}
	return held, used, scoped
}

// widened reports, in the mutation build only, whether a record matching
// where is reachable under used but not under held: that is, whether
// switching the check off changed what the person could reach. It uses the
// same conditions as the check, so a flagged record that the reader may see
// anyway is never counted. COALESCE treats a NULL flag as not flagged, as
// the check does.
func (p *Policy) widened(ctx context.Context, t table, read bool, held, used reach, scoped bool, who gateway.Identity, where string, whereArgs ...any) bool {
	uc, ua := reachCondition(t, read, used, who, scoped)
	rc, ra := reachCondition(t, read, held, who, true)
	args := append(append(append([]any(nil), whereArgs...), ua...), ra...)
	var n int
	err := p.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM "+q(t.name)+" WHERE "+where+
		" AND COALESCE(("+uc+"), 0) AND NOT COALESCE(("+rc+"), 0))", args...).Scan(&n)
	// An error counts as widened, so that kitmutate never calls a check
	// redundant because it could not tell.
	return err != nil || n == 1
}

// identity is the gateway's identity, or the zero Identity on a public or
// webhook route, which names nobody and holds no role.
func identity(ctx context.Context) gateway.Identity {
	id, _ := gateway.From(ctx)
	return id
}

// condition is the SQL condition for a reach, with its arguments. Column
// names are validated by the manifest and quoted.
func condition(t table, r reach, email string) (string, []any) {
	switch r {
	case all:
		return "1", nil
	case own:
		return q(t.name) + "." + q(t.owner) + " = ?", []any{email}
	}
	return "0", nil
}

// readCondition is the condition for reading under the table's read mode:
// the reach, widened to every flagged record when the table declares a
// read flag. Only the exact value 1 flags a record, so NULL, 0 and any text
// leave it under the read mode.
func readCondition(t table, r reach, email string) (string, []any) {
	cond, args := condition(t, r, email)
	if t.flag == "" || r == all {
		return cond, args
	}
	return "(" + cond + " OR " + q(t.name) + "." + q(t.flag) + " = 1)", args
}

// tenantCondition confines a table's rows to the person's tenant, and on
// reading to the shared baseline as well when the table declares one. A
// person with no tenant reaches only the baseline, on reading, and nothing
// else. It is "" for a table without tenancy.
func tenantCondition(t table, read bool, tenant string) (string, []any) {
	if t.tenant == "" {
		return "", nil
	}
	col := q(t.name) + "." + q(t.tenant)
	switch {
	case tenant != "" && read && t.baseline:
		return "(" + col + " = ? OR " + col + " IS NULL)", []any{tenant}
	case tenant != "":
		return col + " = ?", []any{tenant}
	case read && t.baseline:
		return col + " IS NULL", nil
	}
	return "0", nil
}

// reachCondition is readCondition for reading and condition for changing,
// inside the person's tenant when scoped. The tenant condition comes first
// and is joined with AND, so neither the read flag nor a role reaches past
// it.
func reachCondition(t table, read bool, r reach, who gateway.Identity, scoped bool) (string, []any) {
	var cond string
	var args []any
	if read {
		cond, args = readCondition(t, r, who.Email)
	} else {
		cond, args = condition(t, r, who.Email)
	}
	if !scoped {
		return cond, args
	}
	tc, ta := tenantCondition(t, read, who.Tenant)
	if tc == "" {
		return cond, args
	}
	return "(" + tc + " AND (" + cond + "))", append(ta, args...)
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
	held, used, scoped := p.decide(t, op, t.rule(a), who)
	cond, args := reachCondition(t, a == Read, used, who, scoped)
	idCond := q(t.name) + "." + q(t.id) + " = ?"
	query := "SELECT " + q(t.name) + "." + q(t.id) + " FROM " + q(t.name) +
		" WHERE " + idCond + " AND (" + cond + ") LIMIT 1"
	var key any
	err = p.db.QueryRowContext(ctx, query, append([]any{id}, args...)...).Scan(&key)
	noteMutation(t.name, op, who, (held != used || !scoped) && p.widened(ctx, t, a == Read, held, used, scoped, who, idCond, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, ErrNotFound
	}
	if err != nil {
		return Grant{}, err
	}
	return Grant{table: t.name, idCol: t.id, id: key, action: a, cond: cond, args: args}, nil
}

// Create decides whether the person may add a record to the table, under
// its create mode (app.yaml's create, or its change mode), and returns a
// Grant whose Owner is the person's address and, on a tenanted table, whose
// Tenant is the person's tenant. The store stores both, never values from
// the request. Nobody adds a record to a tenanted table without a tenant,
// so a visitor who is not signed in adds one only where the gateway names a
// tenant for them. The store stores that address
// as the owner, never one from the request. It answers ErrNotFound when the
// person may not add one: private and managed need a signed-in person.
//
// Under create: public anyone who may open the page may add a record, and
// the Grant's Owner is "" for a visitor who is not signed in, a device on the
// network or a break-glass card. A suggestion box whose suggestions only
// moderators read declares create: public with read and change
// role:moderator, and needs no Unrestricted.
func (p *Policy) Create(ctx context.Context, tableName string) (Grant, error) {
	t, err := p.table(tableName)
	if err != nil {
		return Grant{}, err
	}
	who := identity(ctx)
	ok := false
	switch t.create.kind {
	case manifest.ModePublic:
		ok = true
	case manifest.ModeRole:
		ok = p.holds(who, t.create.role)
	case manifest.ModePrivate, manifest.ModeManaged:
		ok = who.Named()
	}
	inTenant := t.tenant == "" || who.Tenant != ""
	used := ok || switchedOff(t.name, opCreate) ||
		(switchedOff(t.name, opRole) && t.create.kind == manifest.ModeRole && who.Named())
	usedTenant := inTenant || switchedOff(t.name, opCreate) || switchedOff(t.name, opTenant)
	noteMutation(t.name, opCreate, who, used && usedTenant && !(ok && inTenant))
	if !used || !usedTenant {
		return Grant{}, ErrNotFound
	}
	return Grant{table: t.name, action: create, owner: who.Email, tenant: who.Tenant, tenanted: t.tenant != ""}, nil
}

// Visible returns the Scope of the table's records the signed-in person may
// read, for a list, a count or an export. Pass it to the store, which adds
// its condition to the query's WHERE clause.
func (p *Policy) Visible(ctx context.Context, tableName string) (Scope, error) {
	t, err := p.table(tableName)
	if err != nil {
		return Scope{}, err
	}
	who := identity(ctx)
	held, used, scoped := p.decide(t, opList, t.read, who)
	cond, args := reachCondition(t, true, used, who, scoped)
	noteMutation(t.name, opList, who, (held != used || !scoped) && p.widened(ctx, t, true, held, used, scoped, who, "1"))
	return Scope{table: t.name, cond: cond, args: args}, nil
}

// Grant is the proof that a person may take one action on one record, or
// add one record. Only Check, Create and an Unrestricted value make a valid
// Grant; the zero Grant allows nothing.
type Grant struct {
	table  string
	idCol  string
	id     any
	action Action
	owner  string
	// tenant is the tenant a new record belongs to, and tenanted whether
	// its table keeps records apart for each tenant, for a Grant to add a
	// record. Both come from the policy, so the Grant itself says whether
	// the store must write a tenant.
	tenant   string
	tenanted bool
	// cond and args are the reach condition Check decided the grant
	// under, which Where repeats inside the statement that uses it.
	cond string
	args []any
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
// The condition names the table's columns as "table"."column", so the
// statement must not give the table another name.
func (g Grant) Where(tableName string, need Action) (string, []any, error) {
	if _, err := g.Record(tableName, need); err != nil {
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
	cond := g.cond
	if cond == "" {
		cond = "1"
	}
	if switchedOff(g.table, g.action.String()) {
		cond = "1"
	}
	where := q(g.table) + "." + q(idCol) + " = ? AND (" + cond + ")"
	return where, append([]any{g.id}, g.args...), nil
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
// Grant came from Create (or Policy.CreateFor) for this table. It
// is "" when the table's change mode is public or names a role and nobody
// is named, such as for a break-glass card.
func (g Grant) Owner(tableName string) (string, error) {
	if g.table == "" || g.table != tableName || g.action != create {
		return "", ErrNoGrant
	}
	return g.owner, nil
}

// Tenant returns the tenant to store in a new record's tenant column,
// provided the Grant came from Create or Policy.CreateFor for this table. It
// is the person's tenant as the gateway named it, never one from the
// request, and "" for a table without tenancy, whose store writes no
// tenant. Store it with the owner in the same INSERT.
func (g Grant) Tenant(tableName string) (string, error) {
	if g.table == "" || g.table != tableName || g.action != create {
		return "", ErrNoGrant
	}
	if g.tenanted && g.tenant == "" {
		return "", ErrNoTenant
	}
	return g.tenant, nil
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
	cond  string
	args  []any
}

// Where returns the condition to add to a query's WHERE clause, with its
// arguments, provided the Scope is for this table. The condition names the
// table's columns as "table"."column", so the query must not give the table
// another name.
//
//	cond, args, err := scope.Where("drafts")
//	rows, err := db.QueryContext(ctx, `SELECT id, body FROM drafts WHERE `+cond+` ORDER BY id DESC`, args...)
func (s Scope) Where(tableName string) (string, []any, error) {
	if s.table == "" || s.table != tableName || s.cond == "" {
		return "", nil, ErrNoGrant
	}
	return s.cond, append([]any(nil), s.args...), nil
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
)

// Unrestricted returns the right to reach every record in the table, for
// work that genuinely reads across everyone, such as statistics or a
// scheduled email. On a tenanted table it reaches every tenant's records
// too, so its reason must say why the work crosses tenants. The reason is printed on the app's generated records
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
	return Scope{table: e.table, cond: "1"}
}

// Grant returns a Grant for one record, whoever owns it.
func (e Everyone) Grant(id any, a Action) Grant {
	if e.table == "" || (a != Read && a != Edit) {
		return Grant{}
	}
	return Grant{table: e.table, id: id, action: a}
}

// CreateFor returns a Grant to add a record owned by owner, from the right
// to reach every record in the table, such as one a webhook or a scheduled
// job adds for a named person. owner must be an address the gateway gave,
// never one from a form. An empty owner, or one with spaces or control
// characters, answers ErrNoGrant: a record added by nobody in particular,
// such as an anonymous submission, comes from Create on a table whose
// create mode is public.
//
// It is a method of the policy, so that the Grant carries the table's
// tenancy itself. On a table that keeps records apart for each tenant it
// answers ErrNoTenant, because nothing outside a request names a tenant the
// gateway gave, and a record stored without one would belong to no tenant,
// or, on a table with a baseline, would be read by every tenant.
func (p *Policy) CreateFor(e Everyone, owner string) (Grant, error) {
	t, err := p.table(e.table)
	if err != nil {
		return Grant{}, err
	}
	if t.tenant != "" {
		return Grant{}, ErrNoTenant
	}
	owner = strings.ToLower(strings.TrimSpace(owner))
	if owner == "" || strings.IndexFunc(owner, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 {
		return Grant{}, ErrNoGrant
	}
	return Grant{table: t.name, action: create, owner: owner}, nil
}
