package lobsterdb

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
)

// This file is about the answer of [Client.Schema].

// Schema is the structure of the database, as far as the token can see it. A name that is not here can still be taken.
type Schema struct {
	// Version changes when another part of the schema changes, except for a Count.
	Version string
	// Zone is the time zone of the database.
	Zone string
	// History is nil when the database keeps none, and when IsHistoryTold is false.
	History *SchemaHistory
	// IsHistoryTold is false for a token with a role of the database.
	IsHistoryTold bool
	Caller        SchemaCaller
	Collections   []SchemaCollection
	// RequestID finds the call in the log of the server.
	RequestID string
}

// SchemaHistory tells how long the database keeps the history.
type SchemaHistory struct {
	// Days is nil when it keeps the history for ever.
	Days *int64
}

// SchemaCaller is the token of this client.
type SchemaCaller struct {
	Name string
	// Role is "read", "write" or "admin".
	Role string
	// DatabaseRole is empty for a token without one.
	DatabaseRole string
	// CanRemember is true when the token can use [Client.Remember] and [Client.Forget].
	CanRemember bool
}

// SchemaCollection is one collection.
type SchemaCollection struct {
	Name string
	// Access is "read" or "write". Take each other text as no right to write.
	Access string
	// IsMemory is true for the collection with the notes of [Client.Remember].
	IsMemory bool
	// IsFiltered is true when the token sees only some of the records. Then Count is nil.
	IsFiltered bool
	Count      *int64
	Fields     []SchemaField
	Computed   []SchemaComputed
	Checks     []SchemaCheck
	// UniqueTogether has lists of fields whose values together are only in one record.
	UniqueTogether [][]string
}

// SchemaField is a field of a collection.
type SchemaField struct {
	Name string
	// Type is a type such as "string", "money EUR" or "link customers".
	Type string
	// Choices is empty for each other type than "choice".
	Choices                   []string
	Indexed, Required, Unique bool
	// Default is the JSON of the server, or nil. For a date it can be the text "today()".
	Default json.RawMessage
	// DefaultExpression and Auto are empty without one.
	DefaultExpression, Auto string
}

// SchemaComputed is a field that the server calculates.
type SchemaComputed struct{ Name, Type, Expression string }

// SchemaCheck is a rule for each record of a collection. Message can be empty.
type SchemaCheck struct{ Condition, Message string }

func (s Schema) summary() string { return fmt.Sprintf("Schema(%d collections)", len(s.Collections)) }

// Format hides the names.
func (s Schema) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides the names in log/slog.
func (s Schema) LogValue() slog.Value { return slog.StringValue(s.summary()) }

func (s SchemaCaller) summary() string { return "SchemaCaller" }

// Format hides the names.
func (s SchemaCaller) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides the names in log/slog.
func (s SchemaCaller) LogValue() slog.Value { return slog.StringValue(s.summary()) }

func (s SchemaCollection) summary() string {
	return fmt.Sprintf("SchemaCollection(%d fields)", len(s.Fields))
}

// Format hides the names.
func (s SchemaCollection) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides the names in log/slog.
func (s SchemaCollection) LogValue() slog.Value { return slog.StringValue(s.summary()) }

func (s SchemaField) summary() string { return "SchemaField" }

// Format hides the name and the default.
func (s SchemaField) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides them in log/slog.
func (s SchemaField) LogValue() slog.Value { return slog.StringValue(s.summary()) }

func (s SchemaComputed) summary() string { return "SchemaComputed" }

// Format hides the expression.
func (s SchemaComputed) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides it in log/slog.
func (s SchemaComputed) LogValue() slog.Value { return slog.StringValue(s.summary()) }

func (s SchemaCheck) summary() string { return "SchemaCheck" }

// Format hides the condition.
func (s SchemaCheck) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides it in log/slog.
func (s SchemaCheck) LogValue() slog.Value { return slog.StringValue(s.summary()) }

// Schema returns the collections, the fields and the rules that the token can see.
func (c *Client) Schema(ctx context.Context) (*Schema, error) {
	got, err := c.calls.do(ctx, call{
		op: "schema", method: http.MethodGet, path: "/v1/schema", want: typeJSON, max: maxResponse,
		isRead: true, canRepeat: true,
	})
	if err != nil {
		return nil, err
	}
	var read struct {
		Version     *string         `json:"version"`
		Zone        *string         `json:"zone"`
		History     json.RawMessage `json:"history"`
		Caller      json.RawMessage `json:"caller"`
		Collections json.RawMessage `json:"collections"`
	}
	if err := decode("schema", got.body, &read); err != nil {
		return nil, err
	}
	// One limit for all lists, because each entry needs more memory than its bytes.
	most := newLimit("parts of the schema", maxValues/4)
	history, isTold, hasHistory := readSchemaHistory(read.History)
	caller, hasCaller := readCaller(read.Caller)
	collections, ok := list(read.Collections, most, schemaCollectionReader(most))
	if !ok || !hasHistory || !hasCaller || read.Version == nil || read.Zone == nil {
		return nil, wrongAnswer("schema", got.body, most)
	}
	return &Schema{*read.Version, *read.Zone, history, isTold, caller, collections, got.requestID()}, nil
}

