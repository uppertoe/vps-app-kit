package router

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/gateway"
)

// Site describes where the app is served, for the generated snippet.
type Site struct {
	// Name is the app's folder and service name under apps/ in the server
	// repo, such as "events".
	Name string
	// Host is the site address, such as "bookings.{$DOMAIN}".
	Host string
	// Port is the port the container listens on. Default 8080.
	Port int
	// MemberGroups are the groups the app reads from the gateway's members
	// endpoint (app.yaml's members). The snippet carries them as a
	// "scaffold-members" marker, from which the server's route renderer
	// creates the app's private network to the gateway.
	MemberGroups []string
	// Label is the name the gateway's admin pages show for the app
	// (app.yaml's title).
	Label string
	// Roles are the app's roles beyond user (app.yaml's roles). Every role
	// a route needs, other than user, must be declared here.
	Roles []RoleDecl
	// CardPages are the pages a break-glass card may land on. Each must be
	// a GET route whose level admits a card (access.UserOrNetwork or
	// access.CardRole).
	CardPages []CardPage
}

// CardPage is one page a break-glass card may land on, with the label the
// gateway's admin pages show when a card is made.
type CardPage struct {
	Path  string
	Label string
}

// RoleDecl is one declared role.
type RoleDecl struct {
	Name  string
	Label string
	// Card marks a card role: one the gateway gives only to break-glass
	// cards, which routes need with access.CardRole.
	Card bool
}

