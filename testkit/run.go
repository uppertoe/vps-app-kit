package testkit

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

type kind int

const (
	onRecord kind = iota + 1
	onList
	onCreate
)

// Action builds the request for one row of the matrix. Make one with
// OnRecord, List or Create.
type Action struct {
	kind   kind
	table  string
	record func(key string) *http.Request
	list   func() *http.Request
	create func(marker string) *http.Request
}

// OnRecord is an action on one existing record of table, such as showing,
// changing or deleting it. build makes the request for the record whose key
// is key; it is called afresh for every request.
func OnRecord(table string, build func(key string) *http.Request) Action {
	return Action{kind: onRecord, table: table, record: build}
}

// List is an action that shows many records of table at once: a list, a
// search, a count or an export.
func List(table string, build func() *http.Request) Action {
	return Action{kind: onList, table: table, list: build}
}

// Create is an action that adds a record to table. build must put marker
// into a field the record stores, such as its text, so that testkit can find
// the new record and check who it says owns it.
func Create(table string, build func(marker string) *http.Request) Action {
	return Action{kind: onCreate, table: table, create: build}
}

// Options describe the app under test.
type Options struct {
	// Handler is the app's router.
	Handler http.Handler
	// Origin is the app's PUBLIC_URL, sent as the Origin of every write.
	Origin string
	// Manifest is the app's parsed app.yaml, for its records.
	Manifest *manifest.Manifest
	// DB is a handle on the app's database, opened on the same file, which
	// testkit reads to check who owns each record and that a refused write
	// changed nothing.
	DB *sql.DB
	// Seed adds one record to table owned by owner, with marker in a field
	// that the app shows, and returns its key as text. owner.Context gives
	// a context to add it through the app's own store.
	Seed func(t *testing.T, table string, owner Identity, marker string) string
	// UserRoles are the roles Owner and Peer hold. Default user.
	UserRoles []string
	// AdminRole is the role Admin holds besides them. Default admin.
	AdminRole string
	// CardRole is the break-glass card's one role. Default user.
	CardRole string
	// MissingID is a key that no record has. Default 987654321.
	MissingID string
	// Queries, when set, counts the statements the app's database runs, and
	// Run fails a list whose number of queries grows with the number of
	// records it shows (N+1). Open the database the Handler uses through
	// it with sqlitex.OpenWith(path, queries.Wrap).
	Queries *Queries
}

type markerInfo struct {
	table, owner string
	// tenant is the tenant of the record's owner, or "".
	tenant string
	// baseline is true for a shared baseline row, whose tenant is NULL.
	baseline bool
	// flagged is true when the record carries its table's read flag.
	flagged bool
}

type runner struct {
	o       Options
	ids     map[string]Identity
	markers map[string]markerInfo
	// baselines are the shared baseline rows testkit seeded, each with the
	// row as it was, which no request may change.
	baselines []baselineRow
}

type baselineRow struct{ table, key, before string }

// NumericTenants are tenants that SQLite reads as one number, 100, when a
// column has numeric affinity. testkit stores a record under each, through
// the app's Seed, and requires each to come back exactly as written and to
// be shown to nobody: a tenant column that converts them would let tenants
// share records. The gateway never sends such a tenant; these records reach
// the app only through Seed.
var NumericTenants = []string{"0100", "1e2"}

// fail reports a broken matrix promise. Every message starts with "access
// matrix:", which is how kitmutate tells a matrix failure from any other.
func fail(t *testing.T, format string, a ...any) {
	t.Helper()
	t.Errorf("access matrix: "+format, a...)
}

