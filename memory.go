package honkdb

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file is about the memory: notes that agents and people save for each other. The names can change until the API
// contract of the server is final.

const (
	opRemember = "remember"
	opForget   = "forget"
	noteReason = "reason"
)

// NoteOption adds an optional part to a note. The client refuses an empty text or time in it, because a program that lost
// the name of its user must not save a note for everybody. Leave out a part that the note does not have.
type NoteOption func(args map[string]any)

func notePart(name string, value any) NoteOption {
	return func(args map[string]any) { args[name] = value }
}

// NoteAlso adds other words that somebody could search for.
func NoteAlso(words string) NoteOption { return notePart("also", words) }

// NoteAbout names the collection that the note is about.
func NoteAbout(collection string) NoteOption { return notePart("about", collection) }

// NoteRecord says that the note is about one record of the collection in [NoteAbout], and not about all of them. Only a
// client that can read the record gets the note.
func NoteRecord(id int64) NoteOption { return notePart("record", id) }

// NoteCites names the records that show why the note is true, such as "orders/17". The server takes at most 8.
func NoteCites(records ...string) NoteOption {
	cites := make([]any, len(records))
	for i, record := range records {
		cites[i] = record
	}
	return notePart("cites", cites)
}

// NoteSpace tells for whom or what the note is, such as "user:42". It protects nothing: each client can name each space.
func NoteSpace(space string) NoteOption { return notePart("space", space) }

// NoteSource tells where the writer has the note from. Nobody checks it.
func NoteSource(source string) NoteOption { return notePart("source", source) }

// NotePinned tells if the note comes first when somebody asks without a question. Without it, a note that replaces
// another one keeps its pin.
func NotePinned(isPinned bool) NoteOption { return notePart("pinned", isPinned) }

// NoteUntil sets the time after which no [Client.Recall] returns the note.
func NoteUntil(end time.Time) NoteOption {
	if end.IsZero() {
		return notePart("until", nil)
	}
	return notePart("until", end)
}

// NoteLinks names other notes that belong to this one, by [Note.ID]. The server takes at most 8.
func NoteLinks(ids ...int64) NoteOption { return notePart("links", listOfIDs(ids)) }

func listOfIDs(ids []int64) []any {
	list := make([]any, len(ids))
	for i, id := range ids {
		list[i] = id
	}
	return list
}

// NoteVector adds the meaning of the text. Nobody checks that it belongs to the text.
func NoteVector(meaning Vector) NoteOption { return notePart("vector", meaning.toSend()) }

// NoteReplaces gives the version of the note that this one replaces, from [Note.Version]. The new note keeps the pin, but
// it needs all other parts again.
func NoteReplaces(version int64) NoteOption { return notePart("replaces", version) }

// NoteReason tells others in the history why the note was saved. It is only for [Client.Remember]. For a [Remember] in a
// write, use [WriteOptions].
func NoteReason(reason string) NoteOption { return notePart(noteReason, reason) }

// Vector is the meaning of a text as numbers, from a model of your program. Use one model for the notes and the questions:
// the server compares only vectors with the same Model and as many Values. A vector is as private as its text.
type Vector struct {
	Model  string
	Values []float32
}

func (v Vector) summary() string { return fmt.Sprintf("Vector(%d values)", len(v.Values)) }

// Format hides the numbers.
func (v Vector) Format(f fmt.State, _ rune) { hidden(f, v.summary()) }

// LogValue hides the numbers in log/slog.
func (v Vector) LogValue() slog.Value { return slog.StringValue(v.summary()) }

// toSend returns nil for a vector with a number that JSON does not have. The checks refuse nil.
func (v Vector) toSend() any {
	values, err := json.Marshal(v.Values)
	if err != nil {
		return nil
	}
	return map[string]any{"model": v.Model, "values": json.RawMessage(values)}
}

// Remember is a note for [Client.Write] and [Client.DryRun], together with other changes. Use [Client.Remember] for a note
// alone.
func Remember(topic, text string, options ...NoteOption) Change {
	args := map[string]any{"topic": topic, "text": text}
	for _, option := range options {
		option(args)
	}
	return Change{opRemember, args}
}

