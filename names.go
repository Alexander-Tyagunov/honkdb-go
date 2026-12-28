package honkdb

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// These are codes of an [Error] that come only from the client, like codeWrongCheck.
const (
	codeRepeatedName = "repeated_name"
	codeTooLarge     = "answer_too_large"
	codeWrongFile    = "file_hash_mismatch"
)

// askForLess is the advice for an answer over a limit, but not for a write.
const askForLess = ". Ask for fewer rows, fields or entries"

// maxNames is the most names in one object of an answer, because each one needs far more memory than its bytes.
const maxNames = 10_000

// apiNames are the names that the client reads in an answer.
var apiNames = strings.Fields(`about access added_fields after also at auto before breaks by caller
	can_remember change changed changes checks choices cites code collection collections column columns committed computed
	condition content count created cut database_role days default default_expression defaults defaults_complete deleted
	dry_run elapsed_us empty end error examples expression field fields file filled fits from from_others hint history id
	idempotency indexed inserted inserted_ids is_filtered level limits links links_changed load_bytes memory message model
	more name next note notes older_versions outside parts pinned plan position reason record records refs refs_complete
	renamed request_bytes required reuse_risk role roles_changed roles_not_changed rows rules rules_changed scanned schema
	schema_changes schema_kept score second_links seconds sha256 size source space start states stats steps stops_at
	target text to topic triggers truncated type types undoes unique unique_together until updated use value values
	version visible_to_roles writable_by_roles zone`)

// names tells about the names in JSON.
type names int

const (
	areUnique names = iota
	areRepeated
	areTooMany
)

// namesIn looks at the names in each object of valid JSON, with at most limit names in one of them. Two programs can
// read a name that is there twice in different ways, so a check of one says nothing about the other one.
//
// It reads the text once. To read the content of each object again would take longer with each level.
func namesIn(raw []byte, limit int) names {
	// open has the names of each object around the place, and nil before the first one and for a list.
	var open []map[string]bool
	for at := 0; at < len(raw); {
		switch raw[at] {
		case '{', '[':
			open = append(open, nil)
		case '}', ']':
			open = open[:len(open)-1]
		case '"':
			end := endOfText(raw, at)
			next := afterSpace(raw, end)
			// Only a name has a colon after it.
			if next < len(raw) && raw[next] == ':' {
				name, _ := readText(raw[at:end])
				seen := open[len(open)-1]
				if seen == nil {
					seen = map[string]bool{}
					open[len(open)-1] = seen
				}
				if seen[name] {
					return areRepeated
				}
				if seen[name] = true; len(seen) > limit {
					return areTooMany
				}
			}
			at = next
			continue
		}
		at++
	}
	return areUnique
}

func hasUniqueNames(raw []byte) bool { return namesIn(raw, maxNames) == areUnique }

// readObject reads an object of the API. The library also takes "Committed" for "committed", and the last one of two
// equal names. Another program could read such an answer in another way, so both are errors. The caller must check
// each member that into has as a json.RawMessage.
func readObject(raw []byte, into any) bool {
	if json.Unmarshal(raw, into) != nil {
		return false
	}
	seen := map[string]bool{}
	return members(raw, func(name string, value []byte) bool {
		if seen[name] || len(seen) == maxNames {
			return false
		}
		seen[name] = true
		// Only names with other characters can be one of the API in another form.
		if strings.Trim(name, "abcdefghijklmnopqrstuvwxyz_") != "" && !slices.Contains(apiNames, name) &&
			slices.ContainsFunc(apiNames, func(known string) bool { return strings.EqualFold(name, known) }) {
			return false
		}
		isList := value[0] == '{' || value[0] == '['
		return !isList || isRaw(into, name) || hasUniqueNames(value)
	})
}

// isRaw tells if a struct has this member as a json.RawMessage.
func isRaw(into any, name string) bool {
	fields := reflect.TypeOf(into).Elem()
	for i := range fields.NumField() {
		field := fields.Field(i)
		if field.Tag.Get("json") == name {
			return field.Type == reflect.TypeFor[json.RawMessage]()
		}
	}
	return false
}

// otherMembers returns the members of an answer that a struct does not have. decode has checked the answer.
func otherMembers(body []byte, read any) map[string]json.RawMessage {
	known := map[string]bool{}
	fields := reflect.TypeOf(read).Elem()
	for i := range fields.NumField() {
		known[fields.Field(i).Tag.Get("json")] = true
	}
	other := map[string]json.RawMessage{}
	members(body, func(name string, value []byte) bool {
		if !known[name] {
			// A copy, so that it does not hold the whole answer in memory.
			other[name] = bytes.Clone(value)
		}
		return true
	})
	return other
}

// decode reads JSON. The error does not have a part of it.
func decode(op string, body []byte, into any) error {
	if !utf8.Valid(body) || !isShallow(body, maxAnswerDepth) || !readObject(body, into) {
		return wrongAnswer(op, body)
	}
	return nil
}

// wrongAnswer makes the error for an answer that the client cannot read. A repeated name is the reason also when it is
// in a value of the type json and something else is wrong: the readers do not tell their reason. limits are those that
// the readers used.
func wrongAnswer(op string, body []byte, limits ...*limit) *Error {
	failed := notHonk(op)
	if !utf8.Valid(body) || !isShallow(body, maxAnswerDepth) || !json.Valid(body) {
		return failed
	}
	found := namesIn(body, maxNames)
	if found == areRepeated {
		failed.Code, failed.reason = codeRepeatedName, "an object in the answer has a name twice"
		return failed
	}
	if found == areTooMany {
		limits = append(limits, &limit{"names in an object", maxNames, maxNames + 1})
	}
	for _, l := range limits {
		if l.isOver() {
			failed.Code = codeTooLarge
			failed.reason = "the answer has too many " + l.things + " for this client (limit " + withCommas(l.most) + ")"
			// After a write, this advice would be wrong.
			if op == "query" || op == "history" || op == "dry run" {
				failed.reason += askForLess
			}
			break
		}
	}
	return failed
}

func withCommas(number int) string {
	text := strconv.Itoa(number)
	for at := len(text) - 3; at > 0; at -= 3 {
		text = text[:at] + "," + text[at:]
	}
	return text
}

// hasUniqueNamesToSend is for JSON of the caller. Only the size of a request limits its names.
func hasUniqueNamesToSend(raw []byte) bool { return namesIn(raw, math.MaxInt) == areUnique }