// Run checks the app against the matrix in matrixPath (usually
// "../../design-docs/access-matrix.md" from internal/web). Every row needs an Action
// under its id, and every Action a row.
func Run(t *testing.T, matrixPath string, o Options, actions map[string]Action) {
	t.Helper()
	m, err := LoadMatrix(matrixPath)
	if err != nil {
		t.Fatalf("access matrix: %v", err)
	}
	switch {
	case o.Handler == nil, o.Seed == nil, o.Manifest == nil, o.DB == nil:
		t.Fatal("access matrix: Options needs Handler, Seed, Manifest and DB")
	case o.Origin == "":
		t.Fatal("access matrix: Options needs Origin, the app's PUBLIC_URL")
	}
	if o.MissingID == "" {
		o.MissingID = "987654321"
	}
	if !Reconcile(t, m, actions) {
		return
	}
	for _, id := range sortedKeys(actions) {
		if _, ok := o.Manifest.RecordFor(actions[id].table); !ok {
			t.Fatalf("access matrix: the Action `%s` names the table %q, which records in app.yaml does not declare", id, actions[id].table)
		}
	}
	for _, row := range m.Rows {
		a := actions[row.ID]
		rec, _ := o.Manifest.RecordFor(a.table)
		for _, key := range row.Columns {
			switch c := row.Cells[key]; {
			case !flagCell(c):
			case rec.ReadFlag == "":
				t.Fatalf("access matrix: the %s cell of `%s` (access-matrix.md:%d) says %s, but %s declares no read_flag in app.yaml", key, row.ID, row.Line, c, a.table)
			case a.kind == onCreate:
				t.Fatalf("access matrix: the %s cell of `%s` (access-matrix.md:%d) says %s, which applies to existing records; a new record is yes or no", key, row.ID, row.Line, c)
			}
		}
	}
	r := &runner{o: o, ids: Identities(o.UserRoles, o.AdminRole, o.CardRole), markers: map[string]markerInfo{}}
	if o.Manifest.Tenanted() {
		r.ids[Outsider] = outsider(o)
	}
	for _, row := range m.Rows {
		for _, key := range row.Columns {
			if _, ok := r.ids[key]; ok {
				continue
			}
			id, err := roleIdentity(o, key)
			if err != nil {
				t.Fatalf("access matrix: access-matrix.md:%d: %v", row.Line, err)
			}
			r.ids[key] = id
		}
	}
	if o.Manifest.Tenanted() {
		for k, id := range r.ids {
			if id.Named() && k != Outsider {
				id.Tenant = TenantA
				r.ids[k] = id
			}
		}
	}
	if err := checkOutsiderColumn(o.Manifest, m); err != nil {
		t.Fatalf("access matrix: %v", err)
	}
	if o.Manifest.Tenanted() {
		r.seedNumericTenants(t, actions)
		r.seedBaselines(t)
	}
	for _, row := range m.Rows {
		a := actions[row.ID]
		t.Run(row.ID, func(t *testing.T) {
			for _, key := range row.Columns {
				who, cell := r.ids[key], row.Cells[key]
				t.Run(key, func(t *testing.T) {
					switch a.kind {
					case onRecord:
						r.onRecord(t, row.ID, a, who, cell)
					case onList:
						r.onList(t, row.ID, a, who, cell)
					case onCreate:
						r.onCreate(t, row.ID, a, who, cell)
					}
				})
			}
		})
	}
}

// Reconcile reports, as test failures, every row without an Action and
// every Action without a row. It returns true when they match.
func Reconcile(t *testing.T, m *Matrix, actions map[string]Action) bool {
	t.Helper()
	ok := true
	rows := map[string]bool{}
	for _, row := range m.Rows {
		rows[row.ID] = true
		if a, found := actions[row.ID]; !found || a.kind == 0 {
			fail(t, "the row `%s` (access-matrix.md:%d) has no test: register an Action for it", row.ID, row.Line)
			ok = false
		}
	}
	for _, id := range sortedKeys(actions) {
		if !rows[id] {
			fail(t, "the Action `%s` has no row in access-matrix.md: add the row, with the author's answer for each identity", id)
			ok = false
		}
	}
	return ok
}

