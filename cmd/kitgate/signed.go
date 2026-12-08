package main

// Signed identity. kitgate gives the gateway a signing key and publishes its
// public half to both the gateway and the app, as a server does with
// apps/<gateway>/signing-keys.pub, and runs the app with GATEWAY_ASSERTION
// set to -assertion (enforce by default). Every check through Caddy then
// passes only if the app accepts the real gateway's assertions.
//
// In enforce mode it also goes round Caddy, straight to the app's container,
// and checks that the app refuses forged identity headers with no assertion,
// an assertion for another app and a forged signature, while it admits an
// assertion made with the published key: the last proves the requests reach
// the app, so the refusals are the app's own.

import (
	"debug/buildinfo"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// keysPath is where the gateway and the app both read the key set.
const keysPath = gateway.DefaultSigningKeysFile

// keySet is the published key set's content. The key is made once, before
// the render check, so that the render fixture and the stack publish the
// same key; the render fixture has it in every mode, as a server's
// apps/auth/signing-keys.pub does.
func (t *tester) keySet() string {
	if t.key.KID == "" {
		t.key = signedid.Generate()
	}
	return "# kitgate's throwaway key\n" + t.key.Line() + "\n"
}

// readTenancy reads whether app.yaml declares tenancy. Such an app starts
// only with GATEWAY_SENDS_TENANT=true and with the assertion enforced, so
// kitgate refuses any other -assertion before it starts anything. The
// standard gateway signs no tenant claim, so through Caddy every person
// kitgate signs in is in no workspace: the route levels are checked that
// way, which the tenant does not change, and testBypass sends a tenant
// claim made with the published key straight to the app.
func (t *tester) readTenancy() error {
	b, err := os.ReadFile(*manifestPath)
	if err != nil {
		return nil
	}
	m, err := manifest.Parse(b)
	if err != nil || m.Tenancy == nil {
		return nil
	}
	if t.assertion != gateway.AssertionEnforce {
		return fmt.Errorf("app.yaml declares tenancy (workspaces), so the app starts only with GATEWAY_ASSERTION=enforce, and -assertion %s cannot test it; run kitgate with -assertion enforce, the default", t.assertion)
	}
	t.tenancy = true
	fmt.Println("kitgate: app.yaml declares tenancy, so the app runs with " + ownership.SettingTenant + "=true. The gateway signs no tenant claim, so every person kitgate signs in through Caddy is in no workspace; a tenant claim is tried straight to the app")
	return nil
}

// signingEnv returns the gateway's and the app's extra environment lines and
// volume lines, and the key set file's content, for the mode under test.
func (t *tester) signingEnv() (authEnv, authVol, appEnv, appVol, keys string) {
	if t.assertion == gateway.AssertionOff {
		return "", "", "", "", ""
	}
	authEnv = "      - AUTH_SIGNING_KEY=" + t.key.SeedHex() + "\n      - AUTH_SIGNING_KEYS_FILE=" + keysPath + "\n"
	authVol = "      - ./signing-keys.pub:" + keysPath + ":ro\n"
	appEnv = "      - " + gateway.EnvAssertion + "=" + t.assertion.String() + "\n      - " + gateway.EnvSigningKeysFile + "=" + keysPath + "\n"
	if t.tenancy {
		appEnv += "      - " + ownership.SettingTenant + "=true\n"
	}
	appVol = authVol
	keys = t.keySet()
	return
}

// checkSigning reads both logs once the stack is up: the gateway must say
// it signs with the key the file lists, and the app must say it checks the
// assertion in the mode under test. An app on a kit older than the check
// says nothing, and kitgate then tests it on its headers alone.
func (t *tester) checkSigning() {
	if t.assertion == gateway.AssertionOff {
		return
	}
	auth := t.logs("auth")
	t.check(strings.Contains(auth, "signs Remote-Assertion with key "+t.key.KID),
		"the gateway did not report signing Remote-Assertion with kitgate's key %s, so the gateway image may predate signed identity", t.key.KID)
	app := t.logs(t.service)
	t.appChecks = strings.Contains(app, "signed identity: "+t.assertion.String())
	if t.appChecks {
		fmt.Printf("kitgate: the app checks the gateway's signed identity (%s)\n", t.assertion)
		return
	}
	version, known := appKitVersion(*image)
	switch {
	case assertionGiven():
		t.failf("the app never logged \"signed identity: %s\", although -assertion=%s was given; pass router.Options.App and build with kit v0.13.0 or later", t.assertion, t.assertion)
	case known && kitAtLeast(version, 0, 13, 0):
		t.failf("the app never logged \"signed identity: %s\", although it is built with kit %s, which checks the assertion; pass router.Options.App", t.assertion, version)
	default:
		fmt.Printf("kitgate: the app does not report checking the gateway's signed identity, so its kit predates the check, and kitgate tests it on its identity headers alone\n")
	}
}

// assertionGiven reports whether -assertion was given on the command line.
func assertionGiven() bool {
	given := false
	flag.Visit(func(f *flag.Flag) { given = given || f.Name == "assertion" })
	return given
}

// kitModule is the kit's module path, as an app's build information lists it.
const kitModule = "github.com/uppertoe/vps-app-kit"

// appKitVersion reads the kit's version from the app binary's build
// information, copied out of the image. A kit replaced by a local copy reads
// as "(devel)", which counts as current.
func appKitVersion(img string) (string, bool) {
	dir, err := os.MkdirTemp("", "kitgate-bin-")
	if err != nil {
		return "", false
	}
	defer os.RemoveAll(dir)
	id, err := exec.Command("docker", "create", img).Output()
	if err != nil {
		return "", false
	}
	cid := strings.TrimSpace(string(id))
	defer exec.Command("docker", "rm", "-f", cid).Run()
	bin := filepath.Join(dir, "app")
	if exec.Command("docker", "cp", cid+":/app", bin).Run() != nil {
		return "", false
	}
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		return "", false
	}
	for _, d := range info.Deps {
		if d.Path == kitModule {
			if d.Replace != nil {
				return "(devel)", true
			}
			return d.Version, true
		}
	}
	return "", false
}

