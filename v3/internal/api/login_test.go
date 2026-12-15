package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"net/http/httptest"
)

// browse sends a request the way a browser does: with a cookie and no token.
func browse(t *testing.T, server *httptest.Server, cookie *http.Cookie, method, path, body, origin string) (int, string, *http.Cookie) {
	t.Helper()
	r, err := http.NewRequest(method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	status, data, headers := do(t, server, r)
	for _, set := range (&http.Response{Header: headers}).Cookies() {
		if set.Name == sessionCookie {
			return status, data, set
		}
	}
	return status, data, nil
}

func do(t *testing.T, server *httptest.Server, r *http.Request) (int, string, http.Header) {
	t.Helper()
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var raw json.RawMessage
	_ = json.NewDecoder(response.Body).Decode(&raw)
	return response.StatusCode, string(raw), response.Header
}

func TestBrowserSignInWithUsernameAndPassword(t *testing.T) {
	_, _, server, token := testServer(t)
	state := func(cookie *http.Cookie) string {
		_, body, _ := browse(t, server, cookie, "GET", "/api/v1/login", "", "")
		return strings.TrimSpace(body)
	}
	if got := state(nil); got != `{"configured":false,"signedIn":false}` {
		t.Fatal(got)
	}
	const login = `{"username":"owner","password":"correct horse"}`
	if status, _, cookie := browse(t, server, nil, "PUT", "/api/v1/login", login, server.URL); status != 401 || cookie != nil {
		t.Fatal("a stranger set the password", status)
	}
	status, body, headers := call(t, server, token, "PUT", "/api/v1/login", login, server.URL)
	if status != 200 || strings.Contains(string(body), "fb3_") || headers.Get("Set-Cookie") == "" {
		t.Fatalf("set login: %d %s", status, body)
	}
	if status, body, cookie := browse(t, server, nil, "POST", "/api/v1/login", `{"username":"owner","password":"wrong password"}`, server.URL); status != 401 || cookie != nil || !strings.Contains(body, "wrong_login") {
		t.Fatalf("wrong password: %d %s", status, body)
	}
	if status, _, cookie := browse(t, server, nil, "POST", "/api/v1/login", login, "https://elsewhere.example"); status != 403 || cookie != nil {
		t.Fatal("another site signed this browser in", status)
	}
	status, text, cookie := browse(t, server, nil, "POST", "/api/v1/login", login, server.URL)
	if status != 200 || cookie == nil || !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.MaxAge < 29*24*3600 || strings.Contains(text, cookie.Value) {
		t.Fatalf("sign-in: %d %s %+v", status, text, cookie)
	}
	if got := state(cookie); got != `{"configured":true,"signedIn":true,"username":"owner"}` {
		t.Fatal(got)
	}
	if status, body, _ := browse(t, server, cookie, "GET", "/api/v1/session", "", ""); status != 200 || !strings.Contains(body, `"admin"`) {
		t.Fatalf("session: %d %s", status, body)
	}
	// A change needs this site's own page behind it; the cookie alone is not enough.
	const change = `{"schedulesPaused":true}`
	for origin, want := range map[string]int{"": 403, "https://elsewhere.example": 403, server.URL: 200} {
		if status, body, _ := browse(t, server, cookie, "PATCH", "/api/v1/config", change, origin); status != want {
			t.Errorf("change from %q: %d %s, want %d", origin, status, body, want)
		}
	}
	if status, _, _ := browse(t, server, cookie, "POST", "/mcp", `{}`, server.URL); status != 403 {
		t.Fatal("a browser sign-in was accepted as an agent", status)
	}
	status, _, cleared := browse(t, server, cookie, "POST", "/api/v1/logout", "{}", server.URL)
	if status != 200 || cleared == nil || cleared.MaxAge >= 0 {
		t.Fatalf("sign-out: %d %+v", status, cleared)
	}
	if status, _, _ := browse(t, server, cookie, "GET", "/api/v1/session", "", ""); status != 401 {
		t.Fatal("the old cookie still works after signing out", status)
	}
	if status, _, _ := call(t, server, token, "GET", "/api/v1/session", nil, ""); status != 200 {
		t.Fatal("the admin token stopped working", status)
	}
}

func TestOldCookiesDoNotLockTheOwnerOutButGuessesDo(t *testing.T) {
	e, _, server, token := testServer(t)
	if _, _, err := e.Auth.SetLogin(context.Background(), "owner", "correct horse"); err != nil {
		t.Fatal(err)
	}
	stale := &http.Cookie{Name: sessionCookie, Value: "fb3_" + strings.Repeat("0", 64)}
	for range 25 {
		if status, _, _ := browse(t, server, stale, "GET", "/api/v1/session", "", ""); status != 401 {
			t.Fatal(status)
		}
		if status, _, _ := browse(t, server, nil, "GET", "/api/v1/session", "", ""); status != 401 {
			t.Fatal(status)
		}
	}
	if status, _, _ := call(t, server, token, "GET", "/api/v1/session", nil, ""); status != 200 {
		t.Fatal("an expired or missing cookie counted as guessing", status)
	}
	last := 0
	for range 21 {
		last, _, _ = browse(t, server, nil, "POST", "/api/v1/login", `{"username":"owner","password":"a wrong guess"}`, server.URL)
	}
	if last != 429 {
		t.Fatal("password guessing is not limited", last)
	}
}