var (
	siteNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	roleNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// caddyMatch is one generated handle block.
type caddyMatch struct {
	paths []string // Caddy path matcher values
	level access.Level
	key   string // the literal prefix, for ordering
	exact bool
	from  []string
}

// Caddy renders the app's .caddy snippet. Every registered path gets a named
// matcher and a handle block with its level's guard; the blocks are ordered
// most specific first, as Go's ServeMux chooses; and a final handle answers
// 404 for any path the app did not register, so nothing undeclared reaches
// the container. It returns an error when two routes would share a Caddy
// matcher with different levels, which Go can tell apart and Caddy cannot.
func (rt *Router) Caddy(site Site) (string, error) {
	if !siteNameRe.MatchString(site.Name) {
		return "", fmt.Errorf("router: site name %q must be lower-case letters, digits and hyphens", site.Name)
	}
	if site.Host == "" || strings.ContainsAny(site.Host, " \t\r\n\"") {
		return "", fmt.Errorf("router: site host %q is not a single address", site.Host)
	}
	if site.Port == 0 {
		site.Port = 8080
	}
	upstream := fmt.Sprintf("%s:%d", site.Name, site.Port)

	byKey := map[string]*caddyMatch{}
	for _, r := range rt.Routes() {
		paths, key, exact := caddyPaths(r.Path)
		for _, p := range paths {
			if strings.ContainsAny(p, "{}") {
				return "", fmt.Errorf("router: %s became the Caddy path %s, which still holds a wildcard; this is a fault in the kit", r.Pattern, p)
			}
		}
		// Exact paths are told apart by the whole path; prefixes by their
		// literal part, so "/p/" and "/p/{id}" land in one block.
		id := "prefix " + key
		if exact {
			id = "exact " + key
		}
		if m, ok := byKey[id]; ok {
			if !m.level.Equal(r.Level) {
				return "", fmt.Errorf("router: %s (%s) and %s (%s) both become Caddy %s; give them distinct literal prefixes",
					m.from[0], m.level, r.Pattern, r.Level, id)
			}
			for _, p := range paths {
				if !contains(m.paths, p) {
					m.paths = append(m.paths, p)
				}
			}
			m.from = append(m.from, r.Pattern)
			continue
		}
		byKey[id] = &caddyMatch{paths: paths, level: r.Level, key: key, exact: exact, from: []string{r.Pattern}}
	}
	matches := make([]*caddyMatch, 0, len(byKey))
	for _, m := range byKey {
		matches = append(matches, m)
	}
	sort.Slice(matches, func(i, j int) bool {
		a, b := matches[i], matches[j]
		if a.exact != b.exact {
			return a.exact
		}
		if len(a.key) != len(b.key) {
			return len(a.key) > len(b.key)
		}
		return a.key < b.key
	})

	var b strings.Builder
	w := func(depth int, s string) { b.WriteString(strings.Repeat("\t", depth) + s + "\n") }
	w(0, "# Generated from the app's route list by vps-app-kit. Do not edit:")
	w(0, "# change the routes in the app, then run make generate.")
	w(0, "# Keep comments free of braces: the server's route renderer counts them.")
	if len(site.MemberGroups) > 0 {
		for _, g := range site.MemberGroups {
			if !regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`).MatchString(g) {
				return "", fmt.Errorf("router: member group %q is not a group name", g)
			}
		}
		w(0, "# scaffold-members: "+strings.Join(site.MemberGroups, " ")+" -- reads these groups' members from the gateway")
	}
	// The server's route renderer requires every site to declare who may
	// reach it: a site with a gate marks each open block with an open-path
	// marker; a site with no gate at all carries one public marker.
	gated, hasUser := false, false
	declared := map[string]bool{}
	cardRole := map[string]bool{}
	var cardRoles []string
	for _, r := range site.Roles {
		if !roleNameRe.MatchString(r.Name) || r.Name == "user" {
			return "", fmt.Errorf("router: declared role %q must be a role name other than user", r.Name)
		}
		if strings.TrimSpace(r.Label) == "" || strings.ContainsAny(r.Label, "\"{}\r\n") {
			return "", fmt.Errorf("router: role %q needs a one-line label without quotes or braces", r.Name)
		}
		declared[r.Name] = true
		if r.Card {
			cardRole[r.Name] = true
			cardRoles = append(cardRoles, r.Name)
		}
	}
	var reasons []string
	for _, m := range matches {
		if m.level.Anonymous() {
			reasons = append(reasons, m.level.Reason())
			continue
		}
		gated = true
		role := m.level.RoleName()
		if role == "user" {
			hasUser = true
		} else if !declared[role] {
			return "", fmt.Errorf("router: %s needs the role %q, which app.yaml does not declare under roles", m.from[0], role)
		}
		switch {
		case m.level.IsCardRole() && !cardRole[role]:
			return "", fmt.Errorf("router: %s needs the card role %q, which app.yaml declares as an ordinary role; add card: true to it", m.from[0], role)
		case !m.level.IsCardRole() && cardRole[role]:
			return "", fmt.Errorf("router: %s needs %q with access.Role, but app.yaml declares it as a card role, which only cards hold; use access.CardRole", m.from[0], role)
		}
	}
	if gated && !hasUser {
		// The gateway's manifest needs the user role on every app.
		return "", fmt.Errorf("router: the app has role routes but none needs the user role; give at least one route access.Role(\"user\")")
	}
	if err := rt.checkCardPages(site.CardPages, matches); err != nil {
		return "", err
	}
	tenanted := gateway.TenancyRequired()
	if tenanted {
		if len(site.CardPages) > 0 || len(cardRoles) > 0 {
			return "", fmt.Errorf("router: an app with workspaces admits only signed-in members of a workspace, so it declares no card roles or card pages; a break-glass card belongs to no workspace")
		}
		for _, m := range matches {
			if m.level.AdmitsCards() {
				return "", fmt.Errorf("router: %s is %s, but an app with workspaces admits only signed-in members of a workspace; a network or a break-glass card belongs to none", m.from[0], m.level)
			}
		}
	}
	if !gated {
		w(0, "# scaffold-lint: public -- "+strings.Join(reasons, "; "))
	} else {
		if rt.opts.App != "" {
			// The app names itself to the router, so it can check the
			// gateway's signed identity: the server's route renderer then
			// mounts the gateway's key set into it. The marker follows App
			// rather than GATEWAY_ASSERTION because the snippet is generated
			// without the server's settings, and one committed snippet serves
			// every server whatever mode each sets.
			if rt.opts.App != site.Name {
				return "", fmt.Errorf("router: Options.App is %q but the site is named %q; both must be app.yaml's name, which the gateway signs as the audience", rt.opts.App, site.Name)
			}
			w(0, "# scaffold-signed-identity -- checks the gateway's signed identity on gated requests")
		}
		if tenanted {
			// The server's route renderer turns this into the gateway's
			// @tenant line, so the gateway signs the person's workspace in
			// the identity note for this app alone.
			w(0, "# scaffold-tenant -- signs the workspace in the identity note")
		}
		if site.Label != "" {
			if strings.ContainsAny(site.Label, "\"{}\r\n") {
				return "", fmt.Errorf("router: app label %q must be one line without quotes or braces", site.Label)
			}
			w(0, fmt.Sprintf("# scaffold-app-label: %q", site.Label))
		}
		if len(site.Roles) > 0 {
			var decl []string
			for _, r := range site.Roles {
				decl = append(decl, fmt.Sprintf("%s %q", r.Name, r.Label))
			}
			w(0, "# scaffold-roles: "+strings.Join(decl, " "))
		}
		if len(cardRoles) > 0 {
			w(0, "# scaffold-card-roles: "+strings.Join(cardRoles, " "))
		}
		if len(site.CardPages) > 0 {
			var decl []string
			for _, cp := range site.CardPages {
				decl = append(decl, fmt.Sprintf("%s %q", cp.Path, cp.Label))
			}
			w(0, "# scaffold-card-pages: "+strings.Join(decl, " "))
		}
	}
	w(0, site.Host+" {")
	for i, m := range matches {
		name := fmt.Sprintf("@r%d", i+1)
		w(1, "# "+commentSafe(strings.Join(m.from, ", "))+": "+m.level.String())
		w(1, name+" path "+strings.Join(m.paths, " "))
		w(1, "handle "+name+" {")
		if gated && m.level.Anonymous() {
			reason := m.level.Reason()
			if m.level.IsWebhook() {
				reason = "a signed webhook from " + reason
			}
			w(2, "# scaffold-lint: open-path -- "+strings.Join(m.paths, " ")+": "+reason)
		}
		for _, line := range m.level.CaddyLines(site.Name, upstream, rt.opts.MaxWebhookBody) {
			w(2, line)
		}
		w(1, "}")
	}
	w(1, "# Any path the app did not register: answered 404 by Caddy, so nothing")
	w(1, "# undeclared reaches the app. On a site with roles it is answered only")
	w(1, "# to a holder of the user role, as the renderer requires of a catch-all.")
	w(1, "handle {")
	if gated {
		w(2, fmt.Sprintf("import role_gate %q %q", site.Name, "user"))
	}
	w(2, "respond 404")
	w(1, "}")
	w(0, "}")
	out := b.String()
	if err := checkComments(out); err != nil {
		return "", err
	}
	return out, nil
}

// checkCardPages refuses a card page that a card could not open: one that
// is not a GET route, or whose block's level the app's own check does not
// open to a card. matches are in Caddy's order, most specific first.
func (rt *Router) checkCardPages(pages []CardPage, matches []*caddyMatch) error {
	seen := map[string]bool{}
	for _, cp := range pages {
		if !strings.HasPrefix(cp.Path, "/") || strings.ContainsAny(cp.Path, " \t\r\n\"{}*?#") {
			return fmt.Errorf("router: card page %q must be a path starting with / with no spaces, quotes, braces, wildcards or query", cp.Path)
		}
		if strings.TrimSpace(cp.Label) == "" || strings.ContainsAny(cp.Label, "\"{}\t\r\n") {
			return fmt.Errorf("router: card page %s needs a one-line label without quotes, braces or tabs", cp.Path)
		}
		// Only a trailing slash may leave a segment empty.
		segs := strings.Split(cp.Path[1:], "/")
		for i, seg := range segs {
			if seg == "." || seg == ".." || (seg == "" && i < len(segs)-1) {
				return fmt.Errorf("router: card page %q has an empty, . or .. segment, which the server's renderer refuses", cp.Path)
			}
		}
		if seen[cp.Path] {
			return fmt.Errorf("router: card page %s is listed twice", cp.Path)
		}
		seen[cp.Path] = true
		var m *caddyMatch
		for _, c := range matches {
			if caddyCovers(c.paths, cp.Path) {
				m = c
				break
			}
		}
		if m == nil {
			return fmt.Errorf("router: card page %s is not a registered path", cp.Path)
		}
		if !m.level.AdmitsCards() {
			return fmt.Errorf("router: card page %s is %s (%s), which a break-glass card cannot open; register it with access.UserOrNetwork or access.CardRole", cp.Path, m.from[0], m.level)
		}
		get := false
		for _, r := range rt.routes {
			if (r.Method == "GET" || r.Method == "") && caddyCovers(func() []string { p, _, _ := caddyPaths(r.Path); return p }(), cp.Path) {
				get = true
				break
			}
		}
		if !get {
			return fmt.Errorf("router: card page %s has no GET route, so a card would land on nothing", cp.Path)
		}
	}
	return nil
}

// caddyCovers reports whether a Caddy path matcher with these values
// matches path.
func caddyCovers(paths []string, path string) bool {
	for _, p := range paths {
		if strings.HasSuffix(p, "*") {
			if strings.HasPrefix(path, strings.TrimSuffix(p, "*")) {
				return true
			}
		} else if p == path {
			return true
		}
	}
	return false
}

// MatcherPaths returns the Caddy path matcher values the generated snippet
// uses for a route's path (Route.Path), such as "/x" and "/x/*" for the
// subtree "/x/".
func MatcherPaths(path string) []string {
	paths, _, _ := caddyPaths(path)
	return paths
}

// caddyPaths turns a ServeMux path into Caddy path matcher values. A literal
// path stays exact, as does one that ends in {$} with no other wildcard;
// "/x/" (a subtree) becomes "/x" and "/x/*"; a path with a wildcard segment,
// {name} or {name...}, is cut at the first wildcard and becomes a prefix,
// whatever follows it, {$} included. key is the literal part, used to order
// the blocks. A matcher value never holds a brace.
func caddyPaths(path string) (paths []string, key string, exact bool) {
	// {$} ends the pattern at its slash. With no other wildcard the path is
	// exact; after a wildcard, such as /x/{a}/{$}, the path is cut at that
	// wildcard below like any other.
	if p, ok := strings.CutSuffix(path, "/{$}"); ok {
		p += "/"
		if !strings.Contains(p, "{") {
			return []string{p}, p, true
		}
		path = p
	}
	if i := strings.Index(path, "{"); i >= 0 {
		prefix := path[:i]
		if !strings.HasSuffix(prefix, "/") {
			prefix = prefix[:strings.LastIndex(prefix, "/")+1]
		}
		return []string{prefix + "*"}, prefix, false
	}
	if strings.HasSuffix(path, "/") {
		if path == "/" {
			return []string{"/*"}, "/", false
		}
		return []string{strings.TrimSuffix(path, "/"), path + "*"}, path, false
	}
	return []string{path}, path, true
}

func checkComments(s string) error {
	for i, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") && strings.ContainsAny(t, "{}") {
			return fmt.Errorf("router: generated line %d is a comment containing a brace: %s", i+1, t)
		}
	}
	return nil
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// commentSafe replaces the braces of ServeMux wildcards, which a comment in
// a .caddy file must not contain.
func commentSafe(s string) string {
	return strings.NewReplacer("{", "<", "}", ">").Replace(s)
}
