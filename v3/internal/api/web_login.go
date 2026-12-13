package api

import (
	"net/http"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/engine"
)

const webLeaseCookie = "fb3_web_login"

func webCookiePath(id string) string { return "/interactive/" + id + "/" }
func (s *Server) clearWebCookie(w http.ResponseWriter, r *http.Request, id string) {
	http.SetCookie(w, &http.Cookie{Name: webLeaseCookie, Value: "", Path: webCookiePath(id), HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteStrictMode, MaxAge: -1})
}
func (s *Server) webLoginStart(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(principalKey{}).(auth.Principal)
	value, err := s.Engine.StartWebLogin(r.Context(), p, r.PathValue("id"))
	if err != nil {
		writeError(w, err, r.Pattern)
		return
	}
	maxAge := int(time.Until(value.ExpiresAt).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(w, &http.Cookie{Name: webLeaseCookie, Value: value.Cookie, Path: webCookiePath(value.ID), HttpOnly: true, Secure: secureRequest(r), SameSite: http.SameSiteStrictMode, MaxAge: maxAge, Expires: value.ExpiresAt})
	writeJSON(w, 200, value)
}
func (s *Server) webLoginComplete(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(principalKey{}).(auth.Principal)
	value, err := s.Engine.WebLoginStatus(r.Context(), p, r.PathValue("id"), r.PathValue("lease"), true)
	if err != nil {
		writeError(w, err, r.Pattern)
		return
	}
	if value.State != "waiting" {
		s.clearWebCookie(w, r, r.PathValue("lease"))
	}
	writeJSON(w, 200, value)
}
func (s *Server) webLoginClose(w http.ResponseWriter, r *http.Request) {
	p := r.Context().Value(principalKey{}).(auth.Principal)
	if err := s.Engine.CloseWebLogin(r.Context(), p, r.PathValue("id"), r.PathValue("lease")); err != nil {
		writeError(w, err, r.Pattern)
		return
	}
	s.clearWebCookie(w, r, r.PathValue("lease"))
	writeJSON(w, 200, ok{true})
}
func (s *Server) webInteractive(w http.ResponseWriter, r *http.Request) {
	if !s.sameOrigin(r) {
		writeError(w, auth.ErrForbidden)
		return
	}
	cookie, err := r.Cookie(webLeaseCookie)
	if err != nil {
		writeError(w, &engine.Error{Code: "forbidden", Message: "Open this private sign-in link in the browser that started it, or start again from Accounts."})
		return
	}
	access, err := s.Engine.AuthorizeWebView(r.Context(), r.PathValue("lease"), cookie.Value)
	if err != nil {
		writeError(w, err)
		return
	}
	defer access.Close()
	access.Worker.ProxyInteractive(w, r.WithContext(access.Context), access.SessionID, r.PathValue("tail"))
}
