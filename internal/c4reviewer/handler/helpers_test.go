// target: internal/c4reviewer/handler (package handler_test)
package handler_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
)

func ioNopCloser(r io.Reader) io.ReadCloser { return io.NopCloser(r) }

func urlEncode(s string) string { return url.QueryEscape(s) }

func getenv(k string) string { return os.Getenv(k) }

func sameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func diff(a, b map[string]bool) []string {
	var out []string
	for k := range a {
		if !b[k] {
			out = append(out, "-"+k)
		}
	}
	for k := range b {
		if !a[k] {
			out = append(out, "+"+k)
		}
	}
	sort.Strings(out)
	return out
}

func httptestDo(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
