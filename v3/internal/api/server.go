// Package api exposes the engine's authority; handlers never manipulate a
// destination, grant approval or execute a provider by an alternate code path.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

type Server struct {
	Engine   *engine.Engine
	UI       fs.FS
	mu       sync.Mutex
	failures map[string]attempts
	lost     lostOutcomes
}
type attempts struct {
	Start time.Time
	Count int
}
type principalKey struct{}
type handler func(auth.Principal, *http.Request) (any, error)
type ok struct {
	OK bool `json:"ok"`
}

const callbackPath = "/api/v1/oauth/google/callback"
const oauthCookie = "fb3_oauth_browser"

func New(e *engine.Engine, ui fs.FS) http.Handler {
	s := &Server{Engine: e, UI: ui, failures: map[string]attempts{}}
	public := http.NewServeMux()
	secured := http.NewServeMux()
	public.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok", "version": model.Version})
	})
	public.HandleFunc("GET "+callbackPath, s.oauthCallback(callbackPath, "google", "googleError", e.CompleteGoogle))
	public.HandleFunc("GET "+engine.OneDriveCallback, s.oauthCallback(engine.OneDriveCallback, "onedrive", "oneDriveError", e.CompleteOneDrive))
	public.HandleFunc("GET /api/v1/login", s.loginState)
	public.HandleFunc("POST /api/v1/login", s.login)
	public.HandleFunc("POST /api/v1/logout", s.logout)
	secured.HandleFunc("PUT /api/v1/login", s.setLogin)
	secured.HandleFunc("DELETE /api/v1/login/sessions", s.logoutEverywhere)
	secured.HandleFunc("GET /api/v1/events", s.events)
	route := func(pattern string, fn handler) { secured.HandleFunc(pattern, s.endpoint(fn)) }
	route("GET /api/v1/session", func(p auth.Principal, r *http.Request) (any, error) { return p.Session, nil })
	route("GET /api/v1/config", func(p auth.Principal, r *http.Request) (any, error) { return e.Config(r.Context(), p) })
	route("PATCH /api/v1/config", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.ConfigPatch
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.PatchConfig(r.Context(), p, input)
	})
	route("GET /api/v1/roots/{id}/folders", func(p auth.Principal, r *http.Request) (any, error) {
		return e.ListFolders(r.Context(), p, r.PathValue("id"), r.URL.Query().Get("path"))
	})
	route("POST /api/v1/roots/{id}/folders", func(p auth.Principal, r *http.Request) (any, error) {
		var input struct {
			Parent string `json:"parent"`
			Name   string `json:"name"`
		}
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.CreateFolder(r.Context(), p, r.PathValue("id"), input.Parent, input.Name)
	})
	route("GET /api/v1/jobs", func(p auth.Principal, r *http.Request) (any, error) {
		offset, limit := paging(r)
		var filter *bool
		if raw := r.URL.Query().Get("enabled"); raw != "" {
			enabled, err := strconv.ParseBool(raw)
			if err != nil {
				return nil, invalid("enabled must be true or false")
			}
			filter = &enabled
		}
		return e.ListJobs(r.Context(), p, offset, limit, r.URL.Query().Get("provider"), filter)
	})
	route("GET /api/v1/jobs/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		return e.GetJob(r.Context(), p, r.PathValue("id"))
	})
	route("GET /api/v1/jobs/{id}/seen", func(p auth.Principal, r *http.Request) (any, error) {
		offset, limit := paging(r)
		return e.ListWebSeen(r.Context(), p, r.PathValue("id"), offset, limit)
	})
	route("POST /api/v1/jobs/{id}/seen/forget", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.ForgetWebSeenInput
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.ForgetWebSeen(r.Context(), p, r.PathValue("id"), input)
	})
	route("POST /api/v1/jobs/{id}/seen/import", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.ImportWebSeenInput
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.ImportWebSeen(r.Context(), p, r.PathValue("id"), input)
	})
	route("POST /api/v1/jobs", func(p auth.Principal, r *http.Request) (any, error) {
		var input model.JobDraft
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.SaveJob(r.Context(), p, "", 0, input)
	})
	route("PUT /api/v1/jobs/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		var input struct {
			ExpectedRevision int64          `json:"expectedRevision"`
			Job              model.JobDraft `json:"job"`
		}
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.SaveJob(r.Context(), p, r.PathValue("id"), input.ExpectedRevision, input.Job)
	})
	route("DELETE /api/v1/jobs/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		var input struct {
			ExpectedRevision int64 `json:"expectedRevision"`
		}
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return ok{true}, e.DeleteJob(r.Context(), p, r.PathValue("id"), input.ExpectedRevision)
	})
	route("POST /api/v1/jobs/{id}/preview", func(p auth.Principal, r *http.Request) (any, error) {
		var input model.PreviewRequest
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return s.planning(r, p, input.RequestID, func(ctx context.Context) (any, error) {
			return e.Preview(ctx, p, r.PathValue("id"), input)
		})
	})
	route("GET /api/v1/previews/active", func(p auth.Principal, r *http.Request) (any, error) {
		return e.ActivePreviews(r.Context(), p)
	})
	route("POST /api/v1/jobs/{id}/preview/cancel", func(p auth.Principal, r *http.Request) (any, error) {
		return ok{true}, e.CancelPreview(r.Context(), p, r.PathValue("id"))
	})
	route("GET /api/v1/previews/{id}/actions", func(p auth.Principal, r *http.Request) (any, error) {
		offset, limit := paging(r)
		return e.PreviewActions(r.Context(), p, r.PathValue("id"), offset, limit)
	})
	route("GET /api/v1/proposals", func(p auth.Principal, r *http.Request) (any, error) {
		offset, limit := paging(r)
		return e.ListProposals(r.Context(), p, r.URL.Query().Get("jobId"), r.URL.Query().Get("status"), offset, limit)
	})
	route("POST /api/v1/proposals/{id}/approve", func(p auth.Principal, r *http.Request) (any, error) {
		return e.DecideProposal(r.Context(), p, r.PathValue("id"), true)
	})
	route("POST /api/v1/proposals/{id}/reject", func(p auth.Principal, r *http.Request) (any, error) {
		return e.DecideProposal(r.Context(), p, r.PathValue("id"), false)
	})
	route("POST /api/v1/proposals/{id}/apply", func(p auth.Principal, r *http.Request) (any, error) {
		return e.ApplyProposal(r.Context(), p, r.PathValue("id"))
	})
	route("POST /api/v1/jobs/{id}/runs", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.RunRequest
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return s.planning(r, p, input.RequestID, func(ctx context.Context) (any, error) {
			return e.RunJob(ctx, p, r.PathValue("id"), input)
		})
	})
	route("GET /api/v1/runs", func(p auth.Principal, r *http.Request) (any, error) {
		offset, limit := paging(r)
		return e.ListRuns(r.Context(), p, r.URL.Query().Get("jobId"), r.URL.Query().Get("state"), offset, limit)
	})
	route("GET /api/v1/runs/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		offset, limit := paging(r)
		return e.GetRun(r.Context(), p, r.PathValue("id"), offset, limit)
	})
	route("POST /api/v1/runs/{id}/cancel", func(p auth.Principal, r *http.Request) (any, error) {
		return e.CancelRun(r.Context(), p, r.PathValue("id"))
	})
	route("GET /api/v1/inbox", func(p auth.Principal, r *http.Request) (any, error) { return e.Inbox(r.Context(), p) })
	route("POST /api/v1/inbox/mark", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.InboxMarkInput
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return ok{true}, e.MarkInbox(r.Context(), p, input)
	})
	route("POST /api/v1/inbox/clear", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.InboxClearInput
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return ok{true}, e.ClearInbox(r.Context(), p, input)
	})
	route("POST /api/v1/recoveries/{id}/reviewed", func(p auth.Principal, r *http.Request) (any, error) {
		var input struct {
			ExpectedVersion int64 `json:"expectedVersion"`
			ConfirmReviewed bool  `json:"confirmReviewed"`
		}
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.ReviewRecovery(r.Context(), p, r.PathValue("id"), input.ExpectedVersion, input.ConfirmReviewed)
	})
	route("GET /api/v1/accounts", func(p auth.Principal, r *http.Request) (any, error) { return e.Accounts(r.Context(), p) })
	route("PUT /api/v1/accounts/google/config", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.GoogleConfigInput
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.SaveGoogleConfig(r.Context(), p, input)
	})
	// Connect sets a browser correlation cookie; it is never API authentication.
	secured.HandleFunc("POST /api/v1/accounts/google/connect", func(w http.ResponseWriter, r *http.Request) {
		p := r.Context().Value(principalKey{}).(auth.Principal)
		value, err := e.ConnectGoogle(r.Context(), p)
		if err != nil {
			writeError(w, err)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: value.BrowserBinding, Path: callbackPath, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
		writeJSON(w, 200, value)
	})
	route("DELETE /api/v1/accounts/google", func(p auth.Principal, r *http.Request) (any, error) {
		return ok{true}, e.DisconnectGoogle(r.Context(), p)
	})
	route("PUT /api/v1/accounts/onedrive/config", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.GoogleConfigInput
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.SaveOneDriveConfig(r.Context(), p, input)
	})
	secured.HandleFunc("POST /api/v1/accounts/onedrive/connect", func(w http.ResponseWriter, r *http.Request) {
		p := r.Context().Value(principalKey{}).(auth.Principal)
		value, err := e.ConnectOneDrive(r.Context(), p)
		if err != nil {
			writeError(w, err)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: value.BrowserBinding, Path: engine.OneDriveCallback, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 600})
		writeJSON(w, 200, value)
	})
	route("DELETE /api/v1/accounts/onedrive", func(p auth.Principal, r *http.Request) (any, error) {
		return ok{true}, e.DisconnectOneDrive(r.Context(), p)
	})
	route("PUT /api/v1/accounts/servers/{server}", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.ServerLogin
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.SaveServerLogin(r.Context(), p, r.PathValue("server"), input)
	})
	route("DELETE /api/v1/accounts/servers/{server}", func(p auth.Principal, r *http.Request) (any, error) {
		return ok{true}, e.ForgetServerLogin(r.Context(), p, r.PathValue("server"))
	})
	route("GET /api/v1/filters", func(p auth.Principal, r *http.Request) (any, error) { return e.FilterGroups(r.Context(), p) })
	saveFilter := func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.FilterGroupInput
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.SaveFilterGroup(r.Context(), p, r.PathValue("id"), input)
	}
	route("POST /api/v1/filters", saveFilter)
	route("PUT /api/v1/filters/{id}", saveFilter)
	route("DELETE /api/v1/filters/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		return ok{true}, e.DeleteFilterGroup(r.Context(), p, r.PathValue("id"))
	})
	route("GET /api/v1/rules", func(p auth.Principal, r *http.Request) (any, error) { return e.Rules(r.Context(), p) })
	route("GET /api/v1/rules/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		definition, err := e.RuleDefinition(r.Context(), p, r.PathValue("id"))
		return map[string]any{"definition": definition}, err
	})
	route("PUT /api/v1/rules/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		var input struct {
			Definition json.RawMessage `json:"definition"`
		}
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.SaveRule(r.Context(), p, r.PathValue("id"), input.Definition)
	})
	secured.HandleFunc("POST /api/v1/accounts/web/{id}/login", s.webLoginStart)
	route("GET /api/v1/accounts/web/{id}/login/{lease}", func(p auth.Principal, r *http.Request) (any, error) {
		return e.WebLoginStatus(r.Context(), p, r.PathValue("id"), r.PathValue("lease"), false)
	})
	secured.HandleFunc("POST /api/v1/accounts/web/{id}/login/{lease}/complete", s.webLoginComplete)
	secured.HandleFunc("DELETE /api/v1/accounts/web/{id}/login/{lease}", s.webLoginClose)
	route("GET /api/v1/credentials", func(p auth.Principal, r *http.Request) (any, error) { return e.Credentials(r.Context(), p) })
	route("POST /api/v1/credentials", func(p auth.Principal, r *http.Request) (any, error) {
		var input engine.CredentialDraft
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return e.CreateCredential(r.Context(), p, input)
	})
	route("DELETE /api/v1/credentials/{id}", func(p auth.Principal, r *http.Request) (any, error) {
		return ok{true}, e.RevokeCredential(r.Context(), p, r.PathValue("id"))
	})
	route("POST /api/v1/notifications/test", func(p auth.Principal, r *http.Request) (any, error) {
		var input struct{}
		if err := decode(r, &input); err != nil {
			return nil, err
		}
		return ok{true}, e.TestNotification(r.Context(), p)
	})
	secured.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeError(w, store.ErrNotFound) })
	public.Handle("/api/", s.authenticate(secured))
	public.Handle("/mcp", s.authenticate(s.mcpHandler()))
	public.HandleFunc("GET /interactive/{lease}/{tail...}", s.webInteractive)
	public.HandleFunc("/", s.ui)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'self'")
		w.Header().Set("Cache-Control", "no-store")
		defer func() {
			if panicValue := recover(); panicValue != nil {
				slog.Error("request_panic", "route", r.Pattern, "panic_type", fmt.Sprintf("%T", panicValue))
				writeError(w, errors.New("request failed"))
			}
		}()
		public.ServeHTTP(w, r)
	})
}
func unavailable(message string) handler {
	return func(p auth.Principal, r *http.Request) (any, error) {
		if p.Role != "admin" {
			return nil, auth.ErrForbidden
		}
		return nil, &engine.Error{Code: "unavailable", Message: message}
	}
}
func invalid(message string) error { return &engine.Error{Code: "validation", Message: message} }
func decode(r *http.Request, value any) error {
	data, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		return invalid("Requests must be valid JSON of at most 1 MiB.")
	}
	reader := json.NewDecoder(bytes.NewReader(data))
	reader.DisallowUnknownFields()
	if err := reader.Decode(value); err != nil {
		return invalid("Use a valid JSON request with the documented fields.")
	}
	var extra any
	if err := reader.Decode(&extra); err != io.EOF {
		return invalid("Send one JSON object only.")
	}
	return nil
}
func paging(r *http.Request) (int, int) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	return offset, limit
}
func makePage[T any](items []T, offset, limit int) model.Page[T] {
	total := len(items)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return model.Page[T]{Items: items[offset:end], Offset: offset, Limit: limit, Total: total}
}
func (s *Server) endpoint(fn handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := r.Context().Value(principalKey{}).(auth.Principal)
		value, err := fn(p, r)
		if err != nil {
			writeError(w, err, r.Pattern)
			return
		}
		writeJSON(w, 200, value)
	}
}
func (s *Server) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.limited(r.RemoteAddr) {
			rateLimited(w)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			if !s.sameOrigin(r) {
				writeError(w, auth.ErrForbidden)
				return
			}
		}
		p, attempt, err := s.principal(w, r)
		if err != nil {
			if attempt && s.failed(r.RemoteAddr) {
				rateLimited(w)
				return
			}
			writeError(w, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}
// sameOrigin accepts a browser request only from a page served by this same
// address, whichever name or IP the owner used to reach it.
func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	return strings.EqualFold(u.Host, r.Host)
}

