package httpapi

import (
	"context"
	"net/http"
)

// DeviceHeader carries the authenticated iroh NodeID of the peer. The engine
// sets it after removing any copy sent by the client, so it is trusted only
// on the API socket, never on the TCP port.
const DeviceHeader = "X-Lartheca-Device"

type deviceKey struct{}

// RequireDevice rejects requests without exactly one well-formed device
// header (64 lowercase hex characters) and passes the device ID on through
// the request context (see DeviceID).
func RequireDevice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values(DeviceHeader)
		if len(values) != 1 || !validDeviceID(values[0]) {
			// Never echo the received value.
			writeProblem(w, http.StatusBadRequest, "Missing or invalid device identity",
				"The request must carry exactly one device identity set by the engine.")
			return
		}
		ctx := context.WithValue(r.Context(), deviceKey{}, values[0])
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// DeviceID returns the device ID RequireDevice stored in ctx.
func DeviceID(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(deviceKey{}).(string)
	return id, ok
}

func validDeviceID(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
