package honkdb

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"time"
)

// The names in this file can change until the API contract of the server is final.

// Each type with data has Format and LogValue, so a print or a log shows only a summary. JSON shows the
// data, because a program needs it. So a log that writes a struct as JSON shows what is in it.

// hidden writes a summary for each verb of fmt, so that %v, %+v and %#v cannot show data.
func hidden(f fmt.State, summary string) { _, _ = io.WriteString(f, summary) }

// Query is a query with its limits.
type Query struct {
	// Text is a query in HonkQuery. Never put a value from a user into it.
	Text string
	// Params has the values for the names in Text: "status" is the name for $status. The server puts
	// a value in its place after it has read Text, so a value cannot change the query.
	//
	// A value is nil, bool, an integer, a float, string, [Decimal], [Date], [Appointment], time.Time
	// or a [Param]. A []any, []string or []int64 is a list for "in $name".
	Params map[string]any
	// MaxRows limits the rows of the result. 0 means the default of the server.
	MaxRows int
	// Zone is the time zone of this query, such as "Europe/Berlin". Empty means that of the database.
	Zone string
}

func (q Query) summary() string {
	return fmt.Sprintf("Query(%d bytes, %d params)", len(q.Text), len(q.Params))
}

// Format hides the text and the values.
func (q Query) Format(f fmt.State, _ rune) { hidden(f, q.summary()) }

// LogValue hides the text and the values in log/slog.
func (q Query) LogValue() slog.Value { return slog.StringValue(q.summary()) }

// Result is the answer to a query.
type Result struct {
	Columns []string
	// Types has the type of each column, such as "int" or "link customers".
	Types []string
	// Rows has one value for each column:
	//
	//	int, link        int64
	//	float            float64
	//	decimal, money   Decimal
	//	bool             bool
	//	string, choice   string
	//	date             Date
	//	timestamp        time.Time in UTC
	//	appointment      Appointment
	//	file             FileInfo
	//	json             json.RawMessage, also for a type that this version does not know
	//
	// Null is nil for each type.
	Rows  [][]any
	Stats Stats
	// RequestID finds the call in the log of the server.
	RequestID string
}

// Records returns each row as a map from the name of its column. It fails when two columns have the
// same name, because one of them would be lost.
func (r *Result) Records() ([]Record, error) {
	names := make(map[string]bool, len(r.Columns))
	for _, name := range r.Columns {
		if names[name] {
			return nil, refuse("two columns of the result have the same name")
		}
		names[name] = true
	}
	records := make([]Record, len(r.Rows))
	for i, row := range r.Rows {
		records[i] = make(Record, len(row))
		for c, value := range row {
			records[i][r.Columns[c]] = value
		}
	}
	return records, nil
}

func (r Result) summary() string {
	return fmt.Sprintf("Result(%d columns, %d rows)", len(r.Columns), len(r.Rows))
}

// Format hides the rows.
func (r Result) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the rows in log/slog.
func (r Result) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// Stats tells how the server ran a query. Plan, Scanned and Elapsed are empty for a token with a role of
// the database, because they depend on records that the role hides.
type Stats struct {
	Plan    string
	Rows    int64
	Scanned int64
	// Truncated is true when the limit of rows removed rows from the result.
	Truncated bool
	Elapsed   time.Duration
}

func (s Stats) summary() string {
	return fmt.Sprintf("Stats(%d rows, truncated: %t)", s.Rows, s.Truncated)
}

// Format hides the plan, which can have names from the query.
func (s Stats) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides the plan in log/slog.
func (s Stats) LogValue() slog.Value { return slog.StringValue(s.summary()) }

// Record has the values of the fields of a record. A value is nil, bool, an integer, a float, string,
// [Decimal], [Date], [Appointment], [NewFile], time.Time or json.RawMessage.
//
// A float is not exact. Use [Decimal] for decimal and money fields. A time keeps its microseconds.
type Record map[string]any

func (r Record) summary() string { return fmt.Sprintf("Record(%d fields)", len(r)) }

// Format hides the values.
func (r Record) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the values in log/slog.
func (r Record) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// Change is one operation of a write. Make it with [Insert], [Update], [Delete], [Undo], [AddFields],
// [RenameField], [RenameCollection] or [Operation].
type Change struct {
	op   string
	args map[string]any
}

// with returns a copy that has one more member.
func (c Change) with(name string, value any) Change {
	args := make(map[string]any, len(c.args)+1)
	maps.Copy(args, c.args)
	args[name] = value
	return Change{c.op, args}
}

