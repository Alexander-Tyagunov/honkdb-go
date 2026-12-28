package honkdb

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// The names in this file can change until the API contract of the server is final.

// Kind tells what a program can do about an [Error]. Compare it with errors.Is:
//
//	if errors.Is(err, honkdb.ErrUnknownOutcome) { ... }
type Kind string

// An error has exactly one of these kinds. Those of the kinds ErrRolesCanUse and ErrNoteExists also match
// ErrRequest.
//
// "Nothing was saved" is not certain after a write with a Code that this version of the client does not know. The text of
// the error then says: look at what is saved.
const (
	// ErrConfig: an option, the address or the token is not valid.
	ErrConfig Kind = "config"
	// ErrConnection: there is no connection, or it broke.
	ErrConnection Kind = "connection"
	// ErrTimeout: there was no answer in time, or the caller stopped the call. No write was saved.
	ErrTimeout Kind = "timeout"
	// ErrAuth: the server does not accept the token, or its role does not permit the call.
	ErrAuth Kind = "auth"
	// ErrRequest: the client or the server refused the input. Nothing was saved.
	ErrRequest Kind = "request"
	// ErrRolesCanUse: roles of the database would see or write a new field. Nothing was saved. A person decides if they
	// can, see [Change.RolesCanUse].
	ErrRolesCanUse Kind = "roles can use"
	// ErrNoteExists: the topic of a note has another text. Nothing was saved. Read the note with [Client.Recall], decide, and
	// send its version with [NoteReplaces].
	ErrNoteExists Kind = "note exists"
	// ErrRecordChanged: a record no longer has the values or the file that the write expects. Nothing was saved. Read the
	// record again before you decide what to write.
	ErrRecordChanged Kind = "record changed"
	// ErrBusy: the server has no place for the call now.
	ErrBusy Kind = "busy"
	// ErrServer: the server failed.
	ErrServer Kind = "server"
	// ErrProtocol: the answer is not one of a HonkDB server, is cut, or is too large.
	ErrProtocol Kind = "protocol"
	// ErrUnknownOutcome: a write was sent, but there is no clear answer. It can be saved. Look at
	// the data before you send it again. Such an error matches no other kind, so a program that
	// repeats after ErrTimeout does not repeat a write. It wraps no error.
	ErrUnknownOutcome Kind = "unknown outcome"
	// ErrSavedAnswerUnavailable: an earlier try of this call saved the write, but the server cannot show its answer any
	// more, for example because the token has fewer rights now. Do not send the write again. Such an error matches no other
	// kind. It comes only with [WithWriteKeys].
	ErrSavedAnswerUnavailable Kind = "saved, answer unavailable"
)

// Error lets a Kind be the target of errors.Is.
func (k Kind) Error() string { return "honkdb: " + string(k) }

// Error is each error of this package. Its text has the operation, the status, the code and a fixed
// reason of this package. It never has a value, a token, an address or a text of the server.
type Error struct {
	Kind Kind
	// Op is the call, such as "query". It is empty when nothing was sent.
	Op string
	// Status is the HTTP status, or 0 when no answer with an error is the reason.
	Status int
	// Code is the reason for programs, such as "not_unique". It is empty when the answer does not come
	// from the API. The server can have codes that are not in its documentation yet. Four codes come only from
	// the client: "repeated_name" is for an answer with an object that has a name twice, "answer_too_large" for an
	// answer over a limit of this client, "request_check_failed" for an answer that has no proof that it is for
	// this request, and "file_hash_mismatch" for a file whose content does not have the hash that the server sent.
	// [Client.Edit] also makes "record_not_found" itself, with the status 0, when its query finds no record.
	Code string
	// RequestID finds the request in the log of the server. It can be empty.
	RequestID string

	reason string
	// It is behind a pointer, so fmt shows an address when this struct is a part of another one.
	details *serverText
	// Only an error of the context. Other errors can have a part of the answer in their text.
	cause error
}

type serverText struct {
	message, hint string
	start, end    int
	hasSpan       bool
	position      int
}

func (e *Error) Error() string { return e.summary() }

func (e Error) summary() string {
	text := e.Kind.Error()
	if e.Op != "" {
		text += ": " + e.Op
	}
	if e.Status != 0 {
		text += ": status " + strconv.Itoa(e.Status)
	}
	if e.Code != "" {
		text += ", code " + e.Code
	}
	if e.reason != "" {
		text += ": " + e.reason
	}
	return text
}

// Format hides the text of the server for each verb.
func (e Error) Format(f fmt.State, _ rune) { hidden(f, e.summary()) }

// LogValue hides the text of the server in log/slog.
func (e Error) LogValue() slog.Value { return slog.StringValue(e.summary()) }

// Is compares the kind. ErrRolesCanUse and ErrNoteExists are also an ErrRequest.
func (e *Error) Is(target error) bool {
	kind, ok := target.(Kind)
	return ok && (kind == e.Kind || kind == ErrRequest && (e.Kind == ErrRolesCanUse || e.Kind == ErrNoteExists))
}

// Unwrap returns [context.Canceled], [context.DeadlineExceeded] or nil. After a write was sent, it is nil: a
// program that repeats after such an error could save the changes twice.
func (e *Error) Unwrap() error { return e.cause }