// secureRequest reports HTTPS, either directly or at a reverse proxy in front.
func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
func remoteHost(remote string) string {
	if host, _, err := net.SplitHostPort(remote); err == nil {
		return host
	}
	return remote
}
func (s *Server) limited(remote string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.failures[remoteHost(remote)]
	return entry.Count >= 20 && time.Since(entry.Start) < time.Minute
}
func (s *Server) failed(remote string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	now := time.Now()
	for key, value := range s.failures {
		if now.Sub(value.Start) > time.Minute {
			delete(s.failures, key)
		}
	}
	if len(s.failures) > 2048 {
		s.failures = map[string]attempts{}
	}
	entry := s.failures[host]
	if entry.Start.IsZero() || now.Sub(entry.Start) > time.Minute {
		entry = attempts{Start: now}
	}
	entry.Count++
	s.failures[host] = entry
	return entry.Count > 20
}

// oauthCallback finishes a sign-in at Google or Microsoft and returns to Accounts with
// only a fixed word about the outcome.
func (s *Server) oauthCallback(path, account, failure string, complete func(ctx context.Context, state, code, binding string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		failed := func(code string) {
			http.Redirect(w, r, "/accounts?"+failure+"="+code, http.StatusSeeOther)
		}
		if r.URL.Query().Get("error") != "" {
			failed("cancelled")
			return
		}
		cookie, err := r.Cookie(oauthCookie)
		if err != nil {
			failed("browser_mismatch")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: oauthCookie, Path: path, Value: "", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		if err = complete(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("code"), cookie.Value); err != nil {
			code := "failed"
			var service *engine.Error
			if errors.As(err, &service) {
				if service.Code == "needs_login" {
					code = "access_missing"
				}
				if service.Code == "oauth_account_changed" {
					code = "account_changed"
				}
			}
			failed(code)
			return
		}
		http.Redirect(w, r, "/accounts?connected="+account, http.StatusSeeOther)
	}
}
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(principalKey{}).(auth.Principal)
	allowed := false
	for _, scope := range []string{"jobs:read", "runs:read", "proposals:read", "accounts:read"} {
		allowed = allowed || p.HasScope(scope)
	}
	if !allowed {
		writeError(w, auth.ErrForbidden)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, &engine.Error{Code: "unavailable", Message: "This connection does not support event streaming."})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	changes, unsubscribe := s.Engine.Events.Subscribe()
	defer unsubscribe()
	w.WriteHeader(200)
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if _, err := s.Engine.Auth.Revalidate(r.Context(), p); err != nil {
				return
			}
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case change, open := <-changes:
			if !open {
				return
			}
			if !s.Engine.EventVisible(r.Context(), p, change) {
				continue
			}
			data, _ := json.Marshal(change)
			if _, err := fmt.Fprintf(w, "event: changed\ndata: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
func (s *Server) ui(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "HEAD" {
		writeError(w, store.ErrNotFound)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/mcp") {
		writeError(w, store.ErrNotFound)
		return
	}
	if s.UI == nil {
		http.Error(w, "Build the FileBridge UI before starting the engine.", 503)
		return
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	if name == "" {
		name = "index.html"
	}
	if !fs.ValidPath(name) {
		writeError(w, store.ErrNotFound)
		return
	}
	info, err := fs.Stat(s.UI, name)
	if err != nil || info.IsDir() {
		if path.Ext(name) != "" {
			writeError(w, store.ErrNotFound)
			return
		}
		name = "index.html"
	}
	if strings.Contains(name, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	http.ServeFileFS(w, r, s.UI, name)
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}
func writeError(w http.ResponseWriter, err error, route ...string) {
	status, code, message := 500, "internal", "The request could not be completed. Check the engine status and retry."
	var fields map[string]string
	var service *engine.Error
	var provider *drive.Error
	switch {
	case errors.Is(err, auth.ErrUnauthorized):
		status, code, message = 401, "unauthorized", auth.ErrUnauthorized.Error()
	case errors.Is(err, auth.ErrForbidden):
		status, code, message = 403, "forbidden", auth.ErrForbidden.Error()
	case errors.Is(err, store.ErrNotFound):
		status, code, message = 404, "not_found", "The requested item was not found."
	case errors.Is(err, store.ErrConflict):
		status, code, message = 409, "revision_conflict", store.ErrConflict.Error()
	case errors.Is(err, context.DeadlineExceeded):
		status, code, message = 504, "unavailable", "The request timed out. Retry with the same request ID."
	case errors.As(err, &service):
		code, message, fields = service.Code, service.Message, service.Fields
		status = statusFor(code)
	case errors.As(err, &provider):
		code, message = provider.Code, provider.Message
		status = statusFor(code)
	}
	value := struct {
		Error struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Fields  map[string]string `json:"fields,omitempty"`
		} `json:"error"`
	}{}
	value.Error.Code = code
	value.Error.Message = message
	value.Error.Fields = fields
	if status >= 500 && len(route) > 0 {
		slog.Error("request_failed", "route", route[0], "status", status, "code", code, "error_type", fmt.Sprintf("%T", err))
	}
	writeJSON(w, status, value)
}
func statusFor(code string) int {
	switch code {
	case "validation":
		return 400
	case "forbidden":
		return 403
	case "not_found":
		return 404
	case "revision_conflict", "stale_proposal", "needs_login", "cancelled":
		return 409
	case "unavailable":
		return 503
	default:
		return 500
	}
}
