package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type loginFixture struct {
	mu                                                                sync.Mutex
	token                                                             string
	serial, abandoned                                                 int
	confirmed                                                         bool
	lastAuth, lastCookie, lastIdentity, lastQuery, lastPath, startURL string
}

func (f *loginFixture) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(401)
		return
	}
	reply := func(value any) { w.Header().Set("Content-Type", "application/json"); json.NewEncoder(w).Encode(value) }
	switch {
	case r.URL.Path == "/v1/health":
		reply(browserworker.Health{Status: "ok", Protocol: 1, BrowserAvailable: true, InteractiveAvailable: true})
		return
	case r.URL.Path == "/v1/rules/validate":
		reply(browserworker.RuleValidation{Valid: true, Issues: []browserworker.Issue{}})
		return
	case r.Method == "POST" && r.URL.Path == "/v1/login-sessions":
		var input browserworker.LoginRequest
		json.NewDecoder(r.Body).Decode(&input)
		f.mu.Lock()
		f.serial++
		serial := f.serial
		f.startURL = input.StartURL
		f.mu.Unlock()
		id := fmt.Sprintf("%032x", serial)
		reply(browserworker.LoginSession{ID: id, Path: "/v1/interactive/" + id + "/", ExpiresAt: time.Now().Add(10 * time.Minute)})
		return
	case strings.HasPrefix(r.URL.Path, "/v1/login-sessions/"):
		if r.Method == "DELETE" {
			f.mu.Lock()
			f.abandoned++
			f.mu.Unlock()
			reply(map[string]bool{"ok": true})
			return
		}
		f.mu.Lock()
		ready := f.confirmed
		f.mu.Unlock()
		state := "waiting"
		if ready {
			state = "connected"
		}
		reply(browserworker.LoginStatus{State: state, Message: "private worker message must not escape: " + f.token})
		return
	case strings.HasPrefix(r.URL.Path, "/v1/interactive/"):
		f.mu.Lock()
		f.lastAuth = r.Header.Get("Authorization")
		f.lastCookie = r.Header.Get("Cookie")
		f.lastIdentity = r.Header.Get("X-User-Email")
		f.lastQuery = r.URL.RawQuery
		f.lastPath = r.URL.Path
		f.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/websockify") {
			conn, buffer, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			buffer.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
			buffer.Flush()
			io.Copy(conn, conn)
			return
		}
		w.Header().Set("Set-Cookie", "untrusted-backend-cookie=bad; Path=/")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>Disposable sign-in viewer fixture</html>")
		return
	default:
		w.WriteHeader(404)
	}
}
func setupLoginAPI(t *testing.T) (*engine.Engine, *httptest.Server, string, *loginFixture, string) {
	t.Helper()
	e, owner, front, management := testServer(t)
	f := &loginFixture{token: strings.Repeat("w", 64)}
	backend := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(backend.Close)
	client, err := browserworker.New(browserworker.Options{BaseURL: backend.URL, Token: f.token})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	e.Options.Worker = client
	rule := browserworker.Rule{Protocol: 1, ID: "qa-site", Name: "QA site", Hosts: []string{"site.example.test"}, DownloadHosts: []string{"files.example.test"}, Auth: browserworker.RuleAuth{LoginURL: "https://site.example.test/login", SignedInSelector: ".signed-in", LoggedOutURLIncludes: []string{"/login"}, Hosts: []string{}}, Listing: browserworker.RuleListing{ItemSelector: "a.item"}, Item: browserworker.RuleItem{Prepare: []browserworker.Locator{}, Download: browserworker.Locator{By: "css", Selector: "a.download"}}, PathPattern: "{site}/{item}"}
	definition, _ := json.Marshal(rule)
	if _, err = e.SaveRule(context.Background(), owner, rule.ID, definition); err != nil {
		t.Fatal(err)
	}
	draft := jobDraft("QA web", true)
	draft.Provider = "web"
	draft.SourceURL = "https://site.example.test/projects"
	draft.AllowedHosts = []string{"site.example.test", "files.example.test"}
	draft.Web = &model.WebOptions{RuleID: rule.ID, MaxItems: new(4)}
	job, err := e.SaveJob(context.Background(), owner, "", 0, draft)
	if err != nil {
		t.Fatal(err)
	}
	return e, front, management, f, job.ID
}
func startLoginAPI(t *testing.T, front *httptest.Server, management string) (engine.WebLoginResult, *http.Cookie) {
	t.Helper()
	status, data, header := call(t, front, management, "POST", "/api/v1/accounts/web/qa-site/login", map[string]any{}, front.URL)
	if status != 200 {
		t.Fatalf("start sign-in failed: status %d", status)
	}
	var result engine.WebLoginResult
	if json.Unmarshal(data, &result) != nil || result.ID == "" {
		t.Fatal("invalid start response")
	}
	cookies := (&http.Response{Header: header}).Cookies()
	if len(cookies) != 1 {
		t.Fatal("missing lease cookie")
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/interactive/"+result.ID+"/" || cookie.MaxAge > 600 || cookie.Value == "" {
		t.Fatal("lease cookie is not bounded and path-scoped")
	}
	if strings.Contains(string(data), cookie.Value) || strings.Contains(string(data), "00000000000000000000000000000001") {
		t.Fatal("start response leaked private authorization")
	}
	return result, cookie
}
func viewerRequest(t *testing.T, front *httptest.Server, path string, cookie *http.Cookie, origin string) (int, http.Header) {
	t.Helper()
	request, _ := http.NewRequest("GET", front.URL+path, nil)
	if cookie != nil {
		request.AddCookie(cookie)
	}
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	request.Header.Set("Authorization", "Bearer browser-value-must-not-forward")
	request.Header.Set("X-User-Email", "private-identity")
	response, err := front.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	io.Copy(io.Discard, response.Body)
	return response.StatusCode, response.Header
}
func TestInteractiveLeaseRequiresCookieAndDoesNotAuthorizeAPIOrForwardIdentity(t *testing.T) {
	e, front, management, f, jobID := setupLoginAPI(t)
	owner, err := e.Auth.Authenticate(context.Background(), "Bearer "+management)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := e.CreateCredential(context.Background(), owner, engine.CredentialDraft{Name: "Scoped", Scopes: []string{"jobs:read", "accounts:read"}, JobIDs: []string{jobID}})
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ := call(t, front, agent.Token, "POST", "/api/v1/accounts/web/qa-site/login", map[string]any{}, front.URL); status != 403 {
		t.Fatal("agent opened owner browser")
	}
	lease, cookie := startLoginAPI(t, front, management)
	if status, _ := viewerRequest(t, front, lease.URL, nil, ""); status != 403 {
		t.Fatal("URL alone authorized viewer")
	}
	if status, _ := viewerRequest(t, front, lease.URL, &http.Cookie{Name: cookie.Name, Value: "wrong"}, ""); status != 403 {
		t.Fatal("wrong cookie authorized viewer")
	}
	if status, _ := viewerRequest(t, front, lease.URL, cookie, "https://evil.example"); status != 403 {
		t.Fatal("foreign origin authorized viewer")
	}
	status, headers := viewerRequest(t, front, lease.URL+"?ignored=secret", cookie, front.URL)
	if status != 200 || len((&http.Response{Header: headers}).Cookies()) != 0 || headers.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("viewer proxy response trust boundary failed")
	}
	if !strings.Contains(headers.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal("viewer weakened script policy")
	}
	f.mu.Lock()
	correct := f.lastAuth == "Bearer "+f.token && f.lastCookie == "" && f.lastIdentity == "" && f.lastQuery == "" && f.startURL == "https://site.example.test/projects"
	f.mu.Unlock()
	if !correct {
		t.Fatal("browser identity leaked or login probe used wrong page")
	}
	request, _ := http.NewRequest("GET", front.URL+"/api/v1/session", nil)
	request.AddCookie(cookie)
	response, err := front.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 401 {
		t.Fatal("viewer cookie became API authentication")
	}
	if status, _ := viewerRequest(t, front, lease.URL+"another-api", cookie, front.URL); status != 404 {
		t.Fatal("viewer proxy escaped fixed resource namespace")
	}
}
func TestInteractiveCompletionWaitsForRealProbeAndStartReplacesOldLease(t *testing.T) {
	e, front, management, f, _ := setupLoginAPI(t)
	lease, cookie := startLoginAPI(t, front, management)
	path := "/api/v1/accounts/web/qa-site/login/" + lease.ID + "/complete"
	status, data, _ := call(t, front, management, "POST", path, map[string]any{}, front.URL)
	if status != 200 || !strings.Contains(string(data), `"waiting"`) || strings.Contains(string(data), f.token) {
		t.Fatal("unverified login announced success or leaked worker text")
	}
	second, secondCookie := startLoginAPI(t, front, management)
	if status, _ := viewerRequest(t, front, lease.URL, cookie, ""); status != 403 {
		t.Fatal("replacement kept old lease alive")
	}
	if status, _ := viewerRequest(t, front, second.URL, secondCookie, ""); status != 200 {
		t.Fatal("replacement lease failed")
	}
	f.mu.Lock()
	f.confirmed = true
	f.mu.Unlock()
	status, data, headers := call(t, front, management, "POST", "/api/v1/accounts/web/qa-site/login/"+second.ID+"/complete", map[string]any{}, front.URL)
	if status != 200 || !strings.Contains(string(data), `"connected"`) {
		t.Fatal("confirmed login not saved")
	}
	if cookies := (&http.Response{Header: headers}).Cookies(); len(cookies) != 1 || cookies[0].MaxAge >= 0 {
		t.Fatal("completion did not clear viewer cookie")
	}
	if status, _ := viewerRequest(t, front, second.URL, secondCookie, ""); status != 403 {
		t.Fatal("completed viewer stayed open")
	}
	owner, _ := e.Auth.Authenticate(context.Background(), "Bearer "+management)
	accounts, err := e.Accounts(context.Background(), owner)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, account := range accounts {
		if account.ID == "qa-site" && account.State == "connected" {
			found = true
		}
	}
	if !found {
		t.Fatal("connected account state absent")
	}
}
func websocketViewer(t *testing.T, front *httptest.Server, lease engine.WebLoginResult, cookie *http.Cookie) (net.Conn, *bufio.Reader) {
	t.Helper()
	parsed, _ := url.Parse(front.URL)
	conn, err := net.DialTimeout("tcp", parsed.Host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "GET %swebsockify HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nCookie: %s=%s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", lease.URL, parsed.Host, front.URL, cookie.Name, cookie.Value)
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: "GET"})
	if err != nil || response.StatusCode != 101 {
		t.Fatal("private websocket upgrade failed", err)
	}
	if _, err = conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	echoed := make([]byte, 4)
	if _, err = io.ReadFull(reader, echoed); err != nil || string(echoed) != "ping" {
		t.Fatal("websocket bytes were not tunneled", err)
	}
	return conn, reader
}
func TestInteractiveWebsocketClosesOnAbandonAndLeaseDeadline(t *testing.T) {
	for _, expiry := range []bool{false, true} {
		t.Run(fmt.Sprint(expiry), func(t *testing.T) {
			e, front, management, _, _ := setupLoginAPI(t)
			lease, cookie := startLoginAPI(t, front, management)
			if expiry {
				err := e.State.Update(context.Background(), func(tx *store.Tx) error {
					row, err := tx.Get(context.Background(), "web_login", lease.ID)
					if err != nil {
						return err
					}
					payload, err := store.Decode[map[string]any](row)
					if err != nil {
						return err
					}
					payload["ExpiresAt"] = time.Now().Add(300 * time.Millisecond).UTC().Format(time.RFC3339Nano)
					next, err := store.Encode("web_login", row.ID, payload)
					if err != nil {
						return err
					}
					next.JobID, next.State = row.JobID, row.State
					_, err = tx.Put(context.Background(), next, row.Version)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			conn, reader := websocketViewer(t, front, lease, cookie)
			if !expiry {
				status, _, _ := call(t, front, management, "DELETE", "/api/v1/accounts/web/qa-site/login/"+lease.ID, map[string]any{}, front.URL)
				if status != 200 {
					t.Fatal("abandon failed")
				}
			}
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := reader.ReadByte(); err == nil {
				t.Fatal("closed lease kept websocket alive")
			} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				t.Fatal("lease did not cancel active websocket")
			}
		})
	}
}

func TestInteractiveCookieIsSecureOnlyOverHTTPS(t *testing.T) {
	_, front, management, _, _ := setupLoginAPI(t)
	for _, tc := range []struct {
		target, origin, forwarded string
		secure                    bool
	}{
		{"http://filebridge.example/api/v1/accounts/web/qa-site/login", "https://filebridge.example", "https", true},
		{"http://192.168.1.10:17331/api/v1/accounts/web/qa-site/login", "http://192.168.1.10:17331", "", false},
	} {
		request := httptest.NewRequest("POST", tc.target, strings.NewReader("{}"))
		request.RemoteAddr = "192.0.2.10:42000"
		request.Header.Set("Authorization", "Bearer "+management)
		request.Header.Set("Origin", tc.origin)
		if tc.forwarded != "" {
			request.Header.Set("X-Forwarded-Proto", tc.forwarded)
		}
		recorder := httptest.NewRecorder()
		front.Config.Handler.ServeHTTP(recorder, request)
		cookies := recorder.Result().Cookies()
		if recorder.Code != 200 || len(cookies) != 1 || cookies[0].Secure != tc.secure || !cookies[0].HttpOnly {
			t.Fatalf("%s: status %d, cookies %+v", tc.target, recorder.Code, cookies)
		}
	}
}
