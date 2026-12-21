package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

var libraryID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// receiver never trusts paths or library IDs supplied by a webhook.
type receiver struct {
	secret  [32]byte
	routes  map[string]string
	enqueue func(string)
}

func (h receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, ok := h.routes[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	values := r.Header.Values("X-Lartheca-Webhook-Token")
	if len(values) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	supplied := sha256.Sum256([]byte(values[0]))
	if subtle.ConstantTimeCompare(supplied[:], h.secret[:]) != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 65536))
	if err != nil {
		http.Error(w, "invalid body", http.StatusRequestEntityTooLarge)
		return
	}
	var event struct {
		EventType string `json:"eventType"`
	}
	if err := json.Unmarshal(body, &event); err != nil || event.EventType == "" {
		http.Error(w, "invalid event", http.StatusBadRequest)
		return
	}
	switch event.EventType {
	case "Test":
		w.WriteHeader(http.StatusNoContent)
	case "Download", "Rename", "MovieFileDelete", "EpisodeFileDelete", "MovieDelete", "SeriesDelete":
		h.enqueue(id)
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func scanLibrary(socket, id string) error {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ctx, cancel := context.WithTimeout(context.Background(), 31*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://operator/libraries/"+url.PathEscape(id)+"/scan", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(data) > 65536 {
		return errors.New("invalid operator response")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("operator scan returned %d", resp.StatusCode)
	}
	var report struct {
		Errors *int `json:"errors"`
	}
	if json.Unmarshal(data, &report) != nil || report.Errors == nil || *report.Errors != 0 {
		return errors.New("operator scan incomplete")
	}
	return nil
}

// One bounded pending signal per library. A signal arriving during a scan
// schedules another pass; failures retry while this process remains running.
func queues(routes map[string]string, scan func(string) error) map[string]chan struct{} {
	out := map[string]chan struct{}{}
	for _, id := range routes {
		if _, ok := out[id]; ok {
			continue
		}
		ch := make(chan struct{}, 1)
		out[id] = ch
		go func(id string, ch <-chan struct{}) {
			for range ch {
				for {
					if err := scan(id); err != nil {
						log.Printf("scan %s failed: %v; retrying", id, err)
						time.Sleep(30 * time.Second)
						continue
					}
					log.Printf("scan %s completed", id)
					break
				}
			}
		}(id, ch)
	}
	return out
}

func loopbackAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func readSecret(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("token file must be private and regular")
	}
	data, err := io.ReadAll(io.LimitReader(f, 258))
	if err != nil {
		return "", err
	}
	if len(data) > 257 {
		return "", errors.New("token file too large")
	}
	token := strings.TrimSpace(string(data))
	if len(token) < 32 || len(token) > 256 {
		return "", errors.New("token must be 32 to 256 printable ASCII characters")
	}
	for _, c := range token {
		if c < 33 || c > 126 {
			return "", errors.New("token must be printable ASCII without spaces")
		}
	}
	return token, nil
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:9191", "loopback listener")
	socket := flag.String("socket", "", "operator Unix socket")
	tokenFile := flag.String("token-file", "", "private token file")
	radarr := flag.String("radarr-library", "", "Radarr library ID")
	sonarr := flag.String("sonarr-library", "", "Sonarr library ID")
	flag.Parse()
	if !loopbackAddress(*listen) {
		return errors.New("listener must use a loopback IP")
	}
	if *socket == "" || *tokenFile == "" {
		return errors.New("socket and token-file are required")
	}
	routes := map[string]string{}
	for path, id := range map[string]string{"/radarr": *radarr, "/sonarr": *sonarr} {
		if id == "" {
			continue
		}
		if !libraryID.MatchString(id) {
			return errors.New("invalid library ID")
		}
		routes[path] = id
	}
	if len(routes) == 0 {
		return errors.New("at least one library ID is required")
	}
	token, err := readSecret(*tokenFile)
	if err != nil {
		return err
	}
	pending := queues(routes, func(id string) error { return scanLibrary(*socket, id) })
	h := receiver{secret: sha256.Sum256([]byte(token)), routes: routes, enqueue: func(id string) {
		select {
		case pending[id] <- struct{}{}:
		default:
		}
	}}
	srv := &http.Server{Addr: *listen, Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	log.Printf("webhook listener on %s", *listen)
	return srv.ListenAndServe()
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
