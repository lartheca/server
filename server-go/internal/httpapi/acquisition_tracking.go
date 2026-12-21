package httpapi

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type acquisitionQueueRow struct {
	ID                 int64    `json:"id"`
	MovieID            int64    `json:"movieId"`
	SeriesID           int64    `json:"seriesId"`
	DownloadID         string   `json:"downloadId"`
	Status             string   `json:"status"`
	TrackedState       string   `json:"trackedDownloadState"`
	TrackedStateStatus string   `json:"trackedDownloadStatus"`
	Size               *float64 `json:"size"`
	Left               *float64 `json:"sizeleft"`
	ETA                string   `json:"estimatedCompletionTime"`
	TimeLeft           string   `json:"timeleft"`

	StatusMessages []struct {
		Messages []string `json:"messages"`
	} `json:"statusMessages"`
	ErrorMessage string `json:"errorMessage"`
}

func queueState(row acquisitionQueueRow) string {
	switch {
	case row.TrackedState == "importBlocked":
		return "import_blocked"
	case row.Status == "failed" || row.TrackedState == "failed" || row.TrackedState == "failedPending" || row.TrackedStateStatus == "error":
		return "failed"
	case row.TrackedState == "importing" || row.TrackedState == "importPending" || row.TrackedState == "imported" || row.Status == "completed":
		return "importing"
	case row.Status == "paused":
		return "paused"
	case row.Status == "downloadClientUnavailable" || row.Status == "warning" || row.TrackedStateStatus == "warning":
		return "attention"
	case row.Status == "downloading":
		return "downloading"
	case row.Status == "queued" || row.Status == "delay":
		return "queued"
	default:
		return "queue_unknown"
	}
}

// Map provider diagnostics to fixed categories rather than exposing raw
// messages, which may contain local paths, release names or credentials.
func acquisitionWarning(row acquisitionQueueRow) string {
	switch queueState(row) {
	case "attention", "failed", "import_blocked":
	default:
		return ""
	}
	if row.Status == "downloadClientUnavailable" {
		return "client_unavailable"
	}
	messages := []string{row.ErrorMessage}
	for _, group := range row.StatusMessages {
		messages = append(messages, group.Messages...)
	}
	for _, message := range messages {
		m := strings.ToLower(message)
		switch {
		case strings.Contains(m, "no space left") || strings.Contains(m, "not enough free space") || strings.Contains(m, "disk full") || strings.Contains(m, "insufficient disk space"):
			return "storage_full"
		case strings.Contains(m, "permission denied") || strings.Contains(m, "access denied") || strings.Contains(m, "access to the path") && strings.Contains(m, "denied"):
			return "storage_permission"
		case strings.Contains(m, "path does not exist") || strings.Contains(m, "path is not accessible") || strings.Contains(m, "no files found are eligible for import"):
			return "storage_or_import_path"
		case strings.Contains(m, "download client is unavailable") || strings.Contains(m, "unable to connect to download client"):
			return "client_unavailable"
		case strings.Contains(m, "stalled") || strings.Contains(m, "no peers") || strings.Contains(m, "no seeds"):
			return "transfer_stalled"
		}
	}
	return "unknown"
}

// Long sentinel ETAs from download clients are not meaningful predictions.
const maxAcquisitionETA = 7 * 24 * time.Hour

func queueETA(row acquisitionQueueRow, now time.Time) (float64, bool) {
	if end, err := time.Parse(time.RFC3339Nano, row.ETA); err == nil && end.After(now) && end.Sub(now) <= maxAcquisitionETA {
		return end.Sub(now).Seconds(), true
	}
	// .NET TimeSpan format: [days.]hh:mm:ss[.fraction].
	parts := strings.Split(row.TimeLeft, ":")
	if len(parts) != 3 {
		return 0, false
	}
	hours := strings.Split(parts[0], ".")
	h, err := strconv.ParseFloat(hours[len(hours)-1], 64)
	m, errM := strconv.ParseFloat(parts[1], 64)
	sec, errS := strconv.ParseFloat(parts[2], 64)
	if err != nil || errM != nil || errS != nil || h < 0 || m < 0 || m >= 60 || sec < 0 || sec >= 60 {
		return 0, false
	}
	if len(hours) == 2 {
		days, err := strconv.Atoi(hours[0])
		if err != nil || days < 0 {
			return 0, false
		}
		h += float64(days) * 24
	} else if len(hours) != 1 {
		return 0, false
	}
	total := h*3600 + m*60 + sec
	return total, !math.IsNaN(total) && !math.IsInf(total, 0) && total > 0 && total <= maxAcquisitionETA.Seconds()
}

