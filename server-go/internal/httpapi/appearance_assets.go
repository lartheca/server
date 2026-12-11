package httpapi

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/lartheca/server/server-go/internal/store"
)

const maxAppearanceAsset = 512 * 1024

var appearanceAssetID = regexp.MustCompile(`^[a-f0-9]{64}$`)
var errInvalidAppearanceImage = errors.New("invalid appearance image")

// Bound concurrent image decodes independently of password hashing.
var appearanceDecodeSlots = make(chan struct{}, 2)

func normalizeAppearanceImage(data []byte) ([]byte, string, error) {
	if len(data) == 0 || len(data) > maxAppearanceAsset {
		return nil, "", errInvalidAppearanceImage
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "png" && format != "jpeg") ||
		cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 4096 || cfg.Height > 4096 ||
		int64(cfg.Width)*int64(cfg.Height) > 4000000 {
		return nil, "", errInvalidAppearanceImage
	}
	img, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil || decodedFormat != format || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return nil, "", errInvalidAppearanceImage
	}
	var out bytes.Buffer
	mediaType := "image/png"
	if format == "jpeg" {
		mediaType = "image/jpeg"
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: 85})
	} else {
		err = png.Encode(&out, img)
	}
	if err != nil || out.Len() > maxAppearanceAsset {
		return nil, "", errInvalidAppearanceImage
	}
	return out.Bytes(), mediaType, nil
}

func (s *Server) uploadAppearanceAsset(w http.ResponseWriter, r *http.Request) {
	session, ok := s.mainSession(w, r)
	if !ok {
		return
	}
	select {
	case appearanceDecodeSlots <- struct{}{}:
		defer func() { <-appearanceDecodeSlots }()
	default:
		w.Header().Set("Retry-After", "1")
		writeProblem(w, 429, "Image processing busy", "")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 700000)
	var in struct {
		Data []byte `json:"data"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || dec.Decode(new(any)) != io.EOF {
		writeProblem(w, 400, "Invalid image request", "")
		return
	}
	data, mediaType, err := normalizeAppearanceImage(in.Data)
	if err != nil {
		writeProblem(w, 400, "Invalid or oversized PNG/JPEG image", "")
		return
	}
	digest := sha256.Sum256(data)
	id := hex.EncodeToString(digest[:])
	err = s.store.SaveAppearanceAsset(r.Context(), session, r.Header.Get("X-Lartheca-Profile-Unlock"), id, mediaType, data, time.Now())
	switch {
	case errors.Is(err, store.ErrAppearanceDenied):
		writeProblem(w, 403, "Appearance upload denied", "")
	case errors.Is(err, store.ErrAppearanceAssetLimit):
		writeProblem(w, 409, "Appearance asset limit reached", "")
	case err != nil:
		writeProblem(w, 500, "Appearance asset storage failed", "")
	default:
		writeJSON(w, 201, map[string]string{"id": id})
	}
}

func (s *Server) getAppearanceAsset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentSession(w, r); !ok {
		return
	}
	id := r.PathValue("assetId")
	if !appearanceAssetID.MatchString(id) {
		writeProblem(w, 404, "Asset not found", "")
		return
	}
	mediaType, data, err := s.store.AppearanceAsset(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeProblem(w, 404, "Asset not found", "")
	case err != nil:
		writeProblem(w, 500, "Asset lookup failed", "")
	default:
		writeJSON(w, 200, map[string]any{"media_type": mediaType, "data": data})
	}
}
