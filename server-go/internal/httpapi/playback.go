package httpapi

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/lartheca/server/server-go/internal/engine"
	pb "github.com/lartheca/server/server-go/internal/gen/enginev1"
	"github.com/lartheca/server/server-go/internal/store"
)

var streamID = regexp.MustCompile("^[a-f0-9]{32}$")

type playbackGrant struct {
	session                                      store.DeviceSession
	item, file, path, node, digest, unlockDigest string
	issued, expires                              time.Time
}

func (s *Server) playbackFile(w http.ResponseWriter, r *http.Request) (store.DeviceSession, string, store.PlaybackFile, bool) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return session, "", store.PlaybackFile{}, false
	}
	values := r.Header.Values("X-Lartheca-Profile-Unlock")
	if len(values) != 1 {
		writeProblem(w, 403, "Profile unlock required", "")
		return session, "", store.PlaybackFile{}, false
	}
	f, err := s.store.PlaybackFileFor(r.Context(), session, values[0], r.PathValue("itemId"), "", time.Now())
	if err != nil {
		catalogError(w, err)
		return session, "", f, false
	}
	if !s.playbackPathValid(f) {
		writeProblem(w, 404, "Media unavailable", "")
		return session, "", f, false
	}
	return session, values[0], f, true
}

func (s *Server) playbackPathValid(f store.PlaybackFile) bool {
	if _, err := canonicalLibraryPaths(s.mediaRoot, f.Roots); err != nil {
		return false
	}
	p, err := filepath.EvalSymlinks(f.Path)
	if err != nil || p != f.Path {
		return false
	}
	info, err := os.Lstat(p)
	return err == nil && info.Mode().IsRegular() && info.Size() == f.Size
}

func (s *Server) engineClient() (pb.EngineServiceClient, func(), error) {
	p, ok := s.engine.(engine.Prober)
	if !ok {
		return nil, func() {}, store.ErrLibraryInvalid
	}
	conn, err := engine.Dial(p.Socket)
	if err != nil {
		return nil, func() {}, err
	}
	return pb.NewEngineServiceClient(conn), func() { _ = conn.Close() }, nil
}

