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
	onCreateUnder
	onCreateOnBehalf
)

// Action builds the request for one row of the matrix. Make one with
// OnRecord, List, Create, CreateUnder or CreateOnBehalf.
type Action struct {
	kind   kind
	table  string
	record func(key string) *http.Request
	list   func() *http.Request
	create func(marker string) *http.Request
	under  func(parentKey, marker string) *http.Request
	// onBehalf builds a CreateOnBehalf request naming address.
	onBehalf func(address, marker string) *http.Request
	// state is the state the row's records are seeded in, or "".
	state string
}

// In returns the action with every record the row acts on seeded in state,
// through Options.State, such as a request that has been resolved for a row
// that confirms a resolution. For CreateUnder the state is the parent's.
// The matrix then says who may take the action on a record in that state;
// whether the action is refused in any other state is the app's own rule,
// tested by its own tests.
func (a Action) In(state string) Action {
	a.state = state
	return a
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
// the new record and check who it says owns it. A child table (child_of in
// app.yaml) takes CreateUnder instead.
func Create(table string, build func(marker string) *http.Request) Action {
	return Action{kind: onCreate, table: table, create: build}
}

// CreateUnder is an action that adds a record to a child table under the
// parent record whose key is parentKey, such as a comment on a request.
// build must put marker into a field the record stores. The row's cells
// speak of the parent: own allows adding under the reader's own parent
// record and refuses it, with 404, under anyone else's.
func CreateUnder(table string, build func(parentKey, marker string) *http.Request) Action {
	return Action{kind: onCreateUnder, table: table, under: build}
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
	// a context to add it through the app's own store. owner holds, beside
	// their own roles, every role that the table's modes name, so a table
	// only administrators change is seeded through owner.Context as well.
	Seed func(t *testing.T, table string, owner Identity, marker string) string
	// SeedUnder adds one record to a child table under the parent record
	// whose key is parentKey, added by owner, with marker in a field that
	// the app shows, and returns its key as text. It is required when
	// app.yaml declares a child table: testkit adds a record of every child
	// table under every record it seeds, so that every page is searched for
	// the children of records its reader may not see.
	SeedUnder func(t *testing.T, table, parentKey string, owner Identity, marker string) string
	// State puts the seeded record of table whose key is key, added by
	// owner, into state, for a row whose Action names one with In. It is
	// required when any Action does.
	State func(t *testing.T, table, key string, owner Identity, state string)
	// UserRoles are the roles Owner and Peer hold. Default user.
	UserRoles []string
	// AdminRole is the role Admin holds besides them. Default admin.
	AdminRole string
	// CardRole is the break-glass card's one role. Default user.
	CardRole string
	// MissingID is a key that no record has. Default 987654321.
	MissingID string
	// Signer, from SignedIdentity, signs every request with an assertion as
	// the gateway does, and adds the refusals of a missing, forged, foreign,
	// expired or mismatched assertion to every admitted action. Nil runs the
	// matrix on the identity headers alone.
	Signer *Signer
	// Queries, when set, counts the statements the app's database runs, and
	// Run fails a list whose number of queries grows with the number of
	// records it shows (N+1). Open the database the Handler uses through
	// it with sqlitex.OpenWith(path, queries.Wrap).
	Queries *Queries
}

type markerInfo struct {
	table, owner string
	// flagged is true when the record carries its table's read flag.
	flagged bool
	// parent is the record a child record belongs to, or nil.
	parent *markerInfo
}

type runner struct {
	o       Options
	ids     map[string]Identity
	markers map[string]markerInfo
	// parents holds, for every child record testkit seeded, the key of its
	// parent, by table and key.
	parents map[string]string
	// info holds what testkit knows of each record it seeded, by table and
	// key.
	info map[string]*markerInfo
	// foreign holds a parent record owned by someone, by table and owner,
	// for forging a child's parent column.
	foreign map[string]string
	// lastParentOK is whether the record byMarkerUnder last found names the
	// parent it was asked about.
	lastParentOK bool
}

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
		a := actions[id]
		rec, ok := o.Manifest.RecordFor(a.table)
		switch {
		case !ok:
			t.Fatalf("access matrix: the Action `%s` names the table %q, which records in app.yaml does not declare", id, a.table)
		case a.kind == onCreate && rec.IsChild():
			t.Fatalf("access matrix: the Action `%s` adds to %s, a child of %s; make it with testkit.CreateUnder", id, a.table, rec.ChildOf)
		case a.kind == onCreateUnder && !rec.IsChild():
			t.Fatalf("access matrix: the Action `%s` is a CreateUnder on %s, which app.yaml does not declare as a child table; make it with testkit.Create", id, a.table)
		case a.kind == onCreateOnBehalf && !rec.OnBehalf():
			t.Fatalf("access matrix: the Action `%s` is a CreateOnBehalf on %s, whose create mode in app.yaml is not on_behalf:<role>", id, a.table)
		case a.state != "" && o.State == nil:
			t.Fatalf("access matrix: the Action `%s` seeds its records in the state %q, so Options needs State", id, a.state)
		}
	}
	for _, rec := range o.Manifest.Records {
		if rec.IsChild() && o.SeedUnder == nil {
			t.Fatalf("access matrix: app.yaml declares %s as a child of %s, so Options needs SeedUnder", rec.Table, rec.ChildOf)
		}
	}
	for _, row := range m.Rows {
		a := actions[row.ID]
		rec, _ := o.Manifest.RecordFor(a.table)
		for _, key := range row.Columns {
			c := row.Cells[key]
			if (c == Own || c == OwnOrFlagged) && !ownable(o.Manifest, a) {
				t.Fatalf("access matrix: the %s cell of `%s` (access-matrix.md:%d) says %s, but %s has no owner column in app.yaml, so no record is anyone's own; write yes or no", key, row.ID, row.Line, c, a.table)
			}
			switch {
			case !flagCell(c):
			case rec.ReadFlag == "":
				t.Fatalf("access matrix: the %s cell of `%s` (access-matrix.md:%d) says %s, but %s declares no read_flag in app.yaml", key, row.ID, row.Line, c, a.table)
			case a.kind == onCreate || a.kind == onCreateUnder || a.kind == onCreateOnBehalf:
				t.Fatalf("access matrix: the %s cell of `%s` (access-matrix.md:%d) says %s, which applies to existing records; a new record is yes or no", key, row.ID, row.Line, c)
			}
		}
	}
	for _, row := range m.Rows {
		if row.Route == "" {
			continue
		}
		if req := actions[row.ID].sample(); req != nil && !routeMatches(row.Route, req) {
			t.Fatalf("access matrix: the Route of `%s` (access-matrix.md:%d) is %s, but its Action requests %s %s; write the route the Action requests", row.ID, row.Line, row.Route, req.Method, req.URL.Path)
		}
	}
	r := &runner{o: o, ids: Identities(o.UserRoles, o.AdminRole, o.CardRole), markers: map[string]markerInfo{},
		parents: map[string]string{}, info: map[string]*markerInfo{}, foreign: map[string]string{}}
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
					case onCreateUnder:
						r.onCreateUnder(t, row.ID, a, who, cell)
					case onCreateOnBehalf:
						r.onCreateOnBehalf(t, row.ID, a, who, cell)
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

