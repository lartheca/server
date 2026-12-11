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
	"github.com/lartheca/server/server-go/internal/vault"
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
	call(http.MethodGet, "/profile/unlock", node, "", session.Token, "", 403)
	call(http.MethodGet, "/profile/unlock", node, "", session.Token, unlock.Token, 204)
	call(http.MethodPost, "/profile/unlock", other, "", session.Token, unlock.Token, 401)
	rec = call(http.MethodPost, "/profile/unlock", node, "", session.Token, unlock.Token, 200)
	var renewed struct {
		Expires time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &renewed); err != nil || renewed.Expires.Before(time.Now().Add(time.Hour)) {
		t.Fatal("unlock was not extended beyond the old fifteen-minute window")
	}
	resolved, err := db.ResolveDeviceSession(ctx, node, session.Token, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Expires.After(resolved.ExpiresAt) {
		t.Fatal("unlock exceeds device session expiry")
	}
	if _, err := db.RenewProfileUnlock(ctx, resolved, unlock.Token, renewed.Expires.Add(time.Second)); err == nil {
		t.Fatal("expired unlock was renewed")
	}
	call(http.MethodGet, "/profile/language", node, "", session.Token, "", 403)
	rec = call(http.MethodGet, "/profile/language", node, "", session.Token, unlock.Token, 200)
	if !strings.Contains(rec.Body.String(), `"language":""`) {
		t.Fatal("profile should inherit the default language")
	}
	call(http.MethodPut, "/profile/language", node, `{"language":"fr"}`, session.Token, unlock.Token, 204)
	rec = call(http.MethodGet, "/profile/language", node, "", session.Token, unlock.Token, 200)
	if !strings.Contains(rec.Body.String(), `"language":"fr"`) {
		t.Fatal("profile language was not saved")
	}
	call(http.MethodPut, "/profile/language", node, `{"language":"xx"}`, session.Token, unlock.Token, 400)
	call(http.MethodPut, "/profile/language", other, `{"language":"en"}`, session.Token, unlock.Token, 401)
	call(http.MethodGet, "/discovery?kind=series", node, "", session.Token, unlock.Token, 403)
	call(http.MethodGet, "/discovery/series/123", node, "", session.Token, unlock.Token, 403)
	// Integration settings must stay behind the unlocked administrator guard.
	t.Setenv("LARTHECA_PROWLARR_URL", "")
	t.Setenv("LARTHECA_PROWLARR_API_KEY", "")
	v, err := vault.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.EnableVault(v)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/system/status" || r.Header.Get("X-Api-Key") != "integration-test-key" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "2.0"})
	}))
	defer upstream.Close()
	integration := "/admin/integrations/prowlarr"
	payload, err := json.Marshal(map[string]string{"url": upstream.URL, "credential": "integration-test-key"})
	if err != nil {
		t.Fatal(err)
	}
	call(http.MethodPut, integration+"/configuration", node, string(payload), session.Token, "", 403)
	call(http.MethodPost, integration+"/test", other, string(payload), session.Token, unlock.Token, 401)
	call(http.MethodPost, integration+"/test", node, string(payload), session.Token, unlock.Token, 204)
	rec = call(http.MethodGet, integration+"/configuration", node, "", session.Token, unlock.Token, 200)
	if !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatal("connection test persisted configuration")
	}
	call(http.MethodPut, integration+"/configuration", node, string(payload), session.Token, unlock.Token, 204)
	rec = call(http.MethodGet, integration+"/configuration", node, "", session.Token, unlock.Token, 200)
	if !strings.Contains(rec.Body.String(), `"configured":true`) || strings.Contains(rec.Body.String(), "integration-test-key") {
		t.Fatal("configuration missing or credential disclosed")
	}
	rec = call(http.MethodGet, integration+"/status", node, "", session.Token, unlock.Token, 200)
	if !strings.Contains(rec.Body.String(), `"connected":true`) {
		t.Fatal("saved integration did not connect")
	}
	call(http.MethodDelete, integration+"/configuration", node, "", session.Token, "", 403)
	call(http.MethodDelete, integration+"/configuration", node, "", session.Token, unlock.Token, 204)
	rec = call(http.MethodGet, integration+"/status", node, "", session.Token, unlock.Token, 200)
	if !strings.Contains(rec.Body.String(), `"configured":false`) {
		t.Fatal("removed integration still configured")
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
