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
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
)

// keysPath is where the gateway and the app both read the key set.
const keysPath = gateway.DefaultSigningKeysFile

// signingEnv returns the gateway's and the app's extra environment lines and
// volume lines, and the key set file's content, for the mode under test.
func (t *tester) signingEnv() (authEnv, authVol, appEnv, appVol, keys string) {
	if t.assertion == gateway.AssertionOff {
		return "", "", "", "", ""
	}
	t.key = signedid.Generate()
	authEnv = "      - AUTH_SIGNING_KEY=" + t.key.SeedHex() + "\n      - AUTH_SIGNING_KEYS_FILE=" + keysPath + "\n"
	authVol = "      - ./signing-keys.pub:" + keysPath + ":ro\n"
	appEnv = "      - " + gateway.EnvAssertion + "=" + t.assertion.String() + "\n      - " + gateway.EnvSigningKeysFile + "=" + keysPath + "\n"
	appVol = authVol
	keys = "# kitgate's throwaway key\n" + t.key.Line() + "\n"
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
	fmt.Printf("kitgate: the app does not report checking the gateway's signed identity, so its kit predates the check, and kitgate tests it on its identity headers alone\n")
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
	cases := []struct {
		what  string
		token string
		want  int // 0 means admitted
	}{
		{"forged identity headers with no assertion", "", 401},
		{"an assertion the gateway made for another app", t.key.Mint(signedid.NewClaims(t.app+"-other", sub, role, "person", now)), 401},
		{"an assertion with a forged signature", parts[0] + "." + parts[1] + "." + string(sig), 401},
		{"an assertion signed by a key the server does not publish", (signedid.Key{Private: stranger.Private, KID: t.key.KID}).Mint(signedid.NewClaims(t.app, sub, role, "person", now)), 401},
		{"an expired assertion", t.key.Mint(signedid.NewClaims(t.app, sub, role, "person", now.Add(-5*time.Minute))), 401},
		{"an assertion made with the published key", good, 0},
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
