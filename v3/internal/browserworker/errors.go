package browserworker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Error kinds. Kind is the stable field for callers; Message is safe to show.
const (
	// KindConfig: the operator configuration is not usable. Nothing was sent.
	KindConfig = "config"
	// KindRequest: the caller's input is not acceptable. Nothing was sent.
	KindRequest = "request"
	// KindUnreachable: no usable connection to the worker.
	KindUnreachable = "unreachable"
	// KindTimeout: the worker did not answer within the call's bound.
	KindTimeout = "timeout"
	// KindCancelled: the caller's context ended.
	KindCancelled = "cancelled"
	// KindStalled: a task stream went silent, heartbeats included.
	KindStalled = "stalled"
	// KindUnauthorized: the worker refused the engine's token.
	KindUnauthorized = "unauthorized"
	// KindValidation: the worker rejected the task, rule or sign-in request. See Issues.
	KindValidation = "validation"
	// KindBusy: the task is already running, or the profile or sign-in display is in use.
	KindBusy = "busy"
	// KindSpoolFull: the worker's download spool is over its limit (HTTP 507).
	KindSpoolFull = "spool_full"
	// KindUnavailable: the worker cannot do this here, such as interactive sign-in.
	KindUnavailable = "unavailable"
	// KindNotFound: the task or sign-in session does not exist on the worker.
	KindNotFound = "not_found"
	// KindProtocol: the worker sent something outside the contract. Treat its output as untrusted.
	KindProtocol = "protocol"
	// KindWorker: the worker reported an internal failure.
	KindWorker = "worker"
	// KindArtifact: a staged file is missing, is not a regular file, or does not match its size or hash.
	KindArtifact = "artifact"
)

const (
	maxMessageRunes = 300
	maxNameRunes    = 300
	maxIssues       = 50
)

// Error is the only error type this package returns, apart from a Handler's own
// error. It never contains the worker token or address.
type Error struct {
	Kind string
	// Status is the worker's HTTP status, or 0 when no response was read.
	Status int
	// Code is the worker's own error code when it sent a well-formed one.
	Code string
	// Message is written by this package and is safe to show to a person.
	Message string
	// Detail is the worker's message with control characters removed, for logs.
	Detail string
	Issues []Issue
	cause  error
}

func (e *Error) Error() string { return e.Message }

// Unwrap exposes only context errors, so errors.Is(err, context.Canceled) works
// without carrying transport text that could name the worker address.
func (e *Error) Unwrap() error { return e.cause }

// KindOf returns the Kind of a browserworker error, or "" for any other error.
func KindOf(err error) string {
	var target *Error
	if errors.As(err, &target) {
		return target.Kind
	}
	return ""
}

func configError(message string) error   { return &Error{Kind: KindConfig, Message: message} }
func requestError(message string) error  { return &Error{Kind: KindRequest, Message: message} }
func protocolError(message string) error { return &Error{Kind: KindProtocol, Message: message} }
func artifactError(message string) error { return &Error{Kind: KindArtifact, Message: message} }

var (
	errStalled     = errors.New("task stream stalled")
	errOpenTimeout = errors.New("task stream did not open")
)

// transportError turns a failed request or read into a safe error. The underlying
// text is dropped: it can contain the worker address.
func transportError(ctx context.Context, err error) error {
	cause := context.Cause(ctx)
	var timeout net.Error
	switch {
	case errors.Is(cause, errStalled):
		return &Error{Kind: KindStalled, Message: "The browser worker stopped sending progress, so the task was abandoned."}
	case errors.Is(cause, errOpenTimeout), errors.Is(cause, context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return &Error{Kind: KindTimeout, Message: "The browser worker did not answer in time.", cause: context.DeadlineExceeded}
	case errors.Is(cause, context.Canceled), errors.Is(err, context.Canceled):
		return &Error{Kind: KindCancelled, Message: "The request to the browser worker was cancelled.", cause: context.Canceled}
	case errors.Is(err, errTooLarge):
		return protocolError("The browser worker sent a response larger than the contract allows.")
	case errors.As(err, &timeout) && timeout.Timeout():
		return &Error{Kind: KindTimeout, Message: "The browser worker did not answer in time.", cause: context.DeadlineExceeded}
	default:
		return &Error{Kind: KindUnreachable, Message: "The browser worker could not be reached. Check that it is running and that its address is correct."}
	}
}

var codePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)

