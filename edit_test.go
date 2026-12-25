package lobsterdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const savedAnswer = `{"committed":true,"inserted_ids":[],"change":7}`

// editServer answers each read with one record, and each write with the next of its answers.
type editServer struct {
	columns, types, row string
	// id is the JSON of an id that nobody asked for.
	id string
	// writes are the answers in their order: "changed", "saved", "lost" and others. The last one stays.
	writes []string

	mu     sync.Mutex
	reads  []string
	bodies []string
}

func (s *editServer) sent() (reads, writes []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reads), slices.Clone(s.bodies)
}

func (s *editServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	defer s.mu.Unlock()
	if r.URL.Path == "/v1/query" {
		s.reads = append(s.reads, string(body))
		rows := strings.Count(s.row, "],[") + 1
		if s.row == "" {
			rows = 0
		}
		id := s.id
		if id == "" {
			_, after, _ := strings.Cut(string(body), `"id":`)
			id, _, _ = strings.Cut(after, "}")
			id = `"` + id + `"`
		}
		row := strings.ReplaceAll(strings.Replace(s.row, "[", "["+id+",", 1), "],[", "],["+id+",")
		answerJSON(w, fmt.Sprintf(`{"columns":["id",%s,"types":["int",%s,"rows":[%s],"stats":{"rows":%d,"truncated":false}}`,
			s.columns[1:], s.types[1:], row, rows))
		return
	}
	step := s.writes[min(len(s.bodies), len(s.writes)-1)]
	s.bodies = append(s.bodies, string(body))
	const changed = `{"error":{"code":"record_changed","message":"` + markValue + `","hint":"` + markValue + `","position":1}}`
	switch step {
	case "saved":
		answerJSON(w, savedAnswer)
	case "changed":
		w.Header().Set("Lobster-Api-Version", "1")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, changed)
	case "changed without a version":
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, changed)
	case "changed with a wrong check":
		w.Header().Set(checkHeader, otherCheck(r.Header.Get(checkHeader)))
		w.Header().Set("Lobster-Api-Version", "1")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, changed)
	case "changed and cut":
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Content-Length", "500")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, changed)
	case "failed":
		w.Header().Set("Lobster-Api-Version", "1")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"code":"internal"}}`)
	case "later code":
		w.Header().Set("Lobster-Api-Version", "1")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":{"code":"some_later_code"}}`)
	case "lost":
		panic(http.ErrAbortHandler)
	}
}

func stockServer(writes ...string) *editServer {
	return &editServer{columns: `["stock"]`, types: `["int"]`, row: `["5"]`, writes: writes}
}

func (s *editServer) client(t *testing.T, options ...Option) *Client {
	t.Helper()
	return newClient(t, serve(t, s.ServeHTTP).URL, options...)
}

// sell is the function of the guide. It counts how often it runs.
func sell(runs *int) func(context.Context, *RecordView) (Record, error) {
	return func(_ context.Context, product *RecordView) (Record, error) {
		*runs++
		stock, err := product.Int("stock")
		if err != nil {
			return nil, err
		}
		return Record{"stock": stock - 1}, nil
	}
}

func TestEdit_Runs(t *testing.T) {
	changed := []string{"changed", "changed", "changed", "changed", "changed", "saved"}
	for count := range 6 {
		server, runs := stockServer(changed[5-count:]...), 0
		result, err := server.client(t).Edit(t.Context(), "products", 7, []string{"stock"}, sell(&runs),
			&WriteOptions{Reason: "sold"})
		reads, writes := server.sent()
		if want := min(count+1, 5); runs != want || len(reads) != want || len(writes) != want {
			t.Errorf("%d changes: %d runs, %d reads, %d writes", count, runs, len(reads), len(writes))
		}
		const read = `{"params":{"id":7},"query":"products | where id = $id | select id, stock"}`
		const write = `{"changes":[{"collection":"products","expected":{"stock":"5"},"id":7,"op":"update",` +
			`"record":{"stock":4}}],"reason":"sold"}`
		if reads[0] != read || writes[0] != write {
			t.Errorf("sent %s and %s", reads[0], writes[0])
		}
		if count < 5 && (err != nil || result.Change != 7) {
			t.Errorf("%d changes: %v, %v", count, result, err)
		}
		if count == 5 {
			checkChanged(t, err)
		}
	}
}

