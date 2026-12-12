package browserworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// Bounds for the short calls. A task stream has no overall limit; it is bounded by
// the caller's context and by StreamIdle.
const (
	healthTimeout   = 10 * time.Second
	validateTimeout = 15 * time.Second
	// Starting a sign-in launches a headed browser.
	loginStartTimeout = 60 * time.Second
	loginCheckTimeout = 45 * time.Second
	deleteTimeout     = 30 * time.Second
	// The worker clears abandoned spools before it opens the stream.
	streamOpenTimeout = 2 * time.Minute
	// The worker sends a blank line every 15 seconds while a task runs.
	defaultStreamIdle = 90 * time.Second

	maxResponseBytes = 1 << 20
	maxRequestBytes  = 1 << 20
	maxEventBytes    = 1 << 20
)

var (
	taskIDPattern    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	profilePattern   = regexp.MustCompile(`^[a-z0-9-]{2,40}$`)
	sessionIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Options configure one worker. BaseURL and Token come from operator configuration
// only; nothing in a job, rule or request may supply them.
type Options struct {
	// BaseURL is the worker origin, for example http://worker:17332. No path, query,
	// fragment or credentials.
	BaseURL string
	// Token is the worker bearer. It is sent to BaseURL only and never logged.
	Token string
	// SpoolDir is the engine's read-only view of the worker spool. Leave empty when
	// only health, rule and sign-in calls are needed; artifact calls then fail.
	SpoolDir string
	// StreamIdle is how long a task stream may stay silent. Zero means 90 seconds.
	StreamIdle time.Duration
	// Transport replaces the default transport. It is for tests.
	Transport http.RoundTripper
}

// Client talks to one browser worker. It is safe for concurrent use.
type Client struct {
	base        string
	token       string
	http        *http.Client
	interactive http.RoundTripper
	spool       *os.Root
	streamIdle  time.Duration
}

// New validates the configuration and opens the spool root. It makes no request.
func New(options Options) (*Client, error) {
	u, err := url.Parse(options.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		(u.Path != "" && u.Path != "/") {
		return nil, configError("The browser worker address must be an http or https origin with no path, query or credentials.")
	}
	token := options.Token
	if len(token) < 32 || len(token) > 512 || strings.TrimSpace(token) != token || strings.ContainsFunc(token, func(r rune) bool { return r < 0x21 || r > 0x7e }) {
		return nil, configError("The browser worker token must be 32 to 512 printable characters with no spaces.")
	}
	idle := options.StreamIdle
	if idle == 0 {
		idle = defaultStreamIdle
	}
	if idle < 0 {
		return nil, configError("The browser worker stream idle limit must be positive.")
	}
	transport := options.Transport
	if transport == nil {
		transport = &http.Transport{
			// The token must reach the worker directly, never an environment proxy.
			Proxy:                  nil,
			DialContext:            (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout:    10 * time.Second,
			ResponseHeaderTimeout:  streamOpenTimeout,
			MaxResponseHeaderBytes: 32 << 10,
			MaxIdleConns:           4,
			IdleConnTimeout:        60 * time.Second,
			// Streams must arrive as sent.
			DisableCompression: true,
		}
	}
	interactive := transport
	if base, ok := transport.(*http.Transport); ok {
		copy := base.Clone()
		copy.ResponseHeaderTimeout = 10 * time.Second
		interactive = copy
	}
	client := &Client{
		base:        u.Scheme + "://" + u.Host,
		token:       token,
		streamIdle:  idle,
		interactive: interactive,
		http: &http.Client{
			Transport: transport,
			// A redirect would carry the bearer somewhere else. The worker never redirects API calls.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	if options.SpoolDir != "" {
		root, err := os.OpenRoot(options.SpoolDir)
		if err != nil {
			return nil, configError("The browser worker spool directory could not be opened.")
		}
		client.spool = root
	}
	return client, nil
}

// Close releases the spool root and idle connections.
func (c *Client) Close() error {
	c.http.CloseIdleConnections()
	if closer, ok := c.interactive.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
	if c.spool == nil {
		return nil
	}
	return c.spool.Close()
}

// Health reports what the worker can do right now. A worker speaking another
// protocol version is an error.
func (c *Client) Health(ctx context.Context) (Health, error) {
	var out Health
	if err := c.call(ctx, healthTimeout, http.MethodGet, "/v1/health", nil, &out); err != nil {
		return Health{}, err
	}
	if out.Status != "ok" || out.Protocol != Protocol || out.SpoolMaxBytes < 0 {
		return Health{}, protocolError("The browser worker reported an unsupported protocol version.")
	}
	return out, nil
}

// ValidateRule asks the worker to check a rule definition. No browser runs.
func (c *Client) ValidateRule(ctx context.Context, definition any) (RuleValidation, error) {
	var out RuleValidation
	body := struct {
		Definition any `json:"definition"`
	}{definition}
	if err := c.call(ctx, validateTimeout, http.MethodPost, "/v1/rules/validate", body, &out); err != nil {
		return RuleValidation{}, err
	}
	if out.Valid != (len(out.Issues) == 0) {
		return RuleValidation{}, protocolError("The browser worker returned an inconsistent rule check.")
	}
	out.Issues = cleanIssues(out.Issues)
	return out, nil
}

// StartLogin opens an interactive sign-in for a profile. The returned Path is the
// worker-relative viewer address; the engine proxies it and never hands it out raw.
func (c *Client) StartLogin(ctx context.Context, request LoginRequest) (LoginSession, error) {
	if !profilePattern.MatchString(request.Profile) {
		return LoginSession{}, requestError("The browser profile name is not valid.")
	}
	var out LoginSession
	if err := c.call(ctx, loginStartTimeout, http.MethodPost, "/v1/login-sessions", request, &out); err != nil {
		return LoginSession{}, err
	}
	if !sessionIDPattern.MatchString(out.ID) || out.Path != "/v1/interactive/"+out.ID+"/" || out.ExpiresAt.IsZero() {
		return LoginSession{}, protocolError("The browser worker returned an invalid sign-in session.")
	}
	return out, nil
}

// LoginStatus reports whether the sign-in has reached the site's signed-in state.
func (c *Client) LoginStatus(ctx context.Context, id string) (LoginStatus, error) {
	return c.loginCheck(ctx, http.MethodGet, id, "/status")
}

// CompleteLogin probes the sign-in and closes the browser if it is confirmed.
func (c *Client) CompleteLogin(ctx context.Context, id string) (LoginStatus, error) {
	return c.loginCheck(ctx, http.MethodPost, id, "/complete")
}

func (c *Client) loginCheck(ctx context.Context, method, id, suffix string) (LoginStatus, error) {
	if !sessionIDPattern.MatchString(id) {
		return LoginStatus{}, requestError("The sign-in session id is not valid.")
	}
	var out LoginStatus
	if err := c.call(ctx, loginCheckTimeout, method, "/v1/login-sessions/"+id+suffix, nil, &out); err != nil {
		return LoginStatus{}, err
	}
	switch out.State {
	case LoginWaiting, LoginConnected, LoginExpired, LoginFailed:
	default:
		return LoginStatus{}, protocolError("The browser worker returned an unknown sign-in state.")
	}
	out.Message = cleanText(out.Message, maxMessageRunes)
	return out, nil
}

// AbandonLogin closes a sign-in and releases its profile. It is safe to repeat.
func (c *Client) AbandonLogin(ctx context.Context, id string) error {
	if !sessionIDPattern.MatchString(id) {
		return requestError("The sign-in session id is not valid.")
	}
	return c.expectOK(ctx, "/v1/login-sessions/"+id)
}

// DeleteTask cancels a running task, or removes a finished task's spool. It is safe
// to repeat. Call it once every staged file of the task is committed or abandoned;
// a failure means the spool may remain until the worker's own retention removes it.
func (c *Client) DeleteTask(ctx context.Context, taskID string) error {
	if !taskIDPattern.MatchString(taskID) {
		return requestError("The task id is not valid.")
	}
	return c.expectOK(ctx, "/v1/tasks/"+taskID)
}

func (c *Client) expectOK(ctx context.Context, path string) error {
	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.call(ctx, deleteTimeout, http.MethodDelete, path, nil, &out); err != nil {
		return err
	}
	if !out.OK {
		return protocolError("The browser worker did not confirm the request.")
	}
	return nil
}

// call performs one bounded JSON request.
func (c *Client) call(ctx context.Context, limit time.Duration, method, path string, input, output any) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	response, err := c.send(ctx, method, path, input)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return responseError(ctx, response)
	}
	data, err := readLimited(response.Body, maxResponseBytes)
	if err != nil {
		return transportError(ctx, err)
	}
	if !isJSON(response.Header.Get("Content-Type")) || json.Unmarshal(data, output) != nil {
		return protocolError("The browser worker returned a response that could not be read.")
	}
	return nil
}

func (c *Client) send(ctx context.Context, method, path string, input any) (*http.Response, error) {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, requestError("The request could not be encoded.")
		}
		if len(data) > maxRequestBytes {
			return nil, requestError("The request is larger than the worker accepts (1 MiB).")
		}
		body = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, requestError("The request could not be built.")
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", "application/json, application/x-ndjson")
	if input != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	return response, nil
}

func readLimited(reader io.Reader, limit int) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errTooLarge
	}
	return data, nil
}

var errTooLarge = errors.New("response too large")

func isJSON(contentType string) bool {
	return mediaType(contentType) == "application/json"
}

func mediaType(contentType string) string {
	value, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(value))
}