// ServerMessage returns the text of the server. It can have names of collections, fields and choices, and
// names from the request. Do not log it or show it to other persons.
func (e *Error) ServerMessage() string { return e.text().message }

// ServerHint returns how to correct the input. It can have data, as [Error.ServerMessage].
func (e *Error) ServerHint() string { return e.text().hint }

// Span returns the bytes of Query.Text that are wrong. ok is false when the server sent none.
func (e *Error) Span() (start, end int, ok bool) {
	text := e.text()
	return text.start, text.end, text.hasSpan
}

// Position returns the number of the change that is the reason, starting with 1. It is 0 when no single
// change is. For [Client.Load], it is the number of the line, so 2 is the first change.
func (e *Error) Position() int { return e.text().position }

func (e *Error) text() serverText {
	if e.details == nil {
		return serverText{}
	}
	return *e.details
}

func refuse(reason string) *Error       { return &Error{Kind: ErrRequest, reason: reason} }
func refuseConfig(reason string) *Error { return &Error{Kind: ErrConfig, reason: reason} }

func protocolError(op, reason string) *Error {
	return &Error{Kind: ErrProtocol, Op: op, reason: reason}
}

func notHonk(op string) *Error {
	return protocolError(op, "the answer is not one of a HonkDB server")
}

// unknown makes an error of a write that was sent. It keeps the rest, such as the status, but not the cause.
func unknown(e *Error) *Error {
	e.Kind, e.cause = ErrUnknownOutcome, nil
	// A dry run can end here too. The program must look at the data, and not ask for less.
	e.reason = strings.TrimSuffix(e.reason, askForLess)
	return e
}

// notSent tells that a failed call reached no server, so nothing can be saved.
func notSent(e *Error) *Error {
	e.reason += ", nothing was sent"
	return e
}

// addDetails reads the error of the API. Without a code it is not one, and nothing changes. Then it returns what is wrong
// with the answer.
func (e *Error) addDetails(body []byte) *Error {
	var answer struct {
		Error json.RawMessage `json:"error"`
	}
	var read struct {
		Code     string `json:"code"`
		Message  string `json:"message"`
		Hint     string `json:"hint"`
		Start    *int   `json:"start"`
		End      *int   `json:"end"`
		Position int    `json:"position"`
	}
	if decode(e.Op, body, &answer) != nil || !readObject(answer.Error, &read) || !isCode(read.Code) {
		return wrongAnswer(e.Op, body)
	}
	text := &serverText{message: read.Message, hint: read.Hint, position: max(read.Position, 0)}
	if read.Start != nil && read.End != nil && *read.Start >= 0 && *read.End >= *read.Start {
		text.start, text.end, text.hasSpan = *read.Start, *read.End, true
	}
	if read.Code == codeChanged && e.Status == http.StatusConflict {
		// Its text could tell what the other client wrote, so only the position stays.
		e.Kind, text = ErrRecordChanged, &serverText{position: text.position}
	} else if read.Code == codeRoles && e.Status == http.StatusConflict {
		e.Kind = ErrRolesCanUse
	} else if read.Code == codeNote && e.Status == http.StatusConflict {
		e.Kind = ErrNoteExists
	}
	e.Code, e.details = read.Code, text
	return e
}

const (
	codeChanged  = "record_changed"
	codeInternal = "internal"
	codeNotFound = "record_not_found"
	codeNote     = "note_exists"
	codeRoles    = "roles_can_use"
	// codeSaved is not in knownCodes, because the write is saved. It counts only for a write with a key.
	codeSaved = "saved_answer_unavailable"
)

// knownCodes are the codes in the API contract after which a write saved nothing. After a code of a
// later server, the write can be saved.
var knownCodes = strings.Fields(`already_used backup_running broken_link busy check_failed content_exists cursor_expired disk_full forbidden
	id_exists invalid_input invalid_query invalid_request invalid_value key_reused method_not_allowed name_retired
	no_backup_dir no_content no_views not_allowed not_found not_unique note_exists owner_only query_timeout
	query_too_large rate_limited record_changed record_not_found request_timeout request_too_large required
	result_too_large role_in_use roles_can_use same_name too_many_renames unauthorized unknown_name write_too_large
	wrong_host wrong_signature`)

const (
	lookAtData = "this version of the client does not know the code. Look at what is saved before you send the write again"
	isSaved    = "the write is saved, but its answer cannot be shown. Do not send it again"
	askNote    = "the topic has another text. Read it with Recall, decide, and send its version with NoteReplaces"
	askPerson  = "roles of the database would see or write the new field. A person decides if they can"
)

// reasonOf adds what the program should do after an error of the API.
func (e *Error) reasonOf(isWrite bool) string {
	switch {
	case e.Kind == ErrRolesCanUse:
		return askPerson
	case e.Kind == ErrNoteExists:
		return askNote
	case isWrite && e.Code != codeInternal && !slices.Contains(knownCodes, e.Code):
		return lookAtData
	}
	return ""
}

// isCode accepts only letters and _, because the code is in the text of an error.
func isCode(text string) bool {
	return text != "" && len(text) <= 40 && strings.Trim(text, "abcdefghijklmnopqrstuvwxyz_") == ""
}