// checkChanged looks at the error for a changed record: it has the position, and no text of the server.
func checkChanged(t *testing.T, err error) {
	t.Helper()
	var failed *Error
	if !errors.As(err, &failed) || !errors.Is(err, ErrRecordChanged) || errors.Is(err, ErrRequest) ||
		failed.Code != "record_changed" || failed.Status != 409 || failed.Position() != 1 {
		t.Fatalf("got %v", err)
	}
	if failed.ServerMessage() != "" || failed.ServerHint() != "" || failed.Unwrap() != nil {
		t.Error("the error has a text of the server or a cause")
	}
	noMarks(t, "record changed", err)
	noMarks(t, "record changed", *failed)
	noMarks(t, "details of record changed", *failed.details)
}

func TestExpect(t *testing.T) {
	server := stockServer("changed")
	client := server.client(t)
	old := Record{"stock": int64(5), "note": nil}
	for _, change := range []Change{Update("products", 7, Record{"stock": 4}).Expect(old), Delete("products", 7).Expect(old)} {
		_, err := client.Write(t.Context(), []Change{change}, nil)
		checkChanged(t, err)
		_, err = client.DryRun(t.Context(), []Change{change}, nil)
		checkChanged(t, err)
	}
	_, writes := server.sent()
	for _, body := range writes {
		if !strings.Contains(body, `"expected":{"note":null,"stock":5}`) {
			t.Errorf("sent %s", body)
		}
	}
	first := Update("products", 7, Record{"stock": 4})
	_ = first.Expect(old)
	if _, isChanged := first.args["expected"]; isChanged {
		t.Error("Expect changed the first change")
	}
	for _, change := range []Change{
		first.Expect(nil), first.Expect(Record{}), Insert("products", old).Expect(old), Undo(3).Expect(old), Change{}.Expect(old),
	} {
		_, err := client.Write(t.Context(), []Change{change}, nil)
		checkError(t, "Expect", err, ErrRequest)
	}
	if _, after := server.sent(); len(after) != len(writes) {
		t.Error("a wrong change was sent")
	}
}

// noExpectedValues are the values of expected that compare nothing.
var noExpectedValues = map[string]any{
	"nil": nil, "nil Record": Record(nil), "empty Record": Record{}, "nil map": map[string]any(nil),
	"empty map": map[string]any{}, "null": json.RawMessage("null"), "null with space": json.RawMessage(" null\n"),
	"empty object": json.RawMessage("{}"), "empty object with space": json.RawMessage(" {\t} "),
}

func TestExpectedOfAnOperation(t *testing.T) {
	server := stockServer("saved")
	client := server.client(t)
	for _, op := range []string{"update", "delete"} {
		for name, expected := range noExpectedValues {
			change := Operation(op, map[string]any{"collection": "products", "id": 7, "expected": expected})
			_, err := client.Write(t.Context(), []Change{Delete("products", 1), change}, nil)
			checkError(t, name, err, ErrRequest)
			if err == nil || !strings.Contains(err.Error(), "change 2: expected needs at least one value") {
				t.Errorf("%s: %v", name, err)
			}
			_, err = client.DryRun(t.Context(), []Change{change}, nil)
			checkError(t, name, err, ErrRequest)
		}
	}
	if _, writes := server.sent(); len(writes) != 0 {
		t.Errorf("sent %d writes", len(writes))
	}
}

// Without a clear answer to a write, the function never runs again, also when a later answer would be record_changed.
func TestEdit_UnclearAnswers(t *testing.T) {
	for _, step := range []string{
		"lost", "failed", "later code", "changed without a version", "changed with a wrong check", "changed and cut",
	} {
		for _, before := range [][]string{nil, {"changed"}, {"changed", "changed", "changed", "changed"}} {
			server, runs := stockServer(append(slices.Clone(before), step, "changed", "saved")...), 0
			_, err := server.client(t).Edit(t.Context(), "products", 7, []string{"stock"}, sell(&runs), nil)
			checkError(t, step, err, ErrUnknownOutcome)
			_, writes := server.sent()
			if want := len(before) + 1; runs != want || len(writes) != want {
				t.Errorf("%s after %d: %d runs, %d writes", step, len(before), runs, len(writes))
			}
			if strings.Contains(err.Error(), "nothing was saved") {
				t.Errorf("%s: %v", step, err)
			}
		}
	}
}

