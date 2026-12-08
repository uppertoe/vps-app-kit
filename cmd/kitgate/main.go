// Command kitgate tests an app's access rules through the real sign-in chain.
//
// Given the app's image, it reads the app's own route list and generated
// Caddy snippet from the image, renders the snippet with the scaffold's route
// renderer (which also writes the app-roles manifest the gateway reads), then
// starts the production Caddy with the gateway's guard snippets, the published
// gateway image and the app. An administrator signs in, sets up an
// authenticator with the gateway's setup code as the first administrator on a
// server does, and gives each role the routes use to its own test person, as
// the gateway's admin pages do on a server. Every person signs in for real, reading each one-time code from the
// gateway's log, and requests every route. Each route must admit exactly the
// holders of its role, and must refuse path variants, forged identity headers
// and cross-site writes.
//
// The gateway signs every identity it sends, and the app runs with
// GATEWAY_ASSERTION=enforce (or the mode -assertion names), so every admitted
// request also proves that the app accepts the real gateway's signed
// assertions; kitgate then goes round Caddy to check that the app refuses
// forged ones (see signed.go).
//
//	kitgate -image app:ci
//
// Needs Docker with Compose v2. Leaves nothing behind unless -keep is given.
package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/testkit"
	_ "modernc.org/sqlite"
)

// The versions under test. Renovate keeps the image digests current; the
// guard snippets come from the gateway's repository at the commit named here.
const (
	defaultGatewayImage = "ghcr.io/uppertoe/vps-scaffold-auth:latest@sha256:72c29d9383344ad5359824214851385614540e7b5212c3547baa6379d2cf6806"
	defaultGatewayRef   = "f4da8007ddf67120863883516c82d0fba4bcdfd6"
	// The scaffold commit whose route renderer must accept the app's snippet,
	// as the server repo's render will. Keep it at vps-base-template's main.
	defaultScaffoldRef = "85c548dff82c68d3b7846afb316c017c63f72ec4"
	defaultCaddyImage  = "caddy:2.11.9-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0"
	// A TCP forwarder that stands for the organisation's network: requests through
	// it reach Caddy from insideAddr, which the gateway is told is a network.
	defaultSocatImage = "alpine/socat:1.8.1.3@sha256:0e7fa20211dba39c1759e602901c4b0121a17ab626cdce7f2c001ad73a5f6771"
	insideNetwork     = "kitgate"
	domain            = "e2e.test"
)

// Each run has a Compose project, a test network and local ports of its
// own (see run.go), so two runs on one machine, such as two sessions or two
// CI jobs on one runner, never touch each other's stack, and each run tears
// down only its own.
var (
	project      = "kitgate"
	insideSubnet = "198.18.0.0/24"
	insideAddr   = "198.18.0.10"
)

var (
	image        = flag.String("image", "", "the app image to test (required)")
	gatewayImage = flag.String("gateway-image", defaultGatewayImage, "the gateway image")
	gatewayRef   = flag.String("gateway-ref", defaultGatewayRef, "the gateway commit whose deploy/auth.caddy is used")
	caddyImage   = flag.String("caddy-image", defaultCaddyImage, "the Caddy image")
	scaffoldRef  = flag.String("scaffold-ref", defaultScaffoldRef, "the vps-base-template commit whose route renderer is used")
	port         = flag.Int("port", 18443, "local port for Caddy")
	socatImage   = flag.String("socat-image", defaultSocatImage, "the TCP forwarder that stands for a network")
	insidePort   = flag.Int("inside-port", 18444, "local port for requests from inside the test network")
	keep         = flag.Bool("keep", false, "leave the stack running")
	assertion    = flag.String("assertion", "enforce", "the app's GATEWAY_ASSERTION: off, warn or enforce")
	matrixPath   = flag.String("matrix", "design-docs/access-matrix.md", "the app's access matrix, whose Route column is compared with the level each route declares; none skips the comparison")
	manifestPath = flag.String("manifest", "app.yaml", "the app's manifest, for the roles the matrix's columns name")
	adminRole    = flag.String("admin-role", "admin", "the role the matrix's Administrator column holds")
)

func main() {
	flag.Parse()
	if *image == "" {
		fmt.Fprintln(os.Stderr, "kitgate: -image is required")
		os.Exit(2)
	}
	mode, err := gateway.ParseAssertionMode(*assertion)
	if err != nil {
		fmt.Fprintln(os.Stderr, "kitgate:", err)
		os.Exit(2)
	}
	sweep()
	if err := newRun(); err != nil {
		fmt.Fprintln(os.Stderr, "kitgate:", err)
		os.Exit(2)
	}
	fmt.Println("kitgate: this run's Compose project is", project)
	t := &tester{assertion: mode}
	err = t.run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "kitgate:", err)
	}
	if len(t.failures) > 0 || err != nil {
		if t.dir != "" {
			t.printLogs()
		}
	}
	if t.dir != "" && *keep {
		fmt.Printf("kitgate: the stack is left running, labelled so that later runs' sweeps leave it alone; remove it with docker compose -p %s down -v\n", project)
	}
	if t.dir != "" && !*keep {
		_ = t.compose("down", "-v", "--remove-orphans")
		os.RemoveAll(t.dir)
	}
	fmt.Printf("\n%d checks, %d failed\n", t.checks, len(t.failures))
	for _, f := range t.failures {
		fmt.Println("FAIL", f)
	}
	if len(t.failures) > 0 || err != nil {
		os.Exit(1)
	}
}

// --- the app's declared routes ---------------------------------------------

type route struct {
	method, path, level string
}

type level struct {
	kind string // public, webhook, role or unknown
	role string // for a role level, the role it needs
	// network is true for UserOrNetwork, which Caddy guards as the user
	// role and the app also opens to a request with nobody signed in.
	network bool
	// card is true for CardRole: the gateway's lowest tier, which also
	// admits every holder of an ordinary role and a network.
	card bool
}

func parseLevel(s string) level {
	switch {
	case strings.HasPrefix(s, "public"):
		return level{kind: "public"}
	case strings.HasPrefix(s, "webhook"):
		return level{kind: "webhook"}
	case s == "role user or network":
		// Caddy guards it as the user role, so the people kitgate signs in
		// as see the user role's answers; testNetwork tries the rest.
		return level{kind: "role", role: "user", network: true}
	case strings.HasPrefix(s, "card role "):
		if f := strings.Fields(strings.TrimPrefix(s, "card role ")); len(f) == 1 && f[0] != "user" {
			return level{kind: "role", role: f[0], card: true}
		}
	case strings.HasPrefix(s, "role "):
		if f := strings.Fields(strings.TrimPrefix(s, "role ")); len(f) == 1 {
			return level{kind: "role", role: f[0]}
		}
	}
	return level{kind: "unknown"}
}

