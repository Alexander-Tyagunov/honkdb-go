package lobsterdb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	linesHead  = "HTTP/1.1 200 OK\r\nLobster-Api-Version: 1\r\nContent-Type: application/x-ndjson\r\n"
	exportHead = `{"columns":["id","total"],"types":["int","decimal"]}` + "\n"
	exportRows = `["9007199254740993","1.50"]` + "\n" + `["2",null]` + "\n"
	exportEnd  = `{"end":true,"rows":2}` + "\n"
	exportGood = exportHead + exportRows + exportEnd
)

func chunked(parts ...string) string {
	var text strings.Builder
	for _, part := range parts {
		fmt.Fprintf(&text, "%x\r\n%s\r\n", len(part), part)
	}
	return linesHead + "Transfer-Encoding: chunked\r\n\r\n" + text.String()
}

// allRows reads an export to its end.
func allRows(ctx context.Context, client *Client) (rows [][]any, err error) {
	export, err := client.Export(ctx, Query{Text: "a"})
	if err != nil {
		return nil, err
	}
	for row, err := range export.Rows() {
		if err != nil {
			return rows, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func TestExport_Rows(t *testing.T) {
	text := chunked(exportGood) + "0\r\n\r\n"
	client := newClient(t, rawServer(t, func(c net.Conn, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/export" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(c, text)
		return true
	}))
	total, _ := ParseDecimal("1.50")
	want := [][]any{{int64(9007199254740993), total}, {int64(2), nil}}
	if rows, err := allRows(t.Context(), client); err != nil || !reflect.DeepEqual(rows, want) {
		t.Errorf("got %v, %v", rows, err)
	}
	export, err := client.Export(t.Context(), Query{Text: "a"})
	if err != nil || !reflect.DeepEqual(export.Columns, []string{"id", "total"}) || !reflect.DeepEqual(export.Types, []string{"int", "decimal"}) {
		t.Fatalf("got %v, %v", export, err)
	}
	for range export.Rows() {
	}
	for _, err := range export.Rows() {
		checkError(t, "a second loop", err, ErrRequest)
	}
	export.Close()
	_, err = client.Export(t.Context(), Query{Text: "a", MaxRows: 1})
	checkError(t, "MaxRows", err, ErrRequest)

	const failed = `{"error":{"code":"invalid_query","message":"` + markValue + `"}}` + "\n"
	for name, test := range map[string]struct {
		text string
		kind Kind
		code string
	}{
		"few rows":            {exportHead + exportRows + `{"end":true,"rows":3}` + "\n", ErrProtocol, ""},
		"many rows":           {exportHead + exportRows + `{"end":true,"rows":1}` + "\n", ErrProtocol, ""},
		"no end line":         {exportHead + exportRows, ErrProtocol, ""},
		"an open last line":   {strings.TrimSuffix(exportGood, "\n"), ErrProtocol, ""},
		"no number":           {exportHead + exportRows + `{"end":true}` + "\n", ErrProtocol, ""},
		"not the end":         {exportHead + exportRows + `{"end":false,"rows":2}` + "\n", ErrProtocol, ""},
		"a row after the end": {exportGood + `["3",null]` + "\n", ErrProtocol, ""},
		"a line break after":  {exportGood + "\n", ErrProtocol, ""},
		"an empty line":       {exportHead + "\n" + exportRows + exportEnd, ErrProtocol, ""},
		"a short row":         {exportHead + `["1"]` + "\n" + exportEnd, ErrProtocol, ""},
		"a long row":          {exportHead + `["1",null,null]` + "\n" + exportEnd, ErrProtocol, ""},
		"a wrong value":       {exportHead + `["a",null]` + "\n" + exportEnd, ErrProtocol, ""},
		"no JSON":             {exportHead + `["1",null` + "\n" + exportEnd, ErrProtocol, ""},
		"an error line":       {exportHead + exportRows + failed, ErrServer, "invalid_query"},
		"an error at once":    {exportHead + failed, ErrServer, "invalid_query"},
		"a large row":         {exportHead + `["1","` + strings.Repeat("1", maxLine) + `"]` + "\n", ErrProtocol, codeTooLarge},
		"other types":         {`{"columns":["id"],"types":[]}` + "\n" + exportEnd, ErrProtocol, ""},
		"no head":             {exportRows + exportEnd, ErrProtocol, ""},
	} {
		text = chunked(test.text) + "0\r\n\r\n"
		_, err := allRows(t.Context(), client)
		checkCode(t, name, err, test.kind, test.code)
		var wrong *Error
		if errors.As(err, &wrong) && wrong.Status != 0 {
			t.Errorf("%s: the status is %d", name, wrong.Status)
		}
	}
}

// An export that ends after any byte but the last is an error, in a body with chunks and in one with a length. The
// client refuses a body with neither, because its end cannot be told from a cut.
func TestExport_Cut(t *testing.T) {
	var next atomic.Pointer[string]
	client := newClient(t, rawServer(t, func(c net.Conn, _ *http.Request) bool {
		_, _ = io.WriteString(c, *next.Load())
		return false
	}))
	first := strings.Index(exportGood, "\n") + 1
	for name, whole := range map[string]string{
		"chunks": chunked(exportHead, exportRows, exportEnd) + "0\r\n\r\n",
		"length": linesHead + fmt.Sprintf("Content-Length: %d\r\n\r\n", len(exportGood)) + exportGood,
	} {
		next.Store(&whole)
		if rows, err := allRows(t.Context(), client); err != nil || len(rows) != 2 {
			t.Errorf("%s: %v, %v", name, rows, err)
		}
		// Before the first line is complete, the client tries again, with a pause. A few of these places are enough.
		start := strings.Index(whole, exportHead[:first-1]) + first
		for end := start; end < len(whole); end++ {
			part := whole[:end]
			next.Store(&part)
			if rows, err := allRows(t.Context(), client); err == nil {
				t.Errorf("%s: complete after %d of %d bytes: %v", name, end, len(whole), rows)
			}
		}
	}
	unclear := linesHead + "Connection: close\r\n\r\n" + exportGood
	next.Store(&unclear)
	_, err := allRows(t.Context(), client)
	checkError(t, "neither chunks nor a length", err, ErrProtocol)
}

// No other call gets the connection of an export, whatever its answer was.
func TestExport_Connection(t *testing.T) {
	text, closed := "", make(chan bool, 9)
	client := newClient(t, rawServer(t, func(c net.Conn, _ *http.Request) bool {
		_, _ = io.WriteString(c, text)
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, err := c.Read(make([]byte, 1))
		closed <- err == io.EOF
		return false
	}))
	good := chunked(exportGood) + "0\r\n\r\n"
	for name, test := range map[string]struct {
		text   string
		isGood bool
	}{
		"complete":         {good, true},
		"no end line":      {chunked(exportHead+exportRows) + "0\r\n\r\n", false},
		"an open end line": {chunked(strings.TrimSuffix(exportGood, "\n")) + "0\r\n\r\n", false},
		"compressed":       {strings.Replace(good, "\r\n", "\r\nContent-Encoding: gzip\r\n", 1), false},
	} {
		text = test.text
		if _, err := allRows(t.Context(), client); (err == nil) != test.isGood {
			t.Errorf("%s: %v", name, err)
		}
		if !<-closed {
			t.Errorf("%s: the connection is open", name)
		}
	}
}

func TestExport_Tries(t *testing.T) {
	var tries atomic.Int32
	client := newClient(t, rawServer(t, func(c net.Conn, _ *http.Request) bool {
		if tries.Add(1) == 1 {
			_, _ = io.WriteString(c, chunked(exportHead[:9]))
			return false
		}
		_, _ = io.WriteString(c, chunked(exportGood)+"0\r\n\r\n")
		return true
	}))
	if rows, err := allRows(t.Context(), client); err != nil || len(rows) != 2 || tries.Load() != 2 {
		t.Errorf("got %v, %v after %d tries", rows, err, tries.Load())
	}
	tries.Store(0)
	client = newClient(t, rawServer(t, func(c net.Conn, _ *http.Request) bool {
		tries.Add(1)
		_, _ = io.WriteString(c, chunked(exportHead+exportRows))
		return false
	}))
	rows, err := allRows(t.Context(), client)
	checkError(t, "cut after rows", err, ErrConnection)
	if len(rows) != 2 || tries.Load() != 1 {
		t.Errorf("got %d rows after %d tries", len(rows), tries.Load())
	}
}

func TestExport_StopsAndTimes(t *testing.T) {
	closed := make(chan bool, 9)
	start := func(slow time.Duration) *Client {
		return newClient(t, rawServer(t, func(c net.Conn, _ *http.Request) bool {
			_, err := io.WriteString(c, chunked(exportHead))
			for err == nil {
				time.Sleep(slow)
				_, err = io.WriteString(c, "b\r\n[\"1\",null]\n\r\n")
			}
			closed <- true
			return false
		}))
	}
	isClosed := func(name string) {
		t.Helper()
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the connection is open", name)
		}
	}
	export, err := start(0).Export(t.Context(), Query{Text: "a"})
	if err != nil {
		t.Fatal(err)
	}
	for range export.Rows() {
		break
	}
	isClosed("a loop that stops")

	export, err = start(0).Export(t.Context(), Query{Text: "a"})
	if err != nil {
		t.Fatal(err)
	}
	export.Close()
	export.Close()
	isClosed("Close")
	for _, err := range export.Rows() {
		if err == nil {
			t.Error("a closed export has a row")
		}
	}

	client := start(20 * time.Millisecond)
	client.calls.set.export = 300 * time.Millisecond
	_, err = allRows(t.Context(), client)
	checkError(t, "the time of the export", err, ErrTimeout)
	isClosed("the time of the export")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err = allRows(ctx, start(20*time.Millisecond))
	checkError(t, "the time of the program", err, ErrTimeout)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the cause is %v", err)
	}
	isClosed("the time of the program")
}

// The time limit of a call is not the one of an export, and the server can send it one byte at a time.
func TestExport_Slow(t *testing.T) {
	client := newClient(t, rawServer(t, func(c net.Conn, _ *http.Request) bool {
		head, body, _ := strings.Cut(chunked(exportHead, exportRows, exportEnd)+"0\r\n\r\n", "\r\n\r\n")
		_, _ = io.WriteString(c, head+"\r\n\r\n")
		for i := range len(body) {
			_, _ = io.WriteString(c, body[i:i+1])
			time.Sleep(time.Millisecond)
		}
		return true
	}), WithTimeout(100*time.Millisecond))
	if rows, err := allRows(t.Context(), client); err != nil || len(rows) != 2 {
		t.Errorf("got %v, %v", rows, err)
	}
}

func TestExport_Memory(t *testing.T) {
	const count = 200_000
	row := `["1","` + strings.Repeat("7", 1000) + `"]` + "\n"
	client := newClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Content-Type", typeLines)
		_, _ = io.WriteString(w, `{"columns":["id","text"],"types":["int","string"]}`+"\n")
		for range count {
			_, _ = io.WriteString(w, row)
		}
		_, _ = fmt.Fprintf(w, `{"end":true,"rows":%d}`+"\n", count)
	}).URL)
	export, err := client.Export(t.Context(), Query{Text: "a"})
	if err != nil {
		t.Fatal(err)
	}
	var memory runtime.MemStats
	rows, most := 0, uint64(0)
	for _, err := range export.Rows() {
		if err != nil {
			t.Fatal(err)
		}
		if rows++; rows%20_000 == 0 {
			runtime.ReadMemStats(&memory)
			most = max(most, memory.HeapAlloc)
		}
	}
	if rows != count || most > 100<<20 {
		t.Errorf("%d rows with %d MiB in memory, of %d MiB", rows, most>>20, count*len(row)>>20)
	}
}

