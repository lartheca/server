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

func TestBootstrapProfileAdminHTTP(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, store.Options{Dialect: store.SQLite, DSN: filepath.Join(t.TempDir(), "test.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Migrate(ctx, filepath.Join("..", "..", "..", "migrations")); err != nil {
		t.Fatal(err)
	}
	ticket, err := db.BootstrapToken(ctx, time.Now())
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
	call := func(method, path, peer, body, session, unlock string, want int) *httptest.ResponseRecorder {
		t.Helper()
		s.limiter = auth.NewLimiter()
		req := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		req.Header.Set(DeviceHeader, peer)
		if session != "" {
			req.Header.Set("Authorization", "Bearer "+session)
		}
		if unlock != "" {
			req.Header.Set("X-Lartheca-Profile-Unlock", unlock)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d want %d", method, path, rec.Code, want)
		}
		return rec
	}
	body, err := json.Marshal(map[string]string{"token": ticket, "email": "owner@example.test", "password": "example-password", "profile_name": "Owner", "pin": "123456", "device_name": "Phone", "platform": "ios"})
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/setup", node, string(body), "", "", 201)
	call(http.MethodPost, "/setup", node, string(body), "", "", 401)
	rec := call(http.MethodPost, "/session", node, `{"email":"owner@example.test","password":"example-password"}`, "", "", 201)
	var session struct {
		Token string `json:"session_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &session); err != nil || session.Token == "" {
		t.Fatal("missing session")
	}
	rec = call(http.MethodGet, "/profiles", node, "", session.Token, "", 200)
	var profiles []store.Profile
	if err := json.Unmarshal(rec.Body.Bytes(), &profiles); err != nil || len(profiles) != 1 || !profiles[0].PINRequired {
		t.Fatal("missing protected main profile")
	}
	call(http.MethodGet, "/devices", node, "", session.Token, "", 403)
	path := "/profiles/" + profiles[0].ID + "/unlock"
	call(http.MethodPost, path, node, `{"pin":"000000"}`, session.Token, "", 403)
	rec = call(http.MethodPost, path, node, `{"pin":"123456"}`, session.Token, "", 200)
	var unlock struct {
		Token string `json:"unlock_token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &unlock); err != nil || unlock.Token == "" {
		t.Fatal("missing unlock")
	}
	call(http.MethodGet, "/devices", other, "", session.Token, unlock.Token, 401)
	call(http.MethodPost, "/devices/request", other, `{"name":"TV","platform":"tvos"}`, "", "", 200)
	d, err := db.DeviceByNodeID(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPost, "/devices/"+d.ID+"/approve", node, "", session.Token, unlock.Token, 204)
	call(http.MethodGet, "/devices", node, "", session.Token, unlock.Token, 200)
	call(http.MethodPost, "/devices/"+d.ID+"/revoke", node, "", session.Token, unlock.Token, 204)
	call(http.MethodPost, "/devices/"+d.ID+"/approve", node, "", session.Token, unlock.Token, 403)
	call(http.MethodDelete, "/session", node, "", session.Token, "", 204)
	call(http.MethodGet, "/devices", node, "", session.Token, unlock.Token, 401)
}