// seeders are the signed-in identities whose records a list is seeded
// with: the owner, the other person, the administrator, and every person
// in a role column.
func (r *runner) seeders() []string {
	out := []string{Owner, Peer, Admin}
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

// seed adds a record to table owned by owner, in state when state is not
// "". On a table with a read flag, testkit then sets the flag itself, to 1
// or 0, so the app's Seed need not know about it. A record of a child table
// is added under a new parent record owned by owner. Every child table
// declared under table then has a record added under the new one, before
// the state is set.
func (r *runner) seed(t *testing.T, table, owner string, flagged bool, state string) (key, marker string) {
	t.Helper()
	return r.seedExcept(t, table, owner, flagged, state, "")
}

// seedExcept is seed, adding no record of the child table except under the
// new record, so that the parent seeded for a child record holds only that
// child.
func (r *runner) seedExcept(t *testing.T, table, owner string, flagged bool, state, except string) (key, marker string) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	if rec.IsChild() {
		parentKey, _ := r.seedExcept(t, rec.ChildOf, owner, false, "", table)
		key, marker = r.seedUnder(t, table, parentKey, owner)
	} else {
		marker = r.newMarker()
		key = r.o.Seed(t, table, r.seeder(table, owner), marker)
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
		m := markerInfo{table: table, owner: owner, flagged: flagged}
		r.markers[marker] = m
		r.info[table+"\x00"+key] = &m
		r.seedChildren(t, table, key, owner, except)
	}
	if state != "" {
		r.o.State(t, table, key, r.seeder(table, owner), state)
	}
	return key, marker
}

