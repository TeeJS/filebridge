package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/engine"
)

const sessionCookie = "fb3_session"

type loginInput struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func setSession(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	cookie := &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteStrictMode, MaxAge: -1}
	if token != "" {
		cookie.Expires, cookie.MaxAge = expires, int(time.Until(expires).Seconds())
	}
	http.SetCookie(w, cookie)
}

// principal identifies the caller: a bearer token when one is sent, otherwise the
// owner's sign-in cookie. attempt is false when nobody tried a secret, so that opening
// the page with an old cookie never counts as a failed sign-in.
func (s *Server) principal(w http.ResponseWriter, r *http.Request) (p auth.Principal, attempt bool, err error) {
	header := r.Header.Get("Authorization")
	if header != "" {
		if len(header) > 1024 {
			return p, true, auth.ErrUnauthorized
		}
		p, err = s.Engine.Auth.Authenticate(r.Context(), header)
		return p, true, err
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil || cookie.Value == "" || len(cookie.Value) > 200 {
		return p, false, auth.ErrUnauthorized
	}
	// A browser adds the cookie by itself, so a change must also prove that it comes
	// from this site's own page. Browsers always send Origin with these.
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") == "" {
		return p, false, auth.ErrForbidden
	}
	p, renewed, err := s.Engine.Auth.Session(r.Context(), cookie.Value)
	if err == nil && !renewed.IsZero() {
		setSession(w, r, cookie.Value, renewed)
	}
	return p, false, err
}

func rateLimited(w http.ResponseWriter) {
	writeJSON(w, 429, map[string]any{"error": map[string]string{"code": "rate_limited", "message": "Too many invalid sign-ins. Wait one minute before retrying."}})
}

// loginState tells the sign-in page which form to show. It is public.
func (s *Server) loginState(w http.ResponseWriter, r *http.Request) {
	configured, err := s.Engine.Auth.LoginConfigured(r.Context())
	if err != nil {
		writeError(w, err, r.Pattern)
		return
	}
	signedIn := false
	if cookie, err := r.Cookie(sessionCookie); err == nil && cookie.Value != "" {
		_, renewed, err := s.Engine.Auth.Session(r.Context(), cookie.Value)
		signedIn = err == nil
		if signedIn && !renewed.IsZero() {
			setSession(w, r, cookie.Value, renewed)
		}
	}
	state := map[string]any{"configured": configured, "signedIn": signedIn}
	if signedIn {
		// Only for the owner's own browser, to fill in the form that changes it.
		if state["username"], err = s.Engine.Auth.Username(r.Context()); err != nil {
			writeError(w, err, r.Pattern)
			return
		}
	}
	writeJSON(w, 200, state)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	if s.limited(r.RemoteAddr) {
		rateLimited(w)
		return
	}
	if !s.sameOrigin(r) {
		writeError(w, auth.ErrForbidden)
		return
	}
	var input loginInput
	if err := decode(r, &input); err != nil {
		writeError(w, err)
		return
	}
	token, expires, err := s.Engine.Auth.Login(r.Context(), input.Username, input.Password)
	if errors.Is(err, auth.ErrLogin) {
		if s.failed(r.RemoteAddr) {
			rateLimited(w)
			return
		}
		writeJSON(w, 401, map[string]any{"error": map[string]string{"code": "wrong_login", "message": "The username or password is not right."}})
		return
	}
	if err != nil {
		writeError(w, err, r.Pattern)
		return
	}
	setSession(w, r, token, expires)
	writeJSON(w, 200, ok{true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") == "" || !s.sameOrigin(r) {
		writeError(w, auth.ErrForbidden)
		return
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil && cookie.Value != "" {
		if err = s.Engine.Auth.Logout(r.Context(), cookie.Value); err != nil {
			writeError(w, err, r.Pattern)
			return
		}
	}
	setSession(w, r, "", time.Time{})
	writeJSON(w, 200, ok{true})
}

// setLogin saves a username and password and signs this browser in with them.
func (s *Server) setLogin(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(principalKey{}).(auth.Principal)
	if p.Role != "admin" {
		writeError(w, auth.ErrForbidden)
		return
	}
	var input loginInput
	if err := decode(r, &input); err != nil {
		writeError(w, err)
		return
	}
	token, expires, err := s.Engine.Auth.SetLogin(r.Context(), input.Username, input.Password)
	var problem *auth.LoginProblem
	if errors.As(err, &problem) {
		err = &engine.Error{Code: "validation", Message: problem.Message, Fields: map[string]string{problem.Field: problem.Message}}
	}
	if err != nil {
		writeError(w, err, r.Pattern)
		return
	}
	setSession(w, r, token, expires)
	writeJSON(w, 200, ok{true})
}

// logoutEverywhere ends every sign-in, this browser's included.
func (s *Server) logoutEverywhere(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(principalKey{}).(auth.Principal)
	if p.Role != "admin" {
		writeError(w, auth.ErrForbidden)
		return
	}
	if err := s.Engine.Auth.Logout(r.Context(), ""); err != nil {
		writeError(w, err, r.Pattern)
		return
	}
	setSession(w, r, "", time.Time{})
	writeJSON(w, 200, ok{true})
}
