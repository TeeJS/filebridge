package engine

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/url"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

// webLoginLife is how long a site sign-in window stays open. The worker has the same limit.
const webLoginLife = 30 * time.Minute

type webLogin struct {
	ID, RuleID, RuleHash, WorkerID, CookieHash string
	Principal                                  auth.Principal
	ExpiresAt                                  time.Time
}
type WebLoginResult struct {
	ID        string    `json:"id"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expiresAt"`
	Cookie    string    `json:"-"`
}
type WebViewAccess struct {
	Worker    *browserworker.Client `json:"-"`
	SessionID string                `json:"-"`
	Context   context.Context       `json:"-"`
	Close     func()                `json:"-"`
}

func (e *Engine) StartWebLogin(ctx context.Context, p auth.Principal, ruleID string) (WebLoginResult, error) {
	if err := e.admin(ctx, p); err != nil {
		return WebLoginResult{}, err
	}
	e.webLoginMu.Lock()
	defer e.webLoginMu.Unlock()
	health, err := e.workerHealth(ctx)
	if err != nil {
		return WebLoginResult{}, workerFailure(err)
	}
	if !health.BrowserAvailable || !health.InteractiveAvailable {
		return WebLoginResult{}, fail("unavailable", "Interactive sign-in is unavailable on this worker. Start its Linux display service and retry.")
	}
	rule, err := e.webRule(ctx, ruleID)
	if err != nil {
		return WebLoginResult{}, err
	}
	prior, err := e.State.Scan(ctx, store.Query{Kind: "web_login", JobID: ruleID, State: "active", Limit: 100})
	if err != nil {
		return WebLoginResult{}, err
	}
	for _, row := range prior.Items {
		old, err := store.Decode[webLogin](row)
		if err != nil {
			return WebLoginResult{}, err
		}
		if err = e.finishWebLogin(ctx, old, "failed"); err != nil {
			return WebLoginResult{}, err
		}
		e.abandonWorkerLogin(old.WorkerID)
	}
	startURL, err := e.webLoginStart(ctx, rule)
	if err != nil {
		return WebLoginResult{}, err
	}
	worker, err := e.Options.Worker.StartLogin(ctx, browserworker.LoginRequest{Profile: "p-" + model.RequestKey(e.InstanceID, ruleID)[:32], StartURL: startURL, Rule: rule.Definition})
	if err != nil {
		return WebLoginResult{}, workerFailure(err)
	}
	keep := false
	defer func() {
		if !keep {
			e.abandonWorkerLogin(worker.ID)
		}
	}()
	secret, err := auth.GenerateToken()
	if err != nil {
		return WebLoginResult{}, err
	}
	expires := time.Now().Add(webLoginLife).UTC()
	if worker.ExpiresAt.Before(expires) {
		expires = worker.ExpiresAt
	}
	if !expires.After(time.Now().Add(time.Second)) {
		return WebLoginResult{}, fail("unavailable", "The worker returned an expired sign-in session; start again.")
	}
	lease := webLogin{ID: model.ID(), RuleID: ruleID, RuleHash: rule.Hash, WorkerID: worker.ID, CookieHash: auth.Hash(secret), Principal: p, ExpiresAt: expires}
	err = e.State.Update(ctx, func(tx *store.Tx) error {
		current, err := e.Auth.RevalidateTx(ctx, tx, p)
		if err != nil {
			return err
		}
		if current.Role != "admin" {
			return auth.ErrForbidden
		}
		if err = ruleCurrent(ctx, tx, ruleID, rule.Hash); err != nil {
			return err
		}
		rows, err := tx.Scan(ctx, store.Query{Kind: "web_login", Limit: 10000})
		if err != nil {
			return err
		}
		active := 0
		for _, row := range rows.Items {
			old, err := store.Decode[webLogin](row)
			if err != nil {
				return err
			}
			if !time.Now().Before(old.ExpiresAt) || row.State != "active" {
				if err = tx.Delete(ctx, "web_login", row.ID, row.Version); err != nil {
					return err
				}
			} else {
				active++
			}
		}
		if active >= 8 {
			return fail("unavailable", "Too many sign-in sessions are open; close an existing session first.")
		}
		record, err := store.Encode("web_login", lease.ID, lease)
		if err != nil {
			return err
		}
		record.JobID, record.State = ruleID, "active"
		if _, err = tx.Put(ctx, record, 0); err != nil {
			return err
		}
		return saveWebAccountTx(ctx, tx, ruleID, rule.View.Name, "checking")
	})
	if err != nil {
		return WebLoginResult{}, err
	}
	keep = true
	e.Events.Publish(events.Change{Kind: "account", ID: ruleID})
	return WebLoginResult{ID: lease.ID, URL: "/interactive/" + lease.ID + "/", ExpiresAt: expires, Cookie: secret}, nil
}

