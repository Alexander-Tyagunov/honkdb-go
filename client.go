// Package honkdb is the client for a HonkDB server. It uses only the standard library.
//
//	db, err := honkdb.New("https://db.example.com", os.Getenv("HONK_TOKEN"))
//	result, err := db.Query(ctx, honkdb.Query{Text: "orders | sort -total | take 10"})
//
// A [Client] is safe for many goroutines. Make one, and use it for the life of the program.
//
// The client repeats a read after a broken connection or a busy server. It does not repeat a write:
// when the answer to a write is lost, the error is [ErrUnknownOutcome]. [WithWriteKeys] changes this.
//
// It connects only to the given address, uses no proxy, follows no redirect and always checks the
// certificate. Plain http works only for this computer.
package honkdb

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	maxRequest     = 4 << 20
	maxResponse    = 17 << 20 // The server stops at 16 MiB.
	maxFile        = 25 << 20
	connectTimeout = 5 * time.Second
	// The server gives a query 30 s, and can wait 10 s for a place before it.
	callTimeout = 40 * time.Second
	// The server gives the bytes of a file 120 s.
	fileTimeout = 150 * time.Second

	typeJSON = "application/json"
	typeFile = "application/octet-stream"
	typeText = "text/plain"
)

// Client talks to one server.
type Client struct{ calls *transport }

// Format hides the address and the token for each verb.
func (c *Client) Format(f fmt.State, _ rune) { hidden(f, "honkdb.Client") }

// LogValue hides them in log/slog.
func (c *Client) LogValue() slog.Value { return slog.StringValue("honkdb.Client") }

type settings struct {
	connect, call, file, export time.Duration
	roots                       *x509.CertPool
	reuse, writeKeys            bool
	now                         func() moment
}

// Option changes a setting of a new [Client].
type Option func(*settings) error

// WithTimeout sets the time for each call, with its repetitions. The usual time is 40 s, and 150 s for
// a file. A context can make it shorter.
func WithTimeout(d time.Duration) Option {
	return func(s *settings) error {
		if d <= 0 {
			return refuseConfig("the timeout must be more than 0")
		}
		s.call, s.file = d, d
		return nil
	}
}

// WithConnectTimeout sets the time for a connection, and again for its TLS handshake. The usual time
// is 5 s.
func WithConnectTimeout(d time.Duration) Option {
	return func(s *settings) error {
		if d <= 0 {
			return refuseConfig("the timeout must be more than 0")
		}
		s.connect = d
		return nil
	}
}

// WithRootCAs trusts only the certificate authorities in this PEM text, and not those of the system.
// Use it for a server with a private certificate.
func WithRootCAs(pem []byte) Option {
	return func(s *settings) error {
		s.roots = x509.NewCertPool()
		if !s.roots.AppendCertsFromPEM(pem) {
			return refuseConfig("the PEM text has no certificate")
		}
		return nil
	}
}

// WithReuseConnections tells if a later call can use the connection of an earlier one. The default is true.
// With false, each request gets a new connection, and calls take longer. Use false for a client shared by
// several users behind a proxy.
func WithReuseConnections(reuse bool) Option {
	return func(s *settings) error {
		s.reuse = reuse
		return nil
	}
}

// WithWriteKeys tells if [Client.Write] and [Client.Edit] can send a write again after a lost answer. The default is
// false. With true, each write has a random key, and the server saves the changes of one key only one time. Before the
// first write, and then after 10 minutes, the client asks the server if it keeps keys. When it does not, the client
// sends no key and does not repeat a write.
//
// All servers behind the address must have the same database, and not copies of it. [ErrUnknownOutcome] stays possible.
func WithWriteKeys(use bool) Option {
	return func(s *settings) error {
		s.writeKeys = use
		return nil
	}
}

// New makes a client. It does not connect yet. The address is https://HOST[:PORT], or http:// with
// 127.0.0.1 or [::1]. The client connects to localhost as 127.0.0.1, never ::1.
func New(address, token string, options ...Option) (*Client, error) {
	scheme, host, err := parseAddress(address)
	if err != nil {
		return nil, err
	}
	if err := checkToken(token); err != nil {
		return nil, err
	}
	set := settings{
		connect: connectTimeout, call: callTimeout, file: fileTimeout, export: exportTime,
		reuse: true, writeKeys: usesWriteKeys, now: thisMoment,
	}
	for _, option := range options {
		if err := option(&set); err != nil {
			return nil, err
		}
	}
	return &Client{newTransport(scheme, host, token, set)}, nil
}

