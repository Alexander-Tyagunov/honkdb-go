package lobsterdb

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"
)

// Info is what the server tells about itself. The names can change until the API contract of the server is final.
type Info struct {
	// Version is the version of the server, such as "0.2.0".
	Version string
	// SchemaChanges has the operations of a write that change the fields or the name of a collection, such as "add_fields". It is
	// empty for a server without them. A later server can have names that this version of the client does not know.
	SchemaChanges []string
	// KeyLife is how long the server keeps the key of a write, see [WithWriteKeys]. It is 0 when the server keeps none.
	KeyLife time.Duration
	// HasMemory is true when the server knows the notes of [Client.Remember] and [Client.Recall].
	HasMemory bool
	// RequestBytes is the most bytes of a request, and LoadBytes of a [Client.Load]. They are 0 when the server does not
	// tell them. A program that divides its data must not guess them.
	RequestBytes, LoadBytes int64
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (i Info) summary() string { return fmt.Sprintf("Info(%d schema changes)", len(i.SchemaChanges)) }

// Format shows only a summary.
func (i Info) Format(f fmt.State, _ rune) { hidden(f, i.summary()) }

// LogValue shows only a summary in log/slog.
func (i Info) LogValue() slog.Value { return slog.StringValue(i.summary()) }

// infoCall is also the question of the write keys.
func infoCall() call {
	return call{
		op: "info", method: http.MethodGet, path: "/v1/info", want: typeJSON, max: maxResponse,
		isRead: true, canRepeat: true,
	}
}

// Info asks the server for its version and what it can do. The client does not call this before another call.
func (c *Client) Info(ctx context.Context) (*Info, error) {
	got, err := c.calls.do(ctx, infoCall())
	if err != nil {
		return nil, err
	}
	life, failed := keyLifeIn(got.body)
	if failed != nil {
		return nil, failed
	}
	var read struct {
		Version string          `json:"version"`
		Changes json.RawMessage `json:"schema_changes"`
		Memory  bool            `json:"memory"`
		Limits  json.RawMessage `json:"limits"`
	}
	if decode("info", got.body, &read) != nil {
		return nil, wrongAnswer("info", got.body)
	}
	most := newLimit("schema changes", maxEntries)
	changes, ok := optionalList(read.Changes, most, readText)
	if !ok || slices.Contains(changes, "") {
		return nil, wrongAnswer("info", got.body, most)
	}
	var limits struct {
		Request int64 `json:"request_bytes"`
		Load    int64 `json:"load_bytes"`
	}
	if read.Limits != nil && !readObject(read.Limits, &limits) || limits.Request < 0 || limits.Load < 0 {
		return nil, wrongAnswer("info", got.body)
	}
	if read.Version == "" {
		return nil, notLobster("info")
	}
	return &Info{read.Version, changes, life, read.Memory, limits.Request, limits.Load, got.requestID()}, nil
}

// keyLifeIn reads how long the server keeps a key, or 0 when it keeps none. It looks at no other member of the answer,
// because another form of one must not stop a write.
func keyLifeIn(body []byte) (time.Duration, *Error) {
	var read struct {
		Keys json.RawMessage `json:"idempotency"`
	}
	if decode("info", body, &read) != nil {
		return 0, wrongAnswer("info", body)
	}
	if read.Keys == nil || string(read.Keys) == "null" {
		return 0, nil
	}
	var keys struct {
		Seconds int64 `json:"seconds"`
	}
	const longest = 365 * 24 * 60 * 60 // More than each real value, and far from the limit of a time.Duration.
	if !readObject(read.Keys, &keys) || keys.Seconds <= 0 {
		return 0, wrongAnswer("info", body)
	}
	return time.Duration(min(keys.Seconds, longest)) * time.Second, nil
}
