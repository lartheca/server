package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/lartheca/server/server-go/internal/store"
	"github.com/lartheca/server/server-go/internal/vault"
)

func (s *Server) EnableVault(v *vault.Vault) {
	s.vault = v
}

func (s *Server) providerCredential(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	provider := r.PathValue("providerId")
	if provider != "tmdb" && provider != "fanart" && provider != "stashdb" {
		writeProblem(w, 404, "Unknown provider", "")
		return
	}
	unlock := r.Header.Get("X-Lartheca-Profile-Unlock")
	w.Header().Set("Cache-Control", "no-store")
	configured, err := s.store.ProviderCredentialStatus(r.Context(), session, unlock, provider, time.Now())
	if err != nil {
		providerError(w, err)
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]bool{"configured": configured})
		return
	}
	if r.Method == http.MethodDelete {
		err = s.store.DeleteProviderCredential(r.Context(), session, unlock, provider, time.Now())
	} else {
		var in struct {
			Credential string `json:"credential"`
		}
		if !decodeAccess(w, r, &in) {
			return
		}
		if in.Credential == "" || len(in.Credential) > 4096 || strings.TrimSpace(in.Credential) != in.Credential || strings.IndexFunc(in.Credential, unicode.IsSpace) >= 0 || strings.IndexFunc(in.Credential, unicode.IsControl) >= 0 {
			writeProblem(w, 400, "Invalid credential", "")
			return
		}
		if s.vault == nil {
			writeProblem(w, 503, "Credential vault unavailable", "")
			return
		}
		plain := []byte(in.Credential)
		nonce, encrypted, sealErr := s.vault.Seal(provider, plain)
		clear(plain)
		in.Credential = ""
		if sealErr != nil {
			writeProblem(w, 500, "Credential encryption failed", "")
			return
		}
		err = s.store.SaveProviderCredential(r.Context(), session, unlock, provider, nonce, encrypted, time.Now())
	}
	if err != nil {
		providerError(w, err)
		return
	}
	w.WriteHeader(204)
}

func providerError(w http.ResponseWriter, err error) {
	if errors.Is(err, store.ErrAppearanceDenied) {
		writeProblem(w, 403, "Administrator authorization required", "")
		return
	}
	writeProblem(w, 500, "Credential operation failed", "")
}