// Close closes the connections that no call uses.
func (c *Client) Close() { c.calls.http.CloseIdleConnections() }

// Describe returns the collections and their fields as text for people and agents.
func (c *Client) Describe(ctx context.Context) (string, error) {
	answer, err := c.calls.do(ctx, call{
		op: "describe", method: http.MethodGet, path: "/v1/describe", want: typeText,
		max: maxResponse, isRead: true, canRepeat: true,
	})
	return string(answer.body), err
}

// Query runs a query.
func (c *Client) Query(ctx context.Context, query Query) (*Result, error) {
	request, err := queryRequest(query)
	if err != nil {
		return nil, err
	}
	_, result, err := c.query(ctx, request)
	return result, err
}

func queryRequest(query Query) (map[string]any, error) {
	if query.MaxRows < 0 {
		return nil, refuse("MaxRows must not be negative")
	}
	request := map[string]any{"query": query.Text}
	if len(query.Params) > 0 {
		params, err := encodeParams(query.Params)
		if err != nil {
			return nil, err
		}
		request["params"] = params
	}
	if query.MaxRows > 0 {
		request["max_rows"] = query.MaxRows
	}
	if query.Zone != "" {
		request["zone"] = query.Zone
	}
	return request, nil
}

func (c *Client) query(ctx context.Context, request map[string]any) (answer, *Result, error) {
	got, err := c.postJSON(ctx, call{
		op: "query", path: "/v1/query", isRead: true, canRepeat: true,
	}, request)
	if err != nil {
		return answer{}, nil, err
	}
	result, err := decodeResult(got.body)
	if err != nil {
		return answer{}, nil, err
	}
	result.RequestID = got.requestID()
	return got, result, nil
}

// Write saves all changes, or none of them. It returns when they are on the disk. options can be nil.
func (c *Client) Write(
	ctx context.Context, changes []Change, options *WriteOptions,
) (*WriteResult, error) {
	return c.write(ctx, call{op: "write", start: c.calls.set.now()}, changes, options)
}

// write is Write for a call with its own name and start.
func (c *Client) write(
	ctx context.Context, call call, changes []Change, options *WriteOptions,
) (*WriteResult, error) {
	request, err := writeRequest(changes, options, false)
	if err != nil {
		return nil, err
	}
	call.path = "/v1/write"
	prepared, err := jsonCall(call, request)
	if err != nil {
		return nil, err
	}
	// The caller can change the list while the call runs.
	sent := askedBy(changes)
	got, failed := c.calls.write(ctx, prepared)
	if failed != nil {
		return nil, failed
	}
	fields := newFieldLimit()
	return written(call.op, got.body, func() (*WriteResult, bool) {
		return readSaved(got, sent, fields)
	}, fields)
}

// written reads the answer to a write that was sent. A defect in the reader must not hide that the changes can be
// saved, so this function also makes an error of a panic. The value of the panic can have a part of the answer.
func written[T any](op string, body []byte, read func() (T, bool), limits ...*limit) (got T, err error) {
	defer func() {
		if recover() != nil {
			var nothing T
			got, err = nothing, unknown(protocolError(op, "the client failed with the answer"))
		}
	}()
	got, ok := read()
	if !ok {
		var nothing T
		return nothing, unknown(wrongAnswer(op, body, limits...))
	}
	return got, nil
}

