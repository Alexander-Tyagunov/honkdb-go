package honkdb

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
)

// This file is about new names for fields and collections. The names can change until the API contract of the server is
// final.

const (
	opRenameField      = "rename_field"
	opRenameCollection = "rename_collection"
	reuseNames         = "reuse_names"
)

// RenameField gives a stored or computed field another name. Queries, imports and programs that use the old name fail
// afterwards, so call [Client.DryRun] with the change first. After the first rename in a database, earlier versions of
// HonkDB cannot open it. [Undo] does not take a rename back: send a second one.
func RenameField(collection, field, to string) Change {
	return Change{opRenameField, map[string]any{"collection": collection, "field": field, "to": to}}
}

// RenameCollection gives a collection another name. The rest is as in [RenameField].
func RenameCollection(collection, to string) Change {
	return Change{opRenameCollection, map[string]any{"collection": collection, "to": to}}
}

// ReuseNames returns the change with old names that it can use again. It is for [RenameField], [RenameCollection],
// [AddFields], and for create_collection and set_computed in an [Operation]. It needs a token with the role admin and at
// least one name. A program that still uses such a name then reads and writes other data, so the owner of the database
// decides. The client never sets this itself.
func (c Change) ReuseNames(names ...string) Change {
	list := make([]any, len(names))
	for i, name := range names {
		list[i] = name
	}
	return c.with(reuseNames, list)
}

// Renamed is a field or a collection that a write renamed, or would rename.
type Renamed struct {
	// Collection and Field are the names before the change. Field is empty when the collection has the new name.
	Collection, Field string
	// To is the new name.
	To string
	// RulesChanged is the number of saved rules and unique groups with a new text.
	RulesChanged int64
	// LinksChanged is the number of link fields with the new name of their target.
	LinksChanged int64
	// Rules has the names of these rules and groups. Only a token with the role admin gets them.
	Rules ToldList[string]
	// RolesNotChanged has the names of the roles that do not work and keep their text. The server does not tell when there
	// are none, and only a token with the role admin gets them.
	RolesNotChanged ToldList[string]
}

func (r Renamed) summary() string {
	return fmt.Sprintf("Renamed(%d rules, %d links)", r.RulesChanged, r.LinksChanged)
}

// Format hides the names.
func (r Renamed) Format(f fmt.State, _ rune) { hidden(f, r.summary()) }

// LogValue hides the names in log/slog.
func (r Renamed) LogValue() slog.Value { return slog.StringValue(r.summary()) }

// asked is what the client must know about the changes of a request to read the answer.
type asked struct {
	changes, notes int
	// content is the number of changes that have a result in content.
	content             int
	addsFields, renames bool
}

func askedBy(changes []Change) asked {
	has := func(ops ...string) bool {
		return slices.ContainsFunc(changes, func(change Change) bool { return slices.Contains(ops, change.op) })
	}
	notes, content := 0, 0
	for _, change := range changes {
		if change.op == opRemember {
			notes++
		}
		if slices.Contains(contentOps, change.op) {
			content++
		}
	}
	return asked{len(changes), notes, content, has(opAddFields), has(opRenameField, opRenameCollection)}
}

// readRenamed reads renamed of an answer. Without it, there was no rename only when none was sent and the answer is not a
// repeated one.
func readRenamed(raw []byte, isMissed bool, most *limit) (ToldList[Renamed], bool) {
	if raw == nil && isMissed {
		return ToldList[Renamed]{}, true
	}
	renamed, ok := optionalList(raw, most, renamedReader(most))
	return ToldList[Renamed]{renamed, true}, ok
}

// renamedReader counts the names of the rules with the values of the answer.
func renamedReader(most *limit) func([]byte) (Renamed, bool) {
	return func(raw []byte) (Renamed, bool) {
		var read struct {
			Collection string          `json:"collection"`
			Field      json.RawMessage `json:"field"`
			To         string          `json:"to"`
			Rules      *int64          `json:"rules_changed"`
			Links      *int64          `json:"links_changed"`
			Names      json.RawMessage `json:"rules"`
			NotChanged json.RawMessage `json:"roles_not_changed"`
		}
		if !readObject(raw, &read) || read.Collection == "" || read.To == "" || read.Rules == nil || *read.Rules < 0 ||
			read.Links == nil || *read.Links < 0 {
			return Renamed{}, false
		}
		field, hasField := readText(read.Field)
		isRight := hasField && field != "" || string(read.Field) == "null"
		rules, hasRules := toldTexts(read.Names, most)
		notChanged, hasRoles := toldTexts(read.NotChanged, most)
		return Renamed{read.Collection, field, read.To, *read.Rules, *read.Links, rules, notChanged},
			isRight && hasRules && hasRoles
	}
}

// toldTexts reads a list of texts, which is "not told" when it is missing.
func toldTexts(raw []byte, most *limit) (ToldList[string], bool) {
	if raw == nil {
		return ToldList[string]{}, true
	}
	texts, ok := list(raw, most, readText)
	return ToldList[string]{texts, true}, ok
}

// hasNames is for reuse_names as a value of encodeValue. It is true for a list with at least one name, and no other value.
func hasNames(value any) bool {
	names, isList := value.([]any)
	if raw, isRaw := value.(json.RawMessage); isRaw {
		isList = items(raw, func(raw []byte) bool {
			name, _ := readText(raw)
			names = append(names, name)
			return true
		})
	}
	return isList && len(names) > 0 && !slices.ContainsFunc(names, func(name any) bool {
		text, _ := name.(string)
		return isBlank(text)
	})
}
