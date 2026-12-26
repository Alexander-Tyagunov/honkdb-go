package lobsterdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
)

// This file is about [Client.Load]. The server says that labels and the new collection of a load are a draft.

const (
	typeLines = "application/x-ndjson"
	// maxLoad is the most that a server of any size takes. The limit of a server is in [Info.LoadBytes].
	maxLoad = 256 << 20
)

// RecordRef is the value of a link to a new record of the same load. Make it with [Ref].
type RecordRef struct{ label string }

// Ref links to the record that an earlier insert of the same [Client.Load] made with this label, see [Change.Ref].
func Ref(label string) RecordRef { return RecordRef{label} }

func (r RecordRef) summary() string { return "RecordRef" }

// Format hides the label.
func (r RecordRef) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides it in log/slog.
func (r RecordRef) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// Ref returns the insert with a label for its new record, for [Client.Load]. A label has 1 to 64 of the characters A-Z,
// a-z, 0-9, _ and -.
func (c Change) Ref(label string) Change { return c.with("ref", label) }

// LoadOption is an optional part of a load.
type LoadOption func(head map[string]any) error

// LoadReason tells others in the history why the load was made.
func LoadReason(reason string) LoadOption {
	return func(head map[string]any) error {
		if reason != "" {
			head["reason"] = reason
		}
		return nil
	}
}

// LoadCreate makes a new collection in the transaction of the load. definition has the members of the operation
// create_collection. The client refuses an empty one, because the records must not go into an old collection.
func LoadCreate(definition map[string]any) LoadOption {
	return func(head map[string]any) error {
		if len(definition) == 0 {
			return refuse("the definition of a new collection must not be empty. Without a new one, leave it out")
		}
		// It has the checks of the operation. Its name is the only other member.
		encoded, err := encodeChange(Operation("create_collection", definition))
		delete(encoded, "op")
		head["create"] = encoded
		return err
	}
}

// LoadRefs has the ids of the labels of a load. The zero value is "not told".
type LoadRefs struct {
	ids    map[string]int64
	isTold bool
}

// Get returns the id of each label. A label that is missing in the map has a record that the token cannot read. When
// isTold is false, the server did not tell the ids. In both cases the records are saved.
func (r LoadRefs) Get() (ids map[string]int64, isTold bool) { return r.ids, r.isTold }

func (r LoadRefs) summary() string {
	if !r.isTold {
		return "LoadRefs(not told)"
	}
	return fmt.Sprintf("LoadRefs(%d)", len(r.ids))
}

// Format hides the labels.
func (r LoadRefs) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the labels in log/slog.
func (r LoadRefs) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// MarshalJSON writes the ids. null is for "not told".
func (r LoadRefs) MarshalJSON() ([]byte, error) { return json.Marshal(r.ids) }

