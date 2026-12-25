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
	// SchemaChanges has the operations of a write that change the fields of a collection, such as "add_fields". It is
	// empty for a server without them. A later server can have names that this version of the client does not know.
	SchemaChanges []string
	// KeyLife is how long the server keeps the key of a write, see [WithWriteKeys]. It is 0 when the server keeps none.
	KeyLife time.Duration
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
	info, failed := readInfo(got.body)
	if failed != nil {
		return nil, failed
	}
	if info.Version == "" {
		return nil, notLobster("info")
	}
	info.RequestID = got.requestID()
	return info, nil
}

// readInfo accepts an answer without a version, because the write keys do not need it.
func readInfo(body []byte) (*Info, *Error) {
	var read struct {
		Version string          `json:"version"`
		Changes json.RawMessage `json:"schema_changes"`
		Keys    json.RawMessage `json:"idempotency"`
	}
	if decode("info", body, &read) != nil {
		return nil, wrongAnswer("info", body)
	}
	most := newLimit("schema changes", maxEntries)
	changes, ok := optionalList(read.Changes, most, readText)
	if !ok || slices.Contains(changes, "") {
		return nil, wrongAnswer("info", body, most)
	}
	info := &Info{Version: read.Version, SchemaChanges: changes}
	if read.Keys == nil || string(read.Keys) == "null" {
		return info, nil
	}
	var keys struct {
		Seconds int64 `json:"seconds"`
	}
	const longest = 365 * 24 * 60 * 60 // More than each real value, and far from the limit of a time.Duration.
	if !readObject(read.Keys, &keys) || keys.Seconds <= 0 {
		return nil, wrongAnswer("info", body)
	}
	info.KeyLife = time.Duration(min(keys.Seconds, longest)) * time.Second
	return info, nil
}