// readSaved reads the answer to a write.
func readSaved(got answer, sent asked, fields *limit) (*WriteResult, bool) {
	var answer struct {
		Committed   bool            `json:"committed"`
		InsertedIDs json.RawMessage `json:"inserted_ids"`
		Change      int64           `json:"change"`
		Types       json.RawMessage `json:"types"`
		Defaults    json.RawMessage `json:"defaults"`
		IsComplete  *bool           `json:"defaults_complete"`
		Triggers    json.RawMessage `json:"triggers"`
		AddedFields json.RawMessage `json:"added_fields"`
		SecondLinks json.RawMessage `json:"second_links"`
		Renamed     json.RawMessage `json:"renamed"`
		SchemaKept  bool            `json:"schema_kept"`
		Note        string          `json:"note"`
		Notes       json.RawMessage `json:"notes"`
		Content     json.RawMessage `json:"content"`
	}
	if decode("write", got.body, &answer) != nil || !answer.Committed || answer.Change < 0 {
		return nil, false
	}
	saved := &WriteResult{
		Change: answer.Change, Triggers: answer.Triggers, RequestID: got.requestID(),
		AreDefaultsCut: answer.IsComplete != nil && !*answer.IsComplete, Replayed: got.isReplayed,
		Note: answer.Note, Other: otherMembers(got.body, &answer),
	}
	if answer.SchemaKept || !saved.Replayed {
		saved.SchemaKept = &answer.SchemaKept
	}
	isReplayed := saved.Replayed
	ids, hasIDs := list(answer.InsertedIDs, newLimit("ids", sent.changes), readNewID(isReplayed))
	records, hasTypes := newRecordReader(answer.Types, fields)
	hasDefaults := true
	if answer.Defaults != nil && isReplayed {
		return nil, false
	} else if answer.Defaults != nil {
		saved.Defaults, hasDefaults = list(answer.Defaults, newLimit("defaults", sent.changes), records.defaults)
	}
	saved.InsertedIDs = ids
	var hasLists bool
	saved.AddedFields, saved.SecondLinks, hasLists = readNewFields(answer.AddedFields, answer.SecondLinks, sent.addsFields, fields)
	var hasRenamed bool
	saved.Renamed, hasRenamed = readRenamed(answer.Renamed, sent.renames || isReplayed, fields)
	var hasNotes bool
	saved.Notes, hasNotes = readSavedNotes(answer.Notes, sent, false, isReplayed)
	var hasContent bool
	saved.Content, hasContent = readContentResults(answer.Content, sent)
	return saved, hasIDs && hasTypes && hasDefaults && hasLists && hasRenamed && hasNotes && hasContent &&
		hasUniqueNames(answer.Triggers)
}

// DryRun checks the changes and shows what they would do. It saves nothing. options can be nil.
func (c *Client) DryRun(
	ctx context.Context, changes []Change, options *WriteOptions,
) (*DryRunResult, error) {
	request, err := writeRequest(changes, options, true)
	if err != nil {
		return nil, err
	}
	sent := askedBy(changes)
	got, err := c.postJSON(ctx, call{op: "dry run", path: "/v1/write", isRead: true}, request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Committed   bool            `json:"committed"`
		DryRun      bool            `json:"dry_run"`
		Types       json.RawMessage `json:"types"`
		Records     json.RawMessage `json:"records"`
		More        int64           `json:"more"`
		Triggers    json.RawMessage `json:"triggers"`
		AddedFields json.RawMessage `json:"added_fields"`
		SecondLinks json.RawMessage `json:"second_links"`
		Renamed     json.RawMessage `json:"renamed"`
		Roles       json.RawMessage `json:"roles_changed"`
		Outside     string          `json:"outside"`
		Older       string          `json:"older_versions"`
		Risk        string          `json:"reuse_risk"`
		SchemaKept  bool            `json:"schema_kept"`
		Notes       json.RawMessage `json:"notes"`
		Content     json.RawMessage `json:"content"`
	}
	if decode("dry run", got.body, &answer) != nil || answer.Committed || !answer.DryRun {
		// Without a clear word that this was a dry run, nothing shows that the changes were not saved.
		return nil, unknown(wrongAnswer("dry run", got.body))
	}
	most, fields := newLimit("records", maxEntries), newFieldLimit()
	reader, hasTypes := newRecordReader(answer.Types, fields)
	records, ok := list(answer.Records, most, reader.dryChange)
	added, links, hasLists := readNewFields(answer.AddedFields, answer.SecondLinks, sent.addsFields, fields)
	renamed, hasRenamed := readRenamed(answer.Renamed, sent.renames, fields)
	roles, hasRoles := toldTexts(answer.Roles, fields)
	notes, hasNotes := readSavedNotes(answer.Notes, sent, true, false)
	content, hasContent := readContentResults(answer.Content, sent)
	if !ok || !hasTypes || !hasLists || !hasRenamed || !hasRoles || !hasNotes || !hasContent || answer.More < 0 ||
		!hasUniqueNames(answer.Triggers) {
		return nil, wrongAnswer("dry run", got.body, most, fields)
	}
	return &DryRunResult{
		Records: records, More: answer.More, Triggers: answer.Triggers, AddedFields: added, SecondLinks: links,
		Renamed: renamed, RolesChanged: roles, Outside: answer.Outside, OlderVersions: answer.Older, ReuseRisk: answer.Risk,
		SchemaKept: answer.SchemaKept, Notes: notes, Content: content, Other: otherMembers(got.body, &answer), RequestID: got.requestID(),
	}, nil
}

