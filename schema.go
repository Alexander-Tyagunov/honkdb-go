package lobsterdb

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
)

// This file is about new fields in a collection that exists. The names can change until the API contract of the server
// is final.

const opAddFields = "add_fields"

// rolesCanUse marks the member that [Change.RolesCanUse] adds.
type rolesCanUse bool

// AddFields adds fields to a collection that exists. A field has the members of a field in create_collection, such as
// name, type and required. Call [Client.DryRun] with the change first: [AddedField] tells which roles of the database
// would get the fields.
func AddFields(collection string, fields []map[string]any) Change {
	list := make([]any, len(fields))
	for i, field := range fields {
		list[i] = field
	}
	return Change{opAddFields, map[string]any{"collection": collection, "fields": list}}
}

// Fill returns the [AddFields] with values of new fields for all records that are there. Without it, they have null.
// values has at least one field, and no nil. A field of the type json or file cannot have one.
func (c Change) Fill(values Record) Change { return c.with("fill", values) }

// RolesCanUse returns the [AddFields] with the decision of a person. true means: each role of the database that can use
// the collection can use its new fields too. Without true, the error is [ErrRolesCanUse] when there is such a role. The
// client never sets this itself.
func (c Change) RolesCanUse(canUse bool) Change { return c.with("roles_can_use", rolesCanUse(canUse)) }

// AddedField is a field that a write added, or would add.
type AddedField struct {
	Collection, Field string
	// Filled is the number of records that got the value of Fill.
	Filled int64
	// VisibleToRoles and WritableByRoles tell which roles of the database would see or write the field. The server tells
	// this only in a dry run.
	VisibleToRoles, WritableByRoles RoleAccess
}

func (a AddedField) summary() string { return fmt.Sprintf("AddedField(%d filled)", a.Filled) }

// Format hides the names.
func (a AddedField) Format(f fmt.State, _ rune) { hidden(f, a.summary()) }

// LogValue hides the names in log/slog.
func (a AddedField) LogValue() slog.Value { return slog.StringValue(a.summary()) }

// RoleAccess tells which roles of the database have access. A token with the role admin gets the names. Another one gets
// only yes or no. The zero value is "not told", which does not mean that no role has access.
type RoleAccess struct {
	isTold, hasNames, isAny bool
	names                   []string
}

// Any tells if at least one role has access. When isTold is false, the server did not tell it.
func (a RoleAccess) Any() (hasAny, isTold bool) { return a.isAny, a.isTold }

// Names returns the names of the roles. When isTold is false, the server did not tell the names, and a role can have
// access. See [RoleAccess.Any].
func (a RoleAccess) Names() (names []string, isTold bool) { return a.names, a.hasNames }

func (a RoleAccess) summary() string {
	if !a.isTold {
		return "RoleAccess(not told)"
	}
	return fmt.Sprintf("RoleAccess(any: %t, names told: %t)", a.isAny, a.hasNames)
}

// Format hides the names.
func (a RoleAccess) Format(f fmt.State, _ rune) { hidden(f, a.summary()) }

// LogValue hides the names in log/slog.
func (a RoleAccess) LogValue() slog.Value { return slog.StringValue(a.summary()) }

// MarshalJSON writes the names, or true or false. null is for "not told".
func (a RoleAccess) MarshalJSON() ([]byte, error) {
	switch {
	case a.hasNames:
		return json.Marshal(a.names)
	case a.isTold:
		return json.Marshal(a.isAny)
	}
	return []byte("null"), nil
}

// SecondLink is a warning: the collection has two links to the target now, so has() in a query must name one of them.
type SecondLink struct {
	Collection, Field, Target string
	// Use is the text for a query, such as "has(orders.customer)".
	Use string
}

func (s SecondLink) summary() string { return "SecondLink" }

// Format hides the names.
func (s SecondLink) Format(f fmt.State, _ rune) { hidden(f, s.summary()) }

// LogValue hides the names in log/slog.
func (s SecondLink) LogValue() slog.Value { return slog.StringValue(s.summary()) }

// ToldList is a list that the server does not always tell. The zero value is "not told", which does not mean that the
// list is empty.
type ToldList[T any] struct {
	list   []T
	isTold bool
}

// Get returns the list. When isTold is false, the server did not tell it.
func (l ToldList[T]) Get() (list []T, isTold bool) { return l.list, l.isTold }