// Only records explicitly associated with this provider entity contribute.
// Series episode rows can share a download; count that transfer only once.
func summarizeAcquisitionQueue(rows []acquisitionQueueRow, service string, id int64, now time.Time) map[string]any {
	out := map[string]any{}
	ranks := map[string]int{"queue_unknown": 1, "queued": 2, "paused": 3, "importing": 4, "downloading": 5, "attention": 6, "import_blocked": 7, "failed": 8}
	state := ""
	warning := ""
	seen := map[string]bool{}
	var size, left, longestETA, estimatedRate float64
	knownSize, knownETA := true, true
	count := 0
	for _, row := range rows {
		if id <= 0 || (service != "radarr" && service != "sonarr") || (service == "radarr" && row.MovieID != id) || (service == "sonarr" && row.SeriesID != id) {
			continue
		}
		next := queueState(row)
		if ranks[next] > ranks[state] {
			state = next
			warning = acquisitionWarning(row)
		} else if next == state && (warning == "" || warning == "unknown") {
			warning = acquisitionWarning(row)
		}
		key := strings.ToLower(strings.TrimSpace(row.DownloadID))
		if key == "" {
			if row.ID <= 0 {
				knownSize, knownETA = false, false
				continue
			}
			key = fmt.Sprintf("queue:%d", row.ID)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		count++
		if row.Size == nil || row.Left == nil || *row.Size <= 0 || *row.Left < 0 || *row.Left > *row.Size {
			knownSize, knownETA = false, false
			continue
		}
		size += *row.Size
		left += *row.Left
		if *row.Left > 0 {
			eta, ok := queueETA(row, now)
			if !ok || next != "downloading" {
				knownETA = false
			} else {
				if eta > longestETA {
					longestETA = eta
				}
				estimatedRate += *row.Left / eta
			}
		}
	}
	if state == "" {
		return out
	}
	out["stage"], out["active_transfers"] = state, count
	if warning != "" {
		out["warning_code"] = warning
	}
	if knownSize && size > 0 {
		out["progress"] = (size - left) / size
		out["size_bytes"], out["remaining_bytes"] = size, left
	}
	if knownETA && longestETA > 0 && state == "downloading" {
		out["eta_seconds"], out["estimated_speed_bytes"] = longestETA, estimatedRate
	}
	return out
}

type acquisitionCommand struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Body   struct {
		MovieIDs []int64 `json:"movieIds"`
		MovieID  int64   `json:"movieId"`
		SeriesID int64   `json:"seriesId"`
	} `json:"body"`
}

func activeAcquisitionSearch(commands []acquisitionCommand, service string, id int64) bool {
	for _, cmd := range commands {
		if cmd.Status != "started" && cmd.Status != "queued" {
			continue
		}
		if service == "sonarr" && cmd.Name == "SeriesSearch" && cmd.Body.SeriesID == id {
			return true
		}
		if service == "radarr" && cmd.Name == "MoviesSearch" {
			if cmd.Body.MovieID == id {
				return true
			}
			for _, movieID := range cmd.Body.MovieIDs {
				if movieID == id {
					return true
				}
			}
		}
	}
	return false
}

func (cfg arrConfig) acquisitionTracking(ctx context.Context, item arrIdentity) map[string]any {
	out := map[string]any{"status": "already_managed", "service": cfg.service, "stage": "tracking_unavailable"}
	hasFile := item.HasFile || item.Statistics.EpisodeFileCount > 0
	if hasFile {
		out["status"] = "file_present"
	}
	field := "movieId"
	if cfg.service == "sonarr" {
		field = "seriesId"
		out["episodes_with_files"] = item.Statistics.EpisodeFileCount
	}
	var rows []acquisitionQueueRow
	if err := cfg.api(ctx, http.MethodGet, "/queue/details", url.Values{field: {strconv.FormatInt(item.ID, 10)}}, nil, &rows); err != nil || rows == nil {
		return out
	}
	for key, value := range summarizeAcquisitionQueue(rows, cfg.service, item.ID, time.Now()) {
		out[key] = value
	}
	if out["stage"] != "tracking_unavailable" {
		return out
	}
	var commands []acquisitionCommand
	if cfg.api(ctx, http.MethodGet, "/command", nil, nil, &commands) == nil && activeAcquisitionSearch(commands, cfg.service, item.ID) {
		out["stage"] = "searching"
	} else if hasFile {
		out["stage"] = "file_present"
	} else {
		// No matching active transfer is not proof that a search found nothing.
		out["stage"] = "waiting"
	}
	return out
}
