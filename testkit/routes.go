package testkit

import (
	"fmt"
	"sort"
	"strings"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/manifest"
)

// RouteOptions name the roles of the matrix's fixture identities, as
// Options does for Run.
type RouteOptions struct {
	// UserRoles are the roles Owner and Peer hold. Default user.
	UserRoles []string
	// AdminRole is the role Admin holds besides them. Default admin.
	AdminRole string
	// CardRole is the break-glass card's one role. Default user.
	CardRole string
}

// columnNames are the plain names of the fixed identities, for messages.
var columnNames = map[string]string{
	Owner: "Owner", Peer: "Another person", Admin: "Administrator",
	Anonymous: "Not signed in", Network: "Network", Card: "Break-glass card",
}

func columnName(key string) string {
	if n, ok := columnNames[key]; ok {
		return n
	}
	return strings.TrimPrefix(key, RolePrefix)
}

// CheckRoutes compares the access level the app declares for each route
// the matrix names with the matrix's cells for that route, so that a route
// opened to the wrong role is caught without running the app. routes is
// the app's route table as its -routes flag prints it: one route per line,
// "METHOD PATH LEVEL", with * for a route that serves every method. It
// returns one problem for each mismatch, and none when every route agrees.
//
// Rows that name the same route are taken together. A level is too narrow
// when it refuses an identity that the matrix allows on any of those rows.
// It is too open when it admits an identity that the matrix refuses on
// every one of them, and another level would admit everyone the matrix
// allows while admitting fewer people. The Another tenant column, which an
// app with tenancy carries, is left out: it says nothing about a route's
// level.
func CheckRoutes(m *Matrix, man *manifest.Manifest, routes string, o RouteOptions) []string {
	var problems []string
	declared, err := parseRouteTable(routes)
	if err != nil {
		return []string{err.Error()}
	}
	ids := Identities(o.UserRoles, o.AdminRole, o.CardRole)
	ro := Options{Manifest: man, UserRoles: o.UserRoles, AdminRole: o.AdminRole, CardRole: o.CardRole}

	type group struct {
		route   string
		rows    []Row
		allowed map[string]bool // identity key -> allowed on some row
		keys    map[string]bool // every identity key the rows name
	}
	groups := map[string]*group{}
	var order []string
	for _, row := range m.Rows {
		if row.Route == "" {
			problems = append(problems, fmt.Sprintf("access-matrix.md:%d: `%s` names no route; add a Route column with the method and path the action requests, such as `GET /notes`", row.Line, row.ID))
			continue
		}
		g, ok := groups[row.Route]
		if !ok {
			g = &group{route: row.Route, allowed: map[string]bool{}, keys: map[string]bool{}}
			groups[row.Route] = g
			order = append(order, row.Route)
		}
		g.rows = append(g.rows, row)
		for _, key := range row.Columns {
			// The Another tenant column says nothing about a route's
			// level: its administrator passes every guard the
			// administrator does, and is kept out by the tenant condition
			// in package ownership, which Run checks. ParseMatrix has
			// already refused any cell in it other than no.
			if key == Outsider {
				continue
			}
			if _, ok := ids[key]; !ok {
				id, err := roleIdentity(ro, key)
				if err != nil {
					problems = append(problems, fmt.Sprintf("access-matrix.md:%d: %v", row.Line, err))
					continue
				}
				ids[key] = id
			}
			g.keys[key] = true
			if row.Cells[key] != No {
				g.allowed[key] = true
			}
		}
	}

	candidates := candidateLevels(man, o.AdminRole)
	for _, route := range order {
		g := groups[route]
		var rowIDs []string
		for _, r := range g.rows {
			rowIDs = append(rowIDs, "`"+r.ID+"`")
		}
		which := strings.Join(rowIDs, ", ")
		level, ok := lookupRoute(declared, route)
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: the matrix names this route for %s, but the app declares no such route", route, which))
			continue
		}
		keys := sortedIdentityKeys(g.keys)
		admits := func(l access.Level) map[string]bool {
			out := map[string]bool{}
			for _, k := range keys {
				if l.Admits(ids[k].Gateway()) {
					out[k] = true
				}
			}
			return out
		}
		got := admits(level)
		var narrow, open []string
		for _, k := range keys {
			switch {
			case g.allowed[k] && !got[k]:
				narrow = append(narrow, columnName(k))
			case !g.allowed[k] && got[k]:
				open = append(open, columnName(k))
			}
		}
		if len(narrow) > 0 {
			problems = append(problems, fmt.Sprintf("%s is declared %s, which refuses %s, but the matrix allows them on %s", route, level, join(narrow), which))
		}
		if len(open) == 0 {
			continue
		}
		// The tightest level that admits everyone the matrix allows and
		// strictly fewer than the declared level.
		var best access.Level
		bestN := -1
		for _, c := range candidates {
			a := admits(c)
			if !subset(g.allowed, a) || !subset(a, got) || len(a) >= len(got) {
				continue
			}
			if bestN < 0 || len(a) < bestN {
				best, bestN = c, len(a)
			}
		}
		if bestN >= 0 {
			problems = append(problems, fmt.Sprintf("%s is declared %s, which admits %s, but the matrix refuses them on %s; declare it %s", route, level, join(open), which, best))
		}
	}
	return problems
}

// candidateLevels are the levels a route of the app could declare.
func candidateLevels(man *manifest.Manifest, adminRole string) []access.Level {
	if adminRole == "" {
		adminRole = "admin"
	}
	out := []access.Level{access.Role(gateway.RoleUser), access.UserOrNetwork(), access.Public("candidate")}
	seen := map[string]bool{gateway.RoleUser: true, adminRole: true}
	out = append(out, access.Role(adminRole))
	if man == nil {
		return out
	}
	for _, r := range man.Roles {
		if seen[r.Name] {
			continue
		}
		seen[r.Name] = true
		if r.Card {
			out = append(out, access.CardRole(r.Name))
		} else {
			out = append(out, access.Role(r.Name))
		}
	}
	return out
}

type declaredRoute struct {
	method, path string
	level        access.Level
}

// parseRouteTable reads the app's -routes output.
func parseRouteTable(table string) ([]declaredRoute, error) {
	var out []declaredRoute
	for i, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) < 3 {
			return nil, fmt.Errorf("the app's route table, line %d: %q is not METHOD PATH LEVEL", i+1, line)
		}
		l, err := access.ParseLevel(strings.Join(f[2:], " "))
		if err != nil {
			return nil, fmt.Errorf("the app's route table, line %d, %s %s: %v", i+1, f[0], f[1], err)
		}
		out = append(out, declaredRoute{method: f[0], path: f[1], level: l})
	}
	return out, nil
}

// lookupRoute finds the level of "METHOD /path" in the table. A route
// registered without a method (* in the table) serves every method.
func lookupRoute(table []declaredRoute, route string) (access.Level, bool) {
	method, path, _ := strings.Cut(route, " ")
	for _, d := range table {
		if d.path == path && (d.method == method || d.method == "*") {
			return d.level, true
		}
	}
	return access.Level{}, false
}

func sortedIdentityKeys(m map[string]bool) []string {
	rank := map[string]int{}
	for i, k := range Keys {
		rank[k] = i
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, iok := rank[out[i]]
		rj, jok := rank[out[j]]
		switch {
		case iok && jok:
			return ri < rj
		case iok != jok:
			return iok
		}
		return out[i] < out[j]
	})
	return out
}

// subset reports whether every key true in a is true in b.
func subset(a, b map[string]bool) bool {
	for k, v := range a {
		if v && !b[k] {
			return false
		}
	}
	return true
}

func join(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