// The bytes of each old value go back as they came. The forms are valid JSON that no writer of this client makes.
func TestEdit_ExactValues(t *testing.T) {
	values := []struct{ kind, raw string }{
		{"decimal", `"24.500"`}, {"decimal", `"-0.00"`}, {"money EUR", `"0024.50"`}, {"float", `1.50`}, {"float", `-0`},
		{"float", `1E+2`}, {"float", `0.1000000000000000055`}, {"float", `5e-324`}, {"int", `"-9223372036854775808"`},
		{"link customers", `"981"`}, {"string", `"a<b>&\u00e9\/\u003c\u2028` + "\u2028é" + `"`}, {"string", `""`},
		{"choice", `"open"`}, {"bool", `false`}, {"date", `"2026-12-24"`}, {"timestamp", `"2026-12-24T04:33:42.123456Z"`},
		{"timestamp", `"2026-12-24T04:33:42.500+02:00"`}, {"appointment", `"2027-05-03T09:00:00[Europe/Paris]"`},
		{"string", `null`}, {"float", `null`}, {"money EUR", `null`}, {"int", `null`},
	}
	var names, columns, types, raws []string
	for i, value := range values {
		names = append(names, fmt.Sprintf("f%d", i))
		columns, types = append(columns, fmt.Sprintf("%q", names[i])), append(types, fmt.Sprintf("%q", value.kind))
		raws = append(raws, value.raw)
	}
	in := func(all []string, space string) string {
		return "[" + space + strings.Join(all, space+","+space) + space + "]"
	}
	for _, space := range []string{"", " ", "\n\t"} {
		server := &editServer{columns: in(columns, ""), types: in(types, ""), row: in(raws, space), writes: []string{"saved"}}
		_, err := server.client(t).Edit(t.Context(), "all", 1, names,
			func(context.Context, *RecordView) (Record, error) { return Record{"f0": Decimal{}}, nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, writes := server.sent()
		var body struct {
			Changes []struct {
				Expected map[string]json.RawMessage `json:"expected"`
			} `json:"changes"`
		}
		if err := json.Unmarshal([]byte(writes[0]), &body); err != nil {
			t.Fatal(err)
		}
		expected := body.Changes[0].Expected
		for i, name := range names {
			want := []byte(values[i].raw)
			// RawMessage of a null in a map is "null", and a missing name is nil.
			if !bytes.Equal(expected[name], want) || !strings.Contains(writes[0], `"`+name+`":`+values[i].raw) {
				t.Errorf("%s %s: sent %s", values[i].kind, want, expected[name])
			}
		}
		if len(expected) != len(names) {
			t.Errorf("sent %d values", len(expected))
		}
	}
}

func TestEdit_ErrorsOfTheFunction(t *testing.T) {
	own := errors.New("not enough in stock")
	inner := &Error{Kind: ErrRecordChanged, Op: "write", Status: 409, Code: "record_changed"}
	for _, want := range []error{own, inner} {
		server, runs := stockServer("saved"), 0
		result, err := server.client(t).Edit(t.Context(), "products", 7, []string{"stock"},
			func(context.Context, *RecordView) (Record, error) { runs++; return Record{"stock": 1}, want }, nil)
		if _, writes := server.sent(); err != want || result != nil || runs != 1 || len(writes) != 0 {
			t.Errorf("got %v, %d runs", err, runs)
		}
	}
	server := stockServer("saved")
	client := server.client(t)
	func() {
		defer func() {
			if recover() != "mine" {
				t.Error("the panic did not pass")
			}
		}()
		_, _ = client.Edit(t.Context(), "products", 7, []string{"stock"},
			func(context.Context, *RecordView) (Record, error) { panic("mine") }, nil)
	}()
	for _, values := range []Record{{"other": 1}, {"stock": 1, "id": 2}, {"Stock": 1}, {"": 1}} {
		_, err := client.Edit(t.Context(), "products", 7, []string{"stock"},
			func(context.Context, *RecordView) (Record, error) { return values, nil }, nil)
		checkError(t, "another name", err, ErrRequest)
	}
	for _, values := range []Record{nil, {}} {
		result, err := client.Edit(t.Context(), "products", 7, []string{"stock"},
			func(context.Context, *RecordView) (Record, error) { return values, nil }, nil)
		if err != nil || result != nil {
			t.Errorf("nothing to write: %v, %v", result, err)
		}
	}
	if _, writes := server.sent(); len(writes) != 0 {
		t.Errorf("sent %v", writes)
	}
}

var attackNames = []string{
	"", " ", "a b", "a,b", "a, id", "a.b", "a|b", "stock | take 1", "a;", "a#b", "a\nb", "a\x00", "$id", "a$", "a-b", "-a",
	"count()", "a(b)", "a=b", "1a", "9", "'a'", `"a"`, "a\"", "a\\", "a\u00a0b", "a\u2028", "\u3000a", "a\u0085", "\xff", "a\xff", "customer.name",
	"a--", "/*a*/", "a//", "a\tb", "\x7f", strings.Repeat("a", 101), strings.Repeat("é", 51),
}

func TestEdit_Names(t *testing.T) {
	server := stockServer("saved")
	client := server.client(t)
	change := func(context.Context, *RecordView) (Record, error) {
		t.Error("the function ran")
		return nil, nil
	}
	try := func(collection string, id int64, fields ...string) {
		t.Helper()
		_, err := client.Edit(t.Context(), collection, id, fields, change, nil)
		checkError(t, fmt.Sprintf("%q %q", collection, fields), err, ErrRequest)
	}
	for _, name := range attackNames {
		try(name, 1, "stock")
		try("products", 1, name)
		try("products", 1, "stock", name)
	}
	for _, name := range []string{"select", "From", "SELECT"} {
		try(name, 1, "stock")
	}
	for _, name := range []string{"id", "true", "True", "FALSE", "Null", "nOt", "NOT"} {
		try("products", 1, name)
	}
	try("products", 1)
	try("products", 1, "stock", "price", "stock")
	try("products", 0, "stock")
	try("products", -1, "stock")
	_, err := client.Edit(t.Context(), "products", 1, []string{"stock"}, nil, nil)
	checkError(t, "no function", err, ErrRequest)
	if reads, writes := server.sent(); len(reads)+len(writes) != 0 {
		t.Errorf("sent %v %v", reads, writes)
	}
	for _, name := range []string{"stock", "_", "_1", "from", "ID", "And", "In", "desc", "größe", "名前", "a²", "Ⅷ", "trueish", "falſe", strings.Repeat("a", 100)} {
		if !isFieldName(name) {
			t.Errorf("%q is refused", name)
		}
	}
}

func TestEdit_AnswersThatDoNotFit(t *testing.T) {
	row := func(columns, types, row string) *editServer {
		return &editServer{columns: columns, types: types, row: row, writes: []string{"saved"}}
	}
	for name, test := range map[string]struct {
		server *editServer
		kind   Kind
		code   string
	}{
		"another id":     {&editServer{columns: `["stock","name"]`, types: `["int","string"]`, row: `["1","a"]`, id: `"8"`, writes: []string{"saved"}}, ErrProtocol, ""},
		"a link to 0":    {row(`["stock","name"]`, `["int","link people"]`, `["1","0"]`), ErrProtocol, ""},
		"no record":      {row(`["stock","name"]`, `["int","string"]`, ``), ErrRequest, "record_not_found"},
		"two records":    {row(`["stock","name"]`, `["int","string"]`, `["1","a"],["2","b"]`), ErrProtocol, ""},
		"other columns":  {row(`["stock","nome"]`, `["int","string"]`, `["1","a"]`), ErrProtocol, ""},
		"other order":    {row(`["name","stock"]`, `["string","int"]`, `["a","1"]`), ErrProtocol, ""},
		"a column less":  {row(`["stock"]`, `["int"]`, `["1"]`), ErrProtocol, ""},
		"a file":         {row(`["stock","name"]`, `["int","file"]`, `["1",null]`), ErrRequest, ""},
		"json":           {row(`["stock","name"]`, `["int","json"]`, `["1","a"]`), ErrRequest, ""},
		"an unknown one": {row(`["stock","name"]`, `["int","vector 3"]`, `["1",[1]]`), ErrRequest, ""},
		"no type":        {row(`["stock","name"]`, `["int",""]`, `["1",null]`), ErrRequest, ""},
	} {
		_, err := test.server.client(t).Edit(t.Context(), "products", 7, []string{"stock", "name"},
			func(context.Context, *RecordView) (Record, error) {
				t.Errorf("%s: the function ran", name)
				return nil, nil
			}, nil)
		checkCode(t, name, err, test.kind, test.code)
		if _, writes := test.server.sent(); len(writes) != 0 {
			t.Errorf("%s: sent %v", name, writes)
		}
	}
}

func TestEdit_Size(t *testing.T) {
	large := `"` + strings.Repeat("a", maxRequest) + `"`
	server := &editServer{columns: `["a","b"]`, types: `["string","int"]`, row: "[" + large + `,"1"]`, writes: []string{"saved"}}
	_, err := server.client(t).Edit(t.Context(), "notes", 1, []string{"a", "b"},
		func(context.Context, *RecordView) (Record, error) { return Record{"b": 2}, nil }, nil)
	checkError(t, "a large old value", err, ErrRequest)
	if _, writes := server.sent(); len(writes) != 0 {
		t.Error("the write was sent")
	}
}

func TestEdit_Time(t *testing.T) {
	check := func(name string, err, cause error, server *editServer, writes int) {
		t.Helper()
		checkError(t, name, err, ErrTimeout)
		if !errors.Is(err, cause) || !strings.Contains(err.Error(), "nothing was saved") {
			t.Errorf("%s: %v", name, err)
		}
		if _, sent := server.sent(); len(sent) != writes {
			t.Errorf("%s: %d writes", name, len(sent))
		}
	}
	// The limit is for all runs, and the function gets it too.
	server := stockServer("changed", "saved")
	runs := 0
	_, err := server.client(t, WithTimeout(400*time.Millisecond)).Edit(t.Context(), "products", 7, []string{"stock"},
		func(ctx context.Context, _ *RecordView) (Record, error) {
			if runs++; runs == 2 {
				<-ctx.Done()
			}
			return Record{"stock": 1}, nil
		}, nil)
	check("a slow function", err, context.DeadlineExceeded, server, 1)

	server = stockServer("saved")
	ctx, stop := context.WithCancel(t.Context())
	_, err = server.client(t).Edit(ctx, "products", 7, []string{"stock"},
		func(context.Context, *RecordView) (Record, error) { stop(); return Record{"stock": 1}, nil }, nil)
	check("stopped", err, context.Canceled, server, 0)
	_, err = server.client(t).Edit(ctx, "products", 7, []string{"stock"}, sell(&runs), nil)
	check("stopped before", err, context.Canceled, server, 0)

	// The time ends after record_changed, before there is a second write. No answer comes to the second read.
	server = stockServer("changed", "saved")
	held := func(w http.ResponseWriter, r *http.Request) {
		if reads, _ := server.sent(); r.URL.Path == "/v1/query" && len(reads) == 1 {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		server.ServeHTTP(w, r)
	}
	runs = 0
	_, err = newClient(t, serve(t, held).URL, WithTimeout(400*time.Millisecond)).Edit(
		t.Context(), "products", 7, []string{"stock"}, sell(&runs), nil)
	check("the time ends after a change", err, context.DeadlineExceeded, server, 1)
	if runs != 1 {
		t.Errorf("%d runs", runs)
	}

	client := newClient(t, serve(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }).URL)
	_, err = client.Edit(t.Context(), "products", 7, []string{"stock"}, sell(&runs), nil)
	checkError(t, "a lost read", err, ErrConnection)
	if !strings.Contains(err.Error(), "nothing was saved") {
		t.Error(err)
	}
}

func TestRecordView(t *testing.T) {
	at := time.Date(2026, 1, 31, 8, 0, 0, 0, time.UTC)
	view := RecordView{map[string]viewValue{
		"int": {"int", int64(1)}, "link": {"link", int64(2)}, "float": {"float", 1.5}, "decimal": {"decimal", Decimal{"3"}},
		"money": {"money", Decimal{"4"}}, "bool": {"bool", true}, "string": {"string", "a"}, "choice": {"choice", "b"},
		"date": {"date", Date{2026, 1, 31}}, "timestamp": {"timestamp", at}, "appointment": {"appointment", Appointment{"x", "y"}},
	}}
	getters := map[string]func(RecordView, string) (any, error){
		"int":         func(r RecordView, name string) (any, error) { return r.Int(name) },
		"link":        func(r RecordView, name string) (any, error) { return r.Link(name) },
		"float":       func(r RecordView, name string) (any, error) { return r.Float(name) },
		"decimal":     func(r RecordView, name string) (any, error) { return r.Decimal(name) },
		"bool":        func(r RecordView, name string) (any, error) { return r.Bool(name) },
		"string":      func(r RecordView, name string) (any, error) { return r.Text(name) },
		"date":        func(r RecordView, name string) (any, error) { return r.Date(name) },
		"timestamp":   func(r RecordView, name string) (any, error) { return r.Time(name) },
		"appointment": func(r RecordView, name string) (any, error) { return r.Appointment(name) },
	}
	same := map[string]string{"money": "decimal", "choice": "string"}
	for kind, get := range getters {
		for name, field := range view.fields {
			value, err := get(view, name)
			fits := name == kind || same[name] == kind
			if fits && (err != nil || value != field.value) {
				t.Errorf("%s of %s: %v, %v", kind, name, value, err)
			}
			if !fits {
				checkError(t, kind+" of "+name, err, ErrRequest)
			}
			empty := RecordView{map[string]viewValue{name: {field.kind, nil}}}
			_, err = get(empty, name)
			checkError(t, "null", err, ErrRequest)
			if isNull, err := empty.IsNull(name); !isNull || err != nil {
				t.Errorf("IsNull: %t, %v", isNull, err)
			}
		}
		_, err := get(view, "other")
		checkError(t, "another name", err, ErrRequest)
	}
	_, err := view.IsNull("other")
	checkError(t, "another name", err, ErrRequest)
}
