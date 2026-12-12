package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHealthUsesOnlyLoopbackWithoutDeploymentSettingsProxyOrAuthority(t *testing.T) {
	for _, name := range []string{"FILEBRIDGE_DATA_DIR", "FILEBRIDGE_KEY_FILE", "FILEBRIDGE_ADMIN_TOKEN_FILE", "FILEBRIDGE_LISTEN", "FILEBRIDGE_PUBLIC_URL", "FILEBRIDGE_WEB_MAX_FILE_BYTES", "FILEBRIDGE_ROOTS_JSON", "HTTP_PROXY", "HTTPS_PROXY"} {
		t.Setenv(name, "invalid-unused-setting")
	}
	t.Setenv("NO_PROXY", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.Host)
		if r.Method != "GET" || r.URL.Path != "/api/v1/health" || host != "127.0.0.1" || r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected health request: %s %s %s", r.Method, r.Host, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","version":"fixture"}`))
	}))
	defer server.Close()
	if err := run(context.Background(), []string{"health", "--listen", strings.TrimPrefix(server.URL, "http://")}); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"localhost:17331", "0.0.0.0:17331", "192.0.2.1:17331", "[::]:17331", "127.0.0.1:0", "127.0.0.1:65536", "http://127.0.0.1:17331", "127.0.0.1:17331/extra"} {
		if err := checkHealth(context.Background(), []string{"--listen", address}); err == nil {
			t.Fatalf("unsafe health target accepted: %s", address)
		}
	}
}

func TestHealthRefusesRedirectMalformedOversizedAndFailedResponses(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirected.Add(1) }))
	defer target.Close()
	for _, value := range []struct {
		name, body string
		status     int
	}{
		{"failed", `{"status":"ok","version":"fixture"}`, 503},
		{"redirect", "", 302},
		{"missing version", `{"status":"ok"}`, 200},
		{"bad state", `{"status":"failed","version":"fixture"}`, 200},
		{"extra field", `{"status":"ok","version":"fixture","extra":true}`, 200},
		{"extra object", `{"status":"ok","version":"fixture"}{}`, 200},
		{"oversized", strings.Repeat(" ", 1025), 200},
	} {
		t.Run(value.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", target.URL)
				w.WriteHeader(value.status)
				w.Write([]byte(value.body))
			}))
			defer server.Close()
			if err := checkHealth(context.Background(), []string{"--listen", strings.TrimPrefix(server.URL, "http://")}); err == nil {
				t.Fatal("unhealthy response accepted")
			}
		})
	}
	if redirected.Load() != 0 {
		t.Fatal("health check followed a redirect")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := checkHealth(ctx, []string{"--listen", strings.TrimPrefix(server.URL, "http://")}); err == nil {
		t.Fatal("cancelled health check succeeded")
	}
}
