package lobsterdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
)

func collection(name string, kinds ...string) Change {
	var fields []any
	for i := 0; i < len(kinds); i += 2 {
		fields = append(fields, map[string]any{"name": kinds[i], "type": kinds[i+1]})
	}
	return Operation("create_collection", map[string]any{"collection": name, "fields": fields})
}

func mustWrite(t *testing.T, client *Client, changes ...Change) *WriteResult {
	t.Helper()
	saved, err := client.Write(t.Context(), changes, nil)
	if err != nil {
		t.Fatalf("%v: %s", err, err.(*Error).ServerMessage())
	}
	return saved
}

func readInt64(t *testing.T, client *Client, query string) int64 {
	t.Helper()
	result, err := client.Query(t.Context(), Query{Text: query})
	if err != nil {
		t.Fatal(err)
	}
	return result.Rows[0][0].(int64)
}

// Several clients start from the same value. In each round, exactly one of them can save.
func TestServer_ExpectInARace(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	first := server.client(t, "http", "write")
	mustWrite(t, first, collection("counters", "n", "int"), Insert("counters", Record{"n": 0}))
	clients := []*Client{first}
	for i := range 3 {
		token := server.tokenFor(t, fmt.Sprintf("racer%d", i), "write")
		clients = append(clients, newClientWith(t, "http://"+server.address, token))
	}
	for round := range int64(50) { // The counter has the number of the round.
		var saved, changed atomic.Int32
		var all sync.WaitGroup
		start := make(chan struct{})
		for i, client := range clients {
			all.Go(func() {
				<-start
				change := Update("counters", 1, Record{"n": (round+1)*100 + int64(i)}).Expect(Record{"n": round})
				_, err := client.Write(t.Context(), []Change{change}, nil)
				switch {
				case err == nil:
					saved.Add(1)
				case errors.Is(err, ErrRecordChanged):
					changed.Add(1)
				default:
					t.Error(err)
				}
			})
		}
		close(start)
		all.Wait()
		if saved.Load() != 1 || int(changed.Load()) != len(clients)-1 {
			t.Fatalf("round %d: %d saved, %d changed", round, saved.Load(), changed.Load())
		}
		mustWrite(t, first, Update("counters", 1, Record{"n": round + 1}))
	}
}

func addOne(_ context.Context, counter *RecordView) (Record, error) {
	n, err := counter.Int("n")
	return Record{"n": n + 1}, err
}

// editUntilSaved calls Edit again after ErrRecordChanged, as a program does for a busy record.
func editUntilSaved(ctx context.Context, client *Client) error {
	for {
		_, err := client.Edit(ctx, "counters", 1, []string{"n"}, addOne, nil)
		if !errors.Is(err, ErrRecordChanged) {
			return err
		}
	}
}

func TestServer_EditInARace(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	mustWrite(t, client, collection("counters", "n", "int"), Insert("counters", Record{"n": 0}))
	const workers, each = 6, 25
	var all sync.WaitGroup
	for range workers {
		all.Go(func() {
			for range each {
				if err := editUntilSaved(t.Context(), client); err != nil {
					t.Error(err)
				}
			}
		})
	}
	all.Wait()
	if n := readInt64(t, client, "counters | select n"); n != workers*each {
		t.Errorf("the total is %d, not %d", n, workers*each)
	}
}

// ask sends a request to the server, and returns the answer with its body.
func (s *realServer) ask(r *http.Request) (*http.Response, []byte, error) {
	body, _ := io.ReadAll(r.Body)
	request, _ := http.NewRequest(r.Method, "http://"+s.address+r.URL.Path, bytes.NewReader(body))
	request.Header = r.Header.Clone()
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	return response, answer, err
}

// A proxy passes each write on, and loses some of the answers. Then the total is not less than the sure edits, and
// not more than the sure and the unclear ones.
func TestServer_EditWithLostAnswers(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	token := server.token(t, "write")
	direct := newClientWith(t, "http://"+server.address, token)
	mustWrite(t, direct, collection("counters", "n", "int"), Insert("counters", Record{"n": 0}))
	var writes atomic.Int32
	proxy := serve(t, func(w http.ResponseWriter, r *http.Request) {
		response, answer, err := server.ask(r)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		if r.URL.Path == "/v1/write" && writes.Add(1)%4 == 0 {
			panic(http.ErrAbortHandler)
		}
		maps.Copy(w.Header(), response.Header)
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(answer)
	})
	client := newClientWith(t, proxy.URL, token)
	var sure, unclear atomic.Int64
	var all sync.WaitGroup
	for range 4 {
		all.Go(func() {
			for range 20 {
				switch err := editUntilSaved(t.Context(), client); {
				case err == nil:
					sure.Add(1)
				case errors.Is(err, ErrUnknownOutcome):
					unclear.Add(1)
				default:
					t.Error(err)
				}
			}
		})
	}
	all.Wait()
	n := readInt64(t, direct, "counters | select n")
	if n < sure.Load() || n > sure.Load()+unclear.Load() || unclear.Load() == 0 || sure.Load() == 0 {
		t.Errorf("the total is %d, with %d sure and %d unclear edits", n, sure.Load(), unclear.Load())
	}
}