func parseRoutes(table string) []route {
	var out []route
	for _, line := range strings.Split(table, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		out = append(out, route{method: f[0], path: f[1], level: strings.Join(f[2:], " ")})
	}
	return out
}

// concrete turns a ServeMux pattern into a path that matches it.
func concrete(p string) string {
	p = strings.ReplaceAll(p, "{$}", "")
	return regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(p, "x")
}

// --- the access matrix -----------------------------------------------------

// compareMatrix compares the level each route declares with the cells of
// the matrix rows that name it (testkit.CheckRoutes), before any container
// starts, so a route opened to the wrong role fails here on its own.
func (t *tester) compareMatrix(table string) {
	if *matrixPath == "none" {
		fmt.Println("kitgate: -matrix none, so the routes were not compared with the access matrix")
		return
	}
	fmt.Println("kitgate: comparing each route's level with", *matrixPath)
	t.checks++
	m, err := testkit.LoadMatrix(*matrixPath)
	if err != nil {
		t.failf("the access matrix: %v (run kitgate from the app's root, or give -matrix)", err)
		return
	}
	var man *manifest.Manifest
	if b, err := os.ReadFile(*manifestPath); err == nil {
		if man, err = manifest.Parse(b); err != nil {
			t.failf("the manifest %s: %v", *manifestPath, err)
			return
		}
	}
	for _, p := range testkit.CheckRoutes(m, man, table, testkit.RouteOptions{AdminRole: *adminRole}) {
		t.failf("route and matrix disagree: %s", p)
	}
	t.checks += len(m.Rows)
}

// --- people -----------------------------------------------------------------

type person struct {
	name  string
	email string // "" for anonymous
	// role is the one role this person holds in the app, or "" for a
	// signed-in person the administrator has given no role.
	role string
	b    *browser
}

// admitted reports whether the route's level admits this person. Any role
// satisfies the user role, as the gateway's own check does.
func (p *person) admitted(l level) bool {
	switch l.kind {
	case "public", "webhook":
		return true
	case "role":
		if l.card {
			// A card role is never given to a person; any ordinary role
			// passes its path.
			return p.role != ""
		}
		return p.role != "" && (p.role == l.role || l.role == "user")
	}
	return false
}

// --- the stack --------------------------------------------------------------

type tester struct {
	service      string
	app          string // the app's name in the gateway's role manifest
	roles        []string
	appRoles     string // the rendered app-roles manifest
	authCaddy    string
	memberGroups []string
	network      bool       // a route is UserOrNetwork, so the stack has a network
	dataKey      string     // the gateway's DATA_ENCRYPTION_KEY, hex
	totpSetup    string     // the gateway's TOTP_SETUP_CODE
	cardPages    []string   // from the snippet's scaffold-card-pages marker
	cards        []cardSpec // the cards administer made
	dir          string
	appHost      string
	routes       []route
	people       []*person
	started      time.Time
	checks       int
	failures     []string
	appPort      string                // the port the app listens on
	assertion    gateway.AssertionMode // the app's GATEWAY_ASSERTION
	key          signedid.Key          // the gateway's signing key
	appChecks    bool                  // the app reported checking the assertion
	// tenancy is true when app.yaml declares tenancy: the app then starts
	// only with GATEWAY_SENDS_TENANT=true and in enforce.
	tenancy bool
}

// cardSpec is one break-glass card kitgate makes: the role it holds and the
// page it lands on.
type cardSpec struct{ label, role, page string }

func (t *tester) failf(format string, a ...any) {
	t.failures = append(t.failures, fmt.Sprintf(format, a...))
}

func (t *tester) check(ok bool, format string, a ...any) {
	t.checks++
	if !ok {
		t.failf(format, a...)
	}
}

func (t *tester) compose(args ...string) error {
	cmd := exec.Command("docker", append([]string{"compose", "-p", project, "-f", filepath.Join(t.dir, "compose.yml")}, args...)...)
	cmd.Dir = t.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("docker compose %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return nil
}

func (t *tester) logs(service string) string {
	out, _ := exec.Command("docker", "compose", "-p", project, "-f", filepath.Join(t.dir, "compose.yml"),
		"logs", "--no-log-prefix", "--no-color", service).CombinedOutput()
	return string(out)
}

func (t *tester) printLogs() {
	for _, s := range []string{"auth", "caddy", t.service} {
		lines := strings.Split(strings.TrimSpace(t.logs(s)), "\n")
		if len(lines) > 40 {
			lines = lines[len(lines)-40:]
		}
		fmt.Printf("\n--- %s log (last %d lines) ---\n%s\n", s, len(lines), strings.Join(lines, "\n"))
	}
}

func dockerRun(args ...string) (string, error) {
	out, err := exec.Command("docker", append([]string{"run", "--rm"}, args...)...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("%v: %s", err, ee.Stderr)
		}
	}
	return string(out), err
}

var (
	membersRe  = regexp.MustCompile(`(?m)^# scaffold-members: ([a-z0-9_ -]+?) --`)
	siteRe     = regexp.MustCompile(`(?m)^([a-z0-9-]+)\.\{\$DOMAIN\} \{$`)
	upstreamRe = regexp.MustCompile(`(?m)(?:reverse_proxy|import role)(?: "[^"]*")* ([a-z0-9-]+):(\d+)\b`)
	appRe      = regexp.MustCompile(`(?m)^\s*import role "([a-z0-9_-]+)"`)
	cardPageRe = regexp.MustCompile(`(?m)^# scaffold-card-pages: (.+)$`)
	pairRe     = regexp.MustCompile(`(\S+) "[^"]*"`)
)

