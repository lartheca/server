package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAcquisitionTrackingScopedQueue(t *testing.T) {
	var rows []acquisitionQueueRow
	if err := json.Unmarshal([]byte(`[
		{"id":1,"movieId":42,"status":"downloading","size":1000,"sizeleft":250,"timeleft":"00:00:10"},
		{"id":2,"movieId":99,"status":"failed","size":1000,"sizeleft":1000}
	]`), &rows); err != nil {
		t.Fatal(err)
	}
	out := summarizeAcquisitionQueue(rows, "radarr", 42, time.Now())
	if out["stage"] != "downloading" || out["progress"] != 0.75 || out["active_transfers"] != 1 ||
		out["estimated_speed_bytes"] != float64(25) || out["eta_seconds"] != float64(10) {
		t.Fatalf("unexpected tracking: %+v", out)
	}
	if len(summarizeAcquisitionQueue(rows, "radarr", 100, time.Now())) != 0 {
		t.Fatal("unrelated transfers leaked")
	}
}

func TestAcquisitionTrackingDeduplicatesSeriesAndReportsImportBlock(t *testing.T) {
	var rows []acquisitionQueueRow
	if err := json.Unmarshal([]byte(`[
		{"id":1,"seriesId":42,"downloadId":"HASH","status":"completed","trackedDownloadState":"importBlocked","trackedDownloadStatus":"error","size":1000,"sizeleft":0},
		{"id":2,"seriesId":42,"downloadId":"hash","status":"completed","size":1000,"sizeleft":0}
	]`), &rows); err != nil {
		t.Fatal(err)
	}
	out := summarizeAcquisitionQueue(rows, "sonarr", 42, time.Now())
	if out["stage"] != "import_blocked" || out["progress"] != float64(1) ||
		out["size_bytes"] != float64(1000) || out["active_transfers"] != 1 {
		t.Fatalf("unexpected series tracking: %+v", out)
	}
	if _, ok := out["eta_seconds"]; ok {
		t.Fatal("import delay must not be presented as a download ETA")
	}
}

func TestAcquisitionTrackingSearchAndWaiting(t *testing.T) {
	searching := true
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("tracking attempted a mutation")
		}
		switch r.URL.Path {
		case "/api/v3/queue/details":
			if r.URL.Query().Get("movieId") != "42" {
				t.Error("missing scoped movie query")
			}
			_, _ = w.Write([]byte("[]"))
		case "/api/v3/command":
			if searching {
				_, _ = w.Write([]byte(`[{"name":"MoviesSearch","status":"started","body":{"movieIds":[42]}}]`))
			} else {
				_, _ = w.Write([]byte(`[{"name":"MoviesSearch","status":"started","body":{"movieIds":[99]}}]`))
			}
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	cfg, err := (integrationInput{URL: upstream.URL, Credential: "test-key"}).config("radarr")
	if err != nil {
		t.Fatal(err)
	}
	item := arrIdentity{ID: 42}
	if out := cfg.acquisitionTracking(context.Background(), item); out["stage"] != "searching" {
		t.Fatalf("search status: %+v", out)
	}
	searching = false
	if out := cfg.acquisitionTracking(context.Background(), item); out["stage"] != "waiting" {
		t.Fatalf("unrelated search: %+v", out)
	}
	item.HasFile = true
	if out := cfg.acquisitionTracking(context.Background(), item); out["stage"] != "file_present" || out["status"] != "file_present" {
		t.Fatalf("import status: %+v", out)
	}
}

func TestAcquisitionETARejectsSentinels(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for _, row := range []acquisitionQueueRow{
		{ETA: now.Add(351 * 24 * time.Hour).Format(time.RFC3339)},
		{TimeLeft: "351.00:00:00"},
		{TimeLeft: "00:00:NaN"},
		{TimeLeft: "00:00:00"},
	} {
		if _, ok := queueETA(row, now); ok {
			t.Fatalf("invalid ETA accepted: %+v", row)
		}
	}
	row := acquisitionQueueRow{ETA: now.Add(351 * 24 * time.Hour).Format(time.RFC3339), TimeLeft: "01:02:03"}
	if seconds, ok := queueETA(row, now); !ok || seconds != 3723 {
		t.Fatalf("valid fallback ETA lost: %v, %v", seconds, ok)
	}
}

func TestAcquisitionWarningIsScopedAndSanitized(t *testing.T) {
	var rows []acquisitionQueueRow
	if err := json.Unmarshal([]byte(`[
		{"id":1,"movieId":42,"status":"warning","size":1000,"sizeleft":1000,"statusMessages":[{"messages":["Permission denied: /private/secret"]}]},
		{"id":2,"movieId":99,"status":"warning","errorMessage":"No space left"}
	]`), &rows); err != nil {
		t.Fatal(err)
	}
	out := summarizeAcquisitionQueue(rows, "radarr", 42, time.Now())
	if out["warning_code"] != "storage_permission" {
		t.Fatalf("unexpected warning: %+v", out)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "/private/secret") {
		t.Fatal("private provider message leaked")
	}
	rows[0].StatusMessages = nil
	if got := acquisitionWarning(rows[0]); got != "unknown" {
		t.Fatalf("unexpected fallback: %s", got)
	}
}