func (c Change) summary() string { return "Change" }

// Format hides the values.
func (c Change) Format(f fmt.State, _ rune) { hidden(f, c.summary()) }

// LogValue hides the values in log/slog.
func (c Change) LogValue() slog.Value { return slog.StringValue(c.summary()) }

// Insert adds a record.
func Insert(collection string, record Record) Change {
	return Change{"insert", map[string]any{"collection": collection, "record": record}}
}

// Update changes the given fields of a record.
func Update(collection string, id int64, record Record) Change {
	return Change{"update", map[string]any{"collection": collection, "id": id, "record": record}}
}

// Delete removes a record.
func Delete(collection string, id int64) Change {
	return Change{"delete", map[string]any{"collection": collection, "id": id}}
}

// Expect returns the update or delete with the values that the program read before. When one of them is different
// now, the server saves nothing of the write, and the error is [ErrRecordChanged]. values has at least one field,
// and no json or computed one. nil is for a field without a value. For a field of the type file, the value is the hash in
// [FileInfo.SHA256].
func (c Change) Expect(values Record) Change { return c.with("expected", values) }

// Undo takes back an earlier change.
func Undo(change int64) Change { return Change{"undo", map[string]any{"change": change}} }

// Operation is any other operation of the server, such as "create_collection", with its members. A
// member can have the values of a [Record], and also a []any or a map[string]any. When args has expected, it needs at
// least one value, as in [Change.Expect]. This is not so for "publish", "go_back" and the operations for types and
// shared settings of a website, where expected is a version or a hash, and nil has a meaning.
func Operation(op string, args map[string]any) Change { return Change{op, args} }

// WriteOptions are the optional parts of a write.
type WriteOptions struct {
	// Reason tells others in the history why the change was made.
	Reason string
}

func (WriteOptions) summary() string { return "WriteOptions" }

// Format hides the reason.
func (o WriteOptions) Format(f fmt.State, _ rune) { hidden(f, o.summary()) }

// LogValue hides the reason in log/slog.
func (o WriteOptions) LogValue() slog.Value { return slog.StringValue(o.summary()) }

// WriteResult is the answer to a write that is on the disk.
type WriteResult struct {
	// InsertedIDs has one entry for each new record, in the order of the changes. An entry is nil when the server does
	// not tell the id. This is only so when Replayed is true.
	InsertedIDs []*int64
	// Change is the number in the history. It is 0 when the database keeps none, when nothing changed,
	// and for a token with a role of the database.
	Change int64
	// Defaults has the values that the server added to new records.
	Defaults []Defaults
	// AreDefaultsCut is true when some defaults are missing here, because there are too many.
	AreDefaultsCut bool
	// Triggers has the triggers that ran, as JSON.
	Triggers json.RawMessage
	// AddedFields has the new fields of [AddFields]. It is "not told" when the answer does not have them, such as a
	// repeated one. The fields are saved then too.
	AddedFields ToldList[AddedField]
	// SecondLinks has a warning for each new field that is a second link to the same collection. It is "not told" when
	// AddedFields is.
	SecondLinks ToldList[SecondLink]
	// Renamed has the new names of [RenameField] and [RenameCollection]. It is "not told" when the answer to them does not
	// have it, and in a repeated answer. The new names are saved then too.
	Renamed ToldList[Renamed]
	// SchemaKept is true after an [Undo] of a change that also changed the schema: the records have their earlier values,
	// and the schema stays as it is. It is nil in a repeated answer, which does not tell it.
	SchemaKept *bool
	// Note is there after the operations purge and remove_history. It is a text for the person who erases data, with the
	// next steps: old copies and backups still have the data. It is empty when the server sent none.
	Note string
	// Notes has one entry for each [Remember], in their order. It is "not told" when Replayed is true. Then the whole write
	// is saved. Do not send it again. Read the notes with [Client.Recall] if you need their ids.
	Notes ToldList[SavedNote]
	// Content has one JSON object for each operation of the content of a website, such as "add_document" or "publish", in
	// their order. "create_content" has none. It is "not told" when Replayed is true. Then the whole write is saved. Do not
	// send it again.
	Content ToldList[json.RawMessage]
	// Replayed is true when an earlier try of this call saved the changes, and its answer was lost. Then Defaults and
	// Triggers are empty, also when the server added values or ran triggers. See [WithWriteKeys].
	Replayed bool
	// Other has the members of the answer that this version of the client does not read, as JSON.
	Other map[string]json.RawMessage
	// RequestID finds the call in the log of the server. When Replayed is true, it is that of the last try.
	RequestID string
}