func (t *tester) run() error {
	if err := t.readTenancy(); err != nil {
		return err
	}
	table, err := dockerRun(*image, "-routes")
	if err != nil {
		return fmt.Errorf("listing the app's routes: %w", err)
	}
	snippet, err := dockerRun(*image, "-caddy")
	if err != nil {
		return fmt.Errorf("generating the app's Caddy snippet: %w", err)
	}
	t.routes = parseRoutes(table)
	t.compareMatrix(table)
	site := siteRe.FindStringSubmatch(snippet)
	up := upstreamRe.FindStringSubmatch(snippet)
	if site == nil || up == nil {
		return errors.New("could not read the site address or upstream from the app's snippet")
	}
	t.appHost = site[1] + "." + domain
	service := up[1]
	t.service = service
	t.appPort = up[2]
	if mm := membersRe.FindStringSubmatch(snippet); mm != nil {
		t.memberGroups = strings.Fields(mm[1])
	}

	if m := appRe.FindStringSubmatch(snippet); m != nil {
		t.app = m[1]
	}
	if m := cardPageRe.FindStringSubmatch(snippet); m != nil {
		for _, p := range pairRe.FindAllStringSubmatch(m[1], -1) {
			t.cardPages = append(t.cardPages, p[1])
		}
	}
	t.dataKey = randHex(32)
	t.totpSetup = randHex(16)

	// Who to test as: one holder for each role the routes use, a signed-in
	// person with no role in the app, and nobody at all.
	used := map[string]bool{}
	for _, r := range t.routes {
		l := parseLevel(r.level)
		if l.kind == "unknown" {
			return fmt.Errorf("the route table has a level kitgate does not know: %q", r.level)
		}
		switch {
		case l.card:
			// Only a card holds a card role; the people tested hold the
			// user role, which passes a card role's path.
			used["user"] = true
			t.network = true
		case l.kind == "role":
			used[l.role] = true
		}
		if l.network {
			t.network = true
		}
	}
	t.roles = sorted(used)
	if len(t.roles) > 0 && t.app == "" {
		return errors.New("the routes need roles, but the snippet names no app in an import role guard")
	}
	t.people = []*person{{name: "anonymous"}}
	for _, role := range t.roles {
		t.people = append(t.people, &person{name: "holder of " + role, email: role + "-holder@example.org", role: role})
	}
	if len(t.roles) > 0 {
		t.people = append(t.people, &person{name: "signed in with no role in the app", email: "outsider@example.net"})
	}

	authCaddy, err := fetch("https://raw.githubusercontent.com/uppertoe/vps-scaffold-auth/" + *gatewayRef + "/deploy/auth.caddy")
	if err != nil {
		return fmt.Errorf("fetching the gateway's guard snippets: %w", err)
	}
	// A server's copy marks the sign-in site public, as the renderer requires
	// of every site; the gateway's own copy leaves that to the server.
	if !strings.Contains(authCaddy, "# scaffold-lint: public -- the sign-in service") {
		authCaddy = strings.Replace(authCaddy, "\nauth.{$DOMAIN} {", "\n# scaffold-lint: public -- the sign-in service itself\nauth.{$DOMAIN} {", 1)
	}
	t.authCaddy = authCaddy
	t.checkRender(snippet, service)
	if t.appRoles == "" && len(t.roles) > 0 {
		return errors.New("the render wrote no app-roles manifest, so the gateway would know none of the app's roles")
	}

	if err := t.writeStack(snippet, service); err != nil {
		return err
	}
	fmt.Println("kitgate: starting Caddy, the gateway and", *image)
	if err := t.up(); err != nil {
		return err
	}
	t.started = time.Now()
	t.checkSigning()

	t.testAnonymous()
	if len(t.roles) > 0 || len(t.memberGroups) > 0 {
		if err := t.administer(); err != nil {
			return fmt.Errorf("giving the app's roles: %w", err)
		}
	}
	for _, p := range t.people[1:] {
		t.testPerson(p)
	}
	t.testNetwork()
	t.testCards()
	t.testMembers()
	t.testBypass()
	return nil
}

// administer signs the gateway's administrator in and makes the changes an
// owner makes on a server: each role the routes use goes to its own person,
// and each group the app reads members of becomes a list holding one member.
// The administrator signs in before any role is given, because the sign-in
// page declines an address early when a role is held only by domain groups.
func (t *tester) administer() error {
	boss := &person{name: "gateway administrator", email: "boss@admins.example", b: newBrowser()}
	start := ""
	for _, rt := range t.routes {
		if parseLevel(rt.level).kind == "role" && rt.method == "GET" {
			start = concrete(rt.path)
			break
		}
	}
	if start == "" {
		start = "/kitgate-unregistered"
	}
	fmt.Println("kitgate: signing in as the gateway's administrator to give the app's roles")
	if err := t.signIn(boss, start); err != nil {
		return err
	}
	authHost := "https://auth." + domain
	if err := t.setUpAuthenticator(boss); err != nil {
		return fmt.Errorf("setting up the administrator's authenticator: %w", err)
	}
	page, err := boss.b.do("GET", authHost+"/admin/groups/new", "", nil, nil)
	if err != nil {
		return err
	}
	csrf := hidden(page.body).Get("csrf")
	if csrf == "" {
		return fmt.Errorf("no form token on the gateway's new-group page (%d)", page.status)
	}
	post := func(path string, form url.Values) (reply, error) {
		form.Set("csrf", csrf)
		return boss.b.do("POST", authHost+path, "", form, map[string]string{"Origin": authHost, "Sec-Fetch-Site": "same-origin"})
	}
	for _, g := range t.memberGroups {
		if r, err := post("/admin/groups", url.Values{"name": {g}, "label": {"Kitgate " + g}}); err != nil || r.status >= 400 {
			return fmt.Errorf("creating the list %s: %v %s", g, err, describe(r))
		}
		if r, err := post("/admin/groups/"+g+"/members", url.Values{"email": {"member@example.net"}}); err != nil || r.status >= 400 {
			return fmt.Errorf("adding a member to %s: %v %s", g, err, describe(r))
		}
	}
	if len(t.roles) == 0 {
		return nil
	}
	form := url.Values{}
	if t.network {
		form.Add("c", "give|user|network|"+insideNetwork+"|0")
	}
	for _, p := range t.people {
		if p.role != "" {
			form.Add("c", "give|"+p.role+"|person|"+p.email+"|0")
		}
	}
	r, err := post("/admin/apps/"+t.app+"/save", form)
	if err != nil {
		return err
	}
	if r.status != http.StatusFound {
		return fmt.Errorf("saving the roles of %s answered %s: %.300s", t.app, describe(r), r.body)
	}
	return t.makeCards(boss, post)
}

