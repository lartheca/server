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
