package lobsterdb

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestInfo(t *testing.T) {
	answer, status := "", 200
	var paths []string
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if status != 200 {
			w.Header().Set("Lobster-Api-Version", "1")
			w.WriteHeader(status)
		}
		answerJSON(w, answer)
	})
	client := newClient(t, server.URL)
	for text, want := range map[string]Info{
		`{"version":"0.2.0"}`: {Version: "0.2.0"},
		`{"version":"0.3.0","idempotency":null,"schema_changes":[],"new":{"a":1}}`: {Version: "0.3.0"},
		`{"version":"1","limits":{"request_bytes":4194304,"load_bytes":268435456,"new":1}}`: {
			Version: "1", RequestBytes: 4 << 20, LoadBytes: 256 << 20,
		},
		`{"version":"1","idempotency":{"seconds":3600,"new":1},"schema_changes":["add_fields","new"]}`: {
			Version: "1", KeyLife: time.Hour, SchemaChanges: []string{"add_fields", "new"},
		},
	} {
		answer = text
		got, err := client.Info(t.Context())
		if err != nil || got.Version != want.Version || got.KeyLife != want.KeyLife || got.RequestID == "" ||
			got.RequestBytes != want.RequestBytes || got.LoadBytes != want.LoadBytes || got.SchemaChanges == nil || !slices.Equal(got.SchemaChanges, want.SchemaChanges) {
			t.Errorf("%s: %v, %v", text, got, err)
		}
	}
	for _, answer = range []string{
		`{}`, `[]`, `{"version":1}`, `{"version":""}`, `{"version":"1","schema_changes":null}`, `{"version":"1","schema_changes":"a"}`,
		`{"version":"1","schema_changes":[1]}`, `{"version":"1","schema_changes":[""]}`, `{"version":"1","idempotency":1}`,
		`{"version":"1","version":"2"}`, `{"version":"1","limits":[]}`, `{"version":"1","limits":{"load_bytes":-1}}`,
	} {
		_, err := client.Info(t.Context())
		checkError(t, answer, err, ErrProtocol)
	}
	answer, status = `{"error":{"code":"forbidden"}}`, 403
	_, err := client.Info(t.Context())
	checkCode(t, "not permitted", err, ErrAuth, "forbidden")

	// The client asks nothing before it adds a field.
	paths, answer, status = nil, savedAnswer, 200
	if _, err = client.Write(t.Context(), []Change{addNote()}, nil); err != nil || !slices.Equal(paths, []string{"/v1/write"}) {
		t.Errorf("sent %v, %v", paths, err)
	}
}
