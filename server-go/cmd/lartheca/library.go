package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/lartheca/server/server-go/internal/config"
	"github.com/lartheca/server/server-go/internal/store"
)

func libraryCommand(log *slog.Logger, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: lartheca library create|list|info|scan|enable|disable")
	}
	cfg, err := config.FromEnv()
	if err != nil {
		return err
	}
	timeout := 30 * time.Second
	if args[0] == "scan" {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	switch args[0] {
	case "create":
		flags := flag.NewFlagSet("library create", flag.ContinueOnError)
		name := flags.String("name", "", "library name")
		kind := flags.String("type", "", "media type")
		path := flags.String("path", "", "absolute container storage path")
		owner := flags.String("owner", "", "existing administrator email")
		enabled := flags.Bool("enabled", false, "enable library")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || strings.TrimSpace(*name) == "" || len([]rune(*name)) > 64 || strings.IndexFunc(*name, unicode.IsControl) >= 0 || *owner == "" || store.LibraryUniverse(*kind) == "" {
			return errors.New("invalid library options; name, type, path and owner are required")
		}
		base, err := filepath.EvalSymlinks(cfg.MediaDir)
		if err != nil {
			return errors.New("media root unavailable")
		}
		target, err := filepath.EvalSymlinks(*path)
		if err != nil || !filepath.IsAbs(*path) || target != *path || filepath.Clean(*path) != *path {
			return errors.New("path must be an existing canonical directory")
		}
		rel, err := filepath.Rel(base, target)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			return errors.New("path must be below the configured media root")
		}
		info, err := os.Stat(target)
		if err != nil || !info.IsDir() {
			return errors.New("library directory unavailable")
		}
		db, err := openDatabase(ctx, cfg, log)
		if err != nil {
			return err
		}
		defer db.Close()
		item, err := db.OperatorCreateLibrary(ctx, *owner, strings.TrimSpace(*name), *kind, target, *enabled)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(item)
	case "list":
		if len(args) != 1 {
			return errors.New("usage: lartheca library list")
		}
		db, err := openDatabase(ctx, cfg, log)
		if err != nil {
			return err
		}
		defer db.Close()
		items, err := db.OperatorLibraries(ctx)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(items)
	case "scan", "enable", "disable":
		if len(args) != 2 {
			return errors.New("usage: lartheca library scan|enable|disable ID")
		}
		return operatorLibraryRequest(ctx, cfg, args[0], args[1])
	case "info":
		if len(args) != 2 {
			return errors.New("usage: lartheca library info ID")
		}
		db, err := openDatabase(ctx, cfg, log)
		if err != nil {
			return err
		}
		defer db.Close()
		items, err := db.OperatorLibraries(ctx)
		if err != nil {
			return err
		}
		for _, item := range items {
			if item.ID == args[1] {
				return json.NewEncoder(os.Stdout).Encode(item)
			}
		}
		return store.ErrLibraryNotFound
	default:
		return errors.New("usage: lartheca library create|list|info|scan|enable|disable")
	}
}

func operatorLibraryRequest(ctx context.Context, cfg config.Config, command, id string) error {
	if id == "" || strings.ContainsAny(id, "/\\") {
		return errors.New("invalid library ID")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", cfg.APISocket+".operator")
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	method, path, body := http.MethodPost, "/libraries/"+url.PathEscape(id)+"/scan", []byte(nil)
	if command != "scan" {
		method, path = http.MethodPut, "/libraries/"+url.PathEscape(id)+"/enabled"
		body, _ = json.Marshal(map[string]bool{"enabled": command == "enable"})
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://operator"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("local operator service unavailable; rebuild and start the server")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("operator request failed (%d): %s", resp.StatusCode, data)
	}
	if len(data) > 0 {
		_, err = os.Stdout.Write(data)
	}
	return err
}
