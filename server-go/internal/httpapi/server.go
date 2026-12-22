// Package httpapi exposes the public REST API described in
// contracts/openapi/lartheca.v1.yaml (ADR-0005).
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/lartheca/server/server-go/internal/auth"
	"github.com/lartheca/server/server-go/internal/engine"
	"github.com/lartheca/server/server-go/internal/store"
	"github.com/lartheca/server/server-go/internal/vault"
)

// Version is set at build time with -ldflags.
var Version = "dev"

type Server struct {
	engine        engine.Checker
	log           *slog.Logger
	store         *store.Store
	limiter       *auth.Limiter
	dummyHash     string
	vault         *vault.Vault
	mediaRoot     string
	libraryMu     sync.Mutex
	uploadEnabled bool
	uploads       map[string]*mediaUpload
	uploadJournal string
	playbackMu    sync.Mutex
	playbacks     map[string]playbackGrant
}

func New(e engine.Checker, log *slog.Logger) *Server {
	return &Server{engine: e, log: log}
}

// EnableAccess installs the database-backed access handlers before serving.
func (s *Server) EnableAccess(db *store.Store) error {
	hash, err := auth.HashSecret("dummy credential for unknown accounts")
	if err != nil {
		return err
	}
	s.store = db
	s.limiter = auth.NewLimiter()
	s.dummyHash = hash
	return nil
}

// PublicHandler serves the local TCP port: the health check only, for the
// container HEALTHCHECK. Never add another route here: it has no device
// identity.
func (s *Server) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	return mux
}

