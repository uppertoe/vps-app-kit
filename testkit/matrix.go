package testkit

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Cell is one cell of the matrix.
type Cell string

const (
	// Yes allows the action on anyone's record.
	Yes Cell = "yes"
	// No refuses the action.
	No Cell = "no"
	// Own allows the action on the person's own record and refuses it on
	// anyone else's, with 404. On a list, the person sees only their own
	// records.
	Own Cell = "own"
	// Flagged allows the action on any record that carries the table's
	// read flag (read_flag in app.yaml) and refuses it, with 404, on every
	// record that does not, the person's own included. Every row on a
	// table with a read flag runs against flagged and unflagged records.
	Flagged Cell = "flagged"
	// OwnOrFlagged allows the action on the person's own records and on
	// anyone's flagged record, and refuses it on anyone else's unflagged
	// record, with 404. It is written "own or flagged".
	OwnOrFlagged Cell = "own or flagged"
)

// cellWords maps what a cell may say to its value.
var cellWords = map[string]Cell{
	"yes": Yes, "no": No, "own": Own, "flagged": Flagged,
	"own or flagged": OwnOrFlagged, "own+flagged": OwnOrFlagged, "own, flagged": OwnOrFlagged,
}

// flagCell reports whether the cell depends on the read flag.
func flagCell(c Cell) bool { return c == Flagged || c == OwnOrFlagged }

// Row is one action in the matrix.
type Row struct {
	// ID is the action's id, the text in backticks in the first column.
	ID string
	// Text is the first column as written.
	Text  string
	Cells map[string]Cell
	// Columns are the identity keys of the row's table, in its order: the
	// fixed identities, and a key "role:<header>" for each role column.
	Columns []string
	// Line is the row's line in the file.
	Line int
	// Route is the route the action requests, as the router registers it,
	// such as "GET /admin/report", from the table's Route column, or ""
	// when the table has none. kitgate compares the access level the app
	// declares for it with the row's cells.
	Route string
}

// RouteHeader heads the column that names each action's route. It is never
// read as a role column.
const RouteHeader = "route"

// routeCellRe is a route cell: a method, then a path that starts with /.
var routeCellRe = regexp.MustCompile(`^([A-Z]+)\s+(/\S*)$`)

// parseRouteCell reads a Route cell, with or without backticks, as
// "METHOD /path".
func parseRouteCell(c string) (string, bool) {
	c = strings.TrimSpace(strings.Trim(strings.TrimSpace(c), "`"))
	m := routeCellRe.FindStringSubmatch(strings.Join(strings.Fields(c), " "))
	if m == nil {
		return "", false
	}
	return m[1] + " " + m[2], true
}

// RolePrefix begins the key of a role column: a column headed by one of the
// app's roles, such as Moderator, beyond the fixed identities. Run resolves
// the header to a role in app.yaml, by its label or its name.
const RolePrefix = "role:"

// required are the identities every matrix table must name. Administrator
// is optional, so an app whose privileged roles are, say, Moderator and
// Editor heads a column for each instead.
var required = []string{Owner, Peer, Anonymous, Network, Card}

// Matrix is a parsed access-matrix.md.
type Matrix struct {
	Rows []Row
}

// headers maps the plain words a column may carry to its identity.
var headers = map[string]string{
	"owner": Owner, "the owner": Owner,
	"peer": Peer, "another person": Peer, "another user": Peer, "someone else": Peer,
	"admin": Admin, "administrator": Admin, "an administrator": Admin,
	"anonymous": Anonymous, "not signed in": Anonymous, "a visitor": Anonymous, "visitor": Anonymous,
	"network": Network, "the network": Network, "organisation's network": Network, "on the network": Network,
	"card": Card, "break-glass card": Card, "a break-glass card": Card,
	"outsider": Outsider, "another tenant": Outsider, "administrator in another tenant": Outsider,
	"another workspace": Outsider, "administrator in another workspace": Outsider,
}

var (
	idRe   = regexp.MustCompile("`([a-z0-9][a-z0-9._-]*)`")
	sepRe  = regexp.MustCompile(`^\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?$`)
	tickRe = regexp.MustCompile("`([a-z]+)`")
)

func splitRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// columns reads a header row, and returns the identity of each column after
// the first, or nil when the row is not a matrix header. A matrix header
// names every required identity once; any other column is a role column.
func columns(cells []string) []string {
	if len(cells) < len(required)+1 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range cells[1:] {
		text := strings.Trim(c, "* ")
		if strings.EqualFold(strings.Trim(text, "` "), RouteHeader) {
			if seen[RouteHeader] {
				return nil
			}
			seen[RouteHeader] = true
			out = append(out, RouteHeader)
			continue
		}
		k := headers[strings.ToLower(text)]
		if m := tickRe.FindStringSubmatch(text); m != nil && isKey(m[1]) {
			k = m[1]
		}
		known := isKey(k)
		if !known {
			name := strings.ToLower(strings.TrimPrefix(strings.Trim(text, "`"), RolePrefix))
			if name == "" {
				return nil
			}
			k = RolePrefix + name
		}
		if seen[k] {
			return nil
		}
		seen[k] = true
		out = append(out, k)
	}
	for _, k := range required {
		if !seen[k] {
			return nil
		}
	}
	return out
}

func isKey(k string) bool {
	for _, key := range Keys {
		if key == k {
			return true
		}
	}
	return false
}

// ParseMatrix reads the matrix from Markdown. Every table whose header names
// the six identities is part of the matrix; other tables and text are
// ignored.
func ParseMatrix(src string) (*Matrix, error) {
	lines := strings.Split(src, "\n")
	m := &Matrix{}
	seen := map[string]int{}
	var errs []error
	bad := func(n int, format string, a ...any) {
		errs = append(errs, fmt.Errorf("access-matrix.md:%d: "+format, append([]any{n}, a...)...))
	}
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), "|") || i+1 >= len(lines) || !sepRe.MatchString(strings.TrimSpace(lines[i+1])) {
			continue
		}
		cols := columns(splitRow(lines[i]))
		if cols == nil {
			continue
		}
		for i += 2; i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|"); i++ {
			n := i + 1
			cells := splitRow(lines[i])
			if len(cells) != len(cols)+1 {
				bad(n, "the row has %d cells; the header has %d", len(cells), len(cols)+1)
				continue
			}
			ids := idRe.FindAllStringSubmatch(cells[0], -1)
			if len(ids) != 1 {
				bad(n, "the first cell must say what the action is and carry its id in backticks, such as `draft.read`")
				continue
			}
			row := Row{ID: ids[0][1], Text: cells[0], Cells: map[string]Cell{}, Columns: identityColumns(cols), Line: n}
			if prev, ok := seen[row.ID]; ok {
				bad(n, "the id `%s` is already used on line %d", row.ID, prev)
				continue
			}
			seen[row.ID] = n
			for j, c := range cells[1:] {
				if cols[j] == RouteHeader {
					r, ok := parseRouteCell(c)
					if !ok {
						bad(n, "the Route cell of `%s` reads %q; write the method and the path as the router registers them, such as `GET /notes`", row.ID, c)
						continue
					}
					row.Route = r
					continue
				}
				v, ok := cellWords[strings.Join(strings.Fields(strings.ToLower(strings.Trim(c, "* "))), " ")]
				if !ok {
					bad(n, "the %s cell of `%s` reads %q; write yes, no, own, flagged or own or flagged", cols[j], row.ID, c)
					continue
				}
				if (cols[j] == Network || cols[j] == Card) && v != No && tenantedCols(cols) {
					bad(n, "the %s cell of `%s` reads %q; it must read no, because an app with workspaces (its matrix has an Another tenant column) admits only signed-in members of a workspace, and a network or a break-glass card belongs to none", cols[j], row.ID, c)
					continue
				}
				if cols[j] == Outsider && v != No {
					bad(n, "the Another tenant cell of `%s` reads %q; it must read no, because no page reaches another tenant's records (the only way across is ownership.Unrestricted, whose reason is published)", row.ID, c)
					continue
				}
				row.Cells[cols[j]] = v
			}
			m.Rows = append(m.Rows, row)
		}
		i--
	}
	if len(m.Rows) == 0 && len(errs) == 0 {
		errs = append(errs, errors.New("access-matrix.md holds no matrix: a table whose header names the action and the identities (Owner, Another person, Not signed in, Network, Break-glass card), with Administrator or a column for each of the app's privileged roles"))
	}
	return m, errors.Join(errs...)
}

// tenantedCols reports whether the header has the Another tenant column,
// which an app with workspaces carries and testkit.Run requires of it.
func tenantedCols(cols []string) bool {
	for _, c := range cols {
		if c == Outsider {
			return true
		}
	}
	return false
}

// identityColumns is cols without the Route column.
func identityColumns(cols []string) []string {
	out := make([]string, 0, len(cols))
	for _, c := range cols {
		if c != RouteHeader {
			out = append(out, c)
		}
	}
	return out
}

// HasRoutes reports whether every row names its route.
func (m *Matrix) HasRoutes() bool {
	for _, r := range m.Rows {
		if r.Route == "" {
			return false
		}
	}
	return len(m.Rows) > 0
}

// LoadMatrix reads and parses the matrix file.
func LoadMatrix(path string) (*Matrix, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseMatrix(string(b))
}