// responseError maps a non-200 answer. The worker's own text is kept only in Detail.
func responseError(ctx context.Context, response *http.Response) error {
	out := &Error{Status: response.StatusCode}
	if data, err := readLimited(response.Body, 64<<10); err == nil && isJSON(response.Header.Get("Content-Type")) {
		var body struct {
			Error struct {
				Code    string          `json:"code"`
				Message string          `json:"message"`
				Issues  json.RawMessage `json:"issues"`
			} `json:"error"`
		}
		if json.Unmarshal(data, &body) == nil {
			if codePattern.MatchString(body.Error.Code) {
				out.Code = body.Error.Code
			}
			out.Detail = cleanText(body.Error.Message, maxMessageRunes)
			var issues []Issue
			if len(body.Error.Issues) > 0 && json.Unmarshal(body.Error.Issues, &issues) == nil {
				out.Issues = cleanIssues(issues)
			}
		}
	} else if err != nil && context.Cause(ctx) != nil {
		return transportError(ctx, err)
	}
	switch {
	case response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden:
		out.Kind, out.Message = KindUnauthorized, "The browser worker refused the engine's token. Check that both use the same worker token file."
	case response.StatusCode == http.StatusBadRequest:
		out.Kind, out.Message = KindValidation, "The browser worker rejected the request as not valid."
	case response.StatusCode == http.StatusNotFound:
		out.Kind, out.Message = KindNotFound, "The browser worker does not have that task or sign-in session."
	case response.StatusCode == http.StatusConflict:
		out.Kind = KindBusy
		switch out.Code {
		case "task_running":
			out.Message = "This task is already running on the browser worker."
		case "profile-busy":
			out.Message = "This browser profile is in use by another task or sign-in."
		case "display-busy":
			out.Message = "Another sign-in window is already open. Finish or close it first."
		default:
			out.Message = "The browser worker is busy with a conflicting request."
		}
	case response.StatusCode == http.StatusRequestEntityTooLarge:
		out.Kind, out.Message = KindRequest, "The request is larger than the worker accepts (1 MiB)."
	case response.StatusCode == http.StatusInsufficientStorage:
		out.Kind, out.Message = KindSpoolFull, "The browser worker's download spool is full. Finish or delete earlier tasks, then retry."
	case response.StatusCode == http.StatusServiceUnavailable:
		out.Kind = KindUnavailable
		if out.Code == "interactive-unavailable" {
			out.Message = "Interactive sign-in is not available on this browser worker."
		} else {
			out.Message = "The browser worker is not available right now."
		}
	case response.StatusCode >= 300 && response.StatusCode < 400:
		out.Kind, out.Message = KindProtocol, "The browser worker address answered with a redirect, which is refused."
	case response.StatusCode >= 500:
		out.Kind, out.Message = KindWorker, "The browser worker hit an unexpected error."
	default:
		out.Kind, out.Message = KindProtocol, "The browser worker answered with an unexpected status."
	}
	return out
}

// cleanText makes provider- or worker-supplied display text safe to store and show:
// valid UTF-8, no control or invisible formatting characters, bounded length.
func cleanText(value string, maxRunes int) string {
	if value == "" {
		return ""
	}
	var out strings.Builder
	count := 0
	for _, r := range strings.ToValidUTF8(value, "") {
		if count >= maxRunes {
			break
		}
		if r == '\t' || r == '\n' || r == '\r' || r == ' ' || r == ' ' {
			r = ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			continue
		}
		out.WriteRune(r)
		count++
	}
	return strings.TrimSpace(out.String())
}

// isCleanText reports whether cleanText would leave the value unchanged apart from
// length. Identity and path fields must already be clean; they are never rewritten.
func isCleanText(value string) bool {
	if !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == ' ' || r == ' ' {
			return false
		}
	}
	return true
}

func cleanIssues(issues []Issue) []Issue {
	if len(issues) > maxIssues {
		issues = issues[:maxIssues]
	}
	out := make([]Issue, 0, len(issues))
	for _, issue := range issues {
		out = append(out, Issue{Path: cleanText(issue.Path, 200), Message: cleanText(issue.Message, maxMessageRunes)})
	}
	return out
}