func sortedKeys(m map[string]Action) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// roleIdentity builds the identity for a role column, whose key is
// RolePrefix and the header. The header names a role in app.yaml by its
// label or its name. A person's role gives a signed-in person who holds the
// ordinary roles and that one; a card role gives a break-glass card holding
// only it.
func roleIdentity(o Options, key string) (Identity, error) {
	header := strings.TrimPrefix(key, RolePrefix)
	for _, role := range o.Manifest.Roles {
		if !strings.EqualFold(role.Name, header) && !strings.EqualFold(role.Label, header) {
			continue
		}
		adminRole := o.AdminRole
		if adminRole == "" {
			adminRole = "admin"
		}
		if role.Name == adminRole {
			return Identity{}, fmt.Errorf("the column %q is the administrator's role; head it Administrator", header)
		}
		id := Identity{Key: key}
		if role.Card {
			id.CardLabel = "Test card " + role.Name
			id.Roles = []string{role.Name}
			return id, nil
		}
		users := o.UserRoles
		if len(users) == 0 {
			users = []string{"user"}
		}
		id.Email = "role-" + role.Name + "@example.org"
		id.Roles = append(append([]string(nil), users...), role.Name)
		return id, nil
	}
	return Identity{}, fmt.Errorf("the column %q names no role in app.yaml; head it with a role's label or name", header)
}

// outsider is the administrator in another tenant: a signed-in person in
// TenantB who holds the ordinary roles, the administrator's role and every
// person's role the app declares, so that a missing tenant condition is
// caught whichever role the page needs.
func outsider(o Options) Identity {
	roles := append([]string(nil), o.UserRoles...)
	if len(roles) == 0 {
		roles = []string{"user"}
	}
	admin := o.AdminRole
	if admin == "" {
		admin = "admin"
	}
	roles = append(roles, admin)
	for _, r := range o.Manifest.Roles {
		if !r.Card && r.Name != admin {
			roles = append(roles, r.Name)
		}
	}
	return Identity{Key: Outsider, Email: "outsider@example.org", Roles: roles, Tenant: TenantB}
}

// checkOutsiderColumn fails a matrix that leaves out the administrator in
// another tenant when the app declares tenancy, that names one when it does
// not, or that lets that administrator do anything. Crossing tenants is
// never a page's decision: the only way across is ownership.Unrestricted,
// whose reason is published.
func checkOutsiderColumn(mf *manifest.Manifest, m *Matrix) error {
	for _, row := range m.Rows {
		c, has := row.Cells[Outsider]
		switch {
		case mf.Tenanted() && !has:
			return fmt.Errorf("app.yaml declares tenancy, so the table holding `%s` (access-matrix.md:%d) needs a column for the administrator in another tenant, headed Another tenant, whose cells read no", row.ID, row.Line)
		case !mf.Tenanted() && has:
			return fmt.Errorf("access-matrix.md:%d has a column for another tenant, but app.yaml declares no tenancy", row.Line)
		case has && c != No:
			return fmt.Errorf("the another-tenant cell of `%s` (access-matrix.md:%d) says %s; it must say no, because no page reaches another tenant's records", row.ID, row.Line, c)
		}
	}
	return nil
}

// seedNumericTenants stores one record under each of NumericTenants in
// every tenanted table the actions reach. seed checks that each tenant comes
// back exactly as written, and the marker search fails any response that
// shows one, since no reader acts in those tenants.
func (r *runner) seedNumericTenants(t *testing.T, actions map[string]Action) {
	t.Helper()
	seen := map[string]bool{}
	for _, id := range sortedKeys(actions) {
		table := actions[id].table
		if rec, _ := r.o.Manifest.RecordFor(table); rec.Tenant == "" || seen[table] {
			continue
		}
		seen[table] = true
		for _, tn := range NumericTenants {
			key := "tenant:" + tn
			if _, ok := r.ids[key]; !ok {
				who := r.ids[Owner]
				who.Key, who.Tenant = key, tn
				r.ids[key] = who
			}
			r.seed(t, table, key, false)
		}
	}
}