func (s *Server) probeVideo(w http.ResponseWriter, r *http.Request) {
	_, _, f, ok := s.playbackFile(w, r)
	if !ok {
		return
	}
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	client, closeConn, err := s.engineClient()
	if err != nil {
		writeProblem(w, 503, "Media engine unavailable", "")
		return
	}
	defer closeConn()
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	result, err := client.Probe(ctx, &pb.ProbeRequest{Path: f.Path})
	if err != nil {
		writeProblem(w, 503, "Media probe unavailable", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	streams := make([]map[string]any, 0, len(result.GetStreams()))
	for _, track := range result.GetStreams() {
		streams = append(streams, map[string]any{
			"index": track.GetIndex(), "kind": track.GetKind().String(), "codec": track.GetCodec(),
			"language": track.GetLanguage(), "title": track.GetTitle(), "width": track.GetWidth(),
			"height": track.GetHeight(), "hdr": track.GetHdr(), "channels": track.GetChannels(),
			"is_default": track.GetIsDefault(), "is_forced": track.GetIsForced(),
		})
	}
	writeJSON(w, 200, map[string]any{"container": result.GetContainer(), "duration_ms": result.GetDurationMs(), "size_bytes": result.GetSizeBytes(), "streams": streams})
}

type playbackOptions struct {
	Mode                string              `json:"mode"`
	VideoCodec          string              `json:"video_codec"`
	Adaptive            bool                `json:"adaptive"`
	AudioStreamIndex    *int32              `json:"audio_stream_index"`
	SubtitleStreamIndex *int32              `json:"subtitle_stream_index"`
	SubtitleMode        string              `json:"subtitle_mode"`
	StartPositionMs     int64               `json:"start_position_ms"`
	MaxHeight           int32               `json:"max_height"`
	MaxBitrate          int64               `json:"max_bitrate_bps"`
	Capabilities        *playerCapabilities `json:"capabilities"`
}

func readPlaybackOptions(w http.ResponseWriter, r *http.Request) (playbackOptions, bool) {
	opt := playbackOptions{Mode: "direct_play"}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8192))
	if err != nil {
		writeProblem(w, 400, "Invalid playback options", "")
		return opt, false
	}
	if len(bytes.TrimSpace(raw)) != 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&opt); err != nil || dec.Decode(new(any)) != io.EOF {
			writeProblem(w, 400, "Invalid playback options", "")
			return opt, false
		}
	}
	if opt.Adaptive && opt.Mode != "hls" {
		writeProblem(w, 400, "Adaptive playback requires HLS", "")
		return opt, false
	}
	if opt.SubtitleMode != "" && opt.SubtitleMode != "webvtt" && opt.SubtitleMode != "burn" {
		writeProblem(w, 400, "Invalid subtitle mode", "")
		return opt, false
	}
	if opt.SubtitleMode == "burn" && (opt.SubtitleStreamIndex == nil || opt.Mode != "hls" || opt.Adaptive || opt.StartPositionMs != 0) {
		writeProblem(w, 400, "Bitmap subtitles require single-rendition HLS from the beginning", "")
		return opt, false
	}
	if opt.SubtitleStreamIndex != nil && (*opt.SubtitleStreamIndex < 0 || *opt.SubtitleStreamIndex == 2147483647 || opt.Mode == "direct_play") {
		writeProblem(w, 400, "Invalid subtitle stream selection", "")
		return opt, false
	}
	if opt.StartPositionMs < 0 || opt.StartPositionMs > 0 && opt.Mode != "hls" && opt.Mode != "auto" {
		writeProblem(w, 400, "Invalid playback start position", "")
		return opt, false
	}
	if opt.AudioStreamIndex != nil && (*opt.AudioStreamIndex < 0 || *opt.AudioStreamIndex == 2147483647 || opt.Mode == "direct_play") {
		writeProblem(w, 400, "Invalid audio stream index", "")
		return opt, false
	}
	if opt.VideoCodec != "" && (opt.Mode != "hls" || (opt.VideoCodec != "h264" && opt.VideoCodec != "hevc")) {
		writeProblem(w, 400, "Invalid output codec", "")
		return opt, false
	}
	if opt.Mode != "auto" && opt.Capabilities != nil {
		writeProblem(w, 400, "Capabilities require auto mode", "")
		return opt, false
	}
	switch opt.Mode {
	case "auto":
		if !opt.Capabilities.valid() || (opt.MaxHeight != 0 && opt.MaxHeight != 360 && opt.MaxHeight != 480 && opt.MaxHeight != 720 && opt.MaxHeight != 1080) || (opt.MaxBitrate != 0 && (opt.MaxBitrate < 500000 || opt.MaxBitrate > 12000000)) {
			writeProblem(w, 400, "Invalid automatic playback capabilities", "")
			return opt, false
		}
	case "direct_play", "direct_stream":
		if opt.MaxHeight != 0 || opt.MaxBitrate != 0 {
			writeProblem(w, 400, "Quality options require HLS", "")
			return opt, false
		}
	case "hls":
		if opt.MaxHeight == 0 {
			opt.MaxHeight = 720
		}
		if opt.MaxBitrate == 0 {
			opt.MaxBitrate = map[int32]int64{360: 800000, 480: 1500000, 720: 3000000, 1080: 6000000}[opt.MaxHeight]
		}
		if opt.Adaptive && (opt.MaxHeight < 480 || opt.MaxBitrate < 1500000) {
			writeProblem(w, 400, "Adaptive playback quality too low", "")
			return opt, false
		}
		if opt.MaxHeight != 360 && opt.MaxHeight != 480 && opt.MaxHeight != 720 && opt.MaxHeight != 1080 || opt.MaxBitrate < 500000 || opt.MaxBitrate > 12000000 {
			writeProblem(w, 400, "Unsupported HLS quality", "")
			return opt, false
		}
	default:
		writeProblem(w, 400, "Unsupported playback mode", "")
		return opt, false
	}
	return opt, true
}

