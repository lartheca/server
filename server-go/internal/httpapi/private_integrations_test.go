package httpapi

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPrivateIntegrationConnectionOnly(t *testing.T) {
	in := integrationInput{URL: "http://127.0.0.1:6969", Credential: "test-key"}
	cfg, err := in.config("whisparr")
	if err != nil || cfg.canRequest() {
		t.Fatalf("private connection must not allow requests: %v", err)
	}
	in.EnableRequests = true
	if _, err := in.config("whisparr"); err == nil {
		t.Fatal("private acquisition unexpectedly enabled")
	}
	if acquisitionService("scene") != "" || acquisitionService("adult") != "" {
		t.Fatal("private content routed to an ordinary acquisition service")
	}
	req, err := providerCheckRequest(context.Background(), "stashdb", "test-key")
	if err != nil {
		t.Fatal(err)
	}
	if req.Method != http.MethodPost || req.URL.String() != "https://stashdb.org/graphql" || req.Header.Get("ApiKey") != "test-key" {
		t.Fatal("invalid fixed StashDB connection test")
	}
	body, err := io.ReadAll(req.Body)
	if err != nil || !strings.Contains(string(body), "version { __typename }") {
		t.Fatal("unexpected connection test query")
	}
}
