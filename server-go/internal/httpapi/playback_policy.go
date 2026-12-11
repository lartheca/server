package httpapi

import (
	"slices"

	pb "github.com/lartheca/server/server-go/internal/gen/enginev1"
)

type playerCapabilities struct {
	Containers  []string `json:"containers"`
	VideoCodecs []string `json:"video_codecs"`
	AudioCodecs []string `json:"audio_codecs"`
	HLS         bool     `json:"hls"`
	HLSFMP4     bool     `json:"hls_fmp4"`
	HDR         bool     `json:"hdr"`
	MaxHeight   int32    `json:"max_height"`
}

func (c *playerCapabilities) valid() bool {
	if c == nil || c.MaxHeight < 360 || c.MaxHeight > 4320 || c.Containers == nil || c.VideoCodecs == nil || c.AudioCodecs == nil {
		return false
	}
	for _, values := range [][]string{c.Containers, c.VideoCodecs, c.AudioCodecs} {
		if len(values) > 32 {
			return false
		}
		for _, v := range values {
			if len(v) == 0 || len(v) > 32 {
				return false
			}
			for _, ch := range v {
				if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
					return false
				}
			}
		}
	}
	return len(c.VideoCodecs) > 0
}

// choosePlayback never guesses capabilities from a device platform.
// Auto is conservative about HDR and unknown stream metadata.
func choosePlayback(opt playbackOptions, info *pb.ProbeResponse, processing bool) (playbackOptions, bool) {
	c := opt.Capabilities
	if !c.valid() || info == nil {
		return opt, false
	}
	var video *pb.Stream
	audioCompatible := true
	selectedAudioFound := opt.AudioStreamIndex == nil
	selectedSubtitleFound := opt.SubtitleStreamIndex == nil
	for _, track := range info.GetStreams() {
		switch track.GetKind() {
		case pb.StreamKind_STREAM_KIND_VIDEO:
			if video == nil {
				video = track
			}
		case pb.StreamKind_STREAM_KIND_SUBTITLE:
			if opt.SubtitleStreamIndex != nil && track.GetIndex() == *opt.SubtitleStreamIndex && slices.Contains([]string{"subrip", "ass", "ssa", "webvtt", "mov_text", "text"}, track.GetCodec()) {
				selectedSubtitleFound = true
			}
		case pb.StreamKind_STREAM_KIND_AUDIO:
			if opt.AudioStreamIndex != nil && track.GetIndex() == *opt.AudioStreamIndex {
				selectedAudioFound = true
			}
			if !slices.Contains(c.AudioCodecs, track.GetCodec()) {
				audioCompatible = false
			}
		}
	}
	if !selectedAudioFound || !selectedSubtitleFound {
		return opt, false
	}
	if opt.StartPositionMs > 0 && (info.GetDurationMs() <= 0 || opt.StartPositionMs >= info.GetDurationMs()) {
		return opt, false
	}
	if video == nil || video.GetHeight() <= 0 || video.GetCodec() == "" {
		return opt, false
	}
	height := video.GetHeight()
	originalBitrate := float64(0)
	if info.GetDurationMs() > 0 && info.GetSizeBytes() > 0 {
		originalBitrate = float64(info.GetSizeBytes()) * 8000 / float64(info.GetDurationMs())
	}
	withinLimit := height <= c.MaxHeight && (opt.MaxHeight == 0 || height <= opt.MaxHeight) &&
		(opt.MaxBitrate == 0 || originalBitrate > 0 && originalBitrate <= float64(opt.MaxBitrate))
	if opt.StartPositionMs == 0 && opt.AudioStreamIndex == nil && opt.SubtitleStreamIndex == nil && withinLimit && (!video.GetHdr() || c.HDR) && audioCompatible &&
		slices.Contains(c.Containers, info.GetContainer()) && slices.Contains(c.VideoCodecs, video.GetCodec()) {
		opt.Mode = "direct_play"
		opt.MaxHeight = 0
		opt.MaxBitrate = 0
		return opt, true
	}
	// HLS produces SDR video and AAC stereo, tone-mapping HDR input.
	if !processing || !c.HLS || !slices.Contains(c.AudioCodecs, "aac") {
		return opt, false
	}
	// Keep the legacy H.264/MPEG-TS preference. HEVC requires an explicit
	// fragmented-MP4 HLS capability, not just a native HEVC decoder.
	h264 := slices.Contains(c.VideoCodecs, "h264")
	hevc := c.HLSFMP4 && slices.Contains(c.VideoCodecs, "hevc")
	if !h264 && !hevc {
		return opt, false
	}
	// Direct Stream copies video and therefore cannot tone-map HDR.
	if h264 && opt.StartPositionMs == 0 && withinLimit && !video.GetHdr() && video.GetCodec() == "h264" {
		opt.Mode = "direct_stream"
		opt.MaxHeight = 0
		opt.MaxBitrate = 0
		return opt, true
	}
	opt.Mode = "hls"
	opt.VideoCodec = "h264"
	if !h264 {
		opt.VideoCodec = "hevc"
	}
	max := min(c.MaxHeight, int32(1080))
	if opt.MaxHeight > 0 {
		max = min(max, opt.MaxHeight)
	} else {
		max = min(max, int32(720))
	}
	for _, h := range []int32{1080, 720, 480, 360} {
		if h <= max {
			opt.MaxHeight = h
			if opt.MaxBitrate == 0 {
				opt.MaxBitrate = map[int32]int64{360: 800000, 480: 1500000, 720: 3000000, 1080: 6000000}[h]
			}
			return opt, true
		}
	}
	return opt, false
}