// makeCards makes one break-glass card for each card role the routes use,
// and one holding the user role when a card page is open to it, each landing
// on a card page its role reaches.
func (t *tester) makeCards(boss *person, post func(string, url.Values) (reply, error)) error {
	if len(t.cardPages) == 0 {
		return nil
	}
	want := map[string]string{} // role -> a card page it reaches
	for _, page := range t.cardPages {
		l, ok := t.levelOf(page)
		switch {
		case !ok:
		case l.card:
			if want[l.role] == "" {
				want[l.role] = page
			}
		case l.network:
			if want["user"] == "" {
				want["user"] = page
			}
		}
	}
	if len(want) == 0 {
		return nil
	}
	authHost := "https://auth." + domain
	page, err := boss.b.do("GET", authHost+"/admin/break/new?app="+t.app, "", nil, nil)
	if err != nil {
		return err
	}
	form := hidden(page.body)
	design := regexp.MustCompile(`name="design" value="(\d+)"`).FindStringSubmatch(page.body)
	if form.Get("csrf") == "" || design == nil {
		return fmt.Errorf("the gateway's new-card page has no form token or design (%d)", page.status)
	}
	roles := map[string]bool{}
	for r := range want {
		roles[r] = true
	}
	for _, role := range sorted(roles) {
		c := cardSpec{label: "Kitgate " + role + " card", role: role, page: want[role]}
		r, err := post("/admin/break", url.Values{"label": {c.label}, "app": {t.app}, "role." + t.app: {c.role},
			"page." + t.app: {c.page}, "design": {design[1]}})
		if err != nil || r.status != http.StatusFound {
			return fmt.Errorf("making the card %q: %v %s: %.300s", c.label, err, describe(r), r.body)
		}
		t.cards = append(t.cards, c)
	}
	return nil
}

// levelOf finds the level of the route that serves a GET of path, as the
// app's ServeMux would choose it.
func (t *tester) levelOf(path string) (level, bool) {
	mux := http.NewServeMux()
	levels := map[string]string{}
	for _, rt := range t.routes {
		pattern := rt.path
		if rt.method != "*" {
			pattern = rt.method + " " + rt.path
		}
		if _, dup := levels[pattern]; dup {
			continue
		}
		levels[pattern] = rt.level
		mux.HandleFunc(pattern, func(http.ResponseWriter, *http.Request) {})
	}
	req, err := http.NewRequest("GET", "https://"+t.appHost+path, nil)
	if err != nil {
		return level{}, false
	}
	_, pattern := mux.Handler(req)
	lv, ok := levels[pattern]
	if !ok {
		return level{}, false
	}
	return parseLevel(lv), true
}

// testNetwork comes through the forwarder, from inside the network the
// gateway gives the user role to, with nobody signed in. Such a request
// reaches a UserOrNetwork route; Caddy passes it on a Role("user") route but
// the app itself refuses it, because nobody is named; and the gateway
// refuses it on any other role, which a network never holds.
func (t *tester) testNetwork() {
	if !t.network {
		return
	}
	fmt.Println("kitgate: testing from inside the network, with nobody signed in")
	in := &person{name: "inside the network", b: newBrowserAt(*insidePort)}
	for _, rt := range t.routes {
		l := parseLevel(rt.level)
		if l.kind == "webhook" {
			continue
		}
		path := concrete(rt.path)
		r, err := t.request(in, rt, path, nil)
		if err != nil {
			t.failf("%s %s from inside the network: %v", rt.method, path, err)
			continue
		}
		switch {
		case l.kind == "public" || l.network || l.card:
			t.check(admittedBy(r), "%s %s (%s) from inside the network: got %s, want the app to answer", rt.method, path, rt.level, describe(r))
		case l.role == "user":
			t.check(r.status == http.StatusForbidden && !gatewayRefused(r),
				"%s %s (%s) from inside the network: got %s, want the gateway to pass it and the app to refuse it with 403", rt.method, path, rt.level, describe(r))
		default:
			t.check(gatewayRefused(r), "%s %s (%s) from inside the network: got %s, want the gateway to refuse", rt.method, path, rt.level, describe(r))
		}
	}
	// A visitor outside the network is still sent to sign in.
	for _, rt := range t.routes {
		if l := parseLevel(rt.level); (l.network || l.card) && rt.method == "GET" {
			out := &person{name: "outside the network", b: newBrowser()}
			path := concrete(rt.path)
			r, err := t.request(out, rt, path, nil)
			if err == nil {
				t.check(gatewayRefused(r), "GET %s (%s) from outside the network: got %s, want the gateway to send them to sign in", path, rt.level, describe(r))
			}
			break
		}
	}
}

// testCards scans each card administer made, as a person does, and tries
// every route with it. A card follows the gateway's ladder: a card role
// reaches its own paths only; a card holding the user role reaches the user
// role's paths at Caddy, where the app refuses it on Role("user") routes
// because it names nobody, and card-role and UserOrNetwork paths; neither
// reaches any other role's path.
func (t *tester) testCards() {
	if len(t.cards) == 0 {
		return
	}
	labels := make([]string, 0, len(t.cards))
	for _, c := range t.cards {
		labels = append(labels, c.label)
	}
	tokens, err := t.cardTokens(labels)
	if err != nil {
		t.failf("reading the cards' codes: %v", err)
		return
	}
	authHost := "https://auth." + domain
	for _, c := range t.cards {
		fmt.Printf("kitgate: scanning a card holding the %s role\n", c.role)
		p := &person{name: "a card holding " + c.role, b: newBrowser()}
		page, err := p.b.do("GET", authHost+"/break/"+tokens[c.label], "", nil, nil)
		if err != nil || page.status != http.StatusOK {
			t.failf("opening the card %q: %v %s", c.label, err, describe(page))
			continue
		}
		r, err := p.b.do("POST", authHost+"/break", "", hidden(page.body), map[string]string{"Origin": authHost, "Sec-Fetch-Site": "same-origin"})
		if err != nil || r.status != http.StatusFound {
			t.failf("pressing the card %q's button: %v %s", c.label, err, describe(r))
			continue
		}
		for _, rt := range t.routes {
			l := parseLevel(rt.level)
			if l.kind == "webhook" {
				continue
			}
			path := concrete(rt.path)
			r, err := t.request(p, rt, path, nil)
			if err != nil {
				t.failf("%s %s as %s: %v", rt.method, path, p.name, err)
				continue
			}
			admitted := l.kind == "public" ||
				(l.card && (l.role == c.role || c.role == "user")) ||
				(l.network && c.role == "user")
			switch {
			case admitted:
				t.check(admittedBy(r), "%s %s (%s) as %s: got %s, want the app to answer", rt.method, path, rt.level, p.name, describe(r))
			case l.kind == "role" && !l.card && !l.network && l.role == "user" && c.role == "user":
				t.check(r.status == http.StatusForbidden && !gatewayRefused(r),
					"%s %s (%s) as %s: got %s, want the gateway to pass it and the app to refuse it with 403", rt.method, path, rt.level, p.name, describe(r))
			default:
				t.check(gatewayRefused(r), "%s %s (%s) as %s: got %s, want the gateway to refuse", rt.method, path, rt.level, p.name, describe(r))
			}
		}
	}
}