func writeRequest(changes []Change, options *WriteOptions, isDryRun bool) (map[string]any, error) {
	list := make([]any, len(changes))
	for i, change := range changes {
		encoded, err := encodeChange(change)
		var wrong *Error
		if errors.As(err, &wrong) {
			return nil, refuse(fmt.Sprintf("change %d: %s", i+1, wrong.reason))
		}
		list[i] = encoded
	}
	request := map[string]any{"changes": list}
	if isDryRun {
		request["dry_run"] = true
	}
	if options != nil && options.Reason != "" {
		request["reason"] = options.Reason
	}
	return request, nil
}

// History shows who changed what. It needs a token with the role write.
func (c *Client) History(ctx context.Context, part HistoryRequest) (*History, error) {
	request := map[string]any{}
	if part.Collection != "" {
		request["collection"] = part.Collection
	}
	numbers := map[string]int64{
		"id": part.ID, "change": part.Change, "before": part.Before, "limit": int64(part.Limit),
	}
	for name, number := range numbers {
		if number < 0 {
			return nil, refuse("a number of a history request must not be negative")
		}
		if number > 0 {
			request[name] = number
		}
	}
	got, err := c.postJSON(ctx, call{
		op: "history", path: "/v1/history", isRead: true, canRepeat: true,
	}, request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Types   json.RawMessage `json:"types"`
		Changes json.RawMessage `json:"changes"`
		States  json.RawMessage `json:"states"`
		More    int64           `json:"more"`
	}
	if err := decode("history", got.body, &answer); err != nil {
		return nil, err
	}
	entries, records, fields := newLimit("history entries", maxEntries), newLimit("records", maxEntries), newFieldLimit()
	reader, hasTypes := newRecordReader(answer.Types, fields)
	history := &History{More: answer.More, RequestID: got.requestID()}
	ok, isEntry := false, true
	if part.Change > 0 {
		var entry HistoryEntry
		entry, isEntry = reader.entry("", got.body)
		history.Changes = []HistoryEntry{entry}
		history.Records, ok = list(answer.States, records, reader.change)
		ok = ok && hasUniqueNames(answer.Changes)
	} else {
		history.Changes, ok = list(answer.Changes, entries, func(raw []byte) (HistoryEntry, bool) {
			return reader.entry(part.Collection, raw)
		})
		ok = ok && hasUniqueNames(answer.States)
	}
	if !ok || !hasTypes || !isEntry || answer.More < 0 {
		return nil, wrongAnswer("history", got.body, entries, records, fields)
	}
	return history, nil
}

// UploadFile saves a file in a record that exists. It returns the number of the change in the history,
// as [WriteResult.Change]. It replaces each file that is there, see [Client.UploadFileExpecting].
func (c *Client) UploadFile(ctx context.Context, place FilePlace, file NewFile) (int64, error) {
	return c.upload(ctx, place, file, nil)
}

// UploadFileExpecting is [Client.UploadFile] for a field with this file: [ExpectFile] or [ExpectNoFile]. When the field
// has another file, the server saves nothing, and the error is [ErrRecordChanged].
func (c *Client) UploadFileExpecting(
	ctx context.Context, place FilePlace, file NewFile, expected ExpectedFile,
) (int64, error) {
	return c.upload(ctx, place, file, &expected)
}

// upload compares nothing when expected is nil.
func (c *Client) upload(ctx context.Context, place FilePlace, file NewFile, expected *ExpectedFile) (int64, error) {
	start := c.calls.set.now()
	query, err := placeQuery(place)
	if err != nil {
		return 0, err
	}
	if !isNewFileName(file.Name) {
		return 0, refuse("the name of the file is not valid")
	}
	if len(file.Content) > maxFile {
		return 0, refuse("a file can have at most 25 MiB")
	}
	// The server takes the type from the name when it gets this one.
	kind := typeFile
	if file.Type != "" {
		if kind = file.Type; !isMediaType(kind) {
			return 0, refuse("the media type is not valid")
		}
	}
	upload := call{
		op: "upload", method: http.MethodPut, path: "/v1/file", query: query, body: file.Content,
		fileName: encodeFileName(file.Name), sends: kind, want: typeJSON, max: maxResponse, isFile: true,
		start: start,
	}
	if expected != nil {
		if err := expected.addTo(&upload); err != nil {
			return 0, err
		}
	}
	answer, err := c.calls.do(ctx, upload)
	if err != nil {
		return 0, err
	}
	return written("upload", answer.body, func() (int64, bool) {
		var saved struct {
			Committed bool  `json:"committed"`
			Change    int64 `json:"change"`
		}
		err := decode("upload", answer.body, &saved)
		return saved.Change, err == nil && saved.Committed && saved.Change >= 0
	})
}

