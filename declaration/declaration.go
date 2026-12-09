// Package declaration builds the app's declaration: what the app holds,
// whom it sends information to and which pages it opens to whom, in a form
// a server can read from the published image without running it.
//
// The template's `make generate` writes it to deploy/declaration.json, and
// the shared CI workflow adds that file, unchanged, to the image as the
// label org.vps-app-kit.declaration. The label sits in the image's
// configuration, which the digest covers, so it cannot change under a pin a
// person reviewed. The server's policy check (the scaffold's
// check-app-declarations.py) reads the label with `docker image inspect`
// and refuses an image that asks for more than the server allows, or that
// was built while a hard-to-undo decision was still provisional
// (HardUnconfirmed).
//
// The output is deterministic: the same app.yaml and route list always give
// the same bytes, with every list sorted and no time or build detail in it,
// so the label never differs between two builds of one commit. The kit's
// version is left out for the same reason: a kit update that changes nothing
// the app declares must not change the file.
package declaration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/provisional"
	"github.com/uppertoe/vps-app-kit/router"
)

// Label is the image label that carries the declaration.
const Label = "org.vps-app-kit.declaration"

// Schema is the declaration's format version. A server that does not know
// the version treats the image as carrying no declaration.
const Schema = 1

// MaxBytes is the largest declaration a server reads.
const MaxBytes = 64 << 10

// Route is one open path, as a Caddy path matcher value, with its reason.
type Route struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Declaration is the label's content. The fields are in alphabetical order,
// which is also the order they are written in.
type Declaration struct {
	// CardPages are the pages a break-glass card may land on.
	CardPages []string `json:"card_pages"`
	// CardRoles are the roles only break-glass cards hold.
	CardRoles []string `json:"card_roles"`
	// DataClass is none, personal or health.
	DataClass string `json:"data_class"`
	// HardUnconfirmed are the hard-to-undo decisions still marked
	// provisional: HARD: in the app's source, each as "file: decision". A
	// server refuses an image whose declaration lists any. The field is
	// always written, as [] when nothing waits, and a server requires it, so
	// a declaration from a kit that could not list these decisions is not
	// mistaken for one with nothing waiting. It is null when the source was
	// not read (Build outside the app's root), which a server also refuses.
	HardUnconfirmed []string `json:"hard_unconfirmed"`
	// Members are the gateway groups whose members the app reads.
	Members []string `json:"members"`
	// Name is the app's folder and service name in the server repo.
	Name string `json:"name"`
	// Network are the paths that admit a request with nobody signed in:
	// one admitted by a network, or a break-glass card.
	Network []string `json:"network"`
	// Outbound are the outside HTTPS services the app calls.
	Outbound []string `json:"outbound"`
	// Public are the paths open to anyone, with their reasons.
	Public []Route `json:"public"`
	// Roles are the app's ordinary roles beyond user.
	Roles []string `json:"roles"`
	// Schema is the format version.
	Schema int `json:"schema"`
	// SMTP is the mail server the app sends through, or "".
	SMTP string `json:"smtp"`
	// Webhooks are the paths that admit signed deliveries, with their
	// senders.
	Webhooks []Route `json:"webhooks"`
}

// Site returns the router.Site that app.yaml describes, as the generated
// Caddy snippet needs it.
func Site(m *manifest.Manifest) router.Site {
	roles := make([]router.RoleDecl, 0, len(m.Roles))
	for _, r := range m.Roles {
		roles = append(roles, router.RoleDecl{Name: r.Name, Label: r.Label, Card: r.Card})
	}
	pages := make([]router.CardPage, 0, len(m.CardPages))
	for _, p := range m.CardPages {
		pages = append(pages, router.CardPage{Path: p.Path, Label: p.Label})
	}
	return router.Site{Name: m.Name, Host: m.SiteHost(), Port: m.Port, MemberGroups: m.Members,
		Label: m.Title, Roles: roles, CardPages: pages}
}

// Build returns the declaration of the app that m and rt describe. It
// refuses an app whose Caddy snippet could not be generated, so that a
// declaration exists only for an app the server could run.
//
// Build reads the hard-to-undo decisions still marked provisional
// (HardUnconfirmed) from the working directory when it is the app's root (it
// holds app.yaml), as it is under make generate and kitlint, so that every
// app on this kit carries them without a change to its own code. Anywhere
// else HardUnconfirmed is nil, written as null, so that a declaration built
// from the wrong directory is refused by a server rather than read as one
// with nothing waiting. BuildIn names the root instead.
func Build(m *manifest.Manifest, rt *router.Router) (Declaration, error) {
	if _, err := os.Stat("app.yaml"); err == nil {
		return BuildIn(".", m, rt)
	}
	return assemble(m, rt)
}

