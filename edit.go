package lobsterdb

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxRuns = 5
	// firstWait is the longest time before the second run. It doubles for each later one.
	firstWait = 20 * time.Millisecond
	// maxFieldName is the limit of the server for the bytes of a name.
	maxFieldName = 100
)

// Edit reads fields of a record, calls change with them, and saves the fields that change returns. When another client
// changed one of these fields in the meantime, it reads again and calls change again. So no change is lost.
//
// change only calculates. It can run up to 5 times, so it must not send mail, charge money or do anything else outside
// the database. It can return only names from fields. An error of change stops Edit, and Edit returns it as it is.
//
// When change returns no fields, Edit writes nothing, and both the result and the error are nil.
//
// After 5 runs, the error is [ErrRecordChanged], and nothing was saved. This can happen when many clients change one
// record. After [ErrUnknownOutcome], the change can be saved, and Edit does not call change again. The time limit of a
// call is for all runs together. It does not stop change itself, but the context that change gets ends with it.
//
// fields cannot have a field of the type file or json, or a computed one. For a computed one, the server refuses the
// write, and change has already run. options can be nil.
func (c *Client) Edit(
	ctx context.Context, collection string, id int64, fields []string,
	change func(ctx context.Context, record *RecordView) (Record, error), options *WriteOptions,
) (*WriteResult, error) {
	if change == nil {
		return nil, refuse("an edit needs a function")
	}
	fields = slices.Clone(fields) // The function could change the list of the caller.
	query, err := editQuery(collection, id, fields)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithTimeout(ctx, c.calls.set.call)
	defer stop()
	for run := 1; ; run++ {
		record, expected, err := c.readForEdit(ctx, query, id, fields)
		if err != nil {
			return nil, nothingSaved(err)
		}
		values, err := change(ctx, record)
		if err != nil {
			return nil, err
		}
		for name := range values {
			if !slices.Contains(fields, name) {
				return nil, refuse("the function returned a field that is not in the list of this edit")
			}
		}
		if len(values) == 0 {
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, stoppedEdit(ctx)
		}
		// Each run is a new write with a new body. A key for a safe write belongs here: a new one for each run. Only
		// the same bytes, sent again after a lost answer, can have the same key.
		saved, err := c.Write(ctx, []Change{Update(collection, id, values).Expect(expected)}, options)
		if err == nil {
			return saved, nil
		}
		// Write returns this kind only for a complete answer that nothing was saved.
		if !errors.Is(err, ErrRecordChanged) || run == maxRuns {
			return nil, nothingSaved(err)
		}
		select {
		case <-ctx.Done():
			return nil, stoppedEdit(ctx)
		case <-time.After(rand.N(firstWait << (run - 1))):
		}
	}
}

// editQuery puts names into the text of a query, so it accepts only those that cannot be anything else there.
func editQuery(collection string, id int64, fields []string) (Query, error) {
	if !isCollectionName(collection) {
		return Query{}, refuse("the name of the collection is not valid for an edit")
	}
	if id <= 0 {
		return Query{}, refuse("the number of a record or a change must be more than 0")
	}
	if len(fields) == 0 {
		return Query{}, refuse("an edit needs at least one field")
	}
	names := make(map[string]bool, len(fields))
	for _, field := range fields {
		if !isFieldName(field) {
			return Query{}, refuse("the name of a field is not valid for an edit")
		}
		if names[field] {
			return Query{}, refuse("a field is in the list twice")
		}
		names[field] = true
	}
	text := collection + " | where id = $id | select id, " + strings.Join(fields, ", ")
	return Query{Text: text, Params: map[string]any{"id": id}}, nil
}

// readForEdit returns the record, and each value as the JSON of the answer.
func (c *Client) readForEdit(
	ctx context.Context, query Query, id int64, fields []string,
) (*RecordView, Record, error) {
	request, err := queryRequest(query)
	if err != nil {
		return nil, nil, err
	}
	got, result, err := c.query(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	isOther := !slices.Equal(result.Columns, slices.Concat([]string{"id"}, fields)) || len(result.Rows) > 1 ||
		len(result.Rows) == 1 && result.Rows[0][0] != any(id)
	if isOther || result.Stats.Truncated {
		return nil, nil, protocolError("query", "the answer does not fit the edit")
	}
	if len(result.Rows) == 0 {
		return nil, nil, &Error{
			Kind: ErrRequest, Op: "query", Code: codeNotFound, RequestID: result.RequestID,
			reason: "the record does not exist, or the token cannot read it",
		}
	}
	record := &RecordView{make(map[string]viewValue, len(fields))}
	for i, field := range fields {
		kind, _, _ := strings.Cut(result.Types[i+1], " ")
		if !slices.Contains(editKinds, kind) {
			return nil, nil, refuse("an edit cannot have a field of the type file or json, or of a type that " +
				"this version does not know")
		}
		if kind == "link" && result.Rows[0][i+1] == any(int64(0)) {
			return nil, nil, protocolError("query", "the answer does not fit the edit") // No record has the id 0.
		}
		record.fields[field] = viewValue{kind, result.Rows[0][i+1]}
	}
	// decodeResult has checked the form, so there is one row with a value for each field.
	var answer struct {
		Rows [][]json.RawMessage `json:"rows"`
	}
	if err := decode("query", got.body, &answer); err != nil {
		return nil, nil, err
	}
	expected := make(Record, len(fields))
	for i, field := range fields {
		raw := answer.Rows[0][i+1]
		if raw == nil {
			raw = json.RawMessage("null")
		}
		expected[field] = raw
	}
	return record, expected, nil
}

// stoppedEdit is the error when the time ends or the caller stops, and no write is open.
func stoppedEdit(ctx context.Context) error {
	reason := "the time is over"
	if errors.Is(ctx.Err(), context.Canceled) {
		reason = "the caller stopped the call"
	}
	return nothingSaved(&Error{Kind: ErrTimeout, Op: "edit", reason: reason, cause: ctx.Err()})
}

// nothingSaved adds this fact to an error that does not tell it. Each earlier write of the edit had a certain answer.
func nothingSaved(err error) error {
	var failed *Error
	if errors.As(err, &failed) && (failed.Kind == ErrTimeout || failed.Kind == ErrConnection) {
		if failed.reason != "" {
			failed.reason += ", "
		}
		failed.reason += "nothing was saved"
	}
	return err
}

// editKinds are the types whose values the server compares.
var editKinds = []string{
	"int", "link", "float", "decimal", "money", "bool", "string", "choice", "date", "timestamp", "appointment",
}

// valueWords are constants or operators in a query, in upper and lower case.
var valueWords = []string{"not", "true", "false", "null"}

// isName accepts only a text that the server reads as one name, or refuses. It decides about letters outside ASCII.
func isName(text string) bool {
	if text == "" || len(text) > maxFieldName || !utf8.ValidString(text) || text[0] >= '0' && text[0] <= '9' {
		return false
	}
	for _, c := range text {
		isPlain := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
		if c < utf8.RuneSelf && !isPlain || unicode.IsSpace(c) || unicode.IsControl(c) {
			return false
		}
	}
	return true
}

func isFieldName(text string) bool {
	return isName(text) && text != "id" && !slices.Contains(valueWords, strings.ToLower(text))
}

// isCollectionName also refuses the words of SQL that a query cannot start with.
func isCollectionName(text string) bool {
	lower := strings.ToLower(text)
	return isName(text) && lower != "select" && lower != "from"
}
