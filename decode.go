package lobsterdb

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// The limits stop an answer whose many small values need far more memory than its bytes. The server
	// gives at most 100,000 rows, 1000 entries of a history and 100 records of a dry run.
	maxRows    = 100_000
	maxValues  = 4_000_000
	maxColumns = 10_000
	maxEntries = 10_000
)

func decodeResult(body []byte) (*Result, error) {
	var answer struct {
		Columns json.RawMessage `json:"columns"`
		Types   json.RawMessage `json:"types"`
		Rows    json.RawMessage `json:"rows"`
		Stats   json.RawMessage `json:"stats"`
	}
	if err := decode("query", body, &answer); err != nil {
		return nil, err
	}
	columns, hasColumns := list(answer.Columns, maxColumns, readText)
	types, hasTypes := list(answer.Types, maxColumns, readText)
	var stats struct {
		Plan      string `json:"plan"`
		Rows      int64  `json:"rows"`
		Scanned   int64  `json:"scanned"`
		Truncated *bool  `json:"truncated"`
		Elapsed   int64  `json:"elapsed_us"`
	}
	if !hasColumns || !hasTypes || len(columns) != len(types) || !readObject(answer.Stats, &stats) ||
		stats.Truncated == nil || stats.Scanned < 0 || stats.Elapsed < 0 ||
		stats.Rows < 0 || stats.Rows > maxRows || stats.Rows*int64(len(columns)) > maxValues {
		return nil, notLobster("query")
	}
	read := make([]decoder, len(types))
	for i, name := range types {
		read[i] = decoderOf(name)
	}
	rows := make([][]any, 0, stats.Rows)
	hasRows := items(answer.Rows, func(raw []byte) bool {
		if len(rows) == cap(rows) {
			return false
		}
		row := make([]any, 0, len(read))
		isRow := items(raw, func(raw []byte) bool {
			if len(row) == len(read) {
				return false
			}
			if string(raw) == "null" {
				row = append(row, nil)
				return true
			}
			value, ok := read[len(row)](raw)
			row = append(row, value)
			return ok
		})
		rows = append(rows, row)
		return isRow && len(row) == len(read)
	})
	if !hasRows || int64(len(rows)) != stats.Rows {
		return nil, protocolError("query", "the rows do not fit the columns")
	}
	return &Result{Columns: columns, Types: types, Rows: rows, Stats: Stats{
		stats.Plan, stats.Rows, stats.Scanned, *stats.Truncated,
		time.Duration(stats.Elapsed) * time.Microsecond,
	}}, nil
}

// list reads an array with at most max items. ok is false also when there is no array.
func list[T any](raw []byte, max int, read func([]byte) (T, bool)) (all []T, ok bool) {
	all = []T{}
	ok = items(raw, func(raw []byte) bool {
		if len(all) == max {
			return false
		}
		one, ok := read(raw)
		all = append(all, one)
		return ok
	})
	return all, ok
}

// items gives each item of an array to visit, without a copy. The JSON library already checked raw. It
// stops when visit returns false.
func items(raw []byte, visit func([]byte) bool) bool {
	at := afterSpace(raw, 0)
	if at == len(raw) || raw[at] != '[' {
		return false
	}
	at = afterSpace(raw, at+1)
	for raw[at] != ']' {
		end := endOf(raw, at)
		if !visit(raw[at:end:end]) {
			return false
		}
		if at = afterSpace(raw, end); raw[at] == ',' {
			at = afterSpace(raw, at+1)
		}
	}
	return true
}

func afterSpace(raw []byte, at int) int {
	for at < len(raw) && (raw[at] == ' ' || raw[at] == '\n' || raw[at] == '\r' || raw[at] == '\t') {
		at++
	}
	return at
}

// endOf returns the index after the value that starts at start.
func endOf(raw []byte, start int) int {
	depth, isInText := 0, false
	for at := start; at < len(raw); at++ {
		switch c := raw[at]; {
		case isInText:
			if c == '\\' {
				at++
			} else if c == '"' {
				isInText = false
			}
		case c == '"':
			isInText = true
		case c == '{' || c == '[':
			depth++
		case c == '}' || c == ']':
			if depth == 0 {
				return at
			}
			depth--
		case depth == 0 && (c == ',' || c == ' ' || c == '\n' || c == '\r' || c == '\t'):
			return at
		}
	}
	return len(raw)
}