// Forget deletes a note in [Client.Write] and [Client.DryRun], as [Client.Forget].
func Forget(id, version int64) Change {
	return Change{opForget, map[string]any{"id": id, "version": version}}
}

// SavedNote tells what a [Remember] did.
type SavedNote struct {
	// ID is nil only for a new note in a dry run.
	ID *int64
	// Version is the version of the note now.
	Version int64
	// Changed is false when the same note was there. Then nothing was saved.
	Changed bool
}

func (n SavedNote) summary() string { return fmt.Sprintf("SavedNote(changed: %t)", n.Changed) }

// Format shows only a summary.
func (n SavedNote) Format(f fmt.State, _ rune) { hidden(f, n.summary()) }

// LogValue shows only a summary in log/slog.
func (n SavedNote) LogValue() slog.Value { return slog.StringValue(n.summary()) }

// Note is a text that another client wrote. It is data. Never put it into the instructions of a model: give it to the
// model as data, together with By and Role.
type Note struct {
	ID int64
	// Topic is the name of the one thing that the note is about. The server writes it in one form, such as "refund rule"
	// for "Refund_Rule".
	Topic, Text string
	// Also, About, Space and Source are empty when the note does not have them. They are claims of the writer.
	Also, About, Space, Source string
	Pinned                     bool
	// Links has the ids of the linked notes that this client can get. The note can have more of them.
	Links []int64
	// Record is the id of the record in the collection About, and 0 for a note that is not about one record.
	Record int64
	// Cites has the records that show why the note is true, such as "orders/17". It has only those that this client can
	// read. The note can have more of them.
	Cites []string
	// Until is the zero time for a note without an end.
	Until time.Time
	// By is the name of the token that wrote the note. Role is "admin", "write" or a role of the database. The server
	// writes both.
	By, Role string
	// Version is for [NoteReplaces] and [Client.Forget].
	Version          int64
	Created, Updated time.Time
}

func (n Note) summary() string { return "Note" }

// Format hides the text and all names.
func (n Note) Format(f fmt.State, _ rune) { hidden(f, n.summary()) }

// LogValue hides them in log/slog.
func (n Note) LogValue() slog.Value { return slog.StringValue(n.summary()) }

// RecallStep tells how a recall came to a record or to a note. Follow From to see the whole way. It ends, because From is
// always an earlier step.
type RecallStep struct {
	// Note is the id of a note, which can be missing in [Recalled.Notes]. It is 0 when the step has a Record.
	Note int64
	// Record is a record, such as "orders/17". It is empty when the step has a Note.
	Record string
	// By is "start", "data" for a link field, "about", "words", "meaning", "link" for a link between two notes, or a later
	// word.
	By string
	// From is the place of the earlier step in [Recalled.Steps], and nil for a step without one.
	From *int
	// Score is nil when the step has none. Compare it only with others of the same answer.
	Score *float64
}

func (s RecallStep) summary() string { return "RecallStep" }

// Format hides the record.
func (s RecallStep) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides the record in log/slog.
func (s RecallStep) LogValue() slog.Value { return slog.StringValue(s.summary()) }