func isNullJSON(raw []byte) bool { return string(raw) == "null" }

func readSchemaHistory(raw []byte) (_ *SchemaHistory, isTold, ok bool) {
	if raw == nil || isNullJSON(raw) {
		return nil, raw != nil, true
	}
	var read struct {
		Days json.RawMessage `json:"days"`
	}
	if !readObject(raw, &read) {
		return nil, true, false
	}
	days, ok := numberOrNull(read.Days)
	return &SchemaHistory{days}, true, ok
}

// numberOrNull reads a number of things or null. A missing member is wrong.
func numberOrNull(raw []byte) (number *int64, ok bool) {
	ok = raw != nil && json.Unmarshal(raw, &number) == nil && (number == nil || *number >= 0)
	return number, ok
}

func readCaller(raw []byte) (SchemaCaller, bool) {
	var read struct {
		Name        *string         `json:"name"`
		Role        *string         `json:"role"`
		Database    json.RawMessage `json:"database_role"`
		CanRemember bool            `json:"can_remember"`
	}
	if !readObject(raw, &read) || read.Name == nil || read.Role == nil {
		return SchemaCaller{}, false
	}
	role, isText := readText(read.Database)
	return SchemaCaller{*read.Name, *read.Role, role, read.CanRemember}, isText || isNullJSON(read.Database)
}

func schemaCollectionReader(most *limit) func([]byte) (SchemaCollection, bool) {
	return func(raw []byte) (SchemaCollection, bool) {
		var read struct {
			Name     *string         `json:"name"`
			Access   *string         `json:"access"`
			Memory   bool            `json:"memory"`
			Filtered *bool           `json:"is_filtered"`
			Count    json.RawMessage `json:"count"`
			Fields   json.RawMessage `json:"fields"`
			Computed json.RawMessage `json:"computed"`
			Checks   json.RawMessage `json:"checks"`
			Together json.RawMessage `json:"unique_together"`
		}
		if !readObject(raw, &read) || read.Name == nil || read.Access == nil || read.Filtered == nil {
			return SchemaCollection{}, false
		}
		count, hasCount := numberOrNull(read.Count)
		fields, hasFields := list(read.Fields, most, schemaFieldReader(most))
		computed, hasComputed := list(read.Computed, most, readComputed)
		checks, hasChecks := optionalList(read.Checks, most, readCheck)
		together, ok := optionalList(read.Together, most, func(raw []byte) ([]string, bool) {
			return list(raw, most, readText)
		})
		return SchemaCollection{
			*read.Name, *read.Access, read.Memory, *read.Filtered, count, fields, computed, checks, together,
		}, hasCount && hasFields && hasComputed && hasChecks && ok
	}
}

func schemaFieldReader(most *limit) func([]byte) (SchemaField, bool) {
	return func(raw []byte) (SchemaField, bool) {
		var read struct {
			Name       *string         `json:"name"`
			Type       *string         `json:"type"`
			Choices    json.RawMessage `json:"choices"`
			Indexed    *bool           `json:"indexed"`
			Required   *bool           `json:"required"`
			Unique     *bool           `json:"unique"`
			Default    json.RawMessage `json:"default"`
			Expression string          `json:"default_expression"`
			Auto       string          `json:"auto"`
		}
		if !readObject(raw, &read) || read.Name == nil || read.Type == nil || read.Indexed == nil ||
			read.Required == nil || read.Unique == nil {
			return SchemaField{}, false
		}
		choices, ok := optionalList(read.Choices, most, readText)
		return SchemaField{
			*read.Name, *read.Type, choices, *read.Indexed, *read.Required, *read.Unique, read.Default, read.Expression, read.Auto,
		}, ok
	}
}

func readComputed(raw []byte) (SchemaComputed, bool) {
	var read struct {
		Name       *string `json:"name"`
		Type       *string `json:"type"`
		Expression *string `json:"expression"`
	}
	if !readObject(raw, &read) || read.Name == nil || read.Type == nil || read.Expression == nil {
		return SchemaComputed{}, false
	}
	return SchemaComputed{*read.Name, *read.Type, *read.Expression}, true
}

func readCheck(raw []byte) (SchemaCheck, bool) {
	var read struct {
		Condition *string `json:"condition"`
		Message   string  `json:"message"`
	}
	if !readObject(raw, &read) || read.Condition == nil {
		return SchemaCheck{}, false
	}
	return SchemaCheck{*read.Condition, read.Message}, true
}
