package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lartheca/server/server-go/internal/engine"
)

type fakeEngine engine.Status

func (f fakeEngine) Check(context.Context) engine.Status { return engine.Status(f) }

func TestHealth(t *testing.T) {
	cases := []struct {
		eng        engine.Status
		wantCode   int
		wantStatus string
	}{
		{engine.StatusUp, http.StatusOK, "ok"},
		{engine.StatusDown, http.StatusServiceUnavailable, "degraded"},
	}
	for _, tc := range cases {
		s := New(fakeEngine(tc.eng), slog.New(slog.NewTextHandler(io.Discard, nil)))
		rec := httptest.NewRecorder()
		s.PublicHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))

		if rec.Code != tc.wantCode {
			t.Errorf("engine %s: code %d, want %d", tc.eng, rec.Code, tc.wantCode)
		}
		var body healthResponse
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body.Status != tc.wantStatus || body.Engine != tc.eng {
			t.Errorf("engine %s: body %+v", tc.eng, body)
		}
	}
}

func TestHealthRejectsPost(t *testing.T) {
	s := New(fakeEngine(engine.StatusUp), slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec := httptest.NewRecorder()
	s.PublicHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/health", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("code %d, want 405", rec.Code)
	}
}

func TestPublicHandlerServesHealthOnly(t *testing.T) {
	s := New(fakeEngine(engine.StatusUp), slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := s.PublicHandler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("health: code %d, want 200", rec.Code)
	}
	for _, path := range []string{"/stream/x/file", "/api/v1/anything"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: code %d, want 404", path, rec.Code)
		}
	}
}

func TestDeviceHandlerRequiresDevice(t *testing.T) {
	s := New(fakeEngine(engine.StatusUp), slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := s.DeviceHandler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("no device: code %d, want 400", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.Header.Set(DeviceHeader, validDevice)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("with device: code %d, want 200", rec.Code)
	}
}
