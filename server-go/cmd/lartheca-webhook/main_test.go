package main

import (
	"crypto/sha256"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReceiver(t *testing.T) {
	token := strings.Repeat("a", 32)
	var calls []string
	h := receiver{secret: sha256.Sum256([]byte(token)), routes: map[string]string{"/radarr": "movies", "/sonarr": "series"}, enqueue: func(id string) { calls = append(calls, id) }}
	cases := []struct {
		path, method, token, body string
		status                    int
		call                      string
	}{
		{"/missing", "POST", token, `{}`, 404, ""},
		{"/radarr", "GET", token, `{}`, 405, ""},
		{"/radarr", "POST", "", `{"eventType":"Download"}`, 401, ""},
		{"/radarr", "POST", "wrong", `{"eventType":"Download"}`, 401, ""},
		{"/radarr", "POST", token, `{`, 400, ""},
		{"/radarr", "POST", token, strings.Repeat("x", 65537), 413, ""},
		{"/radarr", "POST", token, `{"eventType":"Test"}`, 204, ""},
		{"/radarr", "POST", token, `{"eventType":"Grab"}`, 204, ""},
		{"/radarr", "POST", token, `{"eventType":"Download","library":"evil"}`, 202, "movies"},
		{"/sonarr", "POST", token, `{"eventType":"EpisodeFileDelete"}`, 202, "series"},
	}
	for _, tc := range cases {
		calls = nil
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.token != "" {
			req.Header.Add("X-Lartheca-Webhook-Token", tc.token)
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.status {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, res.Code, tc.status)
		}
		if tc.call == "" && len(calls) != 0 {
			t.Errorf("unexpected scan: %v", calls)
		}
		if tc.call != "" && (len(calls) != 1 || calls[0] != tc.call) {
			t.Errorf("calls: %v, want %s", calls, tc.call)
		}
	}
	req := httptest.NewRequest("POST", "/radarr", strings.NewReader(`{"eventType":"Download"}`))
	req.Header.Add("X-Lartheca-Webhook-Token", token)
	req.Header.Add("X-Lartheca-Webhook-Token", token)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != 401 {
		t.Fatalf("duplicate token: %d", res.Code)
	}
}

func TestQueueCoalescesWhileScanning(t *testing.T) {
	started := make(chan string, 2)
	permit := make(chan struct{}, 2)
	q := queues(map[string]string{"/radarr": "same", "/sonarr": "same"}, func(id string) error { started <- id; <-permit; return nil })
	if len(q) != 1 {
		t.Fatal("same library must share a queue")
	}
	ch := q["same"]
	ch <- struct{}{}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first scan did not start")
	}
	for i := 0; i < 20; i++ {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	if len(ch) != 1 {
		t.Fatalf("pending = %d", len(ch))
	}
	permit <- struct{}{}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("second scan did not start")
	}
	permit <- struct{}{}
	close(ch)
}

func TestOperatorSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "lartheca-webhook-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "operator.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 2)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Method + " " + r.URL.Path
		if strings.Contains(r.URL.Path, "busy") {
			w.WriteHeader(409)
			return
		}
		if strings.Contains(r.URL.Path, "partial") {
			_, _ = w.Write([]byte(`{"errors":1}`))
			return
		}
		_, _ = w.Write([]byte(`{"errors":0}`))
	})}
	go srv.Serve(ln)
	defer srv.Close()
	if err := scanLibrary(socket, "movies"); err != nil {
		t.Fatal(err)
	}
	if path := <-got; path != "POST /libraries/movies/scan" {
		t.Fatal(path)
	}
	if err := scanLibrary(socket, "busy"); err == nil {
		t.Fatal("expected scan failure")
	}
	if err := scanLibrary(socket, "partial"); err == nil {
		t.Fatal("expected partial scan failure")
	}
}

func TestConfigurationGuards(t *testing.T) {
	for _, addr := range []string{":9191", "0.0.0.0:9191", "192.168.1.4:9191", "localhost:9191"} {
		if loopbackAddress(addr) {
			t.Fatal(addr)
		}
	}
	for _, addr := range []string{"127.0.0.1:9191", "[::1]:9191"} {
		if !loopbackAddress(addr) {
			t.Fatal(addr)
		}
	}
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(strings.Repeat("x", 32)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if token, err := readSecret(p); err != nil || len(token) != 32 {
		t.Fatalf("valid token: %v", err)
	}
	if err := os.Chmod(p, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readSecret(p); err == nil {
		t.Fatal("accepted public token")
	}
	if !libraryID.MatchString("movies-01") || libraryID.MatchString("../movies") {
		t.Fatal("bad ID validation")
	}
}
