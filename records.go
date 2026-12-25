package lobsterdb

import (
	"encoding/json"
	"time"
)

// maxFields is the most values of records in one answer.
const maxFields = 1_000_000

func newFieldLimit() *limit { return newLimit("field values", maxFields) }

// recordReader reads the records of one answer with the types that the answer has.
type recordReader struct {
	types  map[string]map[string]decoder
	fields *limit
}

func newRecordReader(types []byte, fields *limit) (*recordReader, bool) {
	r := &recordReader{map[string]map[string]decoder{}, fields}
	if types == nil {
		return r, true
	}
	ok := members(types, func(collection string, raw []byte) bool {
		if r.types[collection] != nil {
			return false
		}
		types := map[string]decoder{}
		r.types[collection] = types
		return r.fields.take() && members(raw, func(field string, raw []byte) bool {
			name, ok := readText(raw)
			isNew := types[field] == nil
			types[field] = decoderOf(name)
			return ok && isNew && r.fields.take()
		})
	})
	return r, ok
}

func (r *recordReader) record(collection string, raw []byte) (Record, bool) {
	record, types := Record{}, r.types[collection]
	ok := members(raw, func(field string, raw []byte) bool {
		if _, isTwice := record[field]; isTwice || !r.fields.take() {
			return false
		}
		if string(raw) == "null" {
			record[field] = nil
			return true
		}
		read := types[field]
		if read == nil && field == "id" {
			read = decoderOf("link")
		} else if read == nil {
			read = decoderOf("json")
		}
		value, ok := read(raw)
		record[field] = value
		return ok
	})
	return record, ok
}

func (r *recordReader) state(collection string, raw []byte) (State, bool) {
	switch string(raw) {
	case "null":
		return State{}, true
	case `"purged"`:
		return State{IsPurged: true}, true
	}
	record, ok := r.record(collection, raw)
	return State{Record: record}, ok
}

// change reads the difference of one record.
func (r *recordReader) change(raw []byte) (RecordChange, bool) {
	change, ok := r.dryChange(raw)
	return change, ok && change.ID != nil
}

// dryChange reads a difference of a dry run. For a token with a role of the database, a new record has no id.
func (r *recordReader) dryChange(raw []byte) (RecordChange, bool) {
	var read struct {
		Collection string          `json:"collection"`
		ID         json.RawMessage `json:"id"`
		Before     json.RawMessage `json:"before"`
		After      json.RawMessage `json:"after"`
	}
	if !readObject(raw, &read) || read.Collection == "" {
		return RecordChange{}, false
	}
	var id *int64
	hasID := string(read.Before) == "null"
	if read.ID != nil {
		var number int64
		number, hasID = readID(read.ID)
		id = &number
	}
	before, hasBefore := r.state(read.Collection, read.Before)
	after, hasAfter := r.state(read.Collection, read.After)
	return RecordChange{read.Collection, id, before, after}, hasID && hasBefore && hasAfter
}

func (r *recordReader) defaults(raw []byte) (Defaults, bool) {
	var read struct {
		Collection string          `json:"collection"`
		ID         json.RawMessage `json:"id"`
		Record     json.RawMessage `json:"record"`
	}
	if !readObject(raw, &read) || read.Collection == "" {
		return Defaults{}, false
	}
	id, hasID := readID(read.ID)
	record, hasRecord := r.record(read.Collection, read.Record)
	return Defaults{read.Collection, id, record}, hasID && hasRecord
}

// entry reads a change of the history. collection is that of the request for one record.
func (r *recordReader) entry(collection string, raw []byte) (HistoryEntry, bool) {
	var read struct {
		Change  int64           `json:"change"`
		At      time.Time       `json:"at"`
		By      string          `json:"by"`
		Reason  string          `json:"reason"`
		Undoes  int64           `json:"undoes"`
		Records int64           `json:"records"`
		Schema  bool            `json:"schema"`
		Before  json.RawMessage `json:"before"`
		After   json.RawMessage `json:"after"`
		Types   json.RawMessage `json:"types"`
		States  json.RawMessage `json:"states"`
		Renamed json.RawMessage `json:"renamed"`
	}
	// The answer about one change is also an entry, and History reads its other members.
	if !readObject(raw, &read) || read.Change <= 0 || read.At.IsZero() || read.Undoes < 0 ||
		read.Records < 0 {
		return HistoryEntry{}, false
	}
	entry := HistoryEntry{
		Change: read.Change, At: read.At.UTC(), By: read.By, Reason: read.Reason, Undoes: read.Undoes,
		Records: read.Records, IsSchema: read.Schema,
	}
	isBefore, isAfter := true, true
	if read.Before != nil {
		entry.Before, isBefore = r.state(collection, read.Before)
	}
	if read.After != nil {
		entry.After, isAfter = r.state(collection, read.After)
	}
	renamed, isList := toldTexts(read.Renamed, r.fields)
	entry.Renamed = renamed
	return entry, isBefore && isAfter && isList
}

// members gives each member of an object to visit, as items does for an array.
func members(raw []byte, visit func(name string, value []byte) bool) bool {
	at := afterSpace(raw, 0)
	if at == len(raw) || raw[at] != '{' {
		return false
	}
	at = afterSpace(raw, at+1)
	for raw[at] != '}' {
		end := endOfText(raw, at)
		name, ok := readText(raw[at:end])
		if !ok {
			return false
		}
		at = afterSpace(raw, afterSpace(raw, end)+1) // After the colon.
		end = endOf(raw, at)
		if !visit(name, raw[at:end:end]) {
			return false
		}
		if at = afterSpace(raw, end); raw[at] == ',' {
			at = afterSpace(raw, at+1)
		}
	}
	return true
}

// endOfText returns the index after the text that starts at start.
func endOfText(raw []byte, start int) int {
	at := start + 1
	for raw[at] != '"' {
		if raw[at] == '\\' {
			at++
		}
		at++
	}
	return at + 1
}