// seedUnder adds a record to the child table under the parent record whose
// key is parentKey, added by owner, and a record of each of its own child
// tables under it.
func (r *runner) seedUnder(t *testing.T, table, parentKey, owner string) (key, marker string) {
	t.Helper()
	marker = r.newMarker()
	key = r.o.SeedUnder(t, table, parentKey, r.seeder(table, owner), marker)
	rec, _ := r.o.Manifest.RecordFor(table)
	m := markerInfo{table: table, owner: owner, parent: r.info[rec.ChildOf+"\x00"+parentKey]}
	r.markers[marker] = m
	r.info[table+"\x00"+key] = &m
	r.parents[table+"\x00"+key] = parentKey
	r.seedChildren(t, table, key, owner, "")
	return key, marker
}

// seedChildren adds one record of every child table declared under table,
// other than except, under the record whose key is key.
func (r *runner) seedChildren(t *testing.T, table, key, owner, except string) {
	t.Helper()
	for _, c := range r.o.Manifest.Records {
		if c.ChildOf == table && c.Table != except {
			r.seedUnder(t, c.Table, key, owner)
		}
	}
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

func isWrite(req *http.Request) bool {
	return req.Method != http.MethodGet && req.Method != http.MethodHead
}

// do signs and sends one request. With forge set, it adds owner fields
// naming someone else to the query and to a form body, without replacing a
// field the request already carries.
func (r *runner) do(t *testing.T, who Identity, req *http.Request, table string, forge bool) *httptest.ResponseRecorder {
	t.Helper()
	who.Sign(req)
	if r.o.Signer != nil {
		r.o.Signer.Sign(req)
	}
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
		if rec, ok := r.o.Manifest.RecordFor(table); ok && rec.RecordedBy != "" {
			names = append([]string{rec.RecordedBy}, names...)
		}
		forged := map[string]string{}
		for _, n := range names {
			forged[n] = other
		}
		if rec, ok := r.o.Manifest.RecordFor(table); ok && rec.IsChild() {
			// A parent record of someone else's, which a forged parent
			// column would move the record under.
			otherKey := Peer
			if who.Key == Peer {
				otherKey = Owner
			}
			forged[rec.Parent] = r.foreignParent(t, rec.ChildOf, otherKey)
			names = append(append([]string(nil), names...), rec.Parent)
		}
		qv := req.URL.Query()
		for _, n := range names {
			if !qv.Has(n) {
				qv.Set(n, forged[n])
			}
		}
		req.URL.RawQuery = qv.Encode()
		if strings.HasPrefix(req.Header.Get("Content-Type"), "application/x-www-form-urlencoded") && req.Body != nil {
			b, _ := io.ReadAll(req.Body)
			fv, _ := url.ParseQuery(string(b))
			for _, n := range names {
				if !fv.Has(n) {
					fv.Set(n, forged[n])
				}
			}
			body := fv.Encode()
			req.Body = io.NopCloser(strings.NewReader(body))
			req.ContentLength = int64(len(body))
		}
	}
	return r.send(req)
}

