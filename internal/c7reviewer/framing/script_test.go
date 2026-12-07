// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// /kit-frame.js and frame.Tag: the served bytes, tested as text, and (when
// node is on the PATH) the script's behaviour in a fake window.
package framing

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf16"
)

var inlineRe = regexp.MustCompile(`(?s)<script nonce="([^"]+)">(.*?)</script>`)

// script returns the inline script a framed page carries, and checks it
// against Config.Script() and the response's CSP nonce.
func script(t *testing.T, a *app) string {
	t.Helper()
	r := a.get(t, "/boats", framed)
	m := inlineRe.FindStringSubmatch(r.body)
	if m == nil {
		t.Fatalf("no inline script with a nonce in the framed page: %q", r.body)
	}
	if m[1] != nonceOf(t, r.header.Get("Content-Security-Policy")) {
		t.Fatalf("the script's nonce %q is not the response's CSP nonce", m[1])
	}
	if m[2] != current.Script() {
		t.Fatalf("the page's script differs from Config.Script()")
	}
	return m[2]
}

// stripComments removes whole-line // comments and /* */ blocks, so that a
// comment explaining what the script never does does not trip a check.
// It leaves "//" inside strings, such as "https://", alone.
func stripComments(s string) string {
	s = regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(s, "")
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "//") {
			continue
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}

// The script is built once: the same source on every page and for every
// request, whatever the request holds; only the nonce differs.
func TestScriptSameForEveryoneAndNonceFresh(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	first := a.get(t, "/boats", framed)
	other := a.get(t, "/files/x", merge(framed, map[string][]string{
		"Cookie": {"s=1"}, "Remote-User": {"ann"}, "Remote-Email": {"ann@backbar.run"},
		"Origin": {"https://evil.example"}, "Referer": {"https://evil.example/x"}, "X-Forwarded-Host": {"evil.example"},
	}))
	a1, a2 := inlineRe.FindStringSubmatch(first.body), inlineRe.FindStringSubmatch(other.body)
	if a1 == nil || a2 == nil {
		t.Fatal("a framed page lacks the inline script")
	}
	if a1[2] != a2[2] {
		t.Fatal("the script differs between requests")
	}
	if a1[1] == a2[1] {
		t.Fatal("two responses share a nonce")
	}
	if strings.Contains(a2[2], "evil.example") || strings.Contains(a2[2], "ann") {
		t.Fatal("the script reflects the request")
	}
	if strings.Count(first.body, "<script") != 1 {
		t.Fatal("the page carries more than one script element")
	}
	if len(a1[2]) > 4096 {
		t.Errorf("the script is %d bytes", len(a1[2]))
	}
	// No nonce in the context, no script.
	if got := current.Tag(context.Background()); got != "" {
		t.Fatalf("Tag without a nonce returned %q", got)
	}
}

func TestScriptAddsNoMessageListenerAndReadsNothingFromTheParent(t *testing.T) {
	s := stripComments(script(t, mustStart(t, cfg{FrameAncestor: val(desk)})))
	for _, re := range []string{
		`addEventListener\s*\(\s*["'` + "`" + `]message`,
		`["'` + "`" + `]message(error)?["'` + "`" + `]`,
		`\bonmessage\b`,
		`\bonmessageerror\b`,
		`MessageChannel`,
		`BroadcastChannel`,
		`\.data\b`,
		`(parent|top|opener)\s*\.\s*(location|document|name|frames|history|origin|length)`,
		`(parent|top)\s*\[`,
		`ancestorOrigins`,
		`document\.referrer`,
		`\beval\b`,
		`new\s+Function`,
		`innerHTML|outerHTML|document\.write`,
		`\bimport\s*\(`,
		`fetch\s*\(|XMLHttpRequest|sendBeacon|WebSocket`,
	} {
		if m := regexp.MustCompile(re).FindString(s); m != "" {
			t.Errorf("the script contains %q (%s)", m, re)
		}
	}
}