func (e *Engine) webLoginStart(ctx context.Context, rule ruleRecord) (string, error) {
	jobs, err := e.State.Scan(ctx, store.Query{Kind: "job", ExcludeStates: []string{"deleted"}, Limit: 100000})
	if err != nil {
		return "", err
	}
	for _, row := range jobs.Items {
		job, err := store.Decode[jobRecord](row)
		if err != nil {
			return "", err
		}
		if job.View.Provider != "web" || job.View.Web == nil || job.View.Web.RuleID != rule.View.ID {
			continue
		}
		u, err := url.Parse(job.View.SourceURL)
		if err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && model.HostAllowed(u.Hostname(), rule.Definition.Hosts) {
			return job.View.SourceURL, nil
		}
	}
	if len(rule.Definition.Hosts) == 0 {
		return "", fail("unavailable", "The site rule has no source hostname.")
	}
	return "https://" + rule.Definition.Hosts[0] + "/", nil
}

func (e *Engine) readWebLogin(ctx context.Context, p auth.Principal, ruleID, id string) (store.Record, webLogin, error) {
	if err := e.admin(ctx, p); err != nil {
		return store.Record{}, webLogin{}, err
	}
	if !opaqueID.MatchString(id) {
		return store.Record{}, webLogin{}, store.ErrNotFound
	}
	row, err := e.State.Get(ctx, "web_login", id)
	if err != nil {
		return row, webLogin{}, err
	}
	lease, err := store.Decode[webLogin](row)
	if err != nil {
		return row, lease, err
	}
	if lease.RuleID != ruleID {
		return row, lease, store.ErrNotFound
	}
	return row, lease, nil
}
func (e *Engine) WebLoginStatus(ctx context.Context, p auth.Principal, ruleID, id string, complete bool) (browserworker.LoginStatus, error) {
	e.webLoginMu.Lock()
	defer e.webLoginMu.Unlock()
	row, lease, err := e.readWebLogin(ctx, p, ruleID, id)
	if err != nil {
		return browserworker.LoginStatus{}, err
	}
	if row.State == "connected" {
		return loginStatus("connected"), nil
	}
	if row.State != "active" || !time.Now().Before(lease.ExpiresAt) {
		if row.State == "active" {
			if err = e.finishWebLogin(ctx, lease, "expired"); err != nil {
				return browserworker.LoginStatus{}, err
			}
			e.abandonWorkerLogin(lease.WorkerID)
		}
		return loginStatus("expired"), nil
	}
	if _, err = e.Auth.Revalidate(ctx, lease.Principal); err != nil {
		if closeErr := e.finishWebLogin(ctx, lease, "failed"); closeErr != nil {
			return browserworker.LoginStatus{}, closeErr
		}
		e.abandonWorkerLogin(lease.WorkerID)
		return loginStatus("failed"), nil
	}
	if e.Options.Worker == nil {
		return browserworker.LoginStatus{}, fail("unavailable", "The browser worker is not configured.")
	}
	var status browserworker.LoginStatus
	if complete {
		status, err = e.Options.Worker.CompleteLogin(ctx, lease.WorkerID)
	} else {
		status, err = e.Options.Worker.LoginStatus(ctx, lease.WorkerID)
	}
	if browserworker.KindOf(err) == browserworker.KindNotFound {
		status, err = loginStatus("expired"), nil
	}
	if err != nil {
		return browserworker.LoginStatus{}, workerFailure(err)
	}
	if status.State == "connected" && !complete {
		return loginStatus("waiting"), nil
	} // a fresh start-page probe is still required
	if status.State != "waiting" {
		if err = e.finishWebLogin(ctx, lease, status.State); err != nil {
			return browserworker.LoginStatus{}, err
		}
		if status.State != "connected" {
			e.abandonWorkerLogin(lease.WorkerID)
		}
	}
	return loginStatus(status.State), nil
}
func loginStatus(state string) browserworker.LoginStatus {
	message := "Finish signing in in the new window, then choose Finish sign-in again."
	switch state {
	case "connected":
		message = "The site sign-in was verified."
	case "expired":
		message = "This sign-in session expired. Start again from Accounts."
	case "failed":
		message = "This sign-in session is no longer authorized. Start again from Accounts."
	}
	return browserworker.LoginStatus{State: state, Message: message}
}
func (e *Engine) CloseWebLogin(ctx context.Context, p auth.Principal, ruleID, id string) error {
	e.webLoginMu.Lock()
	defer e.webLoginMu.Unlock()
	_, lease, err := e.readWebLogin(ctx, p, ruleID, id)
	if err != nil {
		return err
	}
	if err = e.finishWebLogin(ctx, lease, "failed"); err != nil {
		return err
	}
	e.abandonWorkerLogin(lease.WorkerID)
	return nil
}
func (e *Engine) abandonWorkerLogin(id string) {
	if e.Options.Worker == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = e.Options.Worker.AbandonLogin(ctx, id)
}
func saveWebAccountTx(ctx context.Context, tx *store.Tx, id, name, state string) error {
	row, err := tx.Get(ctx, "account", id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	now := time.Now().UTC()
	view := model.Account{ID: id, Provider: "web", Label: name, State: state, LastCheckedAt: &now}
	if state == "needs_login" {
		view.Message = "Sign in again from Accounts."
	}
	next, err := store.Encode("account", id, struct{ View model.Account }{view})
	if err != nil {
		return err
	}
	next.State = state
	_, err = tx.Put(ctx, next, row.Version)
	return err
}
func (e *Engine) finishWebLogin(ctx context.Context, lease webLogin, state string) error {
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "web_login", lease.ID)
		if err != nil {
			return err
		}
		if row.State != "active" {
			return nil
		}
		if state == "connected" {
			if !time.Now().Before(lease.ExpiresAt) {
				return fail("unavailable", "The sign-in session expired before confirmation. Start again.")
			}
			if err = ruleCurrent(ctx, tx, lease.RuleID, lease.RuleHash); err != nil {
				return err
			}
			if _, err = e.Auth.RevalidateTx(ctx, tx, lease.Principal); err != nil {
				return err
			}
		}
		next, err := store.Encode("web_login", lease.ID, lease)
		if err != nil {
			return err
		}
		next.JobID, next.State = lease.RuleID, state
		if _, err = tx.Put(ctx, next, row.Version); err != nil {
			return err
		}
		rule, err := tx.Get(ctx, "rule", lease.RuleID)
		if err != nil {
			return err
		}
		value, err := store.Decode[ruleRecord](rule)
		if err != nil {
			return err
		}
		accountState := "needs_login"
		if state == "connected" {
			accountState = "connected"
		}
		return saveWebAccountTx(ctx, tx, lease.RuleID, value.View.Name, accountState)
	})
	if err == nil {
		e.closeWebViews(lease.ID)
		e.Events.Publish(events.Change{Kind: "account", ID: lease.RuleID})
	}
	return err
}