func (s *Server) startPlayback(w http.ResponseWriter, r *http.Request) {
	session, unlock, f, ok := s.playbackFile(w, r)
	if !ok {
		return
	}
	opt, ok := readPlaybackOptions(w, r)
	if !ok {
		return
	}
	release := s.accessPermit(w, r)
	if release == nil {
		return
	}
	defer release()
	s.playbackMu.Lock()
	defer s.playbackMu.Unlock()
	now := time.Now()
	// Recheck the live unlock immediately before issuing the grant.
	if _, err := s.store.PlaybackFileFor(r.Context(), session, unlock, f.ItemID, f.ID, now); err != nil {
		catalogError(w, err)
		return
	}
	for id, g := range s.playbacks {
		if !now.Before(g.expires) {
			delete(s.playbacks, id)
		}
	}
	if len(s.playbacks) >= 128 {
		writeProblem(w, 503, "Playback capacity reached", "")
		return
	}
	client, closeConn, err := s.engineClient()
	if err != nil {
		writeProblem(w, 503, "Media engine unavailable", "")
		return
	}
	defer closeConn()
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	if opt.Mode == "auto" {
		info, err := client.Probe(ctx, &pb.ProbeRequest{Path: f.Path})
		if err != nil {
			writeProblem(w, 503, "Media probe unavailable", "")
			return
		}
		health, err := client.Health(ctx, &pb.HealthRequest{})
		processing := err == nil && health.GetTranscodingEnabled() && health.GetFfmpegAvailable()
		var compatible bool
		opt, compatible = choosePlayback(opt, info, processing)
		if !compatible {
			writeProblem(w, 422, "No compatible playback mode", "")
			return
		}
	}
	token, digest := store.NewOpaqueToken()
	request := &pb.StartSessionRequest{Path: f.Path, StreamingToken: token, Mode: pb.PlaybackMode_PLAYBACK_MODE_DIRECT_PLAY}
	suffix := "/file"
	if opt.Mode == "hls" || opt.Mode == "direct_stream" {
		request.Mode = pb.PlaybackMode_PLAYBACK_MODE_HLS_TRANSCODE
		request.VideoCodec = "h264"
		if opt.VideoCodec == "hevc" {
			request.VideoCodec = "hevc"
		}
		if opt.Mode == "direct_stream" {
			request.VideoCodec = "copy"
		}
		if opt.Adaptive {
			if opt.VideoCodec == "hevc" {
				request.VideoCodec = "hevc_adaptive"
			} else {
				request.VideoCodec = "h264_adaptive"
			}
		}
		if opt.SubtitleMode == "burn" {
			request.VideoCodec += "_burn"
		}
		request.AudioCodec = "aac"
		if opt.AudioStreamIndex != nil {
			request.AudioStreamIndex = *opt.AudioStreamIndex + 1
		}
		if opt.SubtitleStreamIndex != nil {
			request.SubtitleStreamIndex = *opt.SubtitleStreamIndex + 1
		}
		request.StartPositionMs = opt.StartPositionMs
		request.MaxHeight = opt.MaxHeight
		request.MaxBitrateBps = opt.MaxBitrate
		suffix = "/index.m3u8"
	}
	result, err := client.StartSession(ctx, request)
	if err != nil {
		if (opt.Adaptive || opt.AudioStreamIndex != nil || opt.SubtitleStreamIndex != nil || opt.StartPositionMs > 0) && status.Code(err) == codes.InvalidArgument {
			writeProblem(w, 422, "Requested playback options unavailable", "")
			return
		}
		writeProblem(w, 503, "Playback engine unavailable", "")
		return
	}
	id := result.GetSessionId()
	if !streamID.MatchString(id) || result.GetPlaybackPath() != "/stream/"+id+suffix {
		writeProblem(w, 503, "Invalid engine response", "")
		return
	}
	node, _ := DeviceID(r.Context())
	unlockDigest, _ := store.OpaqueTokenDigest(unlock)
	expires := now.Add(4 * time.Hour)
	if session.ExpiresAt.Before(expires) {
		expires = session.ExpiresAt
	}
	if s.playbacks == nil {
		s.playbacks = make(map[string]playbackGrant)
	}
	s.playbacks[id] = playbackGrant{session: session, item: f.ItemID, file: f.ID, path: f.Path, node: node, digest: digest, unlockDigest: unlockDigest, issued: now, expires: expires}
	w.Header().Set("Cache-Control", "no-store")
	response := map[string]any{"session_id": id, "playback_path": result.GetPlaybackPath(), "streaming_token": token, "expires_at": expires, "mode": opt.Mode}
	if opt.SubtitleStreamIndex != nil && opt.SubtitleMode != "burn" {
		response["subtitle_path"] = "/stream/" + id + "/subtitles.vtt"
	}
	writeJSON(w, 201, response)
}

// authorizeStream is called by the Rust gateway before serving bytes.
// It is fail-closed and uses the authenticated peer, never a caller-provided identity.
func (s *Server) authorizeStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("streamId")
	node, _ := DeviceID(r.Context())
	token := bearer(r)
	if q := r.URL.Query().Get("token"); q != "" {
		token = q
	}
	digest, err := store.OpaqueTokenDigest(token)
	s.playbackMu.Lock()
	g, ok := s.playbacks[id]
	s.playbackMu.Unlock()
	if err != nil || !ok || node != g.node || subtle.ConstantTimeCompare([]byte(digest), []byte(g.digest)) != 1 || !time.Now().Before(g.expires) {
		writeProblem(w, 404, "Playback unavailable", "")
		return
	}
	f, err := s.store.PlaybackFileForGrant(r.Context(), g.session, g.unlockDigest, g.item, g.file, g.issued, time.Now())
	if err != nil || f.Path != g.path || !s.playbackPathValid(f) {
		writeProblem(w, 404, "Playback unavailable", "")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(204)
}

func (s *Server) stopPlayback(w http.ResponseWriter, r *http.Request) {
	session, ok := s.currentSession(w, r)
	if !ok {
		return
	}
	id := r.PathValue("streamId")
	node, _ := DeviceID(r.Context())
	s.playbackMu.Lock()
	g, ok := s.playbacks[id]
	if !ok || g.session.ID != session.ID || g.node != node {
		s.playbackMu.Unlock()
		writeProblem(w, 404, "Playback unavailable", "")
		return
	}
	delete(s.playbacks, id)
	s.playbackMu.Unlock()
	if client, closeConn, err := s.engineClient(); err == nil {
		defer closeConn()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		_, _ = client.StopSession(ctx, &pb.StopSessionRequest{SessionId: id})
	}
	w.WriteHeader(204)
}