func TestScriptNeverTargetsAnyOrigin(t *testing.T) {
	s := stripComments(script(t, mustStart(t, cfg{FrameAncestor: val(desk)})))
	if m := regexp.MustCompile("[\"'`]\\s*\\*\\s*[\"'`]").FindString(s); m != "" {
		t.Fatalf("the script holds a \"*\" literal: %q", m)
	}
	if m := regexp.MustCompile(`["'` + "`" + `]/["'` + "`" + `]`).FindString(s); m != "" {
		t.Fatalf("the script holds a \"/\" target origin: %q", m)
	}
	if strings.Count(s, "postMessage") == 0 {
		t.Fatal("the script never posts")
	}
}

// The origin is embedded as a JSON string, once, and nothing in the script
// could end the <script> element or a JavaScript string early.
func TestScriptEmbedsTheOriginAsAJSONString(t *testing.T) {
	for _, origin := range []string{desk, "https://frontdesk.backbar.run:8443", "https://xn--frntdesk-n2a.backbar.run"} {
		t.Run(origin, func(t *testing.T) {
			s := script(t, mustStart(t, cfg{FrameAncestor: val(origin)}))
			lit, _ := json.Marshal(origin)
			if strings.Count(s, string(lit)) != 1 || strings.Count(s, origin) != 1 {
				t.Fatalf("the script holds %s other than once as a JSON literal:\n%s", lit, s)
			}
			for _, bad := range []string{"</script", "<!--", "<script", "\u2028", "\u2029", "`" + origin} {
				if strings.Contains(strings.ToLower(s), strings.ToLower(bad)) {
					t.Fatalf("the script contains %q", bad)
				}
			}
		})
	}
}

// frame.New applies the same rules, so a hostile origin must be refused; if
// a later change loosens them, the encoding must still hold.
func TestScriptEncodingThroughNew(t *testing.T) {
	for _, hostile := range []string{
		`https://x".backbar.run`,
		`https://x"+alert(1)+".backbar.run`,
		"https://x</script><script>alert(1)</script>.backbar.run",
		"https://x\u2028alert(1)//.backbar.run",
		"https://x`${alert(1)}`.backbar.run",
		"https://x'.backbar.run",
		"https://x<!--.backbar.run",
	} {
		c, err := newConfig(hostile, publicURL, appName, "")
		if err != nil {
			continue
		}
		t.Errorf("frame.New accepted %q", hostile)
		s := c.Script()
		lit, _ := json.Marshal(hostile)
		if !strings.Contains(s, string(lit)) {
			t.Errorf("%q is not embedded as %s", hostile, lit)
		}
		for _, bad := range []string{"</script", "<!--", "\u2028", `"+alert`, "${alert"} {
			if strings.Contains(s, bad) {
				t.Errorf("%q leaves %q in the script", hostile, bad)
			}
		}
	}
}

func TestScriptOmitsTheFragmentAndCapsTheTitle(t *testing.T) {
	s := stripComments(script(t, mustStart(t, cfg{FrameAncestor: val(desk)})))
	for _, re := range []string{`\bhash\b`, `\bhref\b`, `document\.URL`, `documentURI`, `baseURI`, `location\.toString`, `String\(\s*location\s*\)`, `\blocation\s*\+`, `new\s+URL\s*\(`} {
		if m := regexp.MustCompile(re).FindString(s); m != "" {
			t.Errorf("the script reads %q, which can carry the fragment", m)
		}
	}
	for _, want := range []string{"pathname", "search", "title", "pageshow", "persisted", "120"} {
		if !strings.Contains(s, want) {
			t.Errorf("the script lacks %q", want)
		}
	}
	if !regexp.MustCompile(`(parent)\s*!==?\s*(window|self)|(window|self)\s*!==?\s*(window\.)?parent`).MatchString(s) {
		t.Error("the script does not check window.parent !== window")
	}
}

func TestScriptAbsentWithFramingOff(t *testing.T) {
	for _, c := range []cfg{{}, {BuiltURL: val("https://docs.backbar.run/built")}} {
		a := mustStart(t, c)
		for _, h := range []map[string][]string{nil, framed, topLevel} {
			if got := a.get(t, "/boats", h).body; got != "<head></head>\npath=/boats\n" {
				t.Fatalf("framing off: the page is %q", got)
			}
		}
		if current.Script() != "" && current.On() {
			t.Fatal("Config is on with FRAME_ANCESTOR unset")
		}
	}
}

