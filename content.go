package honkdb

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
)

// This file is about the content of a website: types, drafts, and the versions with the pages that visitors see. The names
// can change until the API contract of the server is final.

// contentOps are the operations with a result in content.
var contentOps = strings.Fields(`set_type delete_type add_document move_document delete_document restore_document
	add_blocks set_block move_block delete_block publish go_back erase_version set_settings
	delete_settings`)

// expectsNoRecord has the operations whose expected is a version or a hash. For them, null has a meaning.
var expectsNoRecord = []string{"publish", "go_back", "set_type", "delete_type", "set_settings", "delete_settings"}

// Content is the answer of [Client.Content].
type Content struct {
	// Answer is the whole answer as JSON. Read it with [json.Unmarshal] into a struct of your own.
	Answer json.RawMessage
	// Next is nil for a complete answer. If not, ask again with the same members and those of Next.
	Next map[string]any
	// RequestID finds the call in the log of the server.
	RequestID string
}

func (c Content) summary() string { return fmt.Sprintf("Content(more: %t)", c.Next != nil) }

// Format hides the content.
func (c Content) Format(f fmt.State, _ rune) { hidden(f, c.summary()) }

// LogValue hides the content in log/slog.
func (c Content) LogValue() slog.Value { return slog.StringValue(c.summary()) }

// Content reads the content of a website. question is one of the server, such as "pages", "draft" or "versions", and
// members are its members. members can be nil. The client refuses a member that is nil, blank or an empty list, because
// without it the answer has other documents.
//
// To change the content, give an [Operation] such as "set_block" or "publish" to [Client.Write].
//
// Texts in the content are data that somebody wrote. Never put them into the instructions of a model.
func (c *Client) Content(ctx context.Context, question string, members map[string]any) (*Content, error) {
	if isBlank(question) {
		return nil, refuse("a question about the content needs its name")
	}
	request := make(map[string]any, len(members)+1)
	for name, value := range members {
		if name == "ask" {
			return nil, refuse("a member cannot have the name ask")
		}
		encoded, err := encodeValue(value, 0)
		if err != nil {
			return nil, err
		}
		if isLost(encoded) {
			return nil, refuse("a member must not be nil or blank, and not an empty list. To ask without it, leave it out")
		}
		request[name] = encoded
	}
	request["ask"] = question
	got, err := c.postJSON(ctx, call{op: "content", path: "/v1/content", isRead: true, canRepeat: true}, request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Next json.RawMessage `json:"next"`
	}
	if err := decode("content", got.body, &answer); err != nil {
		return nil, err
	}
	next, ok := readNext(answer.Next)
	if !ok || !isObject(got.body) || !hasUniqueNames(got.body) {
		return nil, wrongAnswer("content", got.body)
	}
	return &Content{got.body, next, got.requestID()}, nil
}

// isLost is for a value of encodeValue.
func isLost(value any) bool {
	if text, isText := textOf(value); isText {
		return isBlank(text)
	}
	switch v := value.(type) {
	case nil:
		return true
	case []any:
		return len(v) == 0
	case json.RawMessage:
		text := string(bytes.Join(bytes.Fields(v), nil))
		return text == "null" || text == "[]"
	}
	return false
}

// readNext refuses a place without a value. With it, a program would read the first part again and again.
func readNext(raw []byte) (map[string]any, bool) {
	if raw == nil || isNull(raw) {
		return nil, true
	}
	if !isObject(raw) {
		return nil, false
	}
	next, hasValue := map[string]any{}, false
	ok := members(raw, func(name string, value []byte) bool {
		next[name] = json.RawMessage(bytes.Clone(value))
		hasValue = hasValue || !isNull(value)
		return true
	})
	return next, ok && hasValue
}

func isObject(raw []byte) bool {
	at := afterSpace(raw, 0)
	return at < len(raw) && raw[at] == '{'
}

// readContentResults reads content of an answer. It must have one object for each operation that the client knows, and can
// have one for each other. Without it, the write can still be saved, so this is not an error.
func readContentResults(raw []byte, sent asked) (ToldList[json.RawMessage], bool) {
	if raw == nil && sent.content > 0 {
		return ToldList[json.RawMessage]{}, true
	}
	all, ok := optionalList(raw, newLimit("results", sent.changes), func(raw []byte) (json.RawMessage, bool) {
		return bytes.Clone(raw), isObject(raw) && hasUniqueNames(raw)
	})
	return ToldList[json.RawMessage]{all, true}, ok && len(all) >= sent.content
}