// kitAtLeast reports whether version is the release major.minor.patch or a
// later one. A pre-release or pseudo-version counts as its release only
// when it is past it, and "(devel)" counts as current.
func kitAtLeast(version string, major, minor, patch int) bool {
	if version == "(devel)" {
		return true
	}
	core, pre, _ := strings.Cut(strings.TrimPrefix(version, "v"), "-")
	core, _, _ = strings.Cut(core, "+")
	f := strings.Split(core, ".")
	if len(f) != 3 {
		return false
	}
	var n [3]int
	for i := range f {
		v, err := strconv.Atoi(f[i])
		if err != nil {
			return false
		}
		n[i] = v
	}
	want := [3]int{major, minor, patch}
	for i := range n {
		if n[i] != want[i] {
			return n[i] > want[i]
		}
	}
	return pre == ""
}

// bypassCase is one request testBypass sends straight to the app.
type bypassCase struct {
	what  string
	token string
	want  int // 0 means admitted
}

// testBypass goes straight to the app's container, as anything inside the
// server's network could, without Caddy or the gateway.
func (t *tester) testBypass() {
	if t.assertion != gateway.AssertionEnforce || !t.appChecks {
		return
	}
	var rt route
	var role string
	for _, r := range t.routes {
		if l := parseLevel(r.level); l.kind == "role" && r.method == "GET" && !l.network && !l.card {
			rt, role = r, l.role
			break
		}
	}
	if rt.path == "" {
		fmt.Println("kitgate: no GET route needs a role, so the app is not approached without Caddy")
		return
	}
	fmt.Println("kitgate: going round Caddy, straight to the app, with forged identities")
	path := concrete(rt.path)
	sub := role + "-holder@example.org"
	now := time.Now()
	good := t.key.Mint(signedid.NewClaims(t.app, sub, role, "person", now))
	parts := strings.Split(good, ".")
	sig := []byte(parts[2])
	if sig[0] == 'A' {
		sig[0] = 'B'
	} else {
		sig[0] = 'A'
	}
	stranger := signedid.Generate()
	cases := []bypassCase{
		{"forged identity headers with no assertion", "", 401},
		{"an assertion the gateway made for another app", t.key.Mint(signedid.NewClaims(t.app+"-other", sub, role, "person", now)), 401},
		{"an assertion with a forged signature", parts[0] + "." + parts[1] + "." + string(sig), 401},
		{"an assertion signed by a key the server does not publish", (signedid.Key{Private: stranger.Private, KID: t.key.KID}).Mint(signedid.NewClaims(t.app, sub, role, "person", now)), 401},
		{"an expired assertion", t.key.Mint(signedid.NewClaims(t.app, sub, role, "person", now.Add(-5*time.Minute))), 401},
		{"an assertion made with the published key", good, 0},
	}
	if t.tenancy {
		// The gateway's tenant claim, made with the published key, is
		// admitted; a claim the gateway never signs is refused.
		inTenant := signedid.NewClaims(t.app, sub, role, "person", now)
		inTenant.Tenant, inTenant.Team = "tenant-a", "tenant-a"
		teamOnly := signedid.NewClaims(t.app, sub, role, "person", now)
		teamOnly.Team = "tenant-a"
		badTeam := signedid.NewClaims(t.app, sub, role, "person", now)
		badTeam.Team = "Tenant-A"
		differ := signedid.NewClaims(t.app, sub, role, "person", now)
		differ.Team, differ.Tenant = "tenant-a", "tenant-b"
		badTenant := signedid.NewClaims(t.app, sub, role, "person", now)
		badTenant.Tenant, badTenant.Team = "0100", "0100"
		cases = append(cases,
			bypassCase{"an assertion with a tenant claim made with the published key", t.key.Mint(inTenant), 0},
			bypassCase{"an assertion with a team claim alone, made with the published key", t.key.Mint(teamOnly), 0},
			bypassCase{"an assertion with a tenant claim the gateway never signs", t.key.Mint(badTenant), 401},
			bypassCase{"an assertion with a team claim the gateway never signs", t.key.Mint(badTeam), 401},
			bypassCase{"an assertion whose team and tenant claims differ", t.key.Mint(differ), 401})
	}
	for _, c := range cases {
		status, err := t.direct(path, map[string]string{
			gateway.HeaderUser: sub, gateway.HeaderEmail: sub, gateway.HeaderRoles: role, gateway.HeaderAssertion: c.token,
		})
		if err != nil {
			t.failf("GET %s straight to the app with %s: %v", path, c.what, err)
			continue
		}
		if c.want == 0 {
			t.check(status >= 200 && status < 400, "GET %s straight to the app with %s answered %d, want the app to answer", path, c.what, status)
		} else {
			t.check(status == c.want, "GET %s straight to the app with %s answered %d, want %d", path, c.what, status, c.want)
		}
	}
}

var statusRe = regexp.MustCompile(`HTTP/1\.[01] (\d{3})`)

// direct sends one GET to the app's container from a throwaway container on
// the stack's network, and returns the status.
func (t *tester) direct(path string, hdr map[string]string) (int, error) {
	args := []string{"run", "--rm", "--network", project + "_default", "--entrypoint", "wget", *caddyImage, "-q", "-S", "-O", "/dev/null", "-T", "10"}
	for k, v := range hdr {
		if v != "" {
			args = append(args, "--header", k+": "+v)
		}
	}
	args = append(args, "http://"+t.service+":"+t.appPort+path)
	out, _ := exec.Command("docker", args...).CombinedOutput()
	m := statusRe.FindAllStringSubmatch(string(out), -1)
	if m == nil {
		return 0, fmt.Errorf("no answer: %s", strings.TrimSpace(string(out)))
	}
	var n int
	fmt.Sscan(m[len(m)-1][1], &n)
	return n, nil
}
