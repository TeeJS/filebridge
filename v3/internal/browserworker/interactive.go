package browserworker

import (
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"path"
	"strings"
)

// ProxyInteractive serves only a previously authorized session's static viewer
// and WebSocket. The engine must authorize its short-lived cookie and deadline
// before calling this method. No incoming identity or cookie reaches the worker.
func (c *Client) ProxyInteractive(w http.ResponseWriter, r *http.Request, id, suffix string) {
	valid := sessionIDPattern.MatchString(id) && r.Method == http.MethodGet && !strings.ContainsAny(suffix, "\\\x00")
	for _, part := range strings.Split(suffix, "/") {
		if part == ".." || part == "." {
			valid = false
		}
	}
	if suffix != "" && suffix != "index.html" && suffix != "viewer.js" && suffix != "websockify" && !strings.HasPrefix(suffix, "novnc/") {
		valid = false
	}
	if !valid {
		http.Error(w, "This sign-in resource is not available.", http.StatusNotFound)
		return
	}
	target, _ := url.Parse(c.base)
	backendPath := "/v1/interactive/" + id + "/" + suffix
	if path.Clean(backendPath) != "/v1/interactive/"+id && !strings.HasPrefix(path.Clean(backendPath), "/v1/interactive/"+id+"/") {
		http.Error(w, "This sign-in resource is not available.", http.StatusNotFound)
		return
	}
	proxy := &httputil.ReverseProxy{
		Transport: c.interactive,
		ErrorLog:  log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out.URL.Path, p.Out.URL.RawPath, p.Out.URL.RawQuery = backendPath, "", ""
			p.Out.Host = target.Host
			header := http.Header{}
			for _, name := range []string{"Accept", "Accept-Encoding", "If-None-Match", "If-Modified-Since", "Cache-Control", "Connection", "Upgrade", "Sec-WebSocket-Key", "Sec-WebSocket-Version", "Sec-WebSocket-Protocol", "Sec-WebSocket-Extensions"} {
				for _, value := range p.Out.Header.Values(name) {
					header.Add(name, value)
				}
			}
			header.Set("Authorization", "Bearer "+c.token)
			header.Set("Origin", c.base)
			p.Out.Header = header
		},
		ModifyResponse: func(response *http.Response) error {
			if response.StatusCode >= 300 && response.StatusCode < 400 {
				return errors.New("unexpected sign-in redirect")
			}
			for name := range response.Header {
				if strings.EqualFold(name, "Set-Cookie") || strings.HasPrefix(strings.ToLower(name), "access-control-") || strings.EqualFold(name, "Content-Security-Policy") {
					response.Header.Del(name)
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "The private sign-in window is unavailable. Return to Accounts and start again.", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}