// cardTokens reads each card's code from a copy of the gateway's database,
// opened with the data key this run made, as the gateway's own end-to-end
// test does: nothing the gateway serves shows a card's code except its
// printed drawing.
func (t *tester) cardTokens(labels []string) (map[string]string, error) {
	dir, err := os.MkdirTemp("", "kitgate-auth-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := t.compose("cp", "auth:/data/.", dir); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "auth.db"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	key, err := hex.DecodeString(t.dataKey)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range labels {
		var enc string
		if err := db.QueryRow(`SELECT token_enc FROM break_glass_codes WHERE label = ?`, l).Scan(&enc); err != nil {
			return nil, fmt.Errorf("the card %s: %w", l, err)
		}
		// The gateway's secretbox: "v1:" then base64url(nonce || AES-GCM).
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(enc, "v1:"))
		if err != nil || !strings.HasPrefix(enc, "v1:") || len(raw) < gcm.NonceSize() {
			return nil, fmt.Errorf("the card %s: its code is not sealed as the gateway seals it", l)
		}
		plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
		if err != nil {
			return nil, fmt.Errorf("the card %s: %w", l, err)
		}
		out[l] = string(plain)
	}
	return out, nil
}

// testMembers reads each group the app declares through the app's own
// -members flag, inside its container, as the app itself would: through the
// gateway's members endpoint with the app's token. A group the app has not
// declared must be refused.
func (t *tester) testMembers() {
	if len(t.memberGroups) == 0 {
		return
	}
	fmt.Println("kitgate: reading group members through the gateway's members endpoint")
	read := func(group string) (string, error) {
		cmd := exec.Command("docker", "compose", "-p", project, "-f", filepath.Join(t.dir, "compose.yml"),
			"exec", "-T", t.service, "/app", "-members", group)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, g := range t.memberGroups {
		out, err := read(g)
		t.check(err == nil && strings.Contains(out, "member@example.net"),
			"reading the members of %s from inside the app: %v\n%s", g, err, out)
	}
	out, err := read("kitgate_undeclared")
	t.check(err != nil && strings.Contains(out, "may not read"),
		"reading a group the app has not declared must be refused, got: %v\n%s", err, out)
}

// checkRender runs the server's route renderer over the app's snippet, as
// the server repo will when the app is added, with the gateway's guard
// snippets beside it. A snippet the renderer refuses could not be deployed.
// The render also writes the app-roles manifest, which the gateway is given
// below, so the roles under test are the ones a server would declare.
func (t *tester) checkRender(snippet, service string) {
	fmt.Println("kitgate: rendering the snippet with the scaffold's route renderer")
	dir, err := os.MkdirTemp("", "kitgate-render-")
	if err != nil {
		t.failf("render check: %v", err)
		return
	}
	defer os.RemoveAll(dir)
	base := "https://raw.githubusercontent.com/uppertoe/vps-base-template/" + *scaffoldRef + "/docker/"
	// The route renderer runs the app-roles renderer from its own directory,
	// so both are fetched and kept side by side.
	files := map[string]string{
		"docker-compose.yml":           "include:\n  - apps/auth/docker-compose.yml\n  - apps/" + service + "/docker-compose.yml\n",
		"apps/auth/docker-compose.yml": "services:\n  auth:\n    image: example/auth\n",
		"apps/auth/auth.caddy":         t.authCaddy,
		// The gateway's key set, which the renderer mounts into an app whose
		// snippet carries scaffold-signed-identity, and without which it
		// refuses to render such an app.
		"apps/auth/signing-keys.pub":                 t.keySet(),
		"apps/" + service + "/docker-compose.yml":    "services:\n  " + service + ":\n    image: example/app\n",
		"apps/" + service + "/" + service + ".caddy": snippet,
	}
	for _, s := range []string{"render-caddy-routes.sh", "render-app-roles.sh"} {
		body, err := fetch(base + s)
		if err != nil {
			t.failf("render check: fetching %s: %v", s, err)
			return
		}
		files["bin/"+s] = body
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.failf("render check: %v", err)
			return
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.failf("render check: %v", err)
			return
		}
	}
	out, err := exec.Command("bash", filepath.Join(dir, "bin", "render-caddy-routes.sh"), dir, filepath.Join(dir, "out")).CombinedOutput()
	t.check(err == nil, "the server's route renderer refuses the app's snippet:\n%s", out)
	if b, err := os.ReadFile(filepath.Join(dir, "out", "app-roles.tsv")); err == nil {
		t.appRoles = string(b)
	}
}

// standInApp is the app kitgate declares to the gateway when the app under
// test declares none, such as an app whose every page is public.
const standInApp = "kitgate-stand-in"

// gatewayManifest returns the app-roles manifest the gateway is given. The
// gateway refuses to start on a manifest that declares no app, so when the
// rendered one declares none, because the app under test has no roles, a
// stand-in app is declared beside it. The stand-in has its own host, which
// no request kitgate makes reaches, so the app under test is tested exactly
// as it would be served: with no role of its own.
func gatewayManifest(rendered string) string {
	for _, line := range strings.Split(rendered, "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "#") && !strings.HasPrefix(l, "@") {
			return rendered
		}
	}
	if rendered != "" && !strings.HasSuffix(rendered, "\n") {
		rendered += "\n"
	}
	return rendered + "# The app under test declares no roles. The gateway starts only with an\n" +
		"# app declared, so kitgate declares a stand-in that nothing reaches.\n" +
		standInApp + "\tuser\tUser\t" + standInApp + ".{$DOMAIN}\n" +
		"@label\t" + standInApp + "\tKitgate stand-in\n" +
		"@path\t" + standInApp + "\t*\tuser\n"
}

