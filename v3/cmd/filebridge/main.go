package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/api"
	"github.com/TeeJS/filebridge/v3/internal/auth"
	"github.com/TeeJS/filebridge/v3/internal/browserworker"
	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/model"
	"github.com/TeeJS/filebridge/v3/internal/secrets"
	"github.com/TeeJS/filebridge/v3/internal/store"
	"github.com/TeeJS/filebridge/v3/internal/webui"
)

type rootFlags []string

func (r *rootFlags) String() string         { return strings.Join(*r, ",") }
func (r *rootFlags) Set(value string) error { *r = append(*r, value); return nil }
func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

type options struct {
	data, key, admin, listen, public, zone string
	rootsJSON                              string
	confirmRoot                            string
	backupOut, backupFrom                  string
	confirmRestore                         string
	workerURL, workerToken, workerSpool    string
	webMaxFileBytes                        int64
	roots                                  rootFlags
}

func parse(command string, args []string) (options, error) {
	if command == "state-verify" {
		return parseBackupVerification(args)
	}
	var value options
	var webLimit string
	flags := flag.NewFlagSet(command, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	flags.StringVar(&value.data, "data-dir", env("FILEBRIDGE_DATA_DIR", ""), "Separate local 3.0 state directory (required)")
	flags.StringVar(&value.key, "key-file", env("FILEBRIDGE_KEY_FILE", ""), "32-byte state key file outside the state directory (required)")
	flags.StringVar(&value.admin, "admin-token-file", env("FILEBRIDGE_ADMIN_TOKEN_FILE", ""), "Management bearer file (defaults to DATA/admin.token)")
	flags.StringVar(&value.listen, "listen", env("FILEBRIDGE_LISTEN", "127.0.0.1:17331"), "HTTP bind address")
	flags.StringVar(&value.public, "public-url", env("FILEBRIDGE_PUBLIC_URL", ""), "Address people use to reach FileBridge, e.g. https://filebridge.example.com (optional)")
	flags.StringVar(&value.zone, "time-zone", env("FILEBRIDGE_TIME_ZONE", "America/Denver"), "IANA time zone")
	flags.Var(&value.roots, "root", "Configured existing destination: id=absolute-path (repeatable)")
	flags.StringVar(&value.rootsJSON, "roots-json", env("FILEBRIDGE_ROOTS_JSON", ""), "Deployment roots as a JSON array of id/label/path objects")
	flags.StringVar(&value.confirmRoot, "confirm-root", "", "Root ID deliberately selected for offline enrollment")
	if command == "state-backup" {
		flags.StringVar(&value.backupOut, "out", "", "New directory for an offline encrypted-state backup")
	}
	if command == "state-restore" {
		flags.StringVar(&value.backupFrom, "from", "", "Verified backup directory")
		flags.StringVar(&value.confirmRestore, "confirm-restore", "", "Installation ID whose original engine is stopped")
	}
	flags.StringVar(&value.workerURL, "worker-url", env("FILEBRIDGE_WORKER_URL", ""), "Private browser worker origin")
	flags.StringVar(&value.workerToken, "worker-token-file", env("FILEBRIDGE_WORKER_TOKEN_FILE", ""), "Private worker bearer file")
	flags.StringVar(&value.workerSpool, "worker-spool", env("FILEBRIDGE_WORKER_SPOOL", ""), "Existing read-only worker spool mount")
	flags.StringVar(&webLimit, "web-max-file-bytes", env("FILEBRIDGE_WEB_MAX_FILE_BYTES", "34359738368"), "Per-file browser download limit (default32GiB; also capped by worker quota)")
	if err := flags.Parse(args); err != nil {
		return value, err
	}
	if flags.NArg() != 0 {
		return value, errors.New("unexpected positional arguments")
	}
	limit, limitErr := strconv.ParseInt(webLimit, 10, 64)
	if limitErr != nil || limit < 1 || limit > 1<<40 {
		return value, errors.New("web file limit must be between one byte and one TiB")
	}
	value.webMaxFileBytes = limit
	if value.data == "" || value.key == "" {
		return value, errors.New("--data-dir and --key-file are required; use a separate 3.0 state directory")
	}
	var err error
	value.data, err = filepath.Abs(value.data)
	if err != nil {
		return value, err
	}
	value.key, err = filepath.Abs(value.key)
	if err != nil {
		return value, err
	}
	if value.admin == "" {
		value.admin = filepath.Join(value.data, "admin.token")
	}
	value.admin, err = filepath.Abs(value.admin)
	if err != nil {
		return value, err
	}
	if inside(value.data, value.key) || value.key == value.admin {
		return value, errors.New("the encryption key must be separate from the state directory and management token")
	}
	base := strings.ToLower(filepath.Base(value.data))
	if base == "filebridge" || base == "filebridge-dev" || base == "file-bridge" {
		return value, errors.New("choose a new 3.0 directory, not a legacy FileBridge data directory")
	}
	for _, name := range []string{"jobs.json", "oauth.json"} {
		if _, err := os.Lstat(filepath.Join(value.data, name)); err == nil {
			return value, errors.New("legacy installation data found; initialization and serve are refused")
		}
	}
	if _, err := model.LoadTimeZone(value.zone); err != nil {
		return value, errors.New("invalid IANA time zone")
	}
	if value.public != "" {
		u, err := url.Parse(value.public)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return value, errors.New("--public-url must be an http(s) address without a path, credentials or query")
		}
		value.public = strings.TrimRight(value.public, "/")
	}
	return value, nil
}
func inside(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && (relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))))
}
func configuredRoots(values rootFlags, rawJSON string) ([]model.Root, error) {
	out := []model.Root{}
	if rawJSON != "" {
		if len(rawJSON) > 64<<10 {
			return nil, errors.New("roots JSON exceeds 64 KiB")
		}
		var configured []struct {
			ID    string `json:"id"`
			Label string `json:"label"`
			Path  string `json:"path"`
		}
		decoder := json.NewDecoder(strings.NewReader(rawJSON))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&configured); err != nil {
			return nil, errors.New("roots JSON must contain id/label/path objects")
		}
		var extra any
		if err := decoder.Decode(&extra); err != io.EOF {
			return nil, errors.New("send one roots JSON array")
		}
		for _, root := range configured {
			out = append(out, model.Root{ID: root.ID, Label: root.Label, Path: root.Path})
		}
	}
	for _, value := range values {
		parts := strings.SplitN(value, "=", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" || !filepath.IsAbs(parts[1]) {
			return nil, errors.New("use --root id=absolute-path for each existing destination")
		}
		out = append(out, model.Root{ID: parts[0], Label: parts[0], Path: parts[1]})
	}
	if len(out) > 128 {
		return nil, errors.New("configure at most 128 destination roots")
	}
	for _, root := range out {
		if !model.ValidRootID(root.ID) || !filepath.IsAbs(root.Path) {
			return nil, errors.New("each root needs a valid lower-case ID and an absolute path")
		}
	}
	return out, nil
}
func initialize(ctx context.Context, value options) error {
	if err := store.CheckRestoreInterlock(value.data); err != nil {
		return err
	}
	for _, file := range []string{filepath.Join(value.data, "state.db"), value.key, value.admin} {
		if _, err := os.Lstat(file); err == nil {
			return errors.New("initialization refuses existing state or secrets; use serve with the existing paths")
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	token, err := auth.GenerateToken()
	if err != nil {
		return err
	}
	// A setup that fails part-way takes back the files it just wrote, so the next
	// start is a clean first start again instead of a half-made installation.
	if err = secrets.Create(value.key, key); err != nil {
		return fmt.Errorf("create encryption key: %w", err)
	}
	if err = secrets.Create(value.admin, []byte(token+"\n")); err != nil {
		os.Remove(value.key)
		return fmt.Errorf("create admin token file: %w", err)
	}
	state, err := store.Open(ctx, value.data, key)
	if err != nil {
		os.Remove(value.key)
		os.Remove(value.admin)
		return fmt.Errorf("create the database: %w", err)
	}
	defer state.Close()
	fmt.Fprintln(os.Stdout, "Initialized FileBridge 3.0 state.")
	return nil
}

// firstStart sets up a brand-new installation: the state key, the admin token and
// the database. It only acts when none of them exist; with some present and some
// missing nothing is created and serve reports what could not be loaded.
func firstStart(ctx context.Context, value options) (bool, error) {
	for _, file := range []string{filepath.Join(value.data, "state.db"), value.key, value.admin} {
		if _, err := os.Lstat(file); err == nil {
			return false, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	if err := os.MkdirAll(value.data, 0700); err != nil {
		return false, err
	}
	return true, initialize(ctx, value)
}

// workerToken creates the shared worker token when it does not exist yet. The
// worker waits for this file, so the engine is the only one that writes it.
func workerToken(filename string) error {
	if _, err := os.Lstat(filename); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	token, err := auth.GenerateToken()
	if err != nil {
		return err
	}
	return secrets.Create(filename, []byte(token+"\n"))
}
func serve(ctx context.Context, value options) error {
	first, err := firstStart(ctx, value)
	if err != nil {
		return err
	}
	key, err := secrets.Read(value.key, 32)
	if err != nil || len(key) != 32 {
		return errors.New("the existing 32-byte encryption key could not be loaded; no key is generated during serve")
	}
	tokenBytes, err := secrets.Read(value.admin, 1024)
	if err != nil {
		return errors.New("the management token file could not be loaded")
	}
	token := strings.TrimSpace(string(tokenBytes))
	if len(token) < 32 {
		return errors.New("management token must contain at least 32 characters")
	}
	roots, err := configuredRoots(value.roots, value.rootsJSON)
	if err != nil {
		return err
	}
	if _, _, err = net.SplitHostPort(value.listen); err != nil {
		return errors.New("--listen must use host:port")
	}
	state, err := store.OpenExisting(ctx, value.data, key)
	if err != nil {
		return err
	}
	defer state.Close()
	for i := range key {
		key[i] = 0
	}
	var worker *browserworker.Client
	if value.workerURL != "" || value.workerToken != "" || value.workerSpool != "" {
		if value.workerURL == "" || value.workerToken == "" || value.workerSpool == "" {
			return errors.New("worker URL, token file and spool must be configured together")
		}
		value.workerToken, err = filepath.Abs(value.workerToken)
		if err != nil {
			return err
		}
		value.workerSpool, err = filepath.Abs(value.workerSpool)
		if err != nil {
			return err
		}
		if err = workerToken(value.workerToken); err != nil {
			return errors.New("the private worker token file could not be created")
		}
		if err = os.MkdirAll(value.workerSpool, 0700); err != nil {
			return errors.New("the worker spool folder could not be created")
		}
		sharedToken, err := secrets.Read(value.workerToken, 512)
		if err != nil {
			return errors.New("the private worker token file could not be read")
		}
		worker, err = browserworker.New(browserworker.Options{BaseURL: value.workerURL, Token: strings.TrimSpace(string(sharedToken)), SpoolDir: value.workerSpool})
		for i := range sharedToken {
			sharedToken[i] = 0
		}
		if err != nil {
			return errors.New("the private worker origin/token/spool configuration is invalid")
		}
		defer worker.Close()
	}
	secretFiles := []string{value.key, value.admin}
	if value.workerToken != "" {
		secretFiles = append(secretFiles, value.workerToken)
	}
	e, err := engine.New(ctx, state, engine.Options{ManagementToken: token, DataDirectory: value.data, TimeZone: value.zone, PublicURL: value.public, Roots: roots, SecretFiles: secretFiles, Worker: worker, WorkerSpool: value.workerSpool, WebMaxFileBytes: value.webMaxFileBytes})
	for i := range tokenBytes {
		tokenBytes[i] = 0
	}
	if err != nil {
		return err
	}
	defer e.Close()
	// A destination folder that has never been used is set up here, so a new
	// install needs no separate command. Anything unusual is left to the owner.
	if owner, err := e.Auth.Authenticate(ctx, "Bearer "+token); err == nil {
		enrolled, failed := e.EnrollNewRoots(ctx, owner)
		for _, root := range enrolled {
			fmt.Fprintf(os.Stdout, "Destination %s is ready at %s.\n", root.ID, root.Path)
		}
		for id, err := range failed {
			fmt.Fprintf(os.Stdout, "Destination %s could not be set up: %v\n", id, err)
		}
	}
	listener, err := net.Listen("tcp", value.listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	if err = e.Start(ctx); err != nil {
		return err
	}
	server := &http.Server{Handler: api.New(e, webui.Files()), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			e.StopPreviews()
			server.Shutdown(shutdown)
		case <-stopped:
		}
	}()
	defer close(stopped)
	fmt.Fprintf(os.Stdout, "FileBridge %s listening at %s; schedules and runs belong to this engine process.\n", model.Version, listener.Addr().String())
	if first {
		fmt.Fprintf(os.Stdout, "First start. Sign in to the web page with this admin token (printed this once; kept in %s):\n%s\n", value.admin, token)
	}
	err = server.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: filebridge init|serve|root-enroll|root-reenroll|state-backup|state-verify|state-restore --key-file PATH [--data-dir PATH]")
	}
	if args[0] == "version" {
		fmt.Fprintln(os.Stdout, model.Version)
		return nil
	}
	if args[0] == "health" {
		return checkHealth(ctx, args[1:])
	}
	if args[0] != "init" && args[0] != "serve" && args[0] != "root-enroll" && args[0] != "root-reenroll" && args[0] != "state-backup" && args[0] != "state-verify" && args[0] != "state-restore" {
		return errors.New("choose init, serve, root-enroll, root-reenroll, state-backup, state-verify, state-restore, health or version")
	}
	value, err := parse(args[0], args[1:])
	if err != nil {
		return err
	}
	if args[0] == "init" {
		return initialize(ctx, value)
	}
	if args[0] == "root-enroll" || args[0] == "root-reenroll" {
		return enrollDestination(ctx, value, args[0] == "root-reenroll")
	}
	if args[0] == "state-backup" {
		return backupState(ctx, value)
	}
	if args[0] == "state-verify" {
		return verifyStateBackup(ctx, value)
	}
	if args[0] == "state-restore" {
		return restoreState(ctx, value)
	}
	return serve(ctx, value)
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "FileBridge:", err)
		os.Exit(1)
	}
}