// DeviceHandler serves the API socket, reached through the engine's iroh
// gateway: every API route, each request carrying its device identity.
func (s *Server) DeviceHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/health", s.health)
	if s.store != nil {
		mux.HandleFunc("POST /api/v1/admin/libraries/{libraryId}/uploads", s.createMediaUpload)
		mux.HandleFunc("GET /api/v1/admin/uploads/{uploadId}", s.mediaUpload)
		mux.HandleFunc("DELETE /api/v1/admin/uploads/{uploadId}", s.mediaUpload)
		mux.HandleFunc("PUT /api/v1/admin/uploads/{uploadId}/chunks", s.mediaUpload)
		mux.HandleFunc("POST /api/v1/admin/uploads/{uploadId}/complete", s.mediaUpload)
		mux.HandleFunc("POST /api/v1/admin/libraries/{libraryId}/scan", s.scanManagedLibrary)
		mux.HandleFunc("GET /api/v1/libraries", s.listVisibleLibraries)
		mux.HandleFunc("GET /api/v1/libraries/{libraryId}/items", s.catalogItems)
		mux.HandleFunc("GET /api/v1/media/{itemId}", s.catalogItem)
		mux.HandleFunc("GET /api/v1/catalog/tmdb/movie/{tmdbId}", s.catalogTMDBMovie)
		mux.HandleFunc("GET /api/v1/home", s.personalizedHome)
		mux.HandleFunc("GET /api/v1/admin/integrations/{service}/options", s.integrationOptions)
		mux.HandleFunc("GET /api/v1/admin/downloads/{service}/policy", s.downloadPolicy)
		mux.HandleFunc("PUT /api/v1/admin/downloads/{service}/policy", s.downloadPolicy)
		mux.HandleFunc("GET /api/v1/admin/downloads/{service}/sizes", s.downloadSizes)
		mux.HandleFunc("PUT /api/v1/admin/downloads/{service}/sizes", s.downloadSizes)
		mux.HandleFunc("GET /api/v1/admin/integrations/{service}/status", s.arrStatus)
		mux.HandleFunc("GET /api/v1/admin/integrations/{service}/configuration", s.integrationConfiguration)
		mux.HandleFunc("PUT /api/v1/admin/integrations/{service}/configuration", s.integrationConfiguration)
		mux.HandleFunc("DELETE /api/v1/admin/integrations/{service}/configuration", s.integrationConfiguration)
		mux.HandleFunc("POST /api/v1/admin/integrations/{service}/test", s.integrationConfiguration)
		mux.HandleFunc("POST /api/v1/acquisition/{kind}/{tmdbId}", s.requestAcquisition)
		mux.HandleFunc("GET /api/v1/acquisition/{kind}/{tmdbId}", s.requestAcquisition)
		mux.HandleFunc("GET /api/v1/media/{itemId}/probe", s.probeVideo)
		mux.HandleFunc("PUT /api/v1/admin/media/{itemId}/metadata/tmdb", s.editTMDBMetadata)
		mux.HandleFunc("DELETE /api/v1/admin/media/{itemId}/metadata/tmdb", s.editTMDBMetadata)
		mux.HandleFunc("GET /api/v1/media/{itemId}/progress", s.videoProgress)
		mux.HandleFunc("GET /api/v1/media/{itemId}/flags", s.mediaFlags)
		mux.HandleFunc("PUT /api/v1/media/{itemId}/flags", s.mediaFlags)
		mux.HandleFunc("PUT /api/v1/media/{itemId}/progress", s.videoProgress)
		mux.HandleFunc("POST /api/v1/media/{itemId}/playback", s.startPlayback)
		mux.HandleFunc("DELETE /api/v1/playback/{streamId}", s.stopPlayback)
		mux.HandleFunc("GET /internal/playback/{streamId}/authorize", s.authorizeStream)
		mux.HandleFunc("GET /api/v1/media/{itemId}/children", s.catalogItems)
		mux.HandleFunc("GET /api/v1/admin/libraries", s.managedLibraries)
		mux.HandleFunc("POST /api/v1/admin/libraries", s.managedLibraries)
		mux.HandleFunc("PUT /api/v1/admin/libraries/{libraryId}/enabled", s.setLibraryEnabled)
		mux.HandleFunc("DELETE /api/v1/admin/libraries/{libraryId}", s.deleteEmptyLibrary)
		mux.HandleFunc("GET /api/v1/discovery", s.discoverMedia)
		mux.HandleFunc("GET /api/v1/saved-movies", s.savedMovies)
		mux.HandleFunc("GET /api/v1/discovery/movie/{tmdbId}/flags", s.savedMovieFlags)
		mux.HandleFunc("PUT /api/v1/discovery/movie/{tmdbId}/flags", s.savedMovieFlags)
		mux.HandleFunc("GET /api/v1/discovery/collections/{collectionId}", s.movieCollection)
		mux.HandleFunc("GET /api/v1/discovery/{kind}/{tmdbId}", s.discoveryDetails)
		mux.HandleFunc("GET /api/v1/discovery/artwork/{artworkId}", s.getDiscoveryArtwork)
		mux.HandleFunc("POST /api/v1/providers/{providerId}/test", s.testProviderCredential)
		mux.HandleFunc("GET /api/v1/providers/{providerId}/credential", s.providerCredential)
		mux.HandleFunc("PUT /api/v1/providers/{providerId}/credential", s.providerCredential)
		mux.HandleFunc("DELETE /api/v1/providers/{providerId}/credential", s.providerCredential)
		mux.HandleFunc("POST /api/v1/appearance/assets", s.uploadAppearanceAsset)
		mux.HandleFunc("GET /api/v1/appearance/assets/{assetId}", s.getAppearanceAsset)
		mux.HandleFunc("GET /api/v1/appearance", s.getAppearance)
		mux.HandleFunc("PUT /api/v1/appearance", s.updateAppearance)
		mux.HandleFunc("POST /api/v1/setup", s.setup)
		mux.HandleFunc("POST /api/v1/tickets", s.createTicket)
		mux.HandleFunc("POST /api/v1/tickets/redeem", s.redeemDeviceTicket)
		mux.HandleFunc("POST /api/v1/invitations", s.createInvitation)
		mux.HandleFunc("POST /api/v1/invitations/redeem", s.redeemInvitation)
		mux.HandleFunc("GET /api/v1/profile/unlock", s.profileUnlockStatus)
		mux.HandleFunc("POST /api/v1/profile/unlock", s.profileUnlockStatus)
		mux.HandleFunc("GET /api/v1/profile/language", s.profileLanguage)
		mux.HandleFunc("PUT /api/v1/profile/language", s.profileLanguage)
		mux.HandleFunc("GET /api/v1/profile/home-preferences", s.profileHomePreferences)
		mux.HandleFunc("GET /api/v1/admin/accounts/{accountId}/private-access", s.privateAccountGrant)
		mux.HandleFunc("PUT /api/v1/admin/accounts/{accountId}/private-access", s.privateAccountGrant)
		mux.HandleFunc("GET /api/v1/profile/private-access", s.privateAccess)
		mux.HandleFunc("POST /api/v1/profile/private-unlock/{action}", s.privateUnlock)
		mux.HandleFunc("PUT /api/v1/profiles/{profileId}/private-access", s.privateProfileGrant)
		mux.HandleFunc("PUT /api/v1/profile/home-preferences", s.profileHomePreferences)
		mux.HandleFunc("GET /api/v1/profiles", s.listProfiles)
		mux.HandleFunc("POST /api/v1/profiles", s.createSecondaryProfile)
		mux.HandleFunc("PATCH /api/v1/profiles/{profileId}", s.updateProfileAvatar)
		mux.HandleFunc("PUT /api/v1/profiles/{profileId}", s.updateSecondaryProfile)
		mux.HandleFunc("DELETE /api/v1/profiles/{profileId}", s.deleteSecondaryProfile)
		mux.HandleFunc("GET /api/v1/accounts", s.listAccounts)
		mux.HandleFunc("PUT /api/v1/accounts/{accountId}", s.updateAccount)
		mux.HandleFunc("GET /api/v1/accounts/{accountId}/profiles", s.listManagedProfiles)
		mux.HandleFunc("PATCH /api/v1/accounts/{accountId}/profiles/{profileId}/restriction", s.updateManagedProfileAge)
		mux.HandleFunc("GET /api/v1/devices", s.listDevices)
		mux.HandleFunc("POST /api/v1/devices/{deviceId}/approve", s.approveDevice)
		mux.HandleFunc("POST /api/v1/devices/{deviceId}/revoke", s.revokeDevice)
		mux.HandleFunc("POST /api/v1/profiles/{profileId}/unlock", s.unlockProfile)
		mux.HandleFunc("POST /api/v1/devices/request", s.requestDevice)
		mux.HandleFunc("GET /api/v1/devices/status", s.deviceStatus)
		mux.HandleFunc("POST /api/v1/session", s.createSession)
		mux.HandleFunc("DELETE /api/v1/session", s.deleteSession)
		mux.HandleFunc("GET /api/v1/account/sessions", s.listOwnSessions)
		mux.HandleFunc("PUT /api/v1/account/password", s.changeOwnPassword)
		mux.HandleFunc("DELETE /api/v1/account/sessions/{sessionId}", s.revokeOwnSession)
	}
	return RequireDevice(mux)
}

type healthResponse struct {
	Status  string        `json:"status"`
	Version string        `json:"version"`
	Engine  engine.Status `json:"engine"`
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()

	eng := s.engine.Check(ctx)
	resp := healthResponse{Status: "ok", Version: Version, Engine: eng}
	code := http.StatusOK
	if eng != engine.StatusUp {
		resp.Status = "degraded"
		code = http.StatusServiceUnavailable
	}
	writeJSON(w, code, resp)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// problem is an RFC 9457 problem details body.
type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
}

func writeProblem(w http.ResponseWriter, code int, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(problem{Type: "about:blank", Title: title, Status: code, Detail: detail})
}