func sorted(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (t *tester) writeStack(snippet, service string) error {
	dir, err := os.MkdirTemp("", "kitgate-")
	if err != nil {
		return err
	}
	t.dir = dir
	// The app's token for the gateway's members endpoint, when it reads any.
	// As on a server, the app and the gateway share an internal network on
	// which the gateway is known as auth-members, and the members endpoint
	// answers only there.
	var readers, appMembers, authNets, appNets, nets, caddyNets, door, ranges string
	if len(t.memberGroups) > 0 {
		readerToken := randHex(32)
		envName := strings.ToUpper(strings.NewReplacer("-", "_").Replace(service))
		readers = fmt.Sprintf("      - MEMBER_READERS=%s=%s\n      - MEMBER_READER_TOKEN_%s=%s\n",
			service, strings.Join(t.memberGroups, ","), envName, readerToken)
		appMembers = "      - GATEWAY_MEMBERS_URL=http://auth-members:8081\n      - GATEWAY_MEMBERS_TOKEN=" + readerToken + "\n"
		authNets = "    networks:\n      default:\n      members:\n        aliases: [auth-members]\n"
		appNets = "    networks: [default, members]\n"
		nets = "networks:\n  default:\n  members:\n    internal: true\n"
	}
	if t.network {
		// The forwarder alone has insideAddr, on a network of its own that
		// Caddy also joins, so only requests through it come from inside.
		caddyNets = "    networks: [default, inside]\n"
		ranges = "      - NETWORK_RANGES=" + insideNetwork + "=" + insideAddr + "/32\n"
		door = fmt.Sprintf(`  inside-door:
    image: %s
    command: ["TCP-LISTEN:8443,fork,reuseaddr", "TCP:caddy:443"]
    user: "65532:65532"
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    read_only: true
    ports:
      - "127.0.0.1:%d:8443"
    networks:
      inside:
        ipv4_address: %s
    depends_on: [caddy]
`, *socatImage, *insidePort, insideAddr)
		if nets == "" {
			nets = "networks:\n  default:\n"
		}
		nets += "  inside:\n    ipam:\n      config:\n        - subnet: " + insideSubnet + "\n"
	}
	authSign, authKeys, appSign, appKeys, keySet := t.signingEnv()
	appRoles := gatewayManifest(t.appRoles)
	files := map[string]string{
		"auth.caddy":       t.authCaddy,
		"app.caddy":        withGateway(snippet),
		"app-roles.tsv":    appRoles,
		"signing-keys.pub": keySet,
		"Caddyfile": "{\n\tadmin off\n\tlocal_certs\n\tskip_install_trust\n\tauto_https disable_redirects\n}\n\n" +
			"import /etc/caddy/auth.caddy\nimport /etc/caddy/app.caddy\n",
		"compose.yml": fmt.Sprintf(`services:
  caddy:
    image: %[1]s
    environment:
      - DOMAIN=%[2]s
    ports:
      - "127.0.0.1:%[3]d:443"
    volumes:
      - ./Caddyfile:/etc/caddy/Caddyfile:ro
      - ./auth.caddy:/etc/caddy/auth.caddy:ro
      - ./app.caddy:/etc/caddy/app.caddy:ro
%[15]s    depends_on:
      auth:
        condition: service_healthy
      %[4]s:
        condition: service_healthy
  auth:
    image: %[5]s
    user: "65532:65532"
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    read_only: true
    tmpfs: [/tmp]
    volumes:
      - auth_data:/data
      - ./app-roles.tsv:/etc/vps-auth/app-roles.tsv:ro
%[18]s    environment:
      - DOMAIN=%[2]s
      - AUTH_PUBLIC_URL=https://auth.%[2]s
      - ALLOWED_EMAIL_DOMAINS=example.org,example.net
      - ADMIN_EMAILS=boss@admins.example
      - SESSION_SECRET=%[6]s
      - DATA_ENCRYPTION_KEY=%[7]s
      - EMAIL_BACKEND=log
      - EMAIL_FROM=Sign-in <auth@%[2]s>
      - COOKIE_INSECURE=true
      - TOTP_ENABLED=true
      - TOTP_SETUP_CODE=%[22]s
      - OTP_LENGTH=8
      - RATELIMIT_PER_IP=200/15m
      - APP_ROLES_FILE=/etc/vps-auth/app-roles.tsv
%[19]s%[16]s%[8]s%[11]s    healthcheck:
      test: ["CMD", "/app", "-healthcheck"]
      interval: 2s
      timeout: 2s
      retries: 30
  %[4]s:
    image: %[9]s
    user: "65532:65532"
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    read_only: true
    tmpfs: [/tmp]
    volumes:
      - app_data:/data
%[20]s    environment:
      - PUBLIC_URL=https://%[10]s
%[21]s%[12]s%[13]s    healthcheck:
      test: ["CMD", "/app", "-healthcheck"]
      interval: 2s
      timeout: 2s
      retries: 30
%[17]svolumes:
  auth_data:
  app_data:
%[14]s`, *caddyImage, domain, *port, service, *gatewayImage, randHex(32), t.dataKey,
			readers, *image, t.appHost, authNets, appMembers, appNets, nets, caddyNets, ranges, door,
			authKeys, authSign, appKeys, appSign, t.totpSetup),
	}
	if *keep {
		files["compose.yml"] = withKeepLabel(files["compose.yml"])
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// keepLabel marks every container of a stack kept with -keep, and the sweep
// leaves any project that carries it alone.
const keepLabel = "org.vps-app-kit.kitgate-keep=true"

// withKeepLabel adds keepLabel to every service in the compose file.
func withKeepLabel(compose string) string {
	return strings.ReplaceAll(compose, "\n    image: ", "\n    labels: [\""+keepLabel+"\"]\n    image: ")
}

// withGateway names the gateway each site's guards ask, as the server's
// route renderer does when it writes "vars scaffold_gateway <service>:8080"
// into every site block. Guard snippets from before the variable ignore it.
func withGateway(snippet string) string {
	return siteRe.ReplaceAllString(snippet, "$0\n\tvars scaffold_gateway auth:8080")
}

func fetch(u string) (string, error) {
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(u)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("%s: status %d", u, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

// --- a browser --------------------------------------------------------------

type browser struct {
	c   *http.Client
	jar *cookiejar.Jar
}

type reply struct {
	status   int
	location string
	body     string
}

func newBrowser() *browser { return newBrowserAt(*port) }

// newBrowserAt reaches Caddy through the given local port: *port directly,
// or *insidePort through the forwarder inside the test network.
func newBrowserAt(localPort int) *browser {
	jar, _ := cookiejar.New(nil)
	d := &net.Dialer{Timeout: 5 * time.Second}
	addr := fmt.Sprintf("127.0.0.1:%d", localPort)
	return &browser{jar: jar, c: &http.Client{
		Jar:     jar,
		Timeout: 20 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return d.DialContext(ctx, network, addr)
			},
			// Caddy's local CA for the throwaway test domain.
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (b *browser) do(method, target, rawPath string, form url.Values, hdr map[string]string) (reply, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, target, body)
	if err != nil {
		return reply{}, err
	}
	if rawPath != "" {
		req.URL.RawPath = rawPath
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range hdr {
		req.Header.Add(k, v)
	}
	res, err := b.c.Do(req)
	if err != nil {
		return reply{}, err
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return reply{status: res.StatusCode, location: res.Header.Get("Location"), body: string(data)}, nil
}

var reHidden = regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`)

func hidden(page string) url.Values {
	v := url.Values{}
	for _, m := range reHidden.FindAllStringSubmatch(page, -1) {
		v.Set(m[1], html.UnescapeString(m[2]))
	}
	return v
}

// --- sign-in ----------------------------------------------------------------

func (t *tester) codeFor(email string, after int) (string, error) {
	re := regexp.MustCompile(`to=` + regexp.QuoteMeta(email) + ` subject="(\d+) is your sign-in code"`)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if all := re.FindAllStringSubmatch(t.logs("auth"), -1); len(all) > after {
			return all[len(all)-1][1], nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	return "", fmt.Errorf("%w to %s", errNoCode, email)
}

// errNoCode is codeFor's answer when the gateway mailed no code.
var errNoCode = errors.New("no sign-in code was mailed")

func (t *tester) signIn(p *person, start string) error {
	auth := "https://auth." + domain
	r, err := p.b.do("GET", "https://"+t.appHost+start, "", nil, nil)
	if err != nil {
		return err
	}
	if r.status != http.StatusFound || !strings.HasPrefix(r.location, auth+"/login") {
		return fmt.Errorf("GET %s without a session answered %d to %q, not the sign-in page", start, r.status, r.location)
	}
	login, err := p.b.do("GET", r.location, "", nil, nil)
	if err != nil {
		return err
	}
	before := len(regexp.MustCompile(`to=`+regexp.QuoteMeta(p.email)+` subject=`).FindAllString(t.logs("auth"), -1))
	nav := map[string]string{"Origin": "null", "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "navigate"}
	form := hidden(login.body)
	form.Set("email", p.email)
	codePage, err := p.b.do("POST", auth+"/request", "", form, nav)
	if err != nil {
		return err
	}
	if codePage.status != http.StatusOK {
		return fmt.Errorf("requesting a code for %s answered %d", p.email, codePage.status)
	}
	code, err := t.codeFor(p.email, before)
	if err != nil {
		return err
	}
	form = hidden(codePage.body)
	form.Set("code", code)
	done, err := p.b.do("POST", auth+"/verify-code", "", form, nav)
	if err != nil {
		return err
	}
	if done.status != http.StatusFound {
		return fmt.Errorf("entering the code for %s answered %d", p.email, done.status)
	}
	return nil
}

// --- the checks ---------------------------------------------------------------

// outcome reads a reply as admitted (the app answered) or refused (the
// gateway redirected to sign in or to its refusal page, or someone answered
// 401 or 403).
func admittedBy(r reply) bool {
	if (r.status == http.StatusFound || r.status == http.StatusSeeOther || r.status == http.StatusTemporaryRedirect) &&
		strings.HasPrefix(r.location, "https://auth."+domain) {
		return false
	}
	return r.status != http.StatusUnauthorized && r.status != http.StatusForbidden
}

// gatewayRefused reads a reply as refused by the gateway itself: a redirect
// to sign in or to its refusal page. The app refuses as well (either layer
// alone holds), but a refusal must come from the gateway, or Caddy's guard is
// weaker than the route declares.
func gatewayRefused(r reply) bool {
	return (r.status == http.StatusFound || r.status == http.StatusSeeOther || r.status == http.StatusTemporaryRedirect) &&
		strings.HasPrefix(r.location, "https://auth."+domain)
}

// matches reports whether a reply is what the route's level says for this
// person: the app answered, or the gateway refused.
func matches(r reply, want bool) bool {
	if want {
		return admittedBy(r)
	}
	return gatewayRefused(r)
}

func describe(r reply) string {
	if r.location != "" {
		return fmt.Sprintf("%d to %s", r.status, r.location)
	}
	return fmt.Sprint(r.status)
}

func (t *tester) request(p *person, rt route, path string, extra map[string]string) (reply, error) {
	target := "https://" + t.appHost + path
	switch rt.method {
	case "GET", "HEAD", "*":
		return p.b.do("GET", target, "", nil, extra)
	default:
		h := map[string]string{"Origin": "https://" + t.appHost, "Sec-Fetch-Site": "same-origin"}
		for k, v := range extra {
			h[k] = v
		}
		return p.b.do(rt.method, target, "", url.Values{}, h)
	}
}

func (t *tester) testAnonymous() {
	anon := t.people[0]
	anon.b = newBrowser()
	fmt.Println("kitgate: testing as anonymous")
	for _, rt := range t.routes {
		l := parseLevel(rt.level)
		path := concrete(rt.path)
		r, err := t.request(anon, rt, path, nil)
		if err != nil {
			t.failf("%s %s as anonymous: %v", rt.method, path, err)
			continue
		}
		t.check(matches(r, anon.admitted(l)), "%s %s (%s) as anonymous: got %s", rt.method, path, rt.level, describe(r))
		if l.kind == "webhook" {
			t.check(r.status == http.StatusUnauthorized && !strings.HasPrefix(r.location, "https://auth."),
				"%s %s: an unsigned delivery must reach the app and be refused there, got %s", rt.method, path, describe(r))
		}
		if l.kind != "role" || rt.method != "GET" {
			continue
		}
		// Forged identity headers never admit anyone: Caddy deletes them
		// before it asks the gateway, and the gateway sees no session.
		forged, err := t.request(anon, rt, path, forgedIdentity(l.role))
		if err == nil {
			t.check(gatewayRefused(forged), "%s %s with forged identity headers: got %s, want the gateway to refuse", rt.method, path, describe(forged))
		}
		// Other methods on the same path are refused by the gateway too:
		// Caddy guards a path whatever the method.
		for _, m := range []string{"HEAD", "POST", "DELETE"} {
			r, err := anon.b.do(m, "https://"+t.appHost+path, "", nil, map[string]string{"Origin": "https://" + t.appHost})
			if err == nil {
				t.check(gatewayRefused(r), "%s %s (role %s) as anonymous: got %s, want the gateway to refuse", m, path, l.role, describe(r))
			}
		}
		// Spellings of the same path must not slip past the gate.
		for _, v := range variants(path) {
			r, err := anon.b.do("GET", "https://"+t.appHost+v.path, v.raw, nil, nil)
			if err != nil {
				continue
			}
			t.check(r.status < 200 || r.status >= 300, "GET %s (a variant of gated %s) answered %d to anonymous", v.show(), path, r.status)
		}
	}
	// A path the app did not register reaches nothing. On a site with roles
	// the catch-all is answered only to a holder of the user role, so
	// anonymous is sent to sign in; on an all-public site Caddy answers 404.
	r, err := anon.b.do("GET", "https://"+t.appHost+"/kitgate-unregistered-"+randHex(4), "", nil, nil)
	if err == nil {
		if len(t.roles) > 0 {
			t.check(gatewayRefused(r), "an unregistered path answered %s to anonymous, want the gateway to refuse", describe(r))
		} else {
			t.check(r.status == http.StatusNotFound, "an unregistered path answered %s, want 404", describe(r))
		}
	}
}

// forgedIdentity is every identity header a client might send to pass as a
// holder of role, the older gateway's groups header included.
func forgedIdentity(role string) map[string]string {
	return map[string]string{
		"Remote-Email": "boss@admins.example", "Remote-User": "boss@admins.example",
		"Remote-Roles": role + ",user,admin", "Remote-Groups": "admin," + role,
	}
}

type variant struct{ path, raw string }

func (v variant) show() string {
	if v.raw != "" {
		return v.raw
	}
	return v.path
}

func variants(p string) []variant {
	if p == "/" || len(p) < 2 {
		return nil
	}
	first := p[1:2]
	vs := []variant{
		{path: strings.ToUpper(p)},
		{path: "/" + p},
		{path: "/." + p},
		{path: "/x/.." + p},
		{path: p + "/"},
		{path: p, raw: "/%" + strings.ToUpper(hex.EncodeToString([]byte(first))) + p[2:]},
	}
	// An encoded slash inside a path that has more than one segment.
	if i := strings.Index(p[1:], "/"); i > 0 {
		vs = append(vs, variant{path: p, raw: p[:i+1] + "%2F" + p[i+2:]})
	}
	return vs
}

func (t *tester) testPerson(p *person) {
	p.b = newBrowser()
	// Start the sign-in at a route this person may reach. A person with no
	// role starts at any role route and is refused there once signed in.
	start := ""
	for _, rt := range t.routes {
		l := parseLevel(rt.level)
		if rt.method == "GET" && l.kind == "role" && (p.role == "" || p.admitted(l)) {
			start = concrete(rt.path)
			break
		}
	}
	if start == "" {
		fmt.Printf("kitgate: no GET route needs a role %s holds, so they are not signed in\n", p.name)
		return
	}
	fmt.Printf("kitgate: signing in as %s (%s)\n", p.name, p.email)
	if err := t.signIn(p, start); err != nil {
		if p.role == "" && errors.Is(err, errNoCode) {
			// A gateway that knows app roles mails no code to an address
			// that holds none, so this person never gets a session and
			// reaches nothing a role guards. Older gateways mail one.
			t.check(true, "")
			fmt.Printf("kitgate: the gateway mails no code to %s, who holds no role, so they cannot sign in\n", p.name)
			return
		}
		t.failf("signing in as %s: %v", p.name, err)
		return
	}
	for _, rt := range t.routes {
		l := parseLevel(rt.level)
		if l.kind == "webhook" {
			continue
		}
		path := concrete(rt.path)
		r, err := t.request(p, rt, path, nil)
		if err != nil {
			t.failf("%s %s as %s: %v", rt.method, path, p.name, err)
			continue
		}
		t.check(matches(r, p.admitted(l)), "%s %s (%s) as %s: got %s", rt.method, path, rt.level, p.name, describe(r))

		if rt.method != "GET" && p.admitted(l) {
			// The same write from another site is refused.
			x, err := p.b.do(rt.method, "https://"+t.appHost+path, "", url.Values{},
				map[string]string{"Origin": "https://evil." + domain, "Sec-Fetch-Site": "same-site"})
			if err == nil {
				t.check(x.status == http.StatusForbidden, "%s %s from another site as %s: got %s, want 403", rt.method, path, p.name, describe(x))
			}
		}
		if rt.method == "GET" && l.kind == "role" && !p.admitted(l) {
			// A signed-in person who claims the role in a header is still
			// refused by the gateway.
			x, err := p.b.do("GET", "https://"+t.appHost+path, "", nil, forgedIdentity(l.role))
			if err == nil {
				t.check(gatewayRefused(x), "GET %s as %s claiming role %s in a header: got %s, want the gateway to refuse", path, p.name, l.role, describe(x))
			}
		}
	}
	// An unregistered path: any role holder reaches Caddy's 404, and nothing
	// reaches the app; a person with no role is refused by the gateway.
	r, err := p.b.do("GET", "https://"+t.appHost+"/kitgate-unregistered-"+randHex(4), "", nil, nil)
	if err == nil {
		if p.role != "" {
			t.check(r.status == http.StatusNotFound, "an unregistered path answered %s to %s, want 404", describe(r), p.name)
		} else {
			t.check(gatewayRefused(r), "an unregistered path answered %s to %s, want the gateway to refuse", describe(r), p.name)
		}
	}
}