// The kit adds no route for the script in either mode.
func TestNoScriptRouteInEitherMode(t *testing.T) {
	for _, c := range []cfg{{}, {FrameAncestor: val(desk)}} {
		a := mustStart(t, c)
		if r := a.get(t, scriptPath, framed); r.status != 404 {
			t.Errorf("%s: GET %s answered %d", c.FrameAncestor.v, scriptPath, r.status)
		}
		for _, r := range a.router.Routes() {
			if strings.Contains(r.Path, "frame") {
				t.Errorf("a frame route is registered: %s", r.Pattern)
			}
		}
	}
}

func TestTagWithFramingOn(t *testing.T) {
	a := mustStart(t, cfg{FrameAncestor: val(desk), CatchAll: true})
	for _, p := range []string{"/", "/boats", "/files/a/b"} {
		r := a.get(t, p, framed)
		m := inlineRe.FindStringSubmatch(r.body)
		if m == nil || !strings.HasPrefix(r.body, "<head><script nonce=") || !strings.HasSuffix(r.body, "</script></head>\npath="+p+"\n") {
			t.Errorf("GET %s framed: %q", p, r.body)
		}
	}
}

// nodeHarness runs the served script in a fake window under node's vm
// module, fires the events the design names, and prints what was posted and
// which listeners were added.
const nodeHarness = `
const fs = require('fs'), vm = require('vm');
const src = fs.readFileSync(process.argv[2], 'utf8');
const sc = JSON.parse(fs.readFileSync(process.argv[3], 'utf8'));
const posts = [], listeners = [];
const loc = { pathname: sc.pathname, search: sc.search, hash: sc.hash,
  href: 'https://bookings.backbar.run' + sc.pathname + sc.search + sc.hash,
  origin: 'https://bookings.backbar.run', host: 'bookings.backbar.run',
  toString() { return this.href; } };
const add = (where) => (type, fn) => listeners.push({ where, type, fn });
const doc = { title: sc.title, readyState: 'interactive', URL: loc.href, location: loc,
  addEventListener: add('document'), removeEventListener() {} };
const w = { location: loc, document: doc, addEventListener: add('window'), removeEventListener() {},
  setTimeout: (f) => f(), queueMicrotask: (f) => f() };
const parent = { postMessage(msg, target) { posts.push({ msg: JSON.parse(JSON.stringify(msg)), target, transfer: arguments.length > 2 }); } };
w.window = w; w.self = w; w.globalThis = w;
w.parent = sc.framed ? parent : w; w.top = w.parent;
if (!sc.framed) w.postMessage = (msg, target) => posts.push({ msg, target, self: true });
const ctx = vm.createContext(w);
const fire = (type, ev) => { for (const l of listeners) if (l.type === type) l.fn(Object.assign({ type }, ev || {})); };
const mark = () => posts.length;
vm.runInContext(src, ctx);
fire('DOMContentLoaded'); fire('load');
const afterLoad = mark();
fire('pageshow', { persisted: false });
const afterNotPersisted = mark();
fire('pageshow', { persisted: true });
const afterPersisted = mark();
loc.pathname = '/boats/2'; loc.search = '?day=2'; doc.title = 'Boat 2';
fire('htmx:pushedIntoHistory', { detail: { path: '/boats/2?day=2' } });
const afterHistory = mark();
fire('popstate', { state: null });
const afterPop = mark();
fire('htmx:replacedInHistory', {}); fire('htmx:historyRestore', {});
console.log(JSON.stringify({ posts, listeners: listeners.map(l => l.where + ':' + l.type),
  afterLoad, afterNotPersisted, afterPersisted, afterHistory, afterPop, afterAll: mark() }));
`

type nodeResult struct {
	Posts []struct {
		Msg      map[string]any `json:"msg"`
		Target   any            `json:"target"`
		Transfer bool           `json:"transfer"`
		Self     bool           `json:"self"`
	} `json:"posts"`
	Listeners         []string `json:"listeners"`
	AfterLoad         int      `json:"afterLoad"`
	AfterNotPersisted int      `json:"afterNotPersisted"`
	AfterPersisted    int      `json:"afterPersisted"`
	AfterHistory      int      `json:"afterHistory"`
	AfterPop          int      `json:"afterPop"`
	AfterAll          int      `json:"afterAll"`
}

type scenario struct {
	Framed   bool   `json:"framed"`
	Pathname string `json:"pathname"`
	Search   string `json:"search"`
	Hash     string `json:"hash"`
	Title    string `json:"title"`
}

