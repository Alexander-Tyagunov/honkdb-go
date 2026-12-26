package lobsterdb

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"math"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// This file is about [Client.Export]. The server says that this part of its API is a draft.

const (
	// exportTime is a little more than the 10 minutes after which the server ends an export. The first bytes come only
	// after 32 KiB of rows, so a call that finds few of them is quiet for a long time.
	exportTime = 11 * time.Minute
	// maxLine is more than the 8 MiB that a row can have.
	maxLine = 9 << 20
)

// Export gives the rows of a query while they arrive. Close it when you no longer need it.
type Export struct {
	// Columns are the names, and Types the types, as in [Result].
	Columns, Types []string
	// RequestID finds the call in the log of the server.
	RequestID string

	read    []decoder
	stream  *stream
	isTaken atomic.Bool
}

func (e *Export) summary() string {
	if e == nil {
		return "Export"
	}
	return fmt.Sprintf("Export(%d columns)", len(e.Columns))
}

// Format hides the names.
func (e *Export) Format(f fmt.State, _ rune) { hidden(f, e.summary()) }

// LogValue hides the names in log/slog.
func (e *Export) LogValue() slog.Value { return slog.StringValue(e.summary()) }

// Export runs a query without the limit for the rows of [Client.Query]. All rows are from one moment. Query.MaxRows must
// be 0: use take in the query. The whole export, with the work of the program between two rows, has 11 minutes, or the
// time of ctx. A token can have one export at a time.
//
// The rows are complete only when the loop over [Export.Rows] ends without an error.
func (c *Client) Export(ctx context.Context, query Query) (*Export, error) {
	if query.MaxRows != 0 {
		return nil, refuse("an export has no MaxRows. Use take in the query")
	}
	request, err := queryRequest(query)
	if err != nil {
		return nil, err
	}
	// On its own connection, so that nothing of an export that ends in a wrong way can reach another call.
	prepared, err := jsonCall(call{
		op: "export", path: "/v1/export", isRead: true, canRepeat: true, isStream: true, isFresh: true,
	}, request)
	if err != nil {
		return nil, err
	}
	prepared.want, prepared.max = typeLines, math.MaxInt64
	got, err := c.calls.do(ctx, prepared)
	if err != nil {
		return nil, err
	}
	export := &Export{RequestID: got.requestID(), stream: got.stream}
	if err := export.readHead(got.body); err != nil {
		export.Close()
		return nil, err
	}
	return export, nil
}

func (e *Export) readHead(line []byte) error {
	var head struct {
		Columns json.RawMessage `json:"columns"`
		Types   json.RawMessage `json:"types"`
	}
	if err := decode("export", line, &head); err != nil {
		return err
	}
	width := newLimit("columns", maxColumns)
	columns, hasColumns := list(head.Columns, width, readText)
	types, hasTypes := list(head.Types, newLimit("columns", maxColumns), readText)
	if !hasColumns || !hasTypes || len(columns) != len(types) {
		return wrongAnswer("export", line, width)
	}
	e.Columns, e.Types, e.read = columns, types, resultDecoders(types)
	return nil
}

// Close ends the export. It is safe to call it more than one time, and also after the last row.
func (e *Export) Close() { e.stream.close() }

// Rows gives each row with the values of [Result.Rows], and an error in the last step when the rows are not complete. It
// is for one loop. A loop that ends early closes the export.
func (e *Export) Rows() iter.Seq2[[]any, error] {
	return func(yield func([]any, error) bool) {
		if e.isTaken.Swap(true) {
			yield(nil, refuse("the rows of an export are for one loop. Make a new export"))
			return
		}
		defer e.Close()
		for count := int64(0); ; count++ {
			row, isEnd, failed := e.next(count)
			if failed != nil {
				yield(nil, failed)
				return
			}
			if isEnd || !yield(row, nil) {
				return
			}
		}
	}
}

// next reads the row after count rows, or the end.
func (e *Export) next(count int64) (row []any, isEnd bool, _ *Error) {
	line, failed := e.stream.line()
	if failed != nil {
		return nil, false, failed
	}
	if !utf8.Valid(line) || !json.Valid(line) || !isShallow(line, maxAnswerDepth) {
		return nil, false, wrongAnswer("export", line)
	}
	if line[0] == '[' {
		row, ok := readRow(line, e.read)
		if !ok {
			return nil, false, wrongAnswer("export", line)
		}
		return row, false, nil
	}
	var last struct {
		End   bool            `json:"end"`
		Rows  *int64          `json:"rows"`
		Error json.RawMessage `json:"error"`
	}
	if failed := decode("export", line, &last); failed != nil {
		return nil, false, wrongAnswer("export", line)
	}
	if last.Error != nil {
		failed := &Error{Kind: ErrServer, Op: "export", RequestID: e.RequestID}
		if wrong := failed.addDetails(line); wrong != failed {
			return nil, false, wrong
		}
		return nil, false, failed
	}
	if !last.End || last.Rows == nil || *last.Rows != count {
		return nil, false, wrongAnswer("export", line)
	}
	return nil, true, e.stream.end()
}

// stream is an answer that arrives line by line.
type stream struct {
	op   string
	body *bufio.Reader
	use  *connUse
	ctx  context.Context
	// release closes the body and ends the context.
	release func()
}

func (s *stream) close() { s.release() }

// line reads the next line without its end. It is an error when no complete line comes.
func (s *stream) line() ([]byte, *Error) {
	var line []byte
	for {
		part, err := s.body.ReadSlice('\n')
		if len(line)+len(part) > maxLine {
			failed := protocolError(s.op, "a row is too large for this client (limit 9 MiB)")
			failed.Code = codeTooLarge
			return nil, failed
		}
		// A copy, because the next read uses the same memory.
		line = append(line, part...)
		switch {
		case err == nil && len(line) > 1:
			return line[:len(line)-1], nil
		case err == nil:
			return nil, notLobster(s.op)
		case err == io.EOF:
			return nil, protocolError(s.op, "the answer has no end line, so rows are missing")
		case !errors.Is(err, bufio.ErrBufferFull):
			_, failed := lost(s.ctx, s.op, err)
			return nil, failed
		}
	}
}

// end is for the place after the last line: the body must end here too.
func (s *stream) end() *Error {
	_, err := s.body.ReadByte()
	switch {
	case err == nil:
		return protocolError(s.op, "the answer goes on after its end line")
	case err != io.EOF:
		_, failed := lost(s.ctx, s.op, err)
		return failed
	case !s.use.isAlone():
		s.use.close()
		return &Error{Kind: ErrConnection, Op: s.op, reason: "an answer to another request came"}
	}
	return nil
}