func (e *Engine) AuthorizeWebView(ctx context.Context, id, cookie string) (WebViewAccess, error) {
	denied := func() (WebViewAccess, error) {
		return WebViewAccess{}, fail("forbidden", "This private sign-in link is expired or unavailable. Start again from Accounts.")
	}
	if !opaqueID.MatchString(id) || len(cookie) < 32 || len(cookie) > 120 || e.Options.Worker == nil {
		return denied()
	}
	check := func() (webLogin, error) {
		row, err := e.State.Get(ctx, "web_login", id)
		if err != nil {
			return webLogin{}, err
		}
		lease, err := store.Decode[webLogin](row)
		if err != nil {
			return lease, err
		}
		if row.State != "active" || !time.Now().Before(lease.ExpiresAt) || subtle.ConstantTimeCompare([]byte(lease.CookieHash), []byte(auth.Hash(cookie))) != 1 {
			return lease, auth.ErrForbidden
		}
		current, err := e.Auth.Revalidate(ctx, lease.Principal)
		if err != nil || current.Role != "admin" {
			return lease, auth.ErrForbidden
		}
		return lease, e.State.Update(ctx, func(tx *store.Tx) error { return ruleCurrent(ctx, tx, lease.RuleID, lease.RuleHash) })
	}
	lease, err := check()
	if err != nil {
		return denied()
	}
	viewCtx, cancel := context.WithDeadline(ctx, lease.ExpiresAt)
	requestID := model.ID()
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		cancel()
		return denied()
	}
	if e.loginCancels[id] == nil {
		e.loginCancels[id] = map[string]context.CancelFunc{}
	}
	e.loginCancels[id][requestID] = cancel
	e.mu.Unlock()
	close := func() {
		cancel()
		e.mu.Lock()
		delete(e.loginCancels[id], requestID)
		if len(e.loginCancels[id]) == 0 {
			delete(e.loginCancels, id)
		}
		e.mu.Unlock()
	}
	// Register before the second read so close/complete cannot race a newly
	// authorized WebSocket into surviving the lease's revocation.
	if _, err = check(); err != nil {
		close()
		return denied()
	}
	return WebViewAccess{Worker: e.Options.Worker, SessionID: lease.WorkerID, Context: viewCtx, Close: close}, nil
}
func (e *Engine) closeWebViews(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, cancel := range e.loginCancels[id] {
		cancel()
	}
	delete(e.loginCancels, id)
}
