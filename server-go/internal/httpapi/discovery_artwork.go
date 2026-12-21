package httpapi

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"regexp"
	"sync"
	"time"
)

var artworkPath = regexp.MustCompile(`^/[A-Za-z0-9_-]{1,120}\.(jpg|jpeg|png)$`)
var artworkSlots = make(chan struct{}, 4)

type artworkRef struct {
	path       string
	size       string
	session    string
	unlockHash [32]byte
	expires    time.Time
}

var artworkRefs = struct {
	sync.Mutex
	items map[string]artworkRef
}{items: make(map[string]artworkRef)}

func registerArtwork(path, size, session, unlock string) string {
	if !artworkPath.MatchString(path) {
		return ""
	}
	hash := sha256.Sum256([]byte(unlock))
	id := sha256.Sum256([]byte(session + "\x00" + hex.EncodeToString(hash[:]) + "\x00" + size + "\x00" + path))
	key := hex.EncodeToString(id[:])
	artworkRefs.Lock()
	defer artworkRefs.Unlock()
	now := time.Now()
	if len(artworkRefs.items) >= 4096 {
		for k, v := range artworkRefs.items {
			if !v.expires.After(now) {
				delete(artworkRefs.items, k)
			}
		}
	}
	if len(artworkRefs.items) >= 4096 {
		for k := range artworkRefs.items {
			delete(artworkRefs.items, k)
			break
		}
	}
	artworkRefs.items[key] = artworkRef{path: path, size: size, session: session, unlockHash: hash, expires: now.Add(15 * time.Minute)}
	return key
}

func (s *Server) getDiscoveryArtwork(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	unlock := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(unlock) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return
	}
	if _, encrypted, err := s.store.DiscoveryCredential(r.Context(), session, unlock[0], time.Now()); err != nil || len(encrypted) == 0 {
		writeProblem(w, 403, "Discovery denied", "")
		return
	}
	artworkRefs.Lock()
	ref, found := artworkRefs.items[r.PathValue("artworkId")]
	artworkRefs.Unlock()
	if !found || ref.session != session.ID || ref.unlockHash != sha256.Sum256([]byte(unlock[0])) || !ref.expires.After(time.Now()) {
		writeProblem(w, 404, "Artwork not found", "")
		return
	}
	select {
	case artworkSlots <- struct{}{}:
		defer func() { <-artworkSlots }()
	default:
		writeProblem(w, 429, "Artwork busy", "")
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, "https://image.tmdb.org/t/p/"+ref.size+ref.path, nil)
	if err != nil {
		writeProblem(w, 503, "Artwork unavailable", "")
		return
	}
	res, err := providerHTTP.Do(req)
	if err != nil {
		writeProblem(w, 503, "Artwork unavailable", "")
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		writeProblem(w, 503, "Artwork unavailable", "")
		return
	}
	const limit = 512 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit {
		writeProblem(w, 503, "Artwork unavailable", "")
		return
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 2048 || cfg.Height > 2048 || cfg.Width*cfg.Height > 2000000 || (format != "jpeg" && format != "png") {
		writeProblem(w, 503, "Invalid artwork", "")
		return
	}
	if _, encrypted, err := s.store.DiscoveryCredential(r.Context(), session, unlock[0], time.Now()); err != nil || len(encrypted) == 0 {
		writeProblem(w, 403, "Discovery denied", "")
		return
	}
	writeJSON(w, 200, map[string]any{"data": data, "media_type": "image/" + format})
}
