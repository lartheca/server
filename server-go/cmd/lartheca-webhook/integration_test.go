//go:build unix

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/httpapi"
	"github.com/lartheca/server/server-go/internal/store"
)

func TestWebhookScansRealOperatorLibrary(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, store.Options{Dialect: store.SQLite, DSN: filepath.Join(root, "test.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Migrate(ctx, filepath.Join("..", "..", "..", "migrations")); err != nil {
		t.Fatal(err)
	}
	hash, err := auth.HashSecret("example-password")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = db.CreateAccount(ctx, "owner@example.test", "Owner", hash, "Main", hash, true); err != nil {
		t.Fatal(err)
	}
	movies := filepath.Join(root, "Movies")
	if err = os.MkdirAll(movies, 0755); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(movies, "The Matrix (1999).mkv"), make([]byte, 10), 0644); err != nil {
		t.Fatal(err)
	}
	lib, err := db.OperatorCreateLibrary(ctx, "owner@example.test", "Movies", "movies", movies, true)
	if err != nil {
		t.Fatal(err)
	}
	api := httpapi.New(nil, slog.New(slog.DiscardHandler))
	if err = api.EnableAccess(db); err != nil {
		t.Fatal(err)
	}
	api.EnableMediaRoot(root)
	sockDir, err := os.MkdirTemp("/tmp", "lw-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	socket := filepath.Join(sockDir, "op.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: api.OperatorHandler()}
	go server.Serve(listener)
	defer server.Close()
	token := "01234567890123456789012345678901"
	var scanErr error
	called := false
	h := receiver{secret: sha256.Sum256([]byte(token)), routes: map[string]string{"/radarr": lib.ID}, enqueue: func(id string) { called = true; scanErr = scanLibrary(socket, id) }}
	req := httptest.NewRequest(http.MethodPost, "/radarr", strings.NewReader(`{"eventType":"Download"}`))
	req.Header.Set("X-Lartheca-Webhook-Token", token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted || !called || scanErr != nil {
		t.Fatalf("webhook status=%d called=%v scan=%v", rec.Code, called, scanErr)
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr}
	resp, err := client.Post("http://operator/libraries/"+lib.ID+"/scan", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var report struct {
		Added     int `json:"added"`
		Unchanged int `json:"unchanged"`
		Errors    int `json:"errors"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&report); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || report.Added != 0 || report.Unchanged != 1 || report.Errors != 0 {
		t.Fatalf("second scan status=%d report=%+v", resp.StatusCode, report)
	}
}
