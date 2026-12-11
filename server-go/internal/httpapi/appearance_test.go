package httpapi

import (
	"encoding/json"
	"testing"
)

func TestValidateAppearance(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		valid bool
	}{
		{"default", `{"schema_version":1,"revision":0,"name":"Lartheca"}`, true},
		{"custom", `{"schema_version":1,"revision":4,"name":"Cinema","primary":"#FF0022","navigation":"left","button_shape":"pill","text_scale":1.2,"universe_order":["movies","books"]}`, true},
		{"unknown", `{"schema_version":1,"revision":0,"name":"Cinema","script":"bad"}`, false},
		{"version", `{"schema_version":2,"revision":0,"name":"Cinema"}`, false},
		{"negative revision", `{"schema_version":1,"revision":-1,"name":"Cinema"}`, false},
		{"fractional revision", `{"schema_version":1,"revision":1.5,"name":"Cinema"}`, false},
		{"blank name", `{"schema_version":1,"revision":0,"name":" "}`, false},
		{"color", `{"schema_version":1,"revision":0,"name":"Cinema","primary":"red"}`, false},
		{"navigation", `{"schema_version":1,"revision":0,"name":"Cinema","navigation":"floating"}`, false},
		{"duplicate universe", `{"schema_version":1,"revision":0,"name":"Cinema","universe_order":["movies","movies"]}`, false},
		{"asset identifier", `{"schema_version":1,"revision":0,"name":"Cinema","logo_asset":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`, true},
		{"invalid asset identifier", `{"schema_version":1,"revision":0,"name":"Cinema","logo_asset":"https://example.com/logo.png"}`, false},
		{"null asset", `{"schema_version":1,"revision":0,"name":"Cinema","logo_asset":null}`, true},
		{"boolean type", `{"schema_version":1,"revision":0,"name":"Cinema","show_hero":"true"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal([]byte(tt.body), &doc); err != nil {
				t.Fatal(err)
			}
			_, valid := validateAppearance(doc)
			if valid != tt.valid {
				t.Fatalf("valid = %v, want %v", valid, tt.valid)
			}
		})
	}
}
