package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/engine"
	"github.com/lartheca/server/server-go/internal/store"
)

func TestDeviceLoginHTTP(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{Dialect: store.SQLite, DSN: filepath.Join(t.TempDir(), "test.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Migrate(ctx, filepath.Join("..", "..", "..", "migrations")); err != nil {
		t.Fatal(err)
	}
	password := "example-password"
	hash, err := auth.HashSecret(password)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := db.CreateAccount(ctx, "owner@example.test", "Owner", hash, "Main", hash, true)
	if err != nil {
		t.Fatal(err)
	}
	s := New(fakeEngine(engine.StatusUp), slog.New(slog.DiscardHandler))
	if err := s.EnableAccess(db); err != nil {
		t.Fatal(err)
	}
	h := s.DeviceHandler()
	node := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	call := func(handler http.Handler, method, path, peer, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set(DeviceHeader, peer)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(s.PublicHandler(), "POST", "/session", node, "{}", ""); rec.Code != 404 {
		t.Fatalf("public login: %d", rec.Code)
	}
	if rec := call(h, "POST", "/devices/request", node, `{"name":"Phone","platform":"ios"}`, ""); rec.Code != 200 {
		t.Fatalf("device request: %d", rec.Code)
	}
	d, err := db.DeviceByNodeID(ctx, node)
	if err != nil || d.Status != "pending" {
		t.Fatal("device not pending")
	}
	if err := db.ApproveDevice(ctx, d.ID, a.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Reset the limiter rather than sleeping; the limiter has separate tests.
	s.limiter = auth.NewLimiter()
	rec := call(h, "POST", "/session", node, `{"email":"owner@example.test","password":"example-password"}`, "")
	if rec.Code != 201 {
		t.Fatalf("login: %d", rec.Code)
	}
	var issued struct {
		Token string `json:"session_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil || issued.Token == "" {
		t.Fatal("missing session token")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("token response may be cached")
	}
	if rec := call(h, "DELETE", "/session", other, "", issued.Token); rec.Code != 401 {
		t.Fatalf("foreign logout: %d", rec.Code)
	}
	if rec := call(h, "DELETE", "/session", node, "", issued.Token); rec.Code != 204 {
		t.Fatalf("logout: %d", rec.Code)
	}
	if rec := call(h, "DELETE", "/session", node, "", issued.Token); rec.Code != 401 {
		t.Fatalf("revoked session: %d", rec.Code)
	}
}
