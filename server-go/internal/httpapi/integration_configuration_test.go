package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIntegrationConfigurationValidation(t *testing.T) {
	for _, raw := range []string{
		"file:///tmp/service",
		"https://user:pass@example.org",
		"https://example.org?token=secret",
		"https://example.org#fragment",
		"http://192.168.1.10:7878",
	} {
		in := integrationInput{URL: raw, Credential: "test-key"}
		if _, err := in.config("radarr"); err == nil {
			t.Errorf("accepted invalid or unapproved URL %q", raw)
		}
	}
	in := integrationInput{URL: "http://192.168.1.10:7878", Credential: "test-key", AllowHTTP: true}
	if _, err := in.config("radarr"); err != nil {
		t.Fatalf("private HTTP opt-in: %v", err)
	}
	if _, err := in.config("qbittorrent"); err == nil {
		t.Fatal("qBittorrent accepted missing username")
	}
	if _, err := in.config("unknown"); err == nil {
		t.Fatal("accepted unknown service")
	}
}

func TestQBitIntegrationStatus(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "http://"+r.Host {
			t.Error("missing matching origin")
			w.WriteHeader(403)
			return
		}
		if r.URL.Path != "/api/v2/auth/login" {
			cookie, err := r.Cookie("QBT_SID_8080")
			if err != nil || cookie.Value != "test-session" {
				w.WriteHeader(403)
				return
			}
		}
		switch r.URL.Path {
		case "/api/v2/auth/login":
			if r.Method != http.MethodPost || r.ParseForm() != nil ||
				r.Form.Get("username") != "admin" || r.Form.Get("password") != "test-password" {
				w.WriteHeader(403)
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "QBT_SID_8080", Value: "test-session"})
			w.WriteHeader(204)
		case "/api/v2/app/version":
			fmt.Fprint(w, "v5.2.0")
		case "/api/v2/transfer/info":
			fmt.Fprint(w, `{"dl_info_speed":1048576,"up_info_speed":1024}`)
		case "/api/v2/torrents/info":
			if r.URL.Query().Get("filter") != "downloading" {
				t.Error("unexpected torrent filter")
			}
			fmt.Fprint(w, `[{"size":100,"progress":0.5,"eta":60,"name":"private"}, {"size":300,"progress":0.75,"eta":120}]`)
		case "/api/v2/auth/logout":
			w.WriteHeader(200)
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	in := integrationInput{URL: upstream.URL, Username: "admin", Credential: "test-password"}
	cfg, err := in.config("qbittorrent")
	if err != nil {
		t.Fatal(err)
	}
	status, err := cfg.connectionStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status["download_speed"] != int64(1048576) || status["upload_speed"] != int64(1024) ||
		status["active_downloads"] != 2 || status["download_progress"] != 0.6875 || status["eta_seconds"] != int64(120) {
		t.Fatalf("unexpected status: %v", status)
	}
	if _, exists := status["name"]; exists {
		t.Fatal("raw torrent metadata escaped")
	}
}

func TestQBitRejectedLogin(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/auth/login" {
			t.Error("request continued after failed login")
		}
		fmt.Fprint(w, "Fails.")
	}))
	defer upstream.Close()
	cfg, err := (integrationInput{URL: upstream.URL, Username: "admin", Credential: "wrong"}).config("qbittorrent")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.connectionStatus(context.Background()); err == nil {
		t.Fatal("failed login treated as connected")
	}
}

func TestIntegrationHTTPRejectsRedirect(t *testing.T) {
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("redirect followed")
	}))
	defer destination.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer upstream.Close()
	cfg, err := (integrationInput{URL: upstream.URL, Credential: "secret"}).config("radarr")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.connectionStatus(context.Background()); err == nil {
		t.Fatal("redirect treated as connected")
	}
}
