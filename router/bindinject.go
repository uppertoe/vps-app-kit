package router

import (
	"bytes"
	"html"
	"net/http"
	"regexp"
	"strings"
)

// maxInject is the largest HTML page the router holds to bind its forms to
// the team. A larger page, or one that is flushed before it ends, is sent as
// the handler wrote it, and the author binds its forms with TeamField.
const maxInject = 2 << 20

var (
	reForm = regexp.MustCompile(`(?is)<form\b[^>]*>`)
	reGet  = regexp.MustCompile(`(?is)\bmethod\s*=\s*["']?get\b`)
	reBody = regexp.MustCompile(`(?i)<body\b([^>]*)>`)
)

// bindWriter holds an HTML response so that the router can bind it to the
// team, for an app whose teams keep their records in files: each form that
// writes gets the hidden field kit_team, the body gets hx-headers so that every
// htmx request carries X-Kit-Team, and the head gets a meta tag that a script
// reads to set the header on a fetch. The author writes nothing, and cannot
// forget. A response that is not HTML passes straight through.
type bindWriter struct {
	http.ResponseWriter
	team   string
	status int
	buf    bytes.Buffer
	mode   int // 0 undecided, 1 buffering, 2 passing through
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *bindWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *bindWriter) decide() {
	if w.mode != 0 {
		return
	}
	h := w.Header()
	ct := strings.ToLower(h.Get("Content-Type"))
	if w.status == 0 {
		w.status = http.StatusOK
	}
	switch {
	case !strings.HasPrefix(ct, "text/html"), h.Get("Content-Encoding") != "", w.status < 200, w.status == 204, w.status == 304:
		w.mode = 2
		w.ResponseWriter.WriteHeader(w.status)
	default:
		w.mode = 1
		h.Del("Content-Length")
	}
}

func (w *bindWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	if code >= 100 && code < 200 && code != 101 {
		w.ResponseWriter.WriteHeader(code) // an informational response, then the real one
		w.status = 0
		return
	}
	w.decide()
}

func (w *bindWriter) Write(b []byte) (int, error) {
	// A handler that sets no Content-Type gets the type sniffed from its first
	// bytes by net/http; sniff here so that a page is still recognised.
	if w.mode == 0 && w.Header().Get("Content-Type") == "" && w.Header().Get("Content-Encoding") == "" {
		w.Header().Set("Content-Type", http.DetectContentType(b))
	}
	w.decide()
	if w.mode == 2 {
		return w.ResponseWriter.Write(b)
	}
	if w.buf.Len()+len(b) > maxInject {
		w.release()
		return w.ResponseWriter.Write(b)
	}
	return w.buf.Write(b)
}

// release sends what is held as it stands and passes the rest through.
func (w *bindWriter) release() {
	if w.mode != 1 {
		return
	}
	w.mode = 2
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(w.buf.Bytes())
	w.buf.Reset()
}

// Flush sends the page unchanged: a response that is streamed cannot be held.
func (w *bindWriter) Flush() {
	w.decide()
	w.release()
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// finish writes the held page with the binding added. The router calls it
// when the handler returns.
func (w *bindWriter) finish() {
	if w.mode == 0 {
		w.decide()
	}
	if w.mode != 1 {
		return
	}
	w.mode = 2
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(bindHTML(w.buf.Bytes(), w.team))
}

// bindHTML adds the binding to a page. A page that already names kit_team,
// because the author used TeamField, keeps its own forms: two fields would be
// refused as a duplicate.
func bindHTML(page []byte, team string) []byte {
	team = html.EscapeString(team)
	s := string(page)
	field := `<input type="hidden" name="` + BindField + `" value="` + team + `">`
	if !strings.Contains(s, `name="`+BindField+`"`) {
		s = reForm.ReplaceAllStringFunc(s, func(tag string) string {
			if reGet.MatchString(tag) {
				return tag
			}
			return tag + field
		})
	}
	if !strings.Contains(s, "hx-headers") {
		s = reBody.ReplaceAllStringFunc(s, func(tag string) string {
			return "<body hx-headers='{\"" + BindHeader + "\":\"" + team + "\"}'" + tag[len("<body"):]
		})
	}
	if i := strings.Index(strings.ToLower(s), "</head>"); i >= 0 && !strings.Contains(s, `name="kit-team"`) {
		s = s[:i] + `<meta name="kit-team" content="` + team + `">` + s[i:]
	}
	return []byte(s)
}
