package lobsterdb

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
)

// The names in this file can change: the server says that this part of its API is a draft.

// PatternOption adds texts or a field to [Client.TryPattern].
type PatternOption func(request map[string]any)

// PatternValues gives texts to try. The server takes at most 20 with 64 KiB together.
func PatternValues(texts ...string) PatternOption {
	values := make([]any, len(texts))
	for i, text := range texts {
		values[i] = text
	}
	return func(request map[string]any) { request["values"] = values }
}

// PatternField tries the pattern on all values of a field with the type string or choice. The client refuses an empty
// name, because without the field the answer looks as if nothing breaks the pattern.
func PatternField(collection, field string) PatternOption {
	return func(request map[string]any) {
		request["column"] = map[string]any{"collection": collection, "field": field}
	}
}

// PatternResult is the answer of [Client.TryPattern].
type PatternResult struct {
	// Parts explains the pattern, with one entry for each part.
	Parts []PatternPart
	// Values has one entry for each text of [PatternValues], in the same order.
	Values []PatternFit
	// Column is nil without [PatternField].
	Column *PatternColumn
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (r PatternResult) summary() string {
	return fmt.Sprintf("PatternResult(%d parts, %d values)", len(r.Parts), len(r.Values))
}

// Format hides the pattern and the data.
func (r PatternResult) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides them in log/slog.
func (r PatternResult) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// PatternPart explains the bytes from Start to End of the pattern. A part with a higher Level is inside the one before it.
type PatternPart struct {
	Start, End, Level int64
	Text              string
}

func (p PatternPart) summary() string { return fmt.Sprintf("PatternPart(%d to %d)", p.Start, p.End) }

// Format hides the text, which can have a part of the pattern.
func (p PatternPart) Format(f fmt.State, _ rune) { hidden(f, p.summary()) }

// LogValue hides it in log/slog.
func (p PatternPart) LogValue() slog.Value { return slog.StringValue(p.summary()) }

// PatternFit tells if a complete text fits a pattern.
type PatternFit struct {
	Fits bool
	// StopsAt is the byte of the first character that does not fit. It is nil when the text fits, and when it ends too
	// early.
	StopsAt *int64
}

// PatternColumn has the numbers of the records that this client can see. For a client with a role of the database, others
// can still have a value that breaks the pattern.
type PatternColumn struct {
	Fits, Breaks int64
	// Empty is the number of records without a value.
	Empty int64
	// Examples has the first values that do not fit, at most 20.
	Examples []PatternExample
	// Condition is the text for a check with this pattern.
	Condition string
}

func (c PatternColumn) summary() string {
	return fmt.Sprintf("PatternColumn(%d fit, %d break it, %d empty)", c.Fits, c.Breaks, c.Empty)
}

// Format hides the examples and the condition.
func (c PatternColumn) Format(f fmt.State, _ rune) { hidden(f, c.summary()) }

// LogValue hides them in log/slog.
func (c PatternColumn) LogValue() slog.Value { return slog.StringValue(c.summary()) }

// PatternExample is the value of a record that does not fit.
type PatternExample struct {
	ID    int64
	Value string
	// Cut is true when Value is only the start of the text in the record. StopsAt can then be after its end.
	Cut bool
	PatternFit
}

func (e PatternExample) summary() string { return "PatternExample" }

// Format hides the value.
func (e PatternExample) Format(f fmt.State, _ rune) { hidden(f, e.summary()) }

// LogValue hides it in log/slog.
func (e PatternExample) LogValue() slog.Value { return slog.StringValue(e.summary()) }

// TryPattern explains a pattern and tries it on texts and on a field. It changes nothing.
//
// Ask the server, and do not use the package regexp for it: the two can give different results.
func (c *Client) TryPattern(ctx context.Context, pattern string, options ...PatternOption) (*PatternResult, error) {
	request := map[string]any{"pattern": pattern}
	for _, option := range options {
		option(request)
	}
	column, hasColumn := request["column"].(map[string]any)
	for _, name := range column {
		if isBlank(name.(string)) {
			return nil, refuse("PatternField needs the name of a collection and of a field. Without a field, leave it out")
		}
	}
	const op = "try pattern"
	got, err := c.postJSON(ctx, call{op: op, path: "/v1/pattern", isRead: true, canRepeat: true}, request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Parts  json.RawMessage `json:"parts"`
		Values json.RawMessage `json:"values"`
		Column json.RawMessage `json:"column"`
	}
	if err := decode(op, got.body, &answer); err != nil {
		return nil, err
	}
	result := &PatternResult{RequestID: got.requestID()}
	most := newLimit("parts", maxEntries)
	parts, hasParts := list(answer.Parts, most, func(raw []byte) (PatternPart, bool) {
		return readPatternPart(raw, int64(len(pattern)))
	})
	texts, _ := request["values"].([]any)
	values, hasValues := list(answer.Values, newLimit("values", len(texts)), readPatternFit)
	if !hasParts || !hasValues || len(values) != len(texts) || hasColumn != (answer.Column != nil) {
		return nil, wrongAnswer(op, got.body, most)
	}
	for i, value := range values {
		// A program can cut its text at this place.
		if value.StopsAt != nil && *value.StopsAt > int64(len(texts[i].(string))) {
			return nil, wrongAnswer(op, got.body)
		}
	}
	result.Parts, result.Values = parts, values
	if hasColumn {
		column, ok := readPatternColumn(answer.Column)
		if !ok {
			return nil, wrongAnswer(op, got.body)
		}
		result.Column = &column
	}
	return result, nil
}

func readPatternPart(raw []byte, length int64) (PatternPart, bool) {
	var read struct {
		Start *int64  `json:"start"`
		End   *int64  `json:"end"`
		Level *int64  `json:"level"`
		Text  *string `json:"text"`
	}
	if !readObject(raw, &read) || read.Start == nil || read.End == nil || read.Level == nil || read.Text == nil ||
		*read.Start < 0 || *read.End < *read.Start || *read.End > length || *read.Level < 0 {
		return PatternPart{}, false
	}
	return PatternPart{*read.Start, *read.End, *read.Level, *read.Text}, true
}

func readPatternFit(raw []byte) (PatternFit, bool) {
	var read struct {
		Fits    *bool           `json:"fits"`
		StopsAt json.RawMessage `json:"stops_at"`
	}
	if !readObject(raw, &read) || read.Fits == nil {
		return PatternFit{}, false
	} else if read.StopsAt == nil {
		return PatternFit{Fits: *read.Fits}, true
	}
	var at *int64
	ok := json.Unmarshal(read.StopsAt, &at) == nil && at != nil && *at >= 0 && !*read.Fits
	return PatternFit{StopsAt: at}, ok
}

func readPatternColumn(raw []byte) (PatternColumn, bool) {
	var read struct {
		Fits      *int64          `json:"fits"`
		Breaks    *int64          `json:"breaks"`
		Empty     *int64          `json:"empty"`
		Examples  json.RawMessage `json:"examples"`
		Condition *string         `json:"condition"`
	}
	if !readObject(raw, &read) || read.Fits == nil || read.Breaks == nil || read.Empty == nil || read.Condition == nil ||
		min(*read.Fits, *read.Breaks, *read.Empty) < 0 {
		return PatternColumn{}, false
	}
	examples, ok := list(read.Examples, newLimit("examples", maxEntries), readPatternExample)
	return PatternColumn{*read.Fits, *read.Breaks, *read.Empty, examples, *read.Condition}, ok
}

func readPatternExample(raw []byte) (PatternExample, bool) {
	var read struct {
		ID    json.RawMessage `json:"id"`
		Value *string         `json:"value"`
		Cut   *bool           `json:"cut"`
	}
	if !readObject(raw, &read) || read.Value == nil || read.Cut == nil {
		return PatternExample{}, false
	}
	id, hasID := readID(read.ID)
	fit, ok := readPatternFit(raw)
	return PatternExample{id, *read.Value, *read.Cut, fit}, hasID && ok
}
