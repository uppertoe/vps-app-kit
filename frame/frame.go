// Package frame lets an app be shown inside one other origin's page, the
// demonstration's Front desk, which keeps the visit's column beside it. With
// nothing set, nothing changes: the app refuses to be framed at all, as
// every app does.
//
// FRAME_ANCESTOR names the one origin that may frame the app. With it set:
//
//   - the CSP's frame-ancestors names that origin instead of 'none';
//   - Tag gives the layout an inline script (with the response's nonce) that
//     tells the parent frame the app's path, query and title, by postMessage
//     to that exact origin only, and listens for nothing;
//   - the router sends a top-level visit into the desk, at
//     <origin>/<app>/<path>?<query>, so a shared link opens with the visit's
//     column beside it.
//
// BUILT_URL, set or not independently, is the "How this was built" page the
// layout may link to in its footer.
//
// The query string and the page's title reach the desk's address bar and
// history. No kit page puts a secret in a query string, and an app's pages
// must not either.
package frame

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/uppertoe/vps-app-kit/secure"
)

// Settings read by FromEnv.
const (
	EnvAncestor = "FRAME_ANCESTOR"
	EnvBuiltURL = "BUILT_URL"
)

// Config is the framing and footer settings, checked. The zero Config is
// off.
type Config struct {
	ancestor string
	app      string
	script   string
	built    string
}

var labelRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// FromEnv reads FRAME_ANCESTOR and BUILT_URL. publicOrigin is the app's
// router.Options.PublicOrigin and app its name in app.yaml.
func FromEnv(publicOrigin, app string) (Config, error) {
	return New(os.Getenv(EnvAncestor), publicOrigin, app, os.Getenv(EnvBuiltURL))
}

// New checks the settings. An empty ancestor turns framing off, and an
// empty builtURL the footer link; any other value that fails a rule is an
// error, so the app does not start.
func New(ancestor, publicOrigin, app, builtURL string) (Config, error) {
	var c Config
	if builtURL != "" {
		u, err := url.Parse(builtURL)
		if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" || u.Opaque != "" ||
			strings.IndexFunc(builtURL, func(r rune) bool { return r <= ' ' || r > 0x7e || strings.ContainsRune(`"'<>\,;`+"`", r) }) >= 0 {
			return Config{}, fmt.Errorf("frame: %s must be one https URL", EnvBuiltURL)
		}
		if _, err := checkHost(u.Host); err != nil {
			return Config{}, fmt.Errorf("frame: %s: %w", EnvBuiltURL, err)
		}
		c.built = builtURL
	}
	if ancestor == "" {
		return c, nil
	}
	host, err := checkOrigin(ancestor)
	if err != nil {
		return Config{}, err
	}
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(app) {
		return Config{}, fmt.Errorf("frame: %s needs the app's name (router.Options.App)", EnvAncestor)
	}
	own, err := url.Parse(publicOrigin)
	if err != nil || own.Scheme != "https" || own.Host == "" {
		return Config{}, fmt.Errorf("frame: %s needs the app's https public origin (router.Options.PublicOrigin)", EnvAncestor)
	}
	if strings.EqualFold(secure.CanonicalOrigin(publicOrigin), ancestor) || strings.EqualFold(own.Scheme+"://"+own.Host, ancestor) {
		return Config{}, fmt.Errorf("frame: %s is the app's own origin, which would send every visit back to itself", EnvAncestor)
	}
	a, err1 := publicsuffix.EffectiveTLDPlusOne(host)
	b, err2 := publicsuffix.EffectiveTLDPlusOne(strings.ToLower(own.Hostname()))
	if err1 != nil || err2 != nil || a != b {
		return Config{}, fmt.Errorf("frame: %s must be on the app's own registrable domain", EnvAncestor)
	}
	origin, _ := json.Marshal(ancestor) // escapes <, > and &, so it cannot close the script
	c.ancestor, c.app = ancestor, app
	c.script = scriptFor(string(origin))
	return c, nil
}

// checkOrigin accepts exactly https://host[:port], lower-case, LDH labels.
func checkOrigin(s string) (string, error) {
	bad := fmt.Errorf("frame: %s must be one origin, https://host[:port], in lower case", EnvAncestor)
	rest, ok := strings.CutPrefix(s, "https://")
	if !ok || rest == "" || strings.ContainsAny(rest, "/?#@\\ \t,*;'\"()<>+") {
		return "", bad
	}
	host, port := rest, ""
	if i := strings.LastIndexByte(rest, ':'); i >= 0 {
		host, port = rest[:i], rest[i+1:]
		if n, err := strconv.Atoi(port); port == "443" || err != nil || n < 1 || n > 65535 || !regexp.MustCompile(`^[1-9][0-9]{0,4}$`).MatchString(port) {
			return "", bad
		}
	}
	h, err := checkHost(host)
	if err != nil {
		return "", bad
	}
	return h, nil
}

// checkHost accepts a lower-case DNS name of LDH labels, not an IP address
// and not ending in a dot.
func checkHost(host string) (string, error) {
	if host == "" || strings.HasSuffix(host, ".") || net.ParseIP(host) != nil || len(host) > 253 {
		return "", errors.New("the host must be a lower-case DNS name")
	}
	labels := strings.Split(host, ".")
	if len(labels) < 2 {
		return "", errors.New("the host must be a lower-case DNS name")
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return "", errors.New("the host must be a lower-case DNS name")
		}
	}
	if regexp.MustCompile(`^[0-9]+$`).MatchString(labels[len(labels)-1]) {
		return "", errors.New("the host must be a lower-case DNS name")
	}
	return host, nil
}

// On reports whether framing is on.
func (c Config) On() bool { return c.ancestor != "" }

// Ancestor is the origin that may frame the app, or "".
func (c Config) Ancestor() string { return c.ancestor }

// App is the app's name, used in the desk's address.
func (c Config) App() string { return c.app }

// BuiltURL is the "How this was built" page, or "" when none is set. The
// layout owns the link's words.
func (c Config) BuiltURL() string { return c.built }

// Tag is the inline script for the layout's <head>, carrying the response's
// CSP nonce, or "" when framing is off.
func (c Config) Tag(ctx context.Context) template.HTML {
	if c.script == "" {
		return ""
	}
	n := secure.Nonce(ctx)
	if n == "" {
		return ""
	}
	return template.HTML(`<script nonce="` + template.HTMLEscapeString(n) + `">` + c.script + `</script>`)
}

// Script is the script's source, for tests.
func (c Config) Script() string { return c.script }

// scriptFor builds the script. It posts and never listens for messages.
func scriptFor(originJSON string) string {
	return `(function(){if(!(window.parent!==window))return;var o=` + originJSON + `;` +
		`function s(){try{window.parent.postMessage({type:"location",path:location.pathname,query:location.search,` +
		`title:String(document.title||"").slice(0,120)},o)}catch(e){}}` +
		`if(document.readyState==="loading"){document.addEventListener("DOMContentLoaded",s)}else{s()}` +
		`window.addEventListener("pageshow",function(e){if(e.persisted)s()});` +
		`window.addEventListener("popstate",s);` +
		`document.addEventListener("htmx:pushedIntoHistory",s);document.addEventListener("htmx:replacedInHistory",s);` +
		`document.addEventListener("htmx:historyRestore",s)})();`
}
