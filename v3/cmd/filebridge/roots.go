package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/TeeJS/filebridge/v3/internal/engine"
	"github.com/TeeJS/filebridge/v3/internal/secrets"
	"github.com/TeeJS/filebridge/v3/internal/store"
)

func enrollDestination(ctx context.Context, value options, replaceMissing bool) error {
	if value.confirmRoot == "" {
		return errors.New("offline enrollment requires --confirm-root ID; check the intended mount first")
	}
	info, err := os.Lstat(filepath.Join(value.data, "state.db"))
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("destination enrollment requires an existing initialized 3.0 database")
	}
	key, err := secrets.Read(value.key, 32)
	if err != nil || len(key) != 32 {
		return errors.New("the existing 32-byte state key could not be loaded")
	}
	defer func() {
		for i := range key {
			key[i] = 0
		}
	}()
	tokenBytes, err := secrets.Read(value.admin, 1024)
	if err != nil {
		return errors.New("the existing management token file could not be loaded")
	}
	defer func() {
		for i := range tokenBytes {
			tokenBytes[i] = 0
		}
	}()
	token := strings.TrimSpace(string(tokenBytes))
	roots, err := configuredRoots(value.roots, value.rootsJSON)
	if err != nil {
		return err
	}
	secretFiles := []string{value.key, value.admin}
	if value.workerToken != "" {
		absolute, err := filepath.Abs(value.workerToken)
		if err != nil {
			return err
		}
		secretFiles = append(secretFiles, absolute)
	}
	spool := ""
	if value.workerSpool != "" {
		spool, err = filepath.Abs(value.workerSpool)
		if err != nil {
			return err
		}
	}
	state, err := store.OpenExisting(ctx, value.data, key)
	if err != nil {
		return fmt.Errorf("offline enrollment requires the exclusive state lock; stop the engine first: %w", err)
	}
	defer state.Close()
	e, err := engine.New(ctx, state, engine.Options{ManagementToken: token, DataDirectory: value.data, TimeZone: value.zone, PublicURL: value.public, Roots: roots, SecretFiles: secretFiles, WorkerSpool: spool, WebMaxFileBytes: value.webMaxFileBytes})
	if err != nil {
		return err
	}
	defer e.Close()
	owner, err := e.Auth.Authenticate(ctx, "Bearer "+token)
	if err != nil {
		return err
	}
	result, err := e.EnrollRoot(ctx, owner, value.confirmRoot, value.confirmRoot, replaceMissing)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "Verified destination %s at %q (generation %d).\n", result.ID, result.Path, result.Generation)
	if result.DirectoryFlushLimited {
		fmt.Fprintln(os.Stdout, "Directory flush is unsupported; marker persistence across power loss is limited.")
	}
	if replaceMissing {
		fmt.Fprintln(os.Stdout, "Existing web seen history was kept. Review it before using a replacement destination.")
	}
	return nil
}
