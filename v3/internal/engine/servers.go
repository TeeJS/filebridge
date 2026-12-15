package engine

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/drive"
	"github.com/TeeJS/filebridge/v3/internal/events"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/smbsource"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/uncpath"
)

// File servers have one saved sign-in each. The colon keeps their account IDs apart from
// those of site rules.
const serverPrefix = "unc:"

func serverAccountID(server string) string { return serverPrefix + strings.ToLower(server) }

type serverAccount struct {
	View  model.Account
	Login smbsource.Login
}

type ServerLogin struct {
	User     string `json:"user"`
	Password string `json:"password"`
	Guest    bool   `json:"guest"`
}

func serverView(server, state string) model.Account {
	return model.Account{ID: serverAccountID(server), Provider: "unc", Label: server, State: state}
}

// SaveServerLogin signs in to a server and keeps the login only if that worked.
func (e *Engine) SaveServerLogin(ctx context.Context, p auth.Principal, server string, input ServerLogin) (model.Account, error) {
	if err := e.admin(ctx, p); err != nil {
		return model.Account{}, err
	}
	server = strings.ToLower(strings.TrimSpace(server))
	if !uncpath.ValidServer(server) {
		return model.Account{}, validation(map[string]string{"server": "Enter the server's name or IP address, without slashes."})
	}
	input.User = strings.TrimSpace(input.User)
	login := smbsource.Login{Guest: input.Guest}
	if !input.Guest {
		login.User, login.Password = input.User, input.Password
		if login.User == "" || len(login.User) > 300 {
			return model.Account{}, validation(map[string]string{"user": "Enter the user name for this server."})
		}
		if len(login.Password) > 1000 {
			return model.Account{}, validation(map[string]string{"password": "The password is too long."})
		}
		if login.Password == "" {
			saved, err := e.serverAccount(ctx, server)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return model.Account{}, err
			}
			if saved.Login.User != login.User || saved.Login.Password == "" {
				return model.Account{}, validation(map[string]string{"password": "Enter the password."})
			}
			login.Password = saved.Login.Password
		}
	}
	check := smbsource.Check
	if e.Options.CheckServer != nil {
		check = e.Options.CheckServer
	}
	if err := check(ctx, server, login); err != nil {
		var known *drive.Error
		if errors.As(err, &known) {
			if known.Code == "needs_login" {
				return model.Account{}, validation(map[string]string{"password": known.Message})
			}
			return model.Account{}, fail(known.Code, known.Message)
		}
		return model.Account{}, err
	}
	now := time.Now().UTC()
	account := serverAccount{View: serverView(server, "connected"), Login: login}
	account.View.LastCheckedAt = &now
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		if _, err := e.Auth.RevalidateTx(ctx, tx, p); err != nil {
			return err
		}
		return putServerAccount(ctx, tx, account)
	})
	if err != nil {
		return model.Account{}, err
	}
	e.Events.Publish(events.Change{Kind: "account", ID: account.View.ID})
	return account.View, nil
}

func putServerAccount(ctx context.Context, tx *store.Tx, account serverAccount) error {
	old, err := tx.Get(ctx, "account", account.View.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	next, err := store.Encode("account", account.View.ID, account)
	if err != nil {
		return err
	}
	next.State = account.View.State
	_, err = tx.Put(ctx, next, old.Version)
	return err
}

// ForgetServerLogin deletes a saved login.
func (e *Engine) ForgetServerLogin(ctx context.Context, p auth.Principal, server string) error {
	if err := e.admin(ctx, p); err != nil {
		return err
	}
	id := serverAccountID(server)
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		old, err := tx.Get(ctx, "account", id)
		if err != nil {
			return err
		}
		return tx.Delete(ctx, "account", id, old.Version)
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "account", ID: id})
	}
	return err
}

func (e *Engine) serverAccount(ctx context.Context, server string) (serverAccount, error) {
	row, err := e.State.Get(ctx, "account", serverAccountID(server))
	if err != nil {
		return serverAccount{}, err
	}
	return store.Decode[serverAccount](row)
}

// serverLogin is what previews and runs sign in with. After a refusal it stays unused
// until the owner enters it again, so that repeated tries cannot lock the user out.
func (e *Engine) serverLogin(ctx context.Context, server string) (smbsource.Login, error) {
	account, err := e.serverAccount(ctx, server)
	if errors.Is(err, store.ErrNotFound) || (err == nil && account.View.State != "connected") {
		return smbsource.Login{}, fail("needs_login", "Enter the sign-in for "+server+" in Accounts.")
	}
	return account.Login, err
}

func (e *Engine) serverRefused(ctx context.Context, server string) {
	err := e.State.Update(ctx, func(tx *store.Tx) error {
		row, err := tx.Get(ctx, "account", serverAccountID(server))
		if err != nil {
			return err
		}
		account, err := store.Decode[serverAccount](row)
		if err != nil || account.View.State != "connected" {
			return err
		}
		now := time.Now().UTC()
		account.View.State, account.View.Message, account.View.LastCheckedAt = "needs_login", "The server no longer accepts this sign-in. Enter it again.", &now
		if err = putServerAccount(ctx, tx, account); err != nil {
			return err
		}
		return e.enqueueNotification(ctx, tx, notificationEvent{ID: model.ID(), Kind: "sign_in_required", AccountID: account.View.ID, Message: "A file server needs a new sign-in. Check Accounts."})
	})
	if err == nil {
		e.Events.Publish(events.Change{Kind: "account", ID: serverAccountID(server)})
	}
}

// missingServers lists the servers that jobs read from and that have no saved login yet.
func (e *Engine) missingServers(ctx context.Context, known []model.Account, include func(id string) bool) ([]model.Account, error) {
	seen := map[string]bool{}
	for _, account := range known {
		seen[account.ID] = true
	}
	rows, err := e.State.Scan(ctx, store.Query{Kind: "job", ExcludeStates: []string{"deleted"}, Limit: 100000})
	if err != nil {
		return nil, err
	}
	out := []model.Account{}
	for _, row := range rows.Items {
		job, err := store.Decode[jobRecord](row)
		if err != nil {
			return nil, err
		}
		if job.View.Provider != "unc" {
			continue
		}
		source, err := uncpath.Parse(job.View.SourceURL)
		if err != nil {
			continue
		}
		id := serverAccountID(source.Server)
		if !seen[id] && include(id) {
			seen[id] = true
			out = append(out, serverView(strings.ToLower(source.Server), "disconnected"))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}