func (r WriteResult) summary() string {
	return fmt.Sprintf("WriteResult(change %d, %d new records)", r.Change, len(r.InsertedIDs))
}

// Format hides the values.
func (r WriteResult) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the values in log/slog.
func (r WriteResult) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// Defaults are the values that the server added to one new record.
type Defaults struct {
	Collection string
	ID         int64
	Record     Record
}

func (d Defaults) summary() string { return fmt.Sprintf("Defaults(%d fields)", len(d.Record)) }

// Format hides the values.
func (d Defaults) Format(f fmt.State, _ rune) { hidden(f, d.summary()) }

// LogValue hides the values in log/slog.
func (d Defaults) LogValue() slog.Value { return slog.StringValue(d.summary()) }

// DryRunResult is what a write would do.
type DryRunResult struct {
	Records []RecordChange
	// More is the number of records that are not in Records.
	More int64
	// Triggers has the triggers that ran, as JSON.
	Triggers json.RawMessage
	// AddedFields has the new fields of [AddFields], and which roles of the database would see or write them. It is
	// "not told" when the answer does not have them.
	AddedFields ToldList[AddedField]
	// SecondLinks has a warning for each new field that is a second link to the same collection. It is "not told" when
	// AddedFields is.
	SecondLinks ToldList[SecondLink]
	// Renamed has the new names of [RenameField] and [RenameCollection]. It is "not told" when the answer to them does not
	// have it.
	Renamed ToldList[Renamed]
	// RolesChanged has the roles of the database that can show something else after the change. The server does not tell
	// when there are none, and only a token with the role admin gets them.
	RolesChanged ToldList[string]
	// Outside, OlderVersions and ReuseRisk are texts for a person who renames. They tell what keeps the old name, that
	// earlier versions of HonkDB cannot open the database afterwards, and the risk of [Change.ReuseNames]. Each one is
	// empty when the server sent none.
	Outside, OlderVersions, ReuseRisk string
	// SchemaKept is as in [WriteResult], but always told.
	SchemaKept bool
	// Notes has one entry for each [Remember], in their order. The ID of a new note is nil.
	Notes ToldList[SavedNote]
	// Content is as in [WriteResult]. The object of a "publish" has the changes that visitors would see, and their hash.
	Content ToldList[json.RawMessage]
	// Other has the members of the answer that this version of the client does not read, as JSON.
	Other map[string]json.RawMessage
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (r DryRunResult) summary() string {
	return fmt.Sprintf("DryRunResult(%d records, %d more)", len(r.Records), r.More)
}

// Format hides the values.
func (r DryRunResult) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the values in log/slog.
func (r DryRunResult) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// State is a record at one time. Its values have the types of [Result.Rows].
type State struct {
	// Record is nil when there was no record, and when IsPurged is true.
	Record Record
	// IsPurged is true when somebody removed the values for ever.
	IsPurged bool
}

func (s State) summary() string {
	return fmt.Sprintf("State(%d fields, purged: %t)", len(s.Record), s.IsPurged)
}

// Format hides the values.
func (s State) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides the values in log/slog.
func (s State) LogValue() slog.Value { return slog.StringValue(s.summary()) }

// RecordChange is a record before and after a change.
type RecordChange struct {
	Collection string
	// ID is nil only for a new record in a dry run, when the token has a role of the database. The server does not tell
	// such a client which id would be the next.
	ID            *int64
	Before, After State
}

func (r RecordChange) summary() string {
	if r.ID == nil {
		return "RecordChange(new)"
	}
	return fmt.Sprintf("RecordChange(%d)", *r.ID)
}

// Format hides the values.
func (r RecordChange) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the values in log/slog.
func (r RecordChange) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// HistoryRequest selects a part of the history. The zero value gives the last changes.
type HistoryRequest struct {
	// Collection and ID select the changes of one record.
	Collection string
	ID         int64
	// Change selects the records of one change.
	Change int64
	// Before selects changes before this number.
	Before int64
	// Limit is the most entries. 0 means the default of the server.
	Limit int
}

// History is a part of the history, with the newest change first.
type History struct {
	Changes []HistoryEntry
	// Records has the records of one change, when the request selected a change.
	Records []RecordChange
	// More is the number of entries that are not in the answer.
	More int64
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (h History) summary() string {
	return fmt.Sprintf("History(%d changes, %d records)", len(h.Changes), len(h.Records))
}

// Format hides the values.
func (h History) Format(f fmt.State, _ rune) { hidden(f, h.summary()) }

// LogValue hides the values in log/slog.
func (h History) LogValue() slog.Value { return slog.StringValue(h.summary()) }

// HistoryEntry is one change.
type HistoryEntry struct {
	Change int64
	At     time.Time
	By     string
	Reason string
	// Undoes is the number of the change that this one took back, or 0.
	Undoes int64
	// Records is the number of records that changed.
	Records int64
	// IsSchema is true when the change is one of the structure.
	IsSchema bool
	// Renamed has a text for each new name in the change, such as "renamed customers.phone to customers.mobile". Only a
	// token with the role admin gets it.
	Renamed ToldList[string]
	// Before and After are only in the changes of one record.
	Before, After State
}

func (h HistoryEntry) summary() string { return fmt.Sprintf("HistoryEntry(%d)", h.Change) }

// Format hides the values.
func (h HistoryEntry) Format(f fmt.State, _ rune) { hidden(f, h.summary()) }

// LogValue hides the values in log/slog.
func (h HistoryEntry) LogValue() slog.Value { return slog.StringValue(h.summary()) }

// FilePlace is a field of the type file in a record.
type FilePlace struct {
	Collection string
	ID         int64
	Field      string
}

// NewFile is a file to save.
type NewFile struct {
	Name string
	// Type is the media type. Empty means that the server takes it from the name.
	Type    string
	Content []byte
}

func (n NewFile) summary() string { return fmt.Sprintf("NewFile(%d bytes)", len(n.Content)) }

// Format hides the name and the content.
func (n NewFile) Format(f fmt.State, _ rune) { hidden(f, n.summary()) }

// LogValue hides the name and the content in log/slog.
func (n NewFile) LogValue() slog.Value { return slog.StringValue(n.summary()) }

// ExpectedFile is the file that an upload replaces. Make it with [ExpectFile] or [ExpectNoFile].
type ExpectedFile struct {
	isNone bool
	// It is behind a pointer, so fmt shows an address when this struct is a part of another one.
	hash *string
}

// ExpectFile is for an upload over the file with this hash, from [File.SHA256] or [FileInfo.SHA256].
func ExpectFile(sha256 string) ExpectedFile { return ExpectedFile{hash: &sha256} }

// ExpectNoFile is for an upload into a field without a file.
func ExpectNoFile() ExpectedFile { return ExpectedFile{isNone: true} }

func (e ExpectedFile) summary() string { return "ExpectedFile" }

// Format hides the hash.
func (e ExpectedFile) Format(f fmt.State, _ rune) { hidden(f, e.summary()) }

// LogValue hides the hash in log/slog.
func (e ExpectedFile) LogValue() slog.Value { return slog.StringValue(e.summary()) }

// File is a file from the database. Its name and content come from the person who saved it.
type File struct {
	Name    string
	Content []byte
	// SHA256 is the hash of Content, as 64 characters. The client has compared it with Content. It is empty when the
	// server does not tell it. It is as private as the file: who has it can check a guess of the content.
	SHA256 string
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (n File) summary() string { return fmt.Sprintf("File(%d bytes)", len(n.Content)) }

// Format hides the name and the content.
func (n File) Format(f fmt.State, _ rune) { hidden(f, n.summary()) }

// LogValue hides the name and the content in log/slog.
func (n File) LogValue() slog.Value { return slog.StringValue(n.summary()) }

// FileInfo describes a file in the result of a query.
type FileInfo struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
	// SHA256 is the hash of the content, as 64 characters. It is empty when the server does not tell it. It is as
	// private as the file: who has it can check a guess of the content.
	SHA256 string `json:"sha256,omitempty"`
}

func (i FileInfo) summary() string { return fmt.Sprintf("FileInfo(%d bytes)", i.Size) }

// Format hides the name and the hash.
func (i FileInfo) Format(f fmt.State, _ rune) { hidden(f, i.summary()) }

// LogValue hides the name and the hash in log/slog.
func (i FileInfo) LogValue() slog.Value { return slog.StringValue(i.summary()) }

// Backup is a complete copy of the database on the server.
type Backup struct {
	File    string `json:"file"`
	Records int64  `json:"records"`
	// RequestID finds the call in the log of the server.
	RequestID string `json:"-"`
}

func (b Backup) summary() string { return fmt.Sprintf("Backup(%d records)", b.Records) }

// Format hides the name of the file.
func (b Backup) Format(f fmt.State, _ rune) { hidden(f, b.summary()) }

// LogValue hides the name of the file in log/slog.
func (b Backup) LogValue() slog.Value { return slog.StringValue(b.summary()) }
