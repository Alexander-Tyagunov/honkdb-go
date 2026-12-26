package lobsterdb

import (
	"bytes"
	"encoding/json"
	"math"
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

// limit counts things in an answer, up to the most that the client reads.
type limit struct {
	things    string
	most, all int
}

func newLimit(things string, most int) *limit { return &limit{things: things, most: most} }

// take is false for the first thing over the limit. Then the reader stops.
func (l *limit) take() bool {
	l.all++
	return !l.isOver()
}

func (l *limit) isOver() bool { return l.all > l.most }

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
	width := newLimit("columns", maxColumns)
	columns, hasColumns := list(answer.Columns, width, readText)
	types, hasTypes := list(answer.Types, newLimit("columns", maxColumns), readText)
	var stats struct {
		Plan      string `json:"plan"`
		Rows      int64  `json:"rows"`
		Scanned   int64  `json:"scanned"`
		Truncated *bool  `json:"truncated"`
		Elapsed   int64  `json:"elapsed_us"`
	}
	if !hasColumns || !hasTypes || len(columns) != len(types) || !readObject(answer.Stats, &stats) ||
		stats.Truncated == nil || stats.Scanned < 0 || stats.Elapsed < 0 || stats.Rows < 0 {
		return nil, wrongAnswer("query", body, width)
	}
	if stats.Rows > maxRows {
		return nil, wrongAnswer("query", body, &limit{"rows", maxRows, maxRows + 1})
	}
	if values := int(stats.Rows) * len(columns); values > maxValues {
		return nil, wrongAnswer("query", body, &limit{"values", maxValues, values})
	}
	read := resultDecoders(types)
	rows := make([][]any, 0, stats.Rows)
	hasRows := items(answer.Rows, func(raw []byte) bool {
		if len(rows) == cap(rows) {
			return false
		}
		row, ok := readRow(raw, read)
		rows = append(rows, row)
		return ok
	})
	if !hasRows || int64(len(rows)) != stats.Rows {
		failed := wrongAnswer("query", body)
		if failed.Code == "" {
			failed.reason = "the rows do not fit the columns"
		}
		return nil, failed
	}
	return &Result{Columns: columns, Types: types, Rows: rows, Stats: Stats{
		stats.Plan, stats.Rows, stats.Scanned, *stats.Truncated,
		time.Duration(stats.Elapsed) * time.Microsecond,
	}}, nil
}

// list reads an array up to a limit. ok is false also when there is no array.
func list[T any](raw []byte, most *limit, read func([]byte) (T, bool)) (all []T, ok bool) {
	all = []T{}
	ok = items(raw, func(raw []byte) bool {
		if !most.take() {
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

// resultDecoders are for the columns of a query.
func resultDecoders(types []string) []decoder {
	read := make([]decoder, len(types))
	for i, name := range types {
		read[i] = decoderOf(name)
		if kind, _, _ := strings.Cut(name, " "); kind == "link" {
			// A query can return a parameter of the caller, and this can be a 0 with the type of a link.
			read[i] = intDecoder(0)
		}
	}
	return read
}

func readRow(raw []byte, read []decoder) (row []any, ok bool) {
	row = make([]any, 0, len(read))
	ok = items(raw, func(raw []byte) bool {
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
	return row, ok && len(row) == len(read)
}

func decoderOf(name string) decoder {
	kind, _, _ := strings.Cut(name, " ")
	switch kind {
	case "int":
		return intDecoder(math.MinInt64)
	case "link":
		return intDecoder(1)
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
			var v struct {
				Name string          `json:"name"`
				Type string          `json:"type"`
				Size int64           `json:"size"`
				Hash json.RawMessage `json:"sha256"`
			}
			ok := readObject(raw, &v)
			hash, isText := readText(v.Hash)
			isRight := v.Hash == nil || isText && isHash(hash)
			return FileInfo{v.Name, v.Type, v.Size, hash}, ok && v.Name != "" && v.Size >= 0 && isRight
		}
	case "json":
		// This is the text that a person or a program saved. It can have a name twice, and the caller gets it as it is.
		return func(raw []byte) (any, bool) { return json.RawMessage(raw), true }
	default:
		return func(raw []byte) (any, bool) { return json.RawMessage(raw), hasUniqueNames(raw) }
	}
}

func intDecoder(least int64) decoder {
	return func(raw []byte) (any, bool) {
		v, ok := readInt(raw)
		return v, ok && v >= least
	}
}

// readInt reads an integer, which is a string in an answer: many languages lose digits of a JSON number.
func readInt(raw []byte) (int64, bool) {
	text, ok := readText(raw)
	if !ok {
		return 0, false
	}
	return parseInt(text)
}

// parseInt accepts only the one form that the server writes: no plus, and no zero in front.
func parseInt(text string) (int64, bool) {
	number, err := strconv.ParseInt(text, 10, 64)
	return number, err == nil && strconv.FormatInt(number, 10) == text
}

// readID reads the id of a record.
func readID(raw []byte) (int64, bool) {
	id, ok := readInt(raw)
	return id, ok && id > 0
}

// readNewID reads an id in inserted_ids. When the server repeats an answer, "0" stands for an id that it does not tell.
func readNewID(isReplayed bool) func([]byte) (*int64, bool) {
	return func(raw []byte) (*int64, bool) {
		id, ok := readInt(raw)
		if id == 0 {
			return nil, ok && isReplayed
		}
		return &id, ok && id > 0
	}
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