func TestServer_Export(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	const count = 50_000
	changes := make([]Change, count)
	for i := range changes {
		changes[i] = Insert("notes", Record{"n": i}).Ref(fmt.Sprint("n", i))
	}
	loaded, err := client.Load(t.Context(), changes, LoadCreate(map[string]any{
		"collection": "notes", "fields": []any{map[string]any{"name": "n", "type": "int"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if ids, isTold := loaded.Refs.Get(); !isTold || len(ids) != count {
		t.Errorf("%d ids, %v", len(ids), isTold)
	}
	export, err := client.Export(t.Context(), Query{Text: "notes | sort id | select n"})
	if err != nil {
		t.Fatal(err)
	}
	next := int64(0)
	for row, err := range export.Rows() {
		if err != nil || row[0] != next {
			t.Fatalf("row %d is %v, %v", next, row, err)
		}
		next++
	}
	if next != count {
		t.Errorf("%d rows", next)
	}
	// The slot of the token is free again after a loop that stops.
	for range 3 {
		export, err := client.Export(t.Context(), Query{Text: "notes"})
		if err != nil {
			t.Fatal(err)
		}
		for range export.Rows() {
			break
		}
	}
	_, err = client.Export(t.Context(), Query{Text: "nothing"})
	checkCode(t, "an unknown collection", err, ErrRequest, "unknown_name")
}