// Each value goes back to the server as it came, and the server finds that it is the same.
func TestServer_EditExactValues(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	mustWrite(t, client, collection("people", "name", "string"), Insert("people", Record{"name": "Ada"}),
		collection("all", "n", "int", "i", "int", "f", "float", "d", "decimal", "m", "money EUR", "b", "bool", "s", "string",
			"day", "date", "at", "timestamp", "meet", "appointment", "who", "link people"))
	number := func(text string) Decimal {
		value, err := ParseDecimal(text)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	records := []Record{{"n": 0}}
	for _, f := range []float64{
		0, math.Copysign(0, -1), 0.1, 0.1 + 0.2, 1e21, 1e-7, 1e308, -1.5, 123456789012345680, 9007199254740993,
		0.9452706955539223, 0.19688968915087834, 1.7e308, math.MaxFloat64, -math.MaxFloat64,
		math.SmallestNonzeroFloat64, 2.2250738585072014e-308, 2.225073858507201e-308,
		// An earlier server changed the last digit of these.
		-1.275675301505122e+203, 6.357092755222453e+265, -3.624293268689899e+41, 6.204982911627782e+40,
		-7.482199990601611e+257, 2.0360972453020873e+228,
	} {
		records = append(records, Record{"n": 0, "f": f})
	}
	for _, d := range []string{"0", "-0.000000001", "99999999999999999999999999999.999999999", "24.50"} {
		records = append(records, Record{"n": 0, "d": number(d)})
	}
	for _, m := range []string{"0", "24.5", "-1234567890123.45"} {
		records = append(records, Record{"n": 0, "m": number(m)})
	}
	for _, s := range []string{"", " ", "a\"b\\c/<&>", "\u2028\u2029\u200b\x00\x1f\x7f", "é", "e\u0301", "😀", "null", "0"} {
		records = append(records, Record{"n": 0, "s": s})
	}
	records = append(records, Record{
		"n": 0, "i": int64(-9223372036854775808), "b": false, "day": "0001-01-01", "at": "2026-12-24T04:33:42.123456Z",
		"meet": "2027-10-31T02:30:00[Europe/Paris]", "who": 1,
	}, Record{
		"n": 0, "i": int64(9223372036854775807), "b": true, "day": "9999-12-31", "at": "1900-01-01T00:00:00Z",
		"meet": "2027-05-03T09:00:00[Asia/Kolkata]",
	})
	fields := []string{"n", "i", "f", "d", "m", "b", "s", "day", "at", "meet", "who"}
	for i, record := range records {
		id := *mustWrite(t, client, Insert("all", record)).InsertedIDs[0]
		if f, ok := record["f"].(float64); ok {
			got, err := client.Query(t.Context(), Query{Text: "all | where id = $id | select f", Params: map[string]any{"id": id}})
			if err != nil {
				t.Fatal(err)
			}
			if saved := got.Rows[0][0].(float64); math.Float64bits(saved) != math.Float64bits(f) {
				t.Errorf("%v came back as %v", f, saved)
			}
		}
		runs := 0
		_, err := client.Edit(t.Context(), "all", id, fields, func(ctx context.Context, r *RecordView) (Record, error) {
			runs++
			return addOne(ctx, r)
		}, nil)
		if err != nil || runs != 1 {
			t.Errorf("record %d: %d runs, %v", i, runs, err)
		}
	}
	if n := readInt64(t, client, "all | agg sum(n)"); n != int64(len(records)) {
		t.Errorf("%d records changed, not %d", n, len(records))
	}
}

// The server must read each accepted name as one name, or refuse it. For a field that does not exist, its error has the
// place of the name in the query, so a character that ends the name early would give another place.
func TestServer_EditNames(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	mustWrite(t, client, collection("things", "n", "int"), Insert("things", Record{"n": 1}))
	// ask returns true when the server read a name, and false when it refused a character of it.
	ask := func(name string) bool {
		t.Helper()
		query, err := editQuery("things", 1, []string{name})
		if err != nil {
			t.Fatalf("%q: %v", name, err)
		}
		_, err = client.Query(t.Context(), query)
		for errors.Is(err, ErrBusy) {
			time.Sleep(100 * time.Millisecond)
			_, err = client.Query(t.Context(), query)
		}
		var failed *Error
		if !errors.As(err, &failed) || failed.Kind != ErrRequest {
			t.Fatalf("%q: %v", name, err)
		}
		start := strings.LastIndex(query.Text, " ") + 1
		from, to, ok := failed.Span()
		if failed.Code == "unknown_name" && ok && from == start && to == start+len(name) {
			return true
		}
		if !strings.HasPrefix(failed.ServerMessage(), "unexpected character") || from < start {
			t.Fatalf("%q is at %d to %d: %v", name, from, to, err)
		}
		return false
	}
	// Go knows these letters. The names are long, so there are not too many queries.
	name, letters := "a", 0
	for c := rune(0x80); c <= unicode.MaxRune; c++ {
		if !unicode.IsLetter(c) && !unicode.IsNumber(c) {
			continue
		}
		letters++
		if name += string(c); len(name)+4 > maxFieldName {
			if !ask(name) {
				t.Errorf("%q is refused", name)
			}
			name = "a"
		}
	}
	// All other characters that Go knows, such as marks, signs and those that nobody sees, and some that it does not know.
	others := 0
	for c := rune(0x80); c <= unicode.MaxRune; c++ {
		isKnown := unicode.In(c, unicode.M, unicode.P, unicode.S, unicode.Cf)
		if !isName(string(c)) || unicode.IsLetter(c) || unicode.IsNumber(c) || !isKnown && c%997 != 0 {
			continue
		}
		others++
		ask("a" + string(c) + "b")
		if c%10 == 0 {
			ask(string(c))
		}
	}
	if letters < 100_000 || others < 5000 {
		t.Errorf("%d letters and %d other characters", letters, others)
	}
	for _, lookAlike := range []string{"n\uff0cid", "n\uff5ctake", "\uff04id", "n\u200b", "\u200bn", "\ufeffn", "n\u202e", "n\u037e"} {
		_, err := client.Edit(t.Context(), "things", 1, []string{lookAlike}, addOne, nil)
		checkError(t, lookAlike, err, ErrRequest)
	}
	for _, lookAlike := range []string{"ո", "ｎ", "п"} {
		_, err := client.Edit(t.Context(), "things", 1, []string{lookAlike}, addOne, nil)
		checkCode(t, lookAlike, err, ErrRequest, "unknown_name")
	}
}

var queryWords = strings.Fields(`id where select sort take skip group agg as of change changes and or not in contains starts_with
	true false null desc asc from limit top head first offset order orderby filter having project map fields aggregate summarize
	stats join count sum avg min max today now me old new on when every at is like between exists has lower upper round date year
	quarter month week weekday workdays add_months history insert update delete by with total position`)

// Each word of the language is tried as a field and as a collection, if the server can have it. An accepted name must
// read its own value, and a refused one must have a reason.
func TestServer_EditWordsAsNames(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	create := func(name, field string) bool {
		_, err := client.Write(t.Context(), []Change{
			collection(name, "a", "int", field, "int", "z", "int"),
			Insert(name, Record{"a": 1, field: 2, "z": 3}), Insert(name, Record{"a": 4, field: 5, "z": 6}),
		}, nil)
		return err == nil
	}
	// raw sends the query that an edit would send, and tells if it finds the values of the second record.
	raw := func(name, field string) bool {
		result, err := client.Query(t.Context(), Query{
			Text: name + " | where id = $id | select id, " + field + ", z", Params: map[string]any{"id": 2},
		})
		return err == nil && len(result.Rows) == 1 && slices.Equal(result.Rows[0], []any{int64(2), int64(5), int64(6)}) &&
			slices.Equal(result.Columns, []string{"id", field, "z"})
	}
	edit := func(name, field string) {
		result, err := client.Edit(t.Context(), name, 2, []string{field, "z"},
			func(_ context.Context, record *RecordView) (Record, error) {
				own, err := record.Int(field)
				last, _ := record.Int("z")
				if own != 5 || last != 6 {
					t.Errorf("%s of %s is %d, and z is %d", field, name, own, last)
				}
				return Record{field: own + 10}, err
			}, nil)
		if err != nil || result == nil {
			t.Errorf("%s of %s: %v", field, name, err)
			return
		}
		saved, err := client.Query(t.Context(), Query{Text: name})
		want := [][]any{{int64(1), int64(1), int64(2), int64(3)}, {int64(2), int64(4), int64(15), int64(6)}}
		if err != nil || !slices.EqualFunc(saved.Rows, want, slices.Equal) {
			t.Errorf("%s of %s: %v, %v", field, name, saved, err)
		}
	}
	accepted, refused := 0, 0
	for i, word := range queryWords {
		for j, form := range []string{word, strings.ToUpper(word), strings.ToUpper(word[:1]) + word[1:]} {
			other := fmt.Sprintf("c%d_%d", i, j)
			for _, names := range [][2]string{{other, form}, {form, "own"}} {
				name, field := names[0], names[1]
				if !create(name, field) {
					continue
				}
				if isAccepted := isCollectionName(name) && isFieldName(field); isAccepted {
					accepted++
					edit(name, field)
				} else if refused++; raw(name, field) {
					t.Errorf("%s of %s is refused without need", field, name)
				}
			}
		}
	}
	t.Logf("%d names accepted, %d refused", accepted, refused)
	// A server that does not accept the names that the client refuses leaves none to refuse.
	if accepted < 300 {
		t.Error("too few names")
	}
	// Names keep upper and lower case.
	mustWrite(t, client, collection("Things", "Total", "int", "total", "int"), Insert("Things", Record{"Total": 1, "total": 2}))
	_, err := client.Edit(t.Context(), "Things", 1, []string{"total", "Total"},
		func(_ context.Context, record *RecordView) (Record, error) {
			small, _ := record.Int("total")
			large, err := record.Int("Total")
			return Record{"Total": large*10 + small}, err
		}, nil)
	if n := readInt64(t, client, "Things | select Total"); err != nil || n != 12 {
		t.Errorf("Total is %d: %v", n, err)
	}
}

func TestServer_EditRefusals(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	mustWrite(t, client, collection("counters", "n", "int", "scan", "file", "more", "json"),
		Insert("counters", Record{"n": 5}), Insert("counters", Record{"n": nil}),
		Operation("set_computed", map[string]any{"collection": "counters", "computed": []any{
			map[string]any{"name": "double", "expression": "n * 2"},
		}}))
	runs := 0
	edit := func(id int64, fields ...string) error {
		_, err := client.Edit(t.Context(), "counters", id, fields, func(ctx context.Context, record *RecordView) (Record, error) {
			runs++
			return addOne(ctx, record)
		}, nil)
		return err
	}
	checkCode(t, "a missing record", edit(9, "n"), ErrRequest, "record_not_found")
	checkCode(t, "a missing field", edit(1, "n", "nome"), ErrRequest, "unknown_name")
	checkCode(t, "a file", edit(1, "n", "scan"), ErrRequest, "")
	checkCode(t, "json", edit(1, "n", "more"), ErrRequest, "")
	if runs != 0 {
		t.Errorf("the function ran %d times", runs)
	}
	checkCode(t, "a computed field", edit(1, "n", "double"), ErrRequest, "invalid_value")
	checkCode(t, "null", edit(2, "n"), ErrRequest, "")
	if n := readInt64(t, client, "counters | agg sum(n)"); n != 5 || runs != 2 {
		t.Errorf("the total is %d after %d runs", n, runs)
	}
	_, err := client.Write(t.Context(), []Change{Delete("counters", 1).Expect(Record{"n": 6})}, nil)
	checkChanged(t, err)
	mustWrite(t, client, Delete("counters", 1).Expect(Record{"n": 5}))
}

// A program can give expected to Operation itself. An empty one would save without a comparison, so the client refuses it.
func TestServer_ExpectedOfAnOperation(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	mustWrite(t, client, collection("counters", "n", "int", "note", "string"), Insert("counters", Record{"n": 5}))
	update := func(more map[string]any) error {
		args := map[string]any{"collection": "counters", "id": 1, "record": Record{"n": 6}}
		maps.Copy(args, more)
		_, err := client.Write(t.Context(), []Change{Operation("update", args)}, nil)
		return err
	}
	for name, expected := range noExpectedValues {
		checkError(t, name, update(map[string]any{"expected": expected}), ErrRequest)
		if n := readInt64(t, client, "counters | agg sum(n)"); n != 5 {
			t.Fatalf("%s: saved without a comparison", name)
		}
	}
	checkError(t, "another value", update(map[string]any{"expected": Record{"n": 4}}), ErrRecordChanged)
	checkError(t, "null for a value", update(map[string]any{"expected": Record{"n": nil}}), ErrRecordChanged)
	for name, more := range map[string]map[string]any{
		"null for no value": {"expected": map[string]any{"note": nil}},
		"null as JSON":      {"expected": json.RawMessage(`{"note": null}`)},
		"not given":         nil,
	} {
		if err := update(more); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
