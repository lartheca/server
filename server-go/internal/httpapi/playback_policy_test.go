package httpapi

import (
	"testing"

	pb "github.com/lartheca/server/server-go/internal/gen/enginev1"
)

func TestChoosePlayback(t *testing.T) {
	cases := []struct {
		name, container, video, audio string
		height int32
		hdr, processing, hls, playerHDR bool
		want string
	}{
		{"native", "mov", "h264", "aac", 1080, false, true, true, false, "direct_play"},
		{"container", "matroska", "h264", "aac", 1080, false, true, true, false, "direct_stream"},
		{"audio", "mov", "h264", "dts", 1080, false, true, true, false, "direct_stream"},
		{"codec", "matroska", "hevc", "aac", 1080, false, true, true, false, "hls"},
		{"resolution", "mov", "h264", "aac", 2160, false, true, true, false, "hls"},
		{"hdr", "matroska", "hevc", "aac", 1080, true, true, true, false, "hls"},
		{"hdr h264 cannot remux", "matroska", "h264", "aac", 1080, true, true, true, false, "hls"},
		{"hdr remux incompatible even with hdr display", "matroska", "h264", "aac", 1080, true, true, true, true, "hls"},
		{"hdr processing disabled", "matroska", "hevc", "aac", 1080, true, false, true, false, ""},
		{"hdr no hls", "matroska", "hevc", "aac", 1080, true, true, false, false, ""},
		{"native hdr", "mov", "h264", "aac", 1080, true, false, false, true, "direct_play"},
		{"disabled", "matroska", "h264", "aac", 1080, false, false, true, false, ""},
		{"no hls", "matroska", "h264", "aac", 1080, false, true, false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opt := playbackOptions{Mode:"auto", Capabilities:&playerCapabilities{
				Containers:[]string{"mov"}, VideoCodecs:[]string{"h264"}, AudioCodecs:[]string{"aac"},
				MaxHeight:1080, HLS:tc.hls, HDR:tc.playerHDR,
			}}
			info := &pb.ProbeResponse{Container:tc.container, Streams:[]*pb.Stream{
				{Kind:pb.StreamKind_STREAM_KIND_VIDEO, Codec:tc.video, Height:tc.height, Hdr:tc.hdr},
				{Kind:pb.StreamKind_STREAM_KIND_AUDIO, Codec:tc.audio},
			}}
			got, ok := choosePlayback(opt,info,tc.processing)
			if ok != (tc.want!="") || ok && got.Mode!=tc.want {
				t.Fatalf("got %s, %v; want %s",got.Mode,ok,tc.want)
			}
			if got.Mode=="hls" && (got.MaxHeight!=720 || got.MaxBitrate!=3000000) {
				t.Fatalf("unexpected default quality: %+v",got)
			}
		})
	}
}

