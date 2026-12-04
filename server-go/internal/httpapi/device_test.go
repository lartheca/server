package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const validDevice = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestDeviceHandlerRequiresDeviceHeader(t *testing.T) {
	cases := map[string][]string{
		"missing":   nil,
		"empty":     {""},
		"forged":    {"forged"},
		"63 hex":    {validDevice[:63]},
		"65 hex":    {validDevice + "0"},
		"uppercase": {strings.ToUpper(validDevice)},
		"two":       {validDevice, validDevice},
	}
	for name, values := range cases {
		called := false
		h := RequireDevice(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
		req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
		for _, v := range values {
			req.Header.Add(DeviceHeader, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: code %d, want 400", name, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/problem+json" {
			t.Errorf("%s: Content-Type %q, want application/problem+json", name, ct)
		}
		if called {
			t.Errorf("%s: next handler called", name)
		}
		for _, v := range values {
			if v != "" && strings.Contains(rec.Body.String(), v) {
				t.Errorf("%s: body echoes the header value: %s", name, rec.Body.String())
			}
		}
	}
}

func TestDeviceIDReachesHandler(t *testing.T) {
	var got string
	var ok bool
	h := RequireDevice(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok = DeviceID(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/v1/health", nil)
	req.Header.Set(DeviceHeader, validDevice)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if !ok || got != validDevice {
		t.Fatalf("DeviceID = %q, %v; want %q, true", got, ok, validDevice)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("code %d, want 200", rec.Code)
	}
}

func TestDeviceIDAbsentWithoutMiddleware(t *testing.T) {
	if _, ok := DeviceID(httptest.NewRequest(http.MethodGet, "/", nil).Context()); ok {
		t.Fatal("DeviceID reported a device outside RequireDevice")
	}
}