func (l ToldList[T]) summary() string {
	if !l.isTold {
		return "ToldList(not told)"
	}
	return fmt.Sprintf("ToldList(%d)", len(l.list))
}

// Format hides the items.
func (l ToldList[T]) Format(f fmt.State, _ rune) { hidden(f, l.summary()) }

// LogValue hides the items in log/slog.
func (l ToldList[T]) LogValue() slog.Value { return slog.StringValue(l.summary()) }

// MarshalJSON writes the list. null is for "not told".
func (l ToldList[T]) MarshalJSON() ([]byte, error) {
	if !l.isTold {
		return []byte("null"), nil
	}
	return json.Marshal(l.list)
}

func hasAddFields(changes []Change) bool {
	return slices.ContainsFunc(changes, func(change Change) bool { return change.op == opAddFields })
}

// readNewFields reads added_fields and second_links of an answer. After an add_fields, an answer without added_fields
// tells nothing about the new fields, so it does not tell either that there are no second links.
func readNewFields(
	added, links []byte, addsFields bool, most *limit,
) (ToldList[AddedField], ToldList[SecondLink], bool) {
	fields, hasFields := optionalList(added, most, addedFieldReader(most))
	warnings, hasLinks := optionalList(links, most, readSecondLink)
	if addsFields && added == nil {
		return ToldList[AddedField]{}, ToldList[SecondLink]{}, hasLinks
	}
	return ToldList[AddedField]{fields, true}, ToldList[SecondLink]{warnings, true}, hasFields && hasLinks
}

// optionalList reads a list that the server leaves out when it is empty.
func optionalList[T any](raw []byte, most *limit, read func([]byte) (T, bool)) ([]T, bool) {
	if raw == nil {
		return []T{}, true
	}
	return list(raw, most, read)
}

// addedFieldReader counts the names of the roles with the values of the answer.
func addedFieldReader(most *limit) func([]byte) (AddedField, bool) {
	return func(raw []byte) (AddedField, bool) {
		var read struct {
			Collection string          `json:"collection"`
			Field      string          `json:"field"`
			Filled     *int64          `json:"filled"`
			Visible    json.RawMessage `json:"visible_to_roles"`
			Writable   json.RawMessage `json:"writable_by_roles"`
		}
		if !readObject(raw, &read) || read.Collection == "" || read.Field == "" || read.Filled == nil || *read.Filled < 0 {
			return AddedField{}, false
		}
		visible, isVisible := readRoleAccess(read.Visible, most)
		writable, isWritable := readRoleAccess(read.Writable, most)
		return AddedField{read.Collection, read.Field, *read.Filled, visible, writable}, isVisible && isWritable
	}
}

func readRoleAccess(raw []byte, most *limit) (RoleAccess, bool) {
	switch string(raw) {
	case "":
		return RoleAccess{}, true
	case "true", "false":
		return RoleAccess{isTold: true, isAny: string(raw) == "true"}, true
	}
	names, ok := list(raw, most, readText)
	return RoleAccess{isTold: true, hasNames: true, isAny: len(names) > 0, names: names}, ok
}

func readSecondLink(raw []byte) (SecondLink, bool) {
	var read struct {
		Collection string `json:"collection"`
		Field      string `json:"field"`
		Target     string `json:"target"`
		Use        string `json:"use"`
	}
	ok := readObject(raw, &read)
	return SecondLink(read), ok && read.Collection != "" && read.Field != "" && read.Target != "" && read.Use != ""
}

// hasWrongFill is for a value of encodeValue. It is true for a fill without a value, and for one with a null.
func hasWrongFill(fill any) bool {
	if isEmpty(fill) {
		return true
	}
	hasNull := false
	switch v := fill.(type) {
	case map[string]any:
		for _, value := range v {
			raw, isRaw := value.(json.RawMessage)
			hasNull = hasNull || value == nil || isRaw && isNull(raw)
		}
	case json.RawMessage:
		// The server refuses a fill that is not an object.
		members(v, func(_ string, value []byte) bool {
			hasNull = hasNull || isNull(value)
			return true
		})
	}
	return hasNull
}

func isNull(raw []byte) bool {
	at := afterSpace(raw, 0)
	return string(raw[at:endOf(raw, at)]) == "null"
}
