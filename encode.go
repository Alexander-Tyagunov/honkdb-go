package honkdb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"
	"unicode/utf8"
)

const (
	// maxRequestDepth is the limit of the server.
	maxRequestDepth = 64
	// maxAnswerDepth is for a value of the type json in a history or a dry run. An import can save a value with more
	// levels than a request: at most 127. The answer has 4 levels around it.
	maxAnswerDepth = 127 + 4
)

func encodeChange(change Change) (map[string]any, error) {
	if change.op == "" {
		return nil, refuse("it has no operation")
	}
	if _, ok := change.args["expected"].(Record); ok && change.op != "update" && change.op != "delete" {
		return nil, refuse("only an update or a delete can expect values")
	}
	_, hasFill := change.args["fill"].(Record)
	if _, hasRoles := change.args["roles_can_use"].(rolesCanUse); (hasFill || hasRoles) && change.op != opAddFields {
		return nil, refuse("only AddFields can have Fill or RolesCanUse")
	}
	encoded := make(map[string]any, len(change.args)+1)
	for name, value := range change.args {
		if name == "op" {
			return nil, refuse("a member cannot have the name op")
		}
		if (name == "id" || name == "change") && !isIDToSend(value) || name == "record" && !hasIDToSend(value) {
			return nil, refuse("the number of a record or a change must be from 1 to 9223372036854775807, " +
				"without a sign or a zero in front")
		}
		value, err := encodeValue(value, 0)
		if err != nil {
			return nil, err
		}
		if name == "expected" && !slices.Contains(expectsNoRecord, change.op) && isEmpty(value) {
			return nil, refuse("expected needs at least one value. Without a comparison, leave it out")
		}
		if label, isText := textOf(value); name == "ref" && (!isText || isBlank(label)) {
			return nil, refuse("a label must be a text that is not empty. Without one, leave it out")
		}
		if name == "fill" && change.op == opAddFields && hasWrongFill(value) {
			return nil, refuse("fill needs at least one value, and no null. Without values, leave it out")
		}
		if name == reuseNames && !hasNames(value) {
			return nil, refuse("a list of names to use again needs at least one name. Without one, leave it out")
		}
		if change.op == opRemember || change.op == opForget {
			if err := checkNote(change.op, name, value); err != nil {
				return nil, err
			}
		}
		encoded[name] = value
	}
	if _, hasVersion := encoded["version"]; change.op == opForget && !hasVersion {
		return nil, checkNote(change.op, "version", nil)
	}
	encoded["op"] = change.op
	return encoded, nil
}

// isEmpty is for a value of encodeValue. It is true for null and for an object without members.
func isEmpty(value any) bool {
	switch v := value.(type) {
	case nil:
		return true
	case map[string]any:
		return len(v) == 0
	case json.RawMessage:
		text := string(bytes.Join(bytes.Fields(v), nil))
		return text == "null" || text == "{}"
	}
	return false
}

// isIDToSend is for the number of a record or a change. A caller can give each value to [Operation].
func isIDToSend(value any) bool {
	text := ""
	switch v := value.(type) {
	case string:
		text = v
	case json.RawMessage:
		text = string(v)
		if quoted, ok := readText(v); ok {
			text = quoted
		}
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		text = fmt.Sprint(v)
	}
	id, ok := parseInt(text)
	return ok && id > 0
}

// hasIDToSend is false for a record with a wrong id. Most new records have none.
func hasIDToSend(record any) bool {
	fields, _ := record.(map[string]any)
	if own, ok := record.(Record); ok {
		fields = own
	}
	id := fields["id"]
	return id == nil || isIDToSend(id)
}