// LoadResult is the answer to a load that is on the disk.
type LoadResult struct {
	// Change is the number in the history, as [WriteResult.Change].
	Change                     int64
	Inserted, Updated, Deleted int64
	// Refs has the ids of the labels. It is "not told" in a repeated answer to a load with labels.
	Refs LoadRefs
	// Replayed is true when the server repeats the answer to an earlier try, see [WithWriteKeys].
	Replayed bool
	// Other has the members of the answer that this version of the client does not read.
	Other map[string]json.RawMessage
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (r LoadResult) summary() string {
	return fmt.Sprintf("LoadResult(%d inserted, %d updated, %d deleted)", r.Inserted, r.Updated, r.Deleted)
}

// Format hides the labels.
func (r LoadResult) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the labels in log/slog.
func (r LoadResult) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// LoadDryRun is the answer of [Client.DryRunLoad].
type LoadDryRun struct {
	Inserted, Updated, Deleted int64
	// RolesChanged has the roles of the database that change with the new collection. Only a token with the role admin
	// gets it.
	RolesChanged ToldList[string]
	// Other has the members of the answer that this version of the client does not read.
	Other map[string]json.RawMessage
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (r LoadDryRun) summary() string {
	return fmt.Sprintf("LoadDryRun(%d inserts, %d updates, %d deletes)", r.Inserted, r.Updated, r.Deleted)
}

// Format hides the names of the roles.
func (r LoadDryRun) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides them in log/slog.
func (r LoadDryRun) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// Load saves many inserts, updates and deletes in one transaction: all of them, or none. The most bytes of a load are in
// [Info.LoadBytes]. [Error.Position] is the line of a wrong change. The first change is in line 2.
//
// After [ErrUnknownOutcome], look at what is saved before you send the load again.
func (c *Client) Load(ctx context.Context, changes []Change, options ...LoadOption) (*LoadResult, error) {
	call := call{op: "load", start: c.calls.set.now()}
	sent, err := prepareLoad(&call, changes, options, false)
	if err != nil {
		return nil, err
	}
	got, failed := c.calls.write(ctx, call)
	if failed != nil {
		return nil, failed
	}
	return written(call.op, got.body, func() (*LoadResult, bool) {
		var answer loadAnswer
		if decode(call.op, got.body, &answer) != nil || !answer.Committed || answer.DryRun || answer.Change < 0 ||
			!answer.fits(sent) {
			return nil, false
		}
		refs, ok := readRefs(answer.Refs, sent.labels, got.isReplayed || answer.IsComplete != nil && !*answer.IsComplete)
		return &LoadResult{
			answer.Change, sent.inserts, sent.updates, sent.deletes, refs, got.isReplayed,
			otherMembers(got.body, &answer), got.requestID(),
		}, ok
	})
}

// DryRunLoad checks a load and saves nothing.
func (c *Client) DryRunLoad(ctx context.Context, changes []Change, options ...LoadOption) (*LoadDryRun, error) {
	call := call{op: "dry run of a load", isRead: true}
	sent, err := prepareLoad(&call, changes, options, true)
	if err != nil {
		return nil, err
	}
	got, err := c.calls.do(ctx, call)
	if err != nil {
		return nil, err
	}
	var answer loadAnswer
	if decode(call.op, got.body, &answer) != nil || answer.Committed || !answer.DryRun {
		// Without a clear word that this was a dry run, nothing shows that the changes were not saved.
		return nil, unknown(wrongAnswer(call.op, got.body))
	}
	most := newLimit("roles", maxEntries)
	roles, ok := toldTexts(answer.Roles, most)
	if !ok || !answer.fits(sent) {
		return nil, wrongAnswer(call.op, got.body, most)
	}
	return &LoadDryRun{
		sent.inserts, sent.updates, sent.deletes, roles, otherMembers(got.body, &answer), got.requestID(),
	}, nil
}

// loadAnswer is the answer to a load or to its dry run.
type loadAnswer struct {
	Committed  bool            `json:"committed"`
	DryRun     bool            `json:"dry_run"`
	Change     int64           `json:"change"`
	Inserted   *int64          `json:"inserted"`
	Updated    *int64          `json:"updated"`
	Deleted    *int64          `json:"deleted"`
	Refs       json.RawMessage `json:"refs"`
	IsComplete *bool           `json:"refs_complete"`
	Roles      json.RawMessage `json:"roles_changed"`
}

// fits tells if the server counted the changes that were sent.
func (a loadAnswer) fits(sent sentLoad) bool {
	return a.Inserted != nil && a.Updated != nil && a.Deleted != nil &&
		*a.Inserted == sent.inserts && *a.Updated == sent.updates && *a.Deleted == sent.deletes
}

// sentLoad is what the reader must know about a load.
type sentLoad struct {
	inserts, updates, deletes int64
	labels                    map[string]bool
}

// prepareLoad writes the body: a line for the head, and one for each change.
func prepareLoad(call *call, changes []Change, options []LoadOption, isDryRun bool) (sent sentLoad, err error) {
	head := map[string]any{}
	if isDryRun {
		head["dry_run"] = true
	}
	for _, option := range options {
		if err := option(head); err != nil {
			return sent, err
		}
	}
	if call.body, err = appendLine(nil, head); err != nil {
		return sent, err
	}
	sent.labels = map[string]bool{}
	for i, change := range changes {
		line, err := encodeChange(change)
		if err == nil {
			call.body, err = appendLine(call.body, line)
		}
		var wrong *Error
		if errors.As(err, &wrong) {
			return sent, refuse(fmt.Sprintf("change %d: %s", i+1, wrong.reason))
		}
		switch change.op {
		case "insert":
			sent.inserts++
			if label, ok := textOf(line["ref"]); ok {
				sent.labels[label] = true
			}
		case "update":
			sent.updates++
		case "delete":
			sent.deletes++
		}
	}
	call.method, call.path, call.sends, call.want = http.MethodPost, "/v1/load", typeLines, typeJSON
	call.max, call.isFile = maxResponse, true
	return sent, nil
}

// appendLine writes a value as one line.
func appendLine(body []byte, value map[string]any) ([]byte, error) {
	if !isText(value) {
		return nil, refuse("a text is not valid UTF-8")
	}
	start := len(body)
	body, err := appendJSON(body, value)
	if err != nil {
		// The error of the library can have a part of a value.
		return nil, refuse("the change is not valid JSON")
	}
	line := body[start:]
	if !isShallow(line, maxRequestDepth) {
		return nil, refuse("a value has too many levels")
	}
	// A json.RawMessage keeps its line breaks. They are only between its parts, because a text in JSON cannot have one. In a
	// load, the rest would be a change of its own.
	for i, c := range line {
		if c == '\n' || c == '\r' {
			line[i] = ' '
		}
	}
	if len(body) >= maxLoad {
		return nil, refuse("a load can have at most 256 MiB")
	}
	return append(body, '\n'), nil
}

// textOf returns the text of a value of encodeValue.
func textOf(value any) (string, bool) {
	if raw, isRaw := value.(json.RawMessage); isRaw {
		at := afterSpace(raw, 0)
		return readText(raw[at:endOf(raw, at)])
	}
	text, ok := value.(string)
	return text, ok
}

// readRefs reads the ids of the labels. A repeated answer has none, and the server does not always tell them.
func readRefs(raw []byte, labels map[string]bool, isUntold bool) (LoadRefs, bool) {
	if len(labels) > 0 && (raw == nil || isUntold) {
		return LoadRefs{}, true
	}
	refs := LoadRefs{map[string]int64{}, true}
	if raw == nil {
		return refs, true
	}
	ok := raw[0] == '{' && members(raw, func(label string, value []byte) bool {
		id, ok := readID(value)
		_, isTwice := refs.ids[label]
		refs.ids[label] = id
		return ok && !isTwice && labels[label]
	})
	return refs, ok
}