func TestAutoHonorsSelectedAudio(t *testing.T) {
    index := int32(0)
    opt := playbackOptions{Mode: "auto", AudioStreamIndex: &index, Capabilities: &playerCapabilities{
        Containers: []string{"mov"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
        MaxHeight: 1080, HLS: true,
    }}
    info := &pb.ProbeResponse{Container: "mov", Streams: []*pb.Stream{
        {Index: 1, Kind: pb.StreamKind_STREAM_KIND_VIDEO, Codec: "h264", Height: 720},
        {Index: 0, Kind: pb.StreamKind_STREAM_KIND_AUDIO, Codec: "aac"},
    }}
    if got, ok := choosePlayback(opt, info, true); !ok || got.Mode != "direct_stream" {
        t.Fatalf("explicit audio selection must use HLS: %+v, %v", got, ok)
    }
    if _, ok := choosePlayback(opt, info, false); ok {
        t.Fatal("cannot honor selected audio without processing")
    }
    index = 1
    if _, ok := choosePlayback(opt, info, true); ok {
        t.Fatal("video stream cannot be selected as audio")
    }
}

func TestAutoStartPositionRequiresTranscode(t *testing.T) {
    opt := playbackOptions{Mode: "auto", StartPositionMs: 2000, Capabilities: &playerCapabilities{
        Containers: []string{"mov"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
        MaxHeight: 1080, HLS: true,
    }}
    info := &pb.ProbeResponse{Container: "mov", DurationMs: 10000, Streams: []*pb.Stream{
        {Kind: pb.StreamKind_STREAM_KIND_VIDEO, Codec: "h264", Height: 720},
    }}
    if got, ok := choosePlayback(opt, info, true); !ok || got.Mode != "hls" || got.StartPositionMs != 2000 {
        t.Fatalf("offset must be honored by encoded HLS: %+v, %v", got, ok)
    }
    if _, ok := choosePlayback(opt, info, false); ok {
        t.Fatal("cannot honor server-side offset without processing")
    }
    opt.StartPositionMs = 10000
    if _, ok := choosePlayback(opt, info, true); ok {
        t.Fatal("offset at end of source must be rejected")
    }
}

func TestAutoSelectedAudioIsIndependentOfStreamOrder(t *testing.T) {
    index := int32(7)
    opt := playbackOptions{Mode: "auto", AudioStreamIndex: &index, Capabilities: &playerCapabilities{
        Containers: []string{"mov"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}, MaxHeight: 1080, HLS: true,
    }}
    video := &pb.Stream{Index: 1, Kind: pb.StreamKind_STREAM_KIND_VIDEO, Codec: "h264", Height: 720}
    audio := &pb.Stream{Index: 7, Kind: pb.StreamKind_STREAM_KIND_AUDIO, Codec: "aac"}
    for _, streams := range [][]*pb.Stream{{video, audio}, {audio, video}} {
        info := &pb.ProbeResponse{Container: "mov", DurationMs: 10000, Streams: streams}
        if got, ok := choosePlayback(opt, info, true); !ok || got.Mode != "direct_stream" {
            t.Fatalf("valid audio selection depends on stream order: %+v, %v", got, ok)
        }
    }
}

func TestAutoSelectedTextSubtitle(t *testing.T) {
    index := int32(3)
    opt := playbackOptions{Mode: "auto", SubtitleStreamIndex: &index, Capabilities: &playerCapabilities{
        Containers: []string{"mov"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"}, MaxHeight: 1080, HLS: true,
    }}
    subtitle := &pb.Stream{Index: 3, Kind: pb.StreamKind_STREAM_KIND_SUBTITLE, Codec: "subrip"}
    info := &pb.ProbeResponse{Container: "mov", Streams: []*pb.Stream{
        {Index: 0, Kind: pb.StreamKind_STREAM_KIND_VIDEO, Codec: "h264", Height: 720}, subtitle,
    }}
    if got, ok := choosePlayback(opt, info, true); !ok || got.Mode != "direct_stream" {
        t.Fatalf("explicit subtitle must use HLS: %+v, %v", got, ok)
    }
    subtitle.Codec = "hdmv_pgs_subtitle"
    if _, ok := choosePlayback(opt, info, true); ok {
        t.Fatal("bitmap subtitles are not supported")
    }
}

func TestAutoHEVCRequiresExplicitFMP4Capability(t *testing.T) {
    source := &pb.ProbeResponse{Container: "matroska", DurationMs: 10000, Streams: []*pb.Stream{
        {Kind: pb.StreamKind_STREAM_KIND_VIDEO, Codec: "hevc", Height: 1080},
        {Kind: pb.StreamKind_STREAM_KIND_AUDIO, Codec: "aac"},
    }}
    for _, tc := range []struct {
        name string
        codecs []string
        hls, fmp4, processing bool
        want string
    }{
        {"legacy", []string{"h264"}, true, false, true, "h264"},
        {"both prefer h264", []string{"hevc","h264"}, true, true, true, "h264"},
        {"hevc fmp4", []string{"hevc"}, true, true, true, "hevc"},
        {"hevc native only", []string{"hevc"}, true, false, true, ""},
        {"no hls", []string{"hevc"}, false, true, true, ""},
        {"disabled", []string{"hevc"}, true, true, false, ""},
    } {
        t.Run(tc.name, func(t *testing.T) {
            opt := playbackOptions{Mode: "auto", Capabilities: &playerCapabilities{
                Containers: []string{"mov"}, VideoCodecs: tc.codecs, AudioCodecs: []string{"aac"},
                HLS: tc.hls, HLSFMP4: tc.fmp4, MaxHeight: 1080,
            }}
            got, ok := choosePlayback(opt, source, tc.processing)
            if ok != (tc.want != "") || ok && (got.Mode != "hls" || got.VideoCodec != tc.want) {
                t.Fatalf("got %+v, %v; want %q", got, ok, tc.want)
            }
        })
    }
    // A native HEVC file remains directly playable without HLS support.
    opt := playbackOptions{Mode: "auto", Capabilities: &playerCapabilities{
        Containers: []string{"matroska"}, VideoCodecs: []string{"hevc"}, AudioCodecs: []string{"aac"}, MaxHeight: 1080,
    }}
    if got, ok := choosePlayback(opt, source, false); !ok || got.Mode != "direct_play" {
        t.Fatalf("native HEVC should not require fMP4 HLS: %+v, %v", got, ok)
    }
}