// DownloadFile returns the file of a record in memory. It saves nothing: choose the path yourself, and
// do not make it from File.Name, which comes from the person who saved the file. The client compares the content with the
// hash that the server sends.
func (c *Client) DownloadFile(ctx context.Context, place FilePlace) (*File, error) {
	query, err := placeQuery(place)
	if err != nil {
		return nil, err
	}
	answer, err := c.calls.do(ctx, call{
		op: "download", method: http.MethodGet, path: "/v1/file", query: query, want: typeFile,
		max: maxFile, isFile: true, isRead: true, canRepeat: true,
	})
	if err != nil {
		return nil, err
	}
	name, err := url.PathUnescape(downloadName(answer.header))
	if err != nil || !isFileName(name) {
		return nil, protocolError("download", "the answer has no valid file name")
	}
	hash, failed := checkedHash(answer)
	if failed != nil {
		return nil, failed
	}
	return &File{name, answer.body, hash, answer.requestID()}, nil
}

func placeQuery(place FilePlace) (url.Values, error) {
	if !isPlain(place.Collection) || !isPlain(place.Field) || place.ID <= 0 {
		return nil, refuse("a file needs a collection, an id and a field")
	}
	return url.Values{
		"collection": {place.Collection},
		"id":         {strconv.FormatInt(place.ID, 10)},
		"field":      {place.Field},
	}, nil
}

// Backup makes a complete copy on the server. It needs a token with the role admin.
func (c *Client) Backup(ctx context.Context) (*Backup, error) {
	answer, err := c.calls.do(ctx, call{
		op: "backup", method: http.MethodPost, path: "/v1/backup", want: typeJSON, max: maxResponse,
		start: c.calls.set.now(),
	})
	if err != nil {
		return nil, err
	}
	return written("backup", answer.body, func() (*Backup, bool) {
		backup := Backup{RequestID: answer.requestID()}
		err := decode("backup", answer.body, &backup)
		return &backup, err == nil && backup.File != "" && backup.Records >= 0
	})
}

// Health returns nil while the server runs. It does not send the token.
func (c *Client) Health(ctx context.Context) error {
	_, err := c.calls.do(ctx, call{
		op: "health", method: http.MethodGet, path: "/healthz", want: typeText, max: 1 << 10,
		isRead: true, canRepeat: true, isPublic: true,
	})
	return err
}

// Ready returns true when the server can answer queries. It does not send the token. "Not ready" is an answer, so the
// client does not wait and ask again.
func (c *Client) Ready(ctx context.Context) (bool, error) {
	_, err := c.calls.do(ctx, call{
		op: "ready", method: http.MethodGet, path: pathReady, want: typeText, max: 1 << 10,
		isRead: true, canRepeat: true, isPublic: true,
	})
	if errors.Is(err, ErrBusy) {
		return false, nil
	}
	return err == nil, err
}

func (c *Client) postJSON(ctx context.Context, call call, request map[string]any) (answer, error) {
	prepared, err := jsonCall(call, request)
	if err != nil {
		return answer{}, err
	}
	return c.calls.do(ctx, prepared)
}

// jsonCall adds the bytes of a request to a call. Each try sends these bytes.
func jsonCall(prepared call, request map[string]any) (call, error) {
	if !isText(request) {
		return call{}, refuse("a text is not valid UTF-8")
	}
	body, err := appendJSON(nil, request)
	if err != nil {
		// The error of the library can have a part of a value.
		return call{}, refuse("the request is not valid JSON")
	}
	if len(body) > maxRequest {
		return call{}, refuse("a request can have at most 4 MiB")
	}
	if !isShallow(body, maxRequestDepth) {
		return call{}, refuse("a value has too many levels")
	}
	prepared.method, prepared.body, prepared.max = http.MethodPost, body, maxResponse
	prepared.sends, prepared.want = typeJSON, typeJSON
	return prepared, nil
}