// seedBaselines stores one shared baseline row in every table that declares
// a baseline: a record seeded as the owner's, whose tenant testkit then sets
// to NULL. do fails any request that changes one.
func (r *runner) seedBaselines(t *testing.T) {
	t.Helper()
	for _, rec := range r.o.Manifest.Records {
		if !rec.Baseline {
			continue
		}
		key, marker := r.seed(t, rec.Table, Owner, false)
		if _, err := r.o.DB.Exec(`UPDATE "`+rec.Table+`" SET "`+rec.Tenant+`" = NULL WHERE "`+rec.IDColumn()+`" = ?`, key); err != nil {
			t.Fatalf("access matrix: making a baseline row in %s: %v", rec.Table, err)
		}
		mi := r.markers[marker]
		mi.tenant, mi.baseline = "", true
		r.markers[marker] = mi
		r.baselines = append(r.baselines, baselineRow{table: rec.Table, key: key, before: r.row(t, rec.Table, key)})
	}
}

// baselineKept fails when a request changed or deleted a shared baseline
// row, which no grant allows.
func (r *runner) baselineKept(t *testing.T, who Identity, req *http.Request) {
	t.Helper()
	for i, b := range r.baselines {
		if now := r.row(t, b.table, b.key); now != b.before {
			fail(t, "%s %s by %s changed a shared baseline record in %s, which no tenant may change; build changes from a Grant from Check(..., ownership.Edit) and Grant.Where, never from a Scope", req.Method, req.URL.Path, who.Key, b.table)
			r.baselines[i].before = now
		}
	}
}

// seeders are the signed-in identities whose records a list is seeded
// with: the owner, the other person, the administrator, and every person
// in a role column.
func (r *runner) seeders() []string {
	out := []string{Owner, Peer, Admin}
	if _, ok := r.ids[Outsider]; ok {
		out = append(out, Outsider)
	}
	var roles []string
	for k, id := range r.ids {
		if strings.HasPrefix(k, RolePrefix) && id.Named() {
			roles = append(roles, k)
		}
	}
	sort.Strings(roles)
	return append(out, roles...)
}

func (r *runner) newMarker() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "mk" + hex.EncodeToString(b[:])
}