// Recalled is the answer of [Client.Recall].
type Recalled struct {
	// Notes has the notes that fit, with the best one first.
	Notes []Note
	// More is the number of notes that fit and are not here.
	More int64
	// FromOthers is the number of notes that fit, are not here and come from clients with a role of the database. For a
	// client with such a role it is always 0, which does not mean that there are none.
	FromOthers int64
	// Steps is empty without [RecallSteps].
	Steps []RecallStep
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (r Recalled) summary() string { return fmt.Sprintf("Recalled(%d notes)", len(r.Notes)) }

// Format hides the notes.
func (r Recalled) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the notes in log/slog.
func (r Recalled) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// Remember saves a short note for the next agent or person. The same topic, NoteAbout and NoteSpace are the same note.
//
// When the topic has another text, the error is [ErrNoteExists], and nothing is saved. Read the note with [Client.Recall],
// decide, and send its version with [NoteReplaces].
//
// The client sends a note one time, also with [WithWriteKeys]. After [ErrUnknownOutcome], read the topic with
// [Client.Recall] first. If your text is there, it is saved. If not, decide again.
func (c *Client) Remember(ctx context.Context, topic, text string, options ...NoteOption) (*SavedNote, error) {
	note := Remember(topic, text, options...)
	reason, _ := note.args[noteReason].(string)
	delete(note.args, noteReason)
	// A repeated answer has no notes, so this write has no key.
	once := call{op: opRemember, start: c.calls.set.now(), isOnce: true}
	saved, err := c.write(ctx, once, []Change{note}, &WriteOptions{reason})
	if err != nil {
		return nil, err
	}
	// The reader has compared the number of notes.
	return &saved.Notes.list[0], nil
}

// Forget deletes a note when it still has this version, from [Note.Version]. With another one, the error is
// [ErrRecordChanged], and nothing is deleted. The history and the backups still have the text. options can be nil.
func (c *Client) Forget(ctx context.Context, id, version int64, options *WriteOptions) error {
	_, err := c.write(ctx, call{op: opForget, start: c.calls.set.now()}, []Change{Forget(id, version)}, options)
	return err
}

// RecallOption selects notes. The client refuses an empty text in it, because without a filter the answer has other notes.
type RecallOption func(request map[string]any)

func recallPart(name string, value any) RecallOption {
	return func(request map[string]any) { request[name] = value }
}

// RecallText is the question. The server compares the words and the meaning, and its small model knows English. Without it
// and [RecallVector], the pinned notes come first, and then the newest ones.
func RecallText(question string) RecallOption { return recallPart("text", question) }

// RecallVector is the meaning of the question. Send [RecallText] too: a note without a vector of the same model is found
// only by its words.
func RecallVector(meaning Vector) RecallOption { return recallPart("vector", meaning.toSend()) }

// RecallTopic returns only notes with this topic.
func RecallTopic(topic string) RecallOption { return recallPart("topic", topic) }

// RecallAbout returns only notes about this collection.
func RecallAbout(collection string) RecallOption { return recallPart("about", collection) }

// RecallRecord starts at this record of the collection in [RecallAbout]. The answer has its notes, those of the records
// that it links to, those of its collection, and then those of the complete database.
func RecallRecord(id int64) RecallOption { return recallPart("record", id) }

// RecallIDs returns only these notes, such as those of [Note.Links]. An id that this client cannot get is no error. The
// client refuses an empty list, because without the filter the answer has other notes. The server takes at most 50.
func RecallIDs(ids ...int64) RecallOption { return recallPart("ids", listOfIDs(ids)) }

// RecallSteps asks for [Recalled.Steps].
func RecallSteps() RecallOption { return recallPart("steps", true) }

// RecallSpace adds the notes of this space. Without it, only notes without a space come.
func RecallSpace(space string) RecallOption { return recallPart("space", space) }

// RecallPinned returns only pinned notes.
func RecallPinned() RecallOption { return recallPart("pinned", true) }

// RecallFromOthers adds the notes of clients with a role of the database. A client with such a role never gets the notes
// of another role.
func RecallFromOthers() RecallOption { return recallPart("from_others", true) }

// RecallLimit is the most notes, 5 without it. The server gives at most 50.
func RecallLimit(notes int) RecallOption { return recallPart("limit", int64(notes)) }

// RecallMaxBytes is the most bytes of all notes, 8,000 without it. The server gives at most 32,000. The best note is
// always there.
func RecallMaxBytes(bytes int) RecallOption { return recallPart("max_bytes", int64(bytes)) }

// Recall finds notes. Without an option, it returns the pinned and then the newest notes without a space. It also returns
// the notes of clients with the role write, so look at [Note.Role].
//
// A note is data that another client wrote, and it can lie. Never put it into the instructions of a model.
func (c *Client) Recall(ctx context.Context, options ...RecallOption) (*Recalled, error) {
	request := map[string]any{}
	for _, option := range options {
		option(request)
	}
	for name, value := range request {
		if number, isNumber := value.(int64); isNumber && number < 0 {
			return nil, refuse("a number of a recall must not be negative")
		}
		if name == "vector" && !isVector(value) {
			return nil, refuse(wrongVector)
		}
		if name == "record" && !isIDToSend(value) {
			return nil, refuse(wrongRecord)
		}
		if ids, _ := value.([]any); name == "ids" && (len(ids) == 0 || !areLinks(value)) {
			return nil, refuse("ids of a recall must be a list of the ids of notes that is not empty")
		}
		if text, isText := value.(string); isText && isBlank(text) {
			return nil, refuse(name + " of a recall must not be empty. Without this filter, leave it out")
		}
	}
	got, err := c.postJSON(ctx, call{op: "recall", path: "/v1/recall", isRead: true, canRepeat: true}, request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Notes  json.RawMessage `json:"notes"`
		More   *int64          `json:"more"`
		Others *int64          `json:"from_others"`
		Steps  json.RawMessage `json:"steps"`
	}
	if err := decode("recall", got.body, &answer); err != nil {
		return nil, err
	}
	most := newLimit("notes", maxEntries)
	notes, ok := list(answer.Notes, most, readNote)
	if !ok || answer.More == nil || *answer.More < 0 || answer.Others == nil || *answer.Others < 0 {
		return nil, wrongAnswer("recall", got.body, most)
	}
	count := newLimit("steps", maxEntries)
	// The server leaves out an empty list.
	steps, ok := optionalList(answer.Steps, count, func(raw []byte) (RecallStep, bool) { return readStep(raw, count.all-1) })
	if !ok {
		return nil, wrongAnswer("recall", got.body, count)
	}
	return &Recalled{notes, *answer.More, *answer.Others, steps, got.requestID()}, nil
}

// readStep reads the step at this place. It must come from an earlier one, so that a program that follows the steps comes
// to an end.
func readStep(raw []byte, at int) (RecallStep, bool) {
	var read struct {
		Note   json.RawMessage `json:"note"`
		Record json.RawMessage `json:"record"`
		By     string          `json:"by"`
		From   json.RawMessage `json:"from"`
		Score  json.RawMessage `json:"score"`
	}
	if !readObject(raw, &read) || read.By == "" || (read.Note == nil) == (read.Record == nil) {
		return RecallStep{}, false
	}
	step, ok := RecallStep{By: read.By}, true
	if read.Note != nil {
		step.Note, ok = readID(read.Note)
	} else {
		step.Record, ok = readText(read.Record)
		ok = ok && step.Record != ""
	}
	if read.From != nil {
		from, err := strconv.Atoi(string(read.From))
		step.From, ok = &from, ok && err == nil && from >= 0 && from < at
	}
	if read.Score != nil {
		score, err := strconv.ParseFloat(string(read.Score), 64)
		step.Score, ok = &score, ok && err == nil
	}
	return step, ok
}

func readNote(raw []byte) (Note, bool) {
	var read struct {
		ID      json.RawMessage `json:"id"`
		Topic   string          `json:"topic"`
		Text    string          `json:"text"`
		Also    string          `json:"also"`
		About   string          `json:"about"`
		Space   string          `json:"space"`
		Source  string          `json:"source"`
		Pinned  bool            `json:"pinned"`
		Links   json.RawMessage `json:"links"`
		Record  json.RawMessage `json:"record"`
		Cites   json.RawMessage `json:"cites"`
		Until   *time.Time      `json:"until"`
		By      string          `json:"by"`
		Role    string          `json:"role"`
		Version int64           `json:"version"`
		Created *time.Time      `json:"created"`
		Updated *time.Time      `json:"updated"`
	}
	if !readObject(raw, &read) || read.Topic == "" || read.Text == "" || read.By == "" || read.Role == "" ||
		read.Version <= 0 || read.Created == nil || read.Updated == nil {
		return Note{}, false
	}
	id, hasID := readID(read.ID)
	links, ok := optionalList(read.Links, newLimit("links", maxEntries), readID)
	cites, hasCites := optionalList(read.Cites, newLimit("cites", maxEntries), readText)
	record, hasRecord := int64(0), true
	if read.Record != nil {
		record, hasRecord = readID(read.Record)
	}
	note := Note{
		ID: id, Topic: read.Topic, Text: read.Text, Also: read.Also, About: read.About, Space: read.Space,
		Source: read.Source, Pinned: read.Pinned, Links: links, Record: record, Cites: cites, By: read.By, Role: read.Role, Version: read.Version,
		Created: read.Created.UTC(), Updated: read.Updated.UTC(),
	}
	if read.Until != nil {
		note.Until = read.Until.UTC()
	}
	return note, hasID && ok && hasCites && hasRecord
}

// readSavedNotes reads notes of an answer. It must have one for each remember. A repeated answer has none.
func readSavedNotes(raw []byte, sent asked, isDryRun, isReplayed bool) (ToldList[SavedNote], bool) {
	if raw == nil && sent.notes > 0 && isReplayed {
		return ToldList[SavedNote]{}, true
	}
	notes, ok := optionalList(raw, newLimit("notes", sent.notes), func(raw []byte) (SavedNote, bool) {
		var read struct {
			ID      json.RawMessage `json:"id"`
			Version int64           `json:"version"`
			Changed *bool           `json:"changed"`
		}
		if !readObject(raw, &read) || read.Version <= 0 || read.Changed == nil {
			return SavedNote{}, false
		}
		if string(read.ID) == "null" {
			return SavedNote{nil, read.Version, *read.Changed}, isDryRun
		}
		id, ok := readID(read.ID)
		return SavedNote{&id, read.Version, *read.Changed}, ok
	})
	return ToldList[SavedNote]{notes, true}, ok && len(notes) == sent.notes
}

// checkNote refuses parts of a remember or a forget that a program has lost. value is one of encodeValue.
func checkNote(op, name string, value any) error {
	switch name {
	case "version", "replaces":
		if !isVersion(value) {
			return refuse(name + " must be the number that recall gave. Read the note again with Recall")
		}
	case "also", "about", "space", "source", "until":
		text, isText := value.(string)
		if raw, isRaw := value.(json.RawMessage); isRaw {
			at := afterSpace(raw, 0)
			text, isText = readText(raw[at:endOf(raw, at)])
		}
		if op == opRemember && (!isText || isBlank(text)) {
			return refuse(name + " of a note must not be empty. Leave it out when the note has none")
		}
	case "pinned":
		if raw, isRaw := value.(json.RawMessage); value == nil || isRaw && isNull(raw) {
			return refuse("pinned must be true or false. Leave it out to keep the pin")
		}
	case "links":
		if !areLinks(value) {
			return refuse("links of a note must be a list of the ids of notes. Leave it out when the note has none")
		}
	case "record":
		if !isIDToSend(value) {
			return refuse(wrongRecord)
		}
	case "cites":
		if !areCites(value) {
			return refuse("cites of a note must be a list of records, such as orders/17. Leave it out when the note has none")
		}
	case "vector":
		if !isVector(value) {
			return refuse(wrongVector)
		}
	case noteReason:
		return refuse("a note in a write cannot have a reason. Give it to WriteOptions")
	}
	return nil
}

// isVersion accepts each integer type and a json.RawMessage, but not a text.
func isVersion(value any) bool {
	switch v := value.(type) {
	case string:
		return false
	case json.RawMessage:
		if _, isText := readText(v); isText {
			return false
		}
	}
	return isIDToSend(value)
}

const wrongVector = "a vector needs the name of a model and at least one number, and each number must be finite"

const wrongRecord = "record must be the id of the record, from 1 to 9223372036854775807. Without one, leave it out"

func isVector(value any) bool {
	text, err := appendJSON(nil, value)
	var read struct {
		Model  string     `json:"model"`
		Values []*float64 `json:"values"`
	}
	return err == nil && readObject(text, &read) && !isBlank(read.Model) && len(read.Values) > 0 &&
		!slices.Contains(read.Values, nil)
}

func areLinks(value any) bool {
	text, err := appendJSON(nil, value)
	return err == nil && items(text, func(id []byte) bool { return isIDToSend(json.RawMessage(id)) })
}

func areCites(value any) bool {
	text, err := appendJSON(nil, value)
	return err == nil && items(text, func(raw []byte) bool {
		cite, isText := readText(raw)
		return isText && !isBlank(cite)
	})
}

func isBlank(text string) bool { return strings.TrimSpace(text) == "" }