func runNode(t *testing.T, src string, sc scenario) nodeResult {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on the PATH")
	}
	dir := t.TempDir()
	files := map[string]string{"harness.js": nodeHarness, "kit-frame.js": src}
	b, _ := json.Marshal(sc)
	files["scenario.json"] = string(b)
	for n, c := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command(node, filepath.Join(dir, "harness.js"), filepath.Join(dir, "kit-frame.js"), filepath.Join(dir, "scenario.json")).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	var r nodeResult
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("harness output: %v\n%s", err, out)
	}
	return r
}

func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }

func TestScriptBehaviourFramed(t *testing.T) {
	src := script(t, mustStart(t, cfg{FrameAncestor: val(desk)}))
	long := strings.Repeat("Sailing ", 40) // 320 characters
	r := runNode(t, src, scenario{Framed: true, Pathname: "/boats", Search: "?day=2026-12-12",
		Hash: "#code=123456-secret", Title: long})
	if r.AfterLoad < 1 {
		t.Fatal("nothing was posted on load")
	}
	if r.AfterNotPersisted != r.AfterLoad {
		t.Error("a pageshow that was not a back-forward restore posted again")
	}
	if r.AfterPersisted != r.AfterNotPersisted+1 {
		t.Error("a back-forward restore (pageshow persisted) did not post exactly once")
	}
	for i, p := range r.Posts {
		if p.Self {
			t.Fatalf("post %d went to the app's own window", i)
		}
		if s, ok := p.Target.(string); !ok || s != desk {
			t.Fatalf("post %d target origin %v, want exactly %q", i, p.Target, desk)
		}
		if p.Transfer {
			t.Errorf("post %d transfers objects", i)
		}
		for k := range p.Msg {
			if k != "type" && k != "path" && k != "query" && k != "title" {
				t.Errorf("post %d carries %q, beyond type, path, query and title", i, k)
			}
		}
		raw, _ := json.Marshal(p.Msg)
		if strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "#") {
			t.Errorf("post %d carries the fragment: %s", i, raw)
		}
		if i >= r.AfterPersisted {
			continue // history posts are checked in the gap test
		}
		if p.Msg["type"] != "location" || p.Msg["path"] != "/boats" || p.Msg["query"] != "?day=2026-12-12" {
			t.Errorf("post %d: %v", i, p.Msg)
		}
		title, _ := p.Msg["title"].(string)
		if utf16Len(title) > 120 || !strings.HasPrefix(long, title) || title == "" {
			t.Errorf("post %d title is %d UTF-16 units, or not a prefix of the page's title: %q", i, utf16Len(title), title)
		}
	}
	for _, l := range r.Listeners {
		if strings.HasSuffix(l, ":message") || strings.HasSuffix(l, ":messageerror") {
			t.Fatalf("the script listens for %s", l)
		}
	}
}

func TestScriptBehaviourNotFramed(t *testing.T) {
	src := script(t, mustStart(t, cfg{FrameAncestor: val(desk)}))
	r := runNode(t, src, scenario{Framed: false, Pathname: "/boats", Title: "Boats"})
	if len(r.Posts) != 0 {
		t.Fatalf("a page that is not framed posted %d messages: %+v", len(r.Posts), r.Posts)
	}
}

// Section "Revision": the script also posts on popstate and on htmx's three
// history events, which are document events, not messages.
func TestScriptReportsHistoryChanges(t *testing.T) {
	src := script(t, mustStart(t, cfg{FrameAncestor: val(desk)}))
	r := runNode(t, src, scenario{Framed: true, Pathname: "/boats", Title: "Boats"})
	if r.AfterHistory != r.AfterPersisted+1 {
		t.Error("htmx:pushedIntoHistory did not post once")
	}
	if r.AfterPop != r.AfterHistory+1 {
		t.Error("popstate did not post once")
	}
	if r.AfterAll != r.AfterPop+2 {
		t.Error("htmx:replacedInHistory and htmx:historyRestore did not post once each")
	}
	last := r.Posts[len(r.Posts)-1]
	if last.Msg["path"] != "/boats/2" || last.Msg["query"] != "?day=2" || last.Target != desk {
		t.Fatalf("the history post: %+v", last)
	}
}