// decoder reads one JSON value that is not null. The form of a value does not tell its type: a float
// can look like an integer.
type decoder func(raw []byte) (any, bool)

func decoderOf(name string) decoder {
	kind, _, _ := strings.Cut(name, " ")
	switch kind {
	case "int":
		return func(raw []byte) (any, bool) {
			v, ok := readInt(raw)
			return v, ok
		}
	case "link":
		return func(raw []byte) (any, bool) {
			v, ok := readID(raw)
			return v, ok
		}
	case "float":
		return func(raw []byte) (any, bool) {
			v, err := strconv.ParseFloat(string(raw), 64)
			return v, err == nil
		}
	case "decimal", "money":
		return textAs(func(s string) (any, bool) {
			v, err := ParseDecimal(s)
			return v, err == nil
		})
	case "bool":
		return func(raw []byte) (any, bool) {
			isTrue := string(raw) == "true"
			return isTrue, isTrue || string(raw) == "false"
		}
	case "string", "choice":
		return textAs(func(s string) (any, bool) { return s, true })
	case "date":
		return textAs(func(s string) (any, bool) {
			v, err := ParseDate(s)
			return v, err == nil
		})
	case "timestamp":
		return textAs(func(s string) (any, bool) {
			v, err := time.Parse(time.RFC3339Nano, s)
			return v.UTC(), err == nil
		})
	case "appointment":
		return textAs(func(s string) (any, bool) {
			v, ok := parseAppointment(s)
			return v, ok
		})
	case "file":
		return func(raw []byte) (any, bool) {
			var v FileInfo
			ok := readObject(raw, &v)
			return v, ok && v.Name != "" && v.Size >= 0
		}
	default:
		return func(raw []byte) (any, bool) { return json.RawMessage(raw), true }
	}
}

// readInt reads an integer, which is a string in an answer: many languages lose digits of a JSON number.
func readInt(raw []byte) (int64, bool) {
	text, ok := readText(raw)
	if !ok || !isDigits(strings.TrimPrefix(text, "-")) {
		return 0, false
	}
	number, err := strconv.ParseInt(text, 10, 64)
	return number, err == nil
}

// readID reads the id of a record.
func readID(raw []byte) (int64, bool) {
	id, ok := readInt(raw)
	return id, ok && id > 0
}

// apiNames are the names that the client reads in an answer.
var apiNames = strings.Fields(`after at before by change changes code collection columns committed defaults
	defaults_complete dry_run elapsed_us end error file hint id inserted_ids message more name plan position reason
	record records rows scanned schema size start states stats triggers truncated type types undoes`)

// readObject reads an object of the API. The library also takes "Committed" for "committed", and the last one of two
// equal names. Another program could read such an answer in another way, so both are errors.
func readObject(raw []byte, into any) bool {
	if json.Unmarshal(raw, into) != nil {
		return false
	}
	seen := map[string]bool{}
	return members(raw, func(name string, _ []byte) bool {
		if slices.Contains(apiNames, name) {
			isNew := !seen[name]
			seen[name] = true
			return isNew
		}
		// Only names with other characters can be one of these in another form.
		return strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_") == "" ||
			!slices.ContainsFunc(apiNames, func(known string) bool { return strings.EqualFold(name, known) })
	})
}

func readText(raw []byte) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	// Most texts have no escape. Then the bytes between the quotes are the text.
	if bytes.IndexByte(raw, '\\') < 0 {
		return string(raw[1 : len(raw)-1]), true
	}
	var v string
	err := json.Unmarshal(raw, &v)
	return v, err == nil
}

func textAs(read func(string) (any, bool)) decoder {
	return func(raw []byte) (any, bool) {
		s, ok := readText(raw)
		if !ok {
			return nil, false
		}
		return read(s)
	}
}