// BuildIn is Build for the app whose source is under root: it lists the
// hard-to-undo decisions still marked provisional there. It refuses a root
// that holds no app.yaml, so that a declaration is never built from the
// wrong directory with nothing listed.
func BuildIn(root string, m *manifest.Manifest, rt *router.Router) (Declaration, error) {
	if _, err := os.Stat(filepath.Join(root, "app.yaml")); err != nil {
		return Declaration{}, fmt.Errorf("declaration: %s is not the app's root: %w", root, err)
	}
	d, err := assemble(m, rt)
	if err != nil {
		return d, err
	}
	d.HardUnconfirmed = Unconfirmed(provisional.Hard(root))
	return d, nil
}

// MaxUnconfirmed is the most hard-to-undo decisions a declaration lists, and
// MaxUnconfirmedText the longest text of one, in bytes. The server reads at
// most 256 items of at most 512 bytes; the last item says how many more
// there are.
const (
	MaxUnconfirmed     = 64
	MaxUnconfirmedText = 300
)

// Unconfirmed returns the declaration's list for the hard-to-undo decisions
// in hard: one "file: decision" item each, cut to MaxUnconfirmedText bytes
// on a rune boundary, with control characters removed, and at most
// MaxUnconfirmed items. It returns an empty list for none.
func Unconfirmed(hard []provisional.Decision) []string {
	out := []string{}
	for i, h := range hard {
		if i == MaxUnconfirmed-1 && len(hard) > MaxUnconfirmed {
			out = append(out, fmt.Sprintf("and %d more", len(hard)-i))
			break
		}
		item := strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, h.File+": "+h.Text)
		if len(item) > MaxUnconfirmedText {
			cut := MaxUnconfirmedText - len("...")
			for cut > 0 && !utf8.RuneStart(item[cut]) {
				cut--
			}
			item = item[:cut] + "..."
		}
		out = append(out, item)
	}
	return out
}

func assemble(m *manifest.Manifest, rt *router.Router) (Declaration, error) {
	var routes []router.Route
	switch {
	case !m.HasSite():
		// An app with no site has no route for a server to forward, so a
		// route table, if it has one, may hold nothing but /healthz.
		if rt != nil {
			for _, r := range rt.Routes() {
				if r.Path != "/healthz" {
					return Declaration{}, fmt.Errorf("declaration: the app has no site (site: false) but registers %s", r.Pattern)
				}
			}
		}
	case rt == nil:
		return Declaration{}, fmt.Errorf("declaration: an app with a site needs its route table")
	default:
		if _, err := rt.Caddy(Site(m)); err != nil {
			return Declaration{}, fmt.Errorf("declaration: %w", err)
		}
		routes = rt.Routes()
	}
	d := Declaration{
		CardPages: []string{}, CardRoles: []string{}, Members: []string{}, Network: []string{},
		Outbound: []string{}, Public: []Route{}, Roles: []string{}, Webhooks: []Route{},
		DataClass: string(m.DataClass), Name: m.Name, Schema: Schema,
	}
	for _, r := range m.Roles {
		if r.Card {
			d.CardRoles = append(d.CardRoles, r.Name)
		} else {
			d.Roles = append(d.Roles, r.Name)
		}
	}
	for _, p := range m.CardPages {
		d.CardPages = append(d.CardPages, p.Path)
	}
	d.Members = append(d.Members, m.Members...)
	d.Outbound = append(d.Outbound, m.Hosts()...)
	if m.Email != nil {
		d.SMTP = strings.ToLower(m.Email.SMTPHost)
	}
	public, hooks, network := map[string]string{}, map[string]string{}, map[string]bool{}
	for _, r := range routes {
		for _, p := range router.MatcherPaths(r.Path) {
			switch {
			case r.Level.IsWebhook():
				hooks[p] = r.Level.Reason()
			case r.Level.Anonymous():
				public[p] = r.Level.Reason()
			case r.Level.AdmitsCards():
				network[p] = true
			}
		}
	}
	for p, why := range public {
		d.Public = append(d.Public, Route{Path: p, Reason: why})
	}
	for p, why := range hooks {
		d.Webhooks = append(d.Webhooks, Route{Path: p, Reason: why})
	}
	for p := range network {
		d.Network = append(d.Network, p)
	}
	for _, s := range [][]string{d.CardPages, d.CardRoles, d.Members, d.Network, d.Outbound, d.Roles} {
		sort.Strings(s)
	}
	for _, rs := range [][]Route{d.Public, d.Webhooks} {
		sort.Slice(rs, func(i, j int) bool { return rs[i].Path < rs[j].Path })
	}
	return d, nil
}

// JSON writes the declaration as one line of JSON followed by a newline, the
// form deploy/declaration.json holds. Characters such as < and & are written
// as themselves, so the file reads as the label does.
func (d Declaration) JSON() ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil {
		return nil, err
	}
	if b.Len() > MaxBytes {
		return nil, fmt.Errorf("declaration: %d bytes is more than the %d a server reads", b.Len(), MaxBytes)
	}
	return b.Bytes(), nil
}
