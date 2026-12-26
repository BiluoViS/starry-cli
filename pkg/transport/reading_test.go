package transport

import (
	"encoding/json"
	"testing"
)

func TestReadingResultPageContract(t *testing.T) {
	// Mirror the page tuples exercised by the DSH CatalogReader test.
	for _, tt := range []struct {
		name, page string
		valid      bool
	}{
		{"complete", `{"hasMore":false,"nextCursor":"","endReason":"complete"}`, true},
		{"continuation", `{"hasMore":true,"nextCursor":"next","endReason":"limit"}`, true},
		{"complete with limit reason", `{"hasMore":false,"nextCursor":"","endReason":"limit"}`, false},
		{"continuation with complete reason", `{"hasMore":true,"nextCursor":"next","endReason":"complete"}`, false},
		{"complete with cursor", `{"hasMore":false,"nextCursor":"next","endReason":"complete"}`, false},
		{"continuation without cursor", `{"hasMore":true,"nextCursor":"","endReason":"limit"}`, false},
		{"missing reason", `{"hasMore":false,"nextCursor":""}`, false},
		{"missing boolean", `{"nextCursor":"","endReason":"complete"}`, false},
		{"missing cursor", `{"hasMore":false,"endReason":"complete"}`, false},
		{"null cursor", `{"hasMore":false,"nextCursor":null,"endReason":"complete"}`, false},
		{"string boolean", `{"hasMore":"false","nextCursor":"","endReason":"complete"}`, false},
		{"null page", `null`, false},
		{"missing page", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := `{"items":[]}`
			if tt.page != "" {
				data = `{"items":[],"page":` + tt.page + `}`
			}
			out, err := ReadingResult(json.RawMessage(data), nil)
			if tt.valid {
				if err != nil || string(out["data"].(json.RawMessage)) != data {
					t.Fatalf("response changed: %v, %v", out, err)
				}
			} else if api, ok := err.(*APIError); !ok || api.Code != "invalid_page" || out != nil {
				t.Fatalf("expected invalid_page, got %v, %v", out, err)
			}
		})
	}
}
