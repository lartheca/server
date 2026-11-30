package httpapi

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/lartheca/server/server-go/internal/engine"
)

// engineSocket serves HTTP on a Unix socket, like stream-rust does.
func engineSocket(t *testing.T, h http.Handler) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "stream.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
}

func TestStreamProxyRelaysRangeRequests(t *testing.T) {
	var gotRange, gotQuery, gotCookie string
	sock := engineSocket(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRange, gotQuery, gotCookie = r.Header.Get("Range"), r.URL.RawQuery, r.Header.Get("Cookie")
		w.Header().Set("Content-Range", "bytes 0-4/100")
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, "hello")
	}))

	log := slog.New(slog.DiscardHandler)
	api := New(fakeEngine(engine.StatusUp), log).WithStream(NewStreamProxy(sock, log))
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/stream/abc/file?token=t0k", nil)
	req.Header.Set("Range", "bytes=0-4")
	req.Header.Set("Cookie", "session=private")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusPartialContent || string(body) != "hello" {
		t.Fatalf("status %d body %q", resp.StatusCode, body)
	}
	if resp.Header.Get("Content-Range") != "bytes 0-4/100" {
		t.Fatalf("Content-Range %q", resp.Header.Get("Content-Range"))
	}
	if gotRange != "bytes=0-4" || gotQuery != "token=t0k" {
		t.Fatalf("engine saw range=%q query=%q", gotRange, gotQuery)
	}
	if gotCookie != "" {
		t.Fatalf("cookie leaked to engine: %q", gotCookie)
	}
}

func TestStreamProxyEngineDown(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	api := New(fakeEngine(engine.StatusDown), log).
		WithStream(NewStreamProxy(filepath.Join(t.TempDir(), "absent.sock"), log))
	rec := httptest.NewRecorder()
	api.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream/abc/file", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("code %d, want 502", rec.Code)
	}
}

func TestStreamRejectsWrites(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	api := New(fakeEngine(engine.StatusUp), log).WithStream(http.NotFoundHandler())
	rec := httptest.NewRecorder()
	api.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/stream/abc/file", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("code %d, want 405", rec.Code)
	}
}
