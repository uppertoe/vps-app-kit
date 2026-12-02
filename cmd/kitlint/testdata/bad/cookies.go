package bad

import (
	"net/http"

	nh "net/http"
)

func cookies(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Cookie("coffee_id")       // cookie
	_ = r.Cookies()                     // cookie
	http.SetCookie(w, c)                // cookie
	nh.SetCookie(w, &nh.Cookie{})       // cookie x2: an aliased import, and the type
	w.Header().Add("Set-Cookie", "a=b") // cookie
	_ = r.Header.Get("cookie")          // cookie
}
