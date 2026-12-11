// target: internal/c4reviewer/handler (package handler_test)
package handler_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
)

func ioNopCloser(r io.Reader) io.ReadCloser { return io.NopCloser(r) }

func urlEncode(s string) string { return url.QueryEscape(s) }

func getenv(k string) string { return os.Getenv(k) }

func httptestDo(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