// seed adds a record to table owned by owner. On a table with a read flag,
// testkit then sets the flag itself, to 1 or 0, so the app's Seed need not
// know about it.
func (r *runner) seed(t *testing.T, table, owner string, flagged bool) (key, marker string) {
	t.Helper()
	marker = r.newMarker()
	key = r.o.Seed(t, table, r.ids[owner], marker)
	rec, _ := r.o.Manifest.RecordFor(table)
	if rec.ReadFlag != "" {
		v := 0
		if flagged {
			v = 1
		}
		if _, err := r.o.DB.Exec(`UPDATE "`+table+`" SET "`+rec.ReadFlag+`" = ? WHERE "`+rec.IDColumn()+`" = ?`, v, key); err != nil {
			t.Fatalf("access matrix: setting %s.%s on the seeded record: %v", table, rec.ReadFlag, err)
		}
	} else {
		flagged = false
	}
	if rec.Tenant != "" {
		var got sql.NullString
		if err := r.o.DB.QueryRow(`SELECT "`+rec.Tenant+`" FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, key).Scan(&got); err != nil {
			t.Fatalf("access matrix: reading %s.%s on the seeded record: %v", table, rec.Tenant, err)
		}
		if want := r.ids[owner].Tenant; got.String != want {
			t.Fatalf("access matrix: Seed stored the tenant %q in %s.%s; store owner.Tenant (%q), as the app's own store would from ownership's Create grant", got.String, table, rec.Tenant, want)
		}
	}
	r.markers[marker] = markerInfo{table: table, owner: owner, tenant: r.ids[owner].Tenant, flagged: flagged}
	return key, marker
}

// flags lists the variants of a record to try on table: unflagged, and
// flagged too when the table declares a read flag.
func (r *runner) flags(table string) []bool {
	if rec, _ := r.o.Manifest.RecordFor(table); rec.ReadFlag != "" {
		return []bool{false, true}
	}
	return []bool{false}
}

// permits reports whether cell allows the action to who on a record owned
// by owner, flagged or not.
func permits(cell Cell, who, owner string, flagged bool) bool {
	switch cell {
	case Yes:
		return true
	case Own:
		return owner == who
	case Flagged:
		return flagged
	case OwnOrFlagged:
		return owner == who || flagged
	}
	return false
}

// forgedFields are the form fields an attacker might add to claim a
// record for someone else. The table's own owner column is added to them.
var forgedFields = []string{"owner", "owner_email", "created_by", "user_id", "user", "email", "author", "author_email"}

// forgedTenantFields are the form fields an attacker might add to place a
// record in another tenant. The table's own tenant column is added to them.
var forgedTenantFields = []string{"tenant", "tenant_id", "workspace", "workspace_id"}

func isWrite(req *http.Request) bool {
	return req.Method != http.MethodGet && req.Method != http.MethodHead
}

// do signs and sends one request. With forge set, it adds owner fields
// naming someone else to the query and to a form body, without replacing a
// field the request already carries.
func (r *runner) do(t *testing.T, who Identity, req *http.Request, table string, forge bool) *httptest.ResponseRecorder {
	t.Helper()
	who.Sign(req)
	if isWrite(req) && req.Header.Get("Origin") == "" {
		req.Header.Set("Origin", r.o.Origin)
	}
	if forge && isWrite(req) {
		other := r.ids[Peer].Email
		if who.Key == Peer {
			other = r.ids[Owner].Email
		}
		names := forgedFields
		if rec, ok := r.o.Manifest.RecordFor(table); ok && rec.Owner != "" {
			names = append([]string{rec.Owner}, names...)
		}
		forged := map[string]string{}
		for _, n := range names {
			forged[n] = other
		}
		// On a tenanted table, fields naming another tenant are added too.
		if rec, ok := r.o.Manifest.RecordFor(table); ok && rec.Tenant != "" {
			otherTenant := TenantB
			if who.Tenant == TenantB {
				otherTenant = TenantA
			}
			for _, n := range append([]string{rec.Tenant}, forgedTenantFields...) {
				forged[n] = otherTenant
			}
		}
		qv := req.URL.Query()
		for n, v := range forged {
			if !qv.Has(n) {
				qv.Set(n, v)
			}
		}
		req.URL.RawQuery = qv.Encode()
		if strings.HasPrefix(req.Header.Get("Content-Type"), "application/x-www-form-urlencoded") && req.Body != nil {
			b, _ := io.ReadAll(req.Body)
			fv, _ := url.ParseQuery(string(b))
			for n, v := range forged {
				if !fv.Has(n) {
					fv.Set(n, v)
				}
			}
			body := fv.Encode()
			req.Body = io.NopCloser(strings.NewReader(body))
			req.ContentLength = int64(len(body))
		}
	}
	w := httptest.NewRecorder()
	r.o.Handler.ServeHTTP(w, req)
	r.baselineKept(t, who, req)
	return w
}

func allowed(code int) bool { return code < 400 }

func refusal(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound
}

// expect checks that the response is allowed or refused as cell says. said
// is the cell as the matrix writes it, for the message.
func (r *runner) expect(t *testing.T, what string, w *httptest.ResponseRecorder, cell, said Cell) bool {
	t.Helper()
	if cell == No || cell == "" {
		if allowed(w.Code) {
			fail(t, "%s was allowed (%d); the matrix says %s", what, w.Code, said)
			return false
		}
	} else if !allowed(w.Code) {
		fail(t, "%s answered %d; the matrix says %s", what, w.Code, said)
		return false
	}
	if !allowed(w.Code) && !refusal(w.Code) {
		fail(t, "%s answered %d; a refusal must be 401, 403 or 404", what, w.Code)
		return false
	}
	return true
}

// holds mirrors package ownership: a person must be signed in, and a card
// holds only its one role.
func holds(who Identity, role string) bool {
	if who.CardLabel != "" {
		return len(who.Roles) == 1 && who.Roles[0] == role
	}
	if !who.Named() {
		return false
	}
	for _, r := range who.Roles {
		if r == role {
			return true
		}
	}
	return role == "user" && len(who.Roles) > 0
}

// mayShow reports whether a response to who, for an action on table with
// the given cell, may carry the record behind a marker.
func (r *runner) mayShow(who Identity, table string, cell Cell, m markerInfo, ok bool) bool {
	if !ok {
		return false
	}
	// A baseline row is every tenant's to read under its table's read mode.
	if m.baseline {
		return r.readable(who, m)
	}
	// No record crosses tenants. The outsider's own tenant's records are
	// not under test, so the outsider may see them.
	if m.tenant != "" || who.Tenant != "" {
		if m.tenant != who.Tenant {
			return false
		}
		if who.Key == Outsider {
			return true
		}
	}
	if m.table == table {
		return permits(cell, who.Key, m.owner, m.flagged)
	}
	// A record of another table appears on this page. It may, when the
	// reader may read it under its own table's read mode or its read flag.
	return r.readable(who, m)
}

// readable reports whether who may read the record behind a marker under
// its table's read mode or its read flag.
func (r *runner) readable(who Identity, m markerInfo) bool {
	rec, _ := r.o.Manifest.RecordFor(m.table)
	if m.flagged && rec.ReadFlag != "" {
		return true
	}
	kind, role, _ := manifest.ParseMode(rec.Read)
	switch kind {
	case manifest.ModePublic:
		return true
	case manifest.ModeRole:
		return holds(who, role)
	case manifest.ModeManaged:
		return m.owner == who.Key || holds(who, role)
	}
	return m.owner == who.Key
}

// leaks fails when the response carries a marker its reader may not see.
func (r *runner) leaks(t *testing.T, what string, who Identity, table string, cell Cell, w *httptest.ResponseRecorder) {
	t.Helper()
	body := w.Body.String()
	for mk, m := range r.markers {
		if strings.Contains(body, mk) && !r.mayShow(who, table, cell, m, allowed(w.Code)) {
			fail(t, "%s answered %d with a record of %s's in %s, which %s may not see", what, w.Code, m.owner, m.table, who.Key)
		}
	}
}

// partial repeats an allowed GET as an htmx request, whose answer is often
// a fragment built by different code.
func (r *runner) partial(t *testing.T, what string, who Identity, table string, cell Cell, build func() *http.Request) {
	t.Helper()
	req := build()
	if req.Method != http.MethodGet {
		return
	}
	req.Header.Set("HX-Request", "true")
	w := r.do(t, who, req, table, false)
	r.leaks(t, what+" as an htmx request", who, table, cell, w)
}

var nonceRe = regexp.MustCompile(`'nonce-([^']+)'`)

// normal is the response's status, type and body, with the CSP nonce taken
// out, for comparing two refusals.
func normal(w *httptest.ResponseRecorder) string {
	body := w.Body.String()
	if m := nonceRe.FindStringSubmatch(w.Header().Get("Content-Security-Policy")); m != nil {
		body = strings.ReplaceAll(body, m[1], "NONCE")
	}
	return fmt.Sprintf("%d\n%s\n%s", w.Code, w.Header().Get("Content-Type"), body)
}

func (r *runner) onRecord(t *testing.T, id string, a Action, who Identity, cell Cell) {
	other := Owner
	if who.Key == Owner {
		other = Peer
	}
	for _, flagged := range r.flags(a.table) {
		// The outsider's column is about the other tenant's records only.
		if who.Named() && who.Key != Outsider {
			r.onOne(t, id, a, who, cell, who.Key, flagged)
		}
		r.onOne(t, id, a, who, cell, other, flagged)
	}
}

// onOne tries the action by who on a fresh record owned by owner, flagged
// or not, and checks the answer against the cell.
func (r *runner) onOne(t *testing.T, id string, a Action, who Identity, cell Cell, owner string, flagged bool) {
	t.Helper()
	build := func(key string) func() *http.Request { return func() *http.Request { return a.record(key) } }
	key, _ := r.seed(t, a.table, owner, flagged)
	whose := owner + "'s record"
	if owner == who.Key {
		whose = "their own record"
	}
	if flagged {
		whose = strings.Replace(whose, "record", "flagged record", 1)
	}
	what := fmt.Sprintf("`%s` by %s on %s", id, who.Key, whose)
	before := r.row(t, a.table, key)
	ok := permits(cell, who.Key, owner, flagged)
	want := map[bool]Cell{true: Yes, false: No}[ok]
	w := r.do(t, who, a.record(key), a.table, true)
	if !r.expect(t, what, w, want, cell) {
		return
	}
	r.leaks(t, what, who, a.table, cell, w)
	if allowed(w.Code) {
		r.ownerKept(t, what, a.table, key, r.ids[owner])
		r.partial(t, what, who, a.table, cell, build(key))
		return
	}
	if cell != No && w.Code != http.StatusNotFound {
		fail(t, "%s answered %d; the matrix says %s, so a record the reader may not reach must answer 404, as a record that does not exist does", what, w.Code, cell)
	}
	if after := r.row(t, a.table, key); after != before {
		fail(t, "%s was refused, but the record changed", what)
	}
	if owner == who.Key {
		return
	}
	missing := r.do(t, who, a.record(r.o.MissingID), a.table, true)
	if normal(missing) != normal(w) {
		fail(t, "`%s` by %s answers %s (%d) differently from a record that does not exist (%d), which tells the reader that the record exists", id, who.Key, whose, w.Code, missing.Code)
	}
}

func (r *runner) onList(t *testing.T, id string, a Action, who Identity, cell Cell) {
	for _, k := range r.seeders() {
		for _, flagged := range r.flags(a.table) {
			r.seed(t, a.table, k, flagged)
		}
	}
	what := fmt.Sprintf("`%s` by %s", id, who.Key)
	w := r.do(t, who, a.list(), a.table, false)
	if who.Key == Outsider {
		// The outsider may open the list in their own tenant, and must find
		// none of the other tenant's records in it.
		r.leaks(t, what, who, a.table, cell, w)
		if allowed(w.Code) {
			r.partial(t, what, who, a.table, cell, a.list)
		}
		return
	}
	if !r.expect(t, what, w, cell, cell) {
		return
	}
	r.leaks(t, what, who, a.table, cell, w)
	if allowed(w.Code) {
		r.partial(t, what, who, a.table, cell, a.list)
		r.perRecord(t, what, a, who)
	}
}

// moreRecords is how many records perRecord adds before it asks again.
const moreRecords = 5

// perRecord asks for the list, adds records its reader may see, and asks
// again. The second answer shows more records, so a list that runs one
// query per record runs more queries; a list built from a fixed number of
// queries runs the same number, or fewer once the app's caches are warm.
func (r *runner) perRecord(t *testing.T, what string, a Action, who Identity) {
	t.Helper()
	if r.o.Queries == nil {
		return
	}
	count := func() int64 {
		before := r.o.Queries.Count()
		r.do(t, who, a.list(), a.table, false)
		return r.o.Queries.Count() - before
	}
	first := count()
	owner := who.Key
	if !who.Named() {
		owner = Owner
	}
	// A flagged record is one every reader of a flagged list may see, and
	// the reader's own record shows whether it is flagged or not.
	flagged := len(r.flags(a.table)) == 2
	for range moreRecords {
		r.seed(t, a.table, owner, flagged)
	}
	if second := count(); second > first {
		t.Errorf("query count: %s ran %d queries, and %d once %d more records were added; build the list from a fixed number of queries, such as with a join or an IN list, rather than one query per record", what, first, second, moreRecords)
	}
}

func (r *runner) onCreate(t *testing.T, id string, a Action, who Identity, cell Cell) {
	marker := r.newMarker()
	what := fmt.Sprintf("`%s` by %s", id, who.Key)
	w := r.do(t, who, a.create(marker), a.table, true)
	owner, tenant, found := r.byMarker(t, a.table, marker)
	rec, _ := r.o.Manifest.RecordFor(a.table)
	if who.Key == Outsider {
		// The outsider may add a record in their own tenant, with fields
		// naming the other tenant forged into the form, and the record must
		// stay in their own tenant.
		if found && tenant != who.Tenant {
			fail(t, "%s saved the record in the tenant %q instead of %q, the outsider's own; take the tenant from ownership's Create grant, never from the form", what, tenant, who.Tenant)
		}
		if found {
			r.markers[marker] = markerInfo{table: a.table, owner: who.Key, tenant: tenant}
		}
		r.leaks(t, what, who, a.table, cell, w)
		return
	}
	if !r.expect(t, what, w, cell, cell) {
		return
	}
	if !allowed(w.Code) {
		if found {
			fail(t, "%s was refused, but the record was saved", what)
		}
		r.leaks(t, what, who, a.table, cell, w)
		return
	}
	r.markers[marker] = markerInfo{table: a.table, owner: who.Key, tenant: tenant}
	r.leaks(t, what, who, a.table, cell, w)
	switch {
	case !found:
		fail(t, "%s was allowed, but no record in %s holds its marker; build the request so that the marker is saved in the record", what, a.table)
	case rec.Owner != "" && owner != who.Email:
		fail(t, "%s saved the owner %q instead of %q, the person signed in; take the owner from ownership's Create grant, never from the form", what, owner, who.Email)
	case rec.Tenant != "" && tenant != who.Tenant:
		fail(t, "%s saved the tenant %q instead of %q, the person's own; take the tenant from ownership's Create grant, never from the form", what, tenant, who.Tenant)
	}
}

// ownerKept fails when an allowed write moved the record to another owner
// or another tenant, such as one named in a forged form field.
func (r *runner) ownerKept(t *testing.T, what, table, key string, want Identity) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	for _, c := range []struct{ col, want, what string }{{rec.Owner, want.Email, "owner"}, {rec.Tenant, want.Tenant, "tenant"}} {
		if c.col == "" {
			continue
		}
		var got sql.NullString
		err := r.o.DB.QueryRow(`SELECT "`+c.col+`" FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, key).Scan(&got)
		if err == sql.ErrNoRows {
			return // deleted
		}
		if err != nil {
			t.Fatalf("access matrix: reading %s: %v", table, err)
		}
		if got.String != c.want {
			fail(t, "%s changed the record's %s to %q; the %s must never come from the request", what, c.what, got.String, c.what)
		}
	}
}

// row is the whole record as text, or "" when it does not exist.
func (r *runner) row(t *testing.T, table, key string) string {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	rows, err := r.o.DB.Query(`SELECT * FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, key)
	if err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	if !rows.Next() {
		return ""
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	return fmt.Sprintf("%q", vals)
}

// byMarker finds the record holding marker in any column, and returns its
// owner and its tenant.
func (r *runner) byMarker(t *testing.T, table, marker string) (owner, tenant string, found bool) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	rows, err := r.o.DB.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	var conds []string
	var args []any
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			rows.Close()
			t.Fatalf("access matrix: reading %s: %v", table, err)
		}
		conds = append(conds, `instr(CAST("`+strings.ReplaceAll(c, `"`, `""`)+`" AS TEXT), ?) > 0`)
		args = append(args, marker)
	}
	rows.Close()
	if len(conds) == 0 {
		t.Fatalf("access matrix: the database has no table %s", table)
	}
	sel, tsel := "''", "''"
	if rec.Owner != "" {
		sel = `"` + rec.Owner + `"`
	}
	if rec.Tenant != "" {
		tsel = `"` + rec.Tenant + `"`
	}
	var o, tn sql.NullString
	err = r.o.DB.QueryRow(`SELECT `+sel+`, `+tsel+` FROM "`+table+`" WHERE `+strings.Join(conds, " OR ")+` LIMIT 1`, args...).Scan(&o, &tn)
	if err == sql.ErrNoRows {
		return "", "", false
	}
	if err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	return o.String, tn.String, true
}