// encodeValue returns a value that the JSON library writes without a loss. An error has the name of the
// type and never the value.
func encodeValue(value any, depth int) (any, error) {
	if depth > maxRequestDepth {
		return nil, refuse("a value has too many levels")
	}
	switch v := value.(type) {
	case nil, bool, string, int, int8, int16, int32, int64, uint8, uint16, uint32:
		return v, nil
	case rolesCanUse:
		return bool(v), nil
	case uint:
		return encodeValue(uint64(v), depth)
	case uint64:
		if v > math.MaxInt64 {
			return nil, refuse("an integer does not fit in 64 bits with a sign")
		}
		return v, nil
	case float32:
		return encodeValue(float64(v), depth)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, refuse("a float must be finite")
		}
		return v, nil
	case Decimal:
		// The server reads a JSON number as a float, which loses digits.
		return v.String(), nil
	case RecordRef:
		if v.label == "" {
			return nil, refuse("a label must not be empty")
		}
		return map[string]any{"ref": v.label}, nil
	case Date:
		if _, err := ParseDate(v.String()); err != nil {
			return nil, err
		}
		return v.String(), nil
	case Appointment:
		return v.String(), nil
	case time.Time:
		v = v.UTC()
		if v.Year() < 1 || v.Year() > 9999 {
			return nil, refuse("the year of a time must be from 1 to 9999")
		}
		return v.Format("2006-01-02T15:04:05.999999Z"), nil
	case json.RawMessage:
		if !isShallow(v, maxRequestDepth) || !json.Valid(v) {
			return nil, refuse("a json.RawMessage is not valid JSON, or it has too many levels")
		}
		if !hasUniqueNamesToSend(v) {
			return nil, refuse("an object in a json.RawMessage has a name twice")
		}
		return v, nil
	case NewFile:
		if !isNewFileName(v.Name) {
			return nil, refuse("the name of the file is not valid")
		}
		// The library writes []byte as base64, but nil as null.
		file := map[string]any{"name": v.Name, "content": append([]byte{}, v.Content...)}
		if v.Type != "" {
			file["type"] = v.Type
		}
		return file, nil
	case Record:
		return encodeValue(map[string]any(v), depth)
	case map[string]any:
		out := make(map[string]any, len(v))
		for name, value := range v {
			encoded, err := encodeValue(value, depth+1)
			if err != nil {
				return nil, err
			}
			out[name] = encoded
		}
		return out, nil
	case []any:
		out := make([]any, len(v))
		for i, value := range v {
			encoded, err := encodeValue(value, depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = encoded
		}
		return out, nil
	default:
		return nil, refuse(fmt.Sprintf("a value cannot have the type %T", value))
	}
}

// appendJSON writes a value of encodeValue. A json.RawMessage keeps each byte, but the library would change some.
func appendJSON(out []byte, value any) ([]byte, error) {
	var err error
	switch v := value.(type) {
	case json.RawMessage:
		return append(out, v...), nil
	case map[string]any:
		out = append(out, '{')
		for i, name := range slices.Sorted(maps.Keys(v)) {
			if i > 0 {
				out = append(out, ',')
			}
			if out, err = appendJSON(out, name); err != nil {
				return nil, err
			}
			if out, err = appendJSON(append(out, ':'), v[name]); err != nil {
				return nil, err
			}
		}
		return append(out, '}'), nil
	case []any:
		out = append(out, '[')
		for i, item := range v {
			if i > 0 {
				out = append(out, ',')
			}
			if out, err = appendJSON(out, item); err != nil {
				return nil, err
			}
		}
		return append(out, ']'), nil
	default:
		text, err := json.Marshal(v)
		return append(out, text...), err
	}
}

// isText finds a text that is not UTF-8. The JSON library would replace a part of it without an error.
func isText(value any) bool {
	switch v := value.(type) {
	case string:
		return utf8.ValidString(v)
	case json.RawMessage:
		return utf8.Valid(v)
	case map[string]any:
		for name, value := range v {
			if !utf8.ValidString(name) || !isText(value) {
				return false
			}
		}
	case []any:
		for _, value := range v {
			if !isText(value) {
				return false
			}
		}
	}
	return true
}

// isShallow returns false for JSON with too many levels. The library permits 10,000.
func isShallow(data []byte, maxDepth int) bool {
	depth, isInText := 0, false
	for i := 0; i < len(data); i++ {
		switch c := data[i]; {
		case isInText && c == '\\':
			i++
		case c == '"':
			isInText = !isInText
		case isInText:
		case c == '{' || c == '[':
			if depth++; depth > maxDepth {
				return false
			}
		case c == '}' || c == ']':
			depth--
		}
	}
	return true
}