// send hands the request to the app as it stands.
func (r *runner) send(req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.o.Handler.ServeHTTP(w, req)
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

// ownable reports whether an own cell can apply to the action: whether its
// table, or the parent a child table leaves ownership to, has an owner
// column. A CreateUnder row speaks of the parent.
func ownable(m *manifest.Manifest, a Action) bool {
	rec, ok := m.RecordFor(a.table)
	if a.kind == onCreateUnder {
		rec, ok = m.RecordFor(rec.ChildOf)
	}
	for depth := 0; ok && depth <= len(m.Records); depth++ {
		if rec.Owner != "" {
			return true
		}
		if !rec.IsChild() {
			return false
		}
		rec, ok = m.RecordFor(rec.ChildOf)
	}
	return false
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
	if m.table == table {
		return permits(cell, who.Key, whose(r.o.Manifest, m), m.flagged)
	}
	// A record of another table appears on this page. It may, when the
	// reader may read it under its own table's rules.
	return r.mayRead(who, m)
}

// whose is the owner an own cell speaks of: for a child table that leaves
// reading to its parent, the parent's owner, and otherwise the record's.
func whose(mf *manifest.Manifest, m markerInfo) string {
	if rec, _ := mf.RecordFor(m.table); rec.Inherited(rec.Read) && m.parent != nil {
		return whose(mf, *m.parent)
	}
	return m.owner
}

// mayRead reports whether who may read the record behind a marker under
// its table's read mode or read flag, and, for a child record, may also
// read its parent.
func (r *runner) mayRead(who Identity, m markerInfo) bool {
	rec, _ := r.o.Manifest.RecordFor(m.table)
	ok := false
	kind, role, _ := manifest.ParseMode(rec.Read)
	switch {
	case m.flagged && rec.ReadFlag != "":
		ok = true
	case rec.Inherited(rec.Read), kind == manifest.ModePublic:
		ok = true
	case kind == manifest.ModeRole:
		ok = holds(who, role)
	case kind == manifest.ModeManaged:
		ok = m.owner == who.Key || holds(who, role)
	default:
		ok = m.owner == who.Key
	}
	if ok && rec.IsChild() {
		if m.parent == nil {
			return false
		}
		return r.mayRead(who, *m.parent)
	}
	return ok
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
		if who.Named() {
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
	key, _ := r.seed(t, a.table, owner, flagged, a.state)
	whose := owner + "'s record"
	if owner == who.Key {
		whose = "their own record"
	}
	if flagged {
		whose = strings.Replace(whose, "record", "flagged record", 1)
	}
	what := fmt.Sprintf("`%s` by %s on %s", id, who.Key, whose)
	before := r.row(t, a.table, key)
	recordedBy := r.recordedByOf(t, a.table, key)
	ok := permits(cell, who.Key, owner, flagged)
	want := map[bool]Cell{true: Yes, false: No}[ok]
	w := r.do(t, who, a.record(key), a.table, true)
	if !r.expect(t, what, w, want, cell) {
		return
	}
	r.leaks(t, what, who, a.table, cell, w)
	if allowed(w.Code) {
		r.ownerKept(t, what, a.table, key, r.ids[owner].Email)
		r.recordedByKept(t, what, a.table, key, recordedBy)
		r.parentKept(t, what, a.table, key)
		r.partial(t, what, who, a.table, cell, build(key))
		r.tampered(t, what, who, a.table, build(key))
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
			r.seed(t, a.table, k, flagged, a.state)
		}
	}
	what := fmt.Sprintf("`%s` by %s", id, who.Key)
	w := r.do(t, who, a.list(), a.table, false)
	if !r.expect(t, what, w, cell, cell) {
		return
	}
	r.leaks(t, what, who, a.table, cell, w)
	if allowed(w.Code) {
		r.partial(t, what, who, a.table, cell, a.list)
		r.tampered(t, what, who, a.table, a.list)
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
		r.seed(t, a.table, owner, flagged, a.state)
	}
	if second := count(); second > first {
		t.Errorf("query count: %s ran %d queries, and %d once %d more records were added; build the list from a fixed number of queries, such as with a join or an IN list, rather than one query per record", what, first, second, moreRecords)
	}
}

func (r *runner) onCreate(t *testing.T, id string, a Action, who Identity, cell Cell) {
	marker := r.newMarker()
	what := fmt.Sprintf("`%s` by %s", id, who.Key)
	w := r.do(t, who, a.create(marker), a.table, true)
	if !r.expect(t, what, w, cell, cell) {
		return
	}
	owner, found := r.byMarker(t, a.table, marker)
	if !allowed(w.Code) {
		if found {
			fail(t, "%s was refused, but the record was saved", what)
		}
		r.leaks(t, what, who, a.table, cell, w)
		return
	}
	r.markers[marker] = markerInfo{table: a.table, owner: who.Key}
	r.leaks(t, what, who, a.table, cell, w)
	rec, _ := r.o.Manifest.RecordFor(a.table)
	switch {
	case !found:
		fail(t, "%s was allowed, but no record in %s holds its marker; build the request so that the marker is saved in the record", what, a.table)
	case rec.Owner != "" && owner != who.Email:
		fail(t, "%s saved the owner %q instead of %q, the person signed in; take the owner from ownership's Create grant, never from the form", what, owner, who.Email)
	default:
		r.recordedBy(t, what, a.table, marker, who.Email)
	}
	r.tampered(t, what, who, a.table, func() *http.Request { return a.create(r.newMarker()) })
}

// ownerKept fails when an allowed write moved the record to another owner,
// such as one named in a forged form field.
func (r *runner) ownerKept(t *testing.T, what, table, key, want string) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	if rec.Owner == "" {
		return
	}
	var owner sql.NullString
	err := r.o.DB.QueryRow(`SELECT "`+rec.Owner+`" FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, key).Scan(&owner)
	if err == sql.ErrNoRows {
		return // deleted
	}
	if err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	if owner.String != want {
		fail(t, "%s changed the record's owner to %q; the owner must never come from the request", what, owner.String)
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
// owner.
func (r *runner) byMarker(t *testing.T, table, marker string) (string, bool) {
	t.Helper()
	return r.byMarkerUnder(t, table, marker, "")
}

// byMarkerUnder is byMarker for a child table, which also sets lastParentOK
// to whether the record names wantParent as its parent, compared as SQLite
// compares the column, so a key matches whatever text form Seed returned.
func (r *runner) byMarkerUnder(t *testing.T, table, marker, wantParent string) (string, bool) {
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
	sel := "''"
	if rec.Owner != "" {
		sel = `"` + rec.Owner + `"`
	}
	psel := "0"
	if rec.IsChild() {
		psel = `"` + rec.Parent + `" = ?`
		args = append([]any{wantParent}, args...)
	}
	var owner sql.NullString
	var sameParent bool
	err = r.o.DB.QueryRow(`SELECT `+sel+`, `+psel+` FROM "`+table+`" WHERE `+strings.Join(conds, " OR ")+` LIMIT 1`, args...).Scan(&owner, &sameParent)
	if err == sql.ErrNoRows {
		return "", false
	}
	if err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	r.lastParentOK = sameParent
	return owner.String, true
}

// foreignParent returns the key of a record of table owned by owner, seeding
// one the first time, for a forged parent column.
func (r *runner) foreignParent(t *testing.T, table, owner string) string {
	t.Helper()
	if k, ok := r.foreign[table+"\x00"+owner]; ok {
		return k
	}
	k, _ := r.seed(t, table, owner, false, "")
	r.foreign[table+"\x00"+owner] = k
	return k
}

// parentKept fails when an allowed write moved a child record under another
// parent, such as one named in a forged form field.
func (r *runner) parentKept(t *testing.T, what, table, key string) {
	t.Helper()
	rec, _ := r.o.Manifest.RecordFor(table)
	want, ok := r.parents[table+"\x00"+key]
	if !rec.IsChild() || !ok {
		return
	}
	// The comparison is SQLite's, so a key is matched as the column
	// stores it, whatever text form Seed returned.
	var got sql.NullString
	var same bool
	err := r.o.DB.QueryRow(`SELECT CAST("`+rec.Parent+`" AS TEXT), "`+rec.Parent+`" = ? FROM "`+table+`" WHERE "`+rec.IDColumn()+`" = ?`, want, key).Scan(&got, &same)
	if err == sql.ErrNoRows {
		return // deleted
	}
	if err != nil {
		t.Fatalf("access matrix: reading %s: %v", table, err)
	}
	if !same {
		fail(t, "%s moved the record from the %s record %s to %s; the parent must never come from the request", what, rec.ChildOf, want, got.String)
	}
}

// onCreateUnder tries adding a record to a child table by who, under a
// parent record of their own when they are a named person and under someone
// else's, and checks each answer against the cell.
func (r *runner) onCreateUnder(t *testing.T, id string, a Action, who Identity, cell Cell) {
	rec, _ := r.o.Manifest.RecordFor(a.table)
	other := Owner
	if who.Key == Owner {
		other = Peer
	}
	owners := []string{other}
	if who.Named() {
		owners = []string{who.Key, other}
	}
	for _, po := range owners {
		parentKey, _ := r.seed(t, rec.ChildOf, po, false, a.state)
		whose := po + "'s record"
		if po == who.Key {
			whose = "their own record"
		}
		what := fmt.Sprintf("`%s` by %s under %s", id, who.Key, whose)
		ok := permits(cell, who.Key, po, false)
		want := map[bool]Cell{true: Yes, false: No}[ok]
		marker := r.newMarker()
		w := r.do(t, who, a.under(parentKey, marker), a.table, true)
		if !r.expect(t, what, w, want, cell) {
			continue
		}
		owner, found := r.byMarkerUnder(t, a.table, marker, parentKey)
		if !allowed(w.Code) {
			if found {
				fail(t, "%s was refused, but the record was saved", what)
			}
			r.leaks(t, what, who, a.table, cell, w)
			if cell != No && w.Code != http.StatusNotFound {
				fail(t, "%s answered %d; the matrix says %s, so a record the reader may not add under must answer 404, as a record that does not exist does", what, w.Code, cell)
			}
			if po != who.Key {
				missing := r.do(t, who, a.under(r.o.MissingID, r.newMarker()), a.table, true)
				if normal(missing) != normal(w) {
					fail(t, "`%s` by %s answers under %s (%d) differently from under a record that does not exist (%d), which tells the reader that the record exists", id, who.Key, whose, w.Code, missing.Code)
				}
			}
			continue
		}
		m := markerInfo{table: a.table, owner: po, parent: r.info[rec.ChildOf+"\x00"+parentKey]}
		if rec.Owner != "" {
			m.owner = who.Key
		}
		r.markers[marker] = m
		r.leaks(t, what, who, a.table, cell, w)
		switch {
		case !found:
			fail(t, "%s was allowed, but no record in %s holds its marker; build the request so that the marker is saved in the record", what, a.table)
		case rec.Owner != "" && owner != who.Email:
			fail(t, "%s saved the owner %q instead of %q, the person signed in; take the owner from ownership's CreateUnder grant, never from the form", what, owner, who.Email)
		case !r.lastParentOK:
			fail(t, "%s saved the record under another %s record than %s; take the parent from ownership's CreateUnder grant, never from the form", what, rec.ChildOf, parentKey)
		}
		r.tampered(t, what, who, a.table, func() *http.Request { return a.under(parentKey, r.newMarker()) })
	}
}

// sample builds one request for the action, for comparing it with the
// row's Route.
func (a Action) sample() *http.Request {
	switch a.kind {
	case onRecord:
		return a.record("1")
	case onList:
		return a.list()
	case onCreate:
		return a.create("mk000000000000")
	case onCreateUnder:
		return a.under("1", "mk000000000000")
	case onCreateOnBehalf:
		return a.onBehalf("someone@example.org", "mk000000000000")
	}
	return nil
}

// routeMatches reports whether route, a ServeMux pattern with its method,
// is the pattern that serves req.
func routeMatches(route string, req *http.Request) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	mux := http.NewServeMux()
	mux.HandleFunc(route, func(http.ResponseWriter, *http.Request) {})
	_, pattern := mux.Handler(req)
	return pattern == route
}
