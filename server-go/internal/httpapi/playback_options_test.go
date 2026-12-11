package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPlaybackOptions(t *testing.T) {
	cases:=[]struct{body,mode string;height int32;bitrate int64;ok bool}{
		{"","direct_play",0,0,true},
		{`{"mode":"direct_stream"}`,"direct_stream",0,0,true},
		{`{"mode":"direct_stream","max_height":720}`,"",0,0,false},
		{`{"mode":"hls"}`,"hls",720,3000000,true},
		{`{"mode":"hls","max_height":1080}`,"hls",1080,6000000,true},
		{`{"mode":"hls","max_height":480,"max_bitrate_bps":1000000}`,"hls",480,1000000,true},
		{`{"mode":"hls","max_height":2160}`,"",0,0,false},
		{`{"mode":"hls","max_bitrate_bps":99999999}`,"",0,0,false},
		{`{"mode":"direct_play","max_height":720}`,"",0,0,false},
		{`{"path":"/etc/passwd"}`,"",0,0,false},
		{`{} {}`,"",0,0,false},
	}
	for _,tc:=range cases{
		r:=httptest.NewRequest("POST","/playback",strings.NewReader(tc.body))
		w:=httptest.NewRecorder()
		got,ok:=readPlaybackOptions(w,r)
		if ok!=tc.ok{t.Fatalf("%q: success=%v want %v",tc.body,ok,tc.ok)}
		if ok && (got.Mode!=tc.mode || got.MaxHeight!=tc.height || got.MaxBitrate!=tc.bitrate){t.Errorf("%q: unexpected options %+v",tc.body,got)}
		if !ok && w.Code!=400{t.Errorf("%q: status %d",tc.body,w.Code)}
	}
}

func TestPlaybackAudioIndex(t *testing.T) {
    for _, tc := range []struct {
        body string
        ok bool
        want int32
    }{
        {`{"mode":"hls","audio_stream_index":0}`, true, 0},
        {`{"mode":"direct_stream","audio_stream_index":2}`, true, 2},
        {`{"mode":"hls","audio_stream_index":-1}`, false, 0},
        {`{"mode":"hls","audio_stream_index":2147483647}`, false, 0},
        {`{"mode":"direct_play","audio_stream_index":1}`, false, 0},
    } {
        w := httptest.NewRecorder()
        got, ok := readPlaybackOptions(w, httptest.NewRequest("POST", "/playback", strings.NewReader(tc.body)))
        if ok != tc.ok || ok && (got.AudioStreamIndex == nil || *got.AudioStreamIndex != tc.want) {
            t.Fatalf("%s: got %+v, %v", tc.body, got, ok)
        }
    }
}

func TestPlaybackStartPosition(t *testing.T) {
    for _, tc := range []struct {
        body string
        ok bool
        want int64
    }{
        {`{"mode":"hls","start_position_ms":12345}`, true, 12345},
        {`{"mode":"hls","start_position_ms":0}`, true, 0},
        {`{"mode":"hls","start_position_ms":-1}`, false, 0},
        {`{"mode":"direct_stream","start_position_ms":1000}`, false, 0},
        {`{"mode":"direct_play","start_position_ms":1000}`, false, 0},
    } {
        w := httptest.NewRecorder()
        got, ok := readPlaybackOptions(w, httptest.NewRequest("POST", "/playback", strings.NewReader(tc.body)))
        if ok != tc.ok || ok && got.StartPositionMs != tc.want {
            t.Fatalf("%s: got %+v, %v", tc.body, got, ok)
        }
    }
}

func TestPlaybackSubtitleIndex(t *testing.T) {
    for _, tc := range []struct{ body string; ok bool }{
        {`{"mode":"hls","subtitle_stream_index":0}`, true},
        {`{"mode":"direct_stream","subtitle_stream_index":3}`, true},
        {`{"mode":"direct_play","subtitle_stream_index":3}`, false},
        {`{"mode":"hls","subtitle_stream_index":-1}`, false},
        {`{"mode":"hls","subtitle_stream_index":2147483647}`, false},
        {`{"mode":"hls","subtitle_stream_index":3,"start_position_ms":1000}`, true},
    } {
        w := httptest.NewRecorder()
        got, ok := readPlaybackOptions(w, httptest.NewRequest("POST", "/playback", strings.NewReader(tc.body)))
        if ok != tc.ok || ok && got.SubtitleStreamIndex == nil {
            t.Fatalf("%s: got %+v, %v", tc.body, got, ok)
        }
    }
}

func TestAdaptivePlaybackOptions(t *testing.T) {
    for _, tc := range []struct{ body string; ok bool }{
        {`{"mode":"hls","adaptive":true}`, true},
        {`{"mode":"hls","adaptive":true,"video_codec":"h264","max_height":480}`, true},
        {`{"mode":"hls","adaptive":true,"video_codec":"hevc"}`, true},
        {`{"mode":"hls","adaptive":true,"max_height":360}`, false},
        {`{"mode":"hls","adaptive":true,"max_bitrate_bps":1000000}`, false},
        {`{"mode":"direct_stream","adaptive":true}`, false},
        {`{"mode":"hls","adaptive":true,"video_codec":"av1"}`, false},
    } {
        w := httptest.NewRecorder()
        got, ok := readPlaybackOptions(w, httptest.NewRequest("POST", "/playback", strings.NewReader(tc.body)))
        if ok != tc.ok || ok && !got.Adaptive {
            t.Fatalf("%s: got %+v, %v", tc.body, got, ok)
        }
    }
}

func TestBitmapSubtitlePlaybackOptions(t *testing.T) {
    for _, tc := range []struct{ body string; ok bool }{
        {`{"mode":"hls","subtitle_mode":"burn","subtitle_stream_index":0}`, true},
        {`{"mode":"hls","video_codec":"hevc","subtitle_mode":"burn","subtitle_stream_index":4}`, true},
        {`{"mode":"hls","subtitle_mode":"burn"}`, false},
        {`{"mode":"hls","subtitle_mode":"burn","subtitle_stream_index":1,"adaptive":true}`, false},
        {`{"mode":"hls","subtitle_mode":"burn","subtitle_stream_index":1,"start_position_ms":1000}`, false},
        {`{"mode":"direct_stream","subtitle_mode":"burn","subtitle_stream_index":1}`, false},
        {`{"mode":"hls","subtitle_mode":"unknown","subtitle_stream_index":1}`, false},
    } {
        w := httptest.NewRecorder()
        _, ok := readPlaybackOptions(w, httptest.NewRequest("POST", "/playback", strings.NewReader(tc.body)))
        if ok != tc.ok {
            t.Fatalf("%s: got %v; want %v", tc.body, ok, tc.ok)
        }
    }
}
