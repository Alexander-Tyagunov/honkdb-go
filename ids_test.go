package lobsterdb

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The tests in this file are about the ids of records, answers with many levels, and connections that the server closed.

// TestIDsOfAnAnswer has the id 0, which only a repeated answer to a write can have.
func TestIDsOfAnAnswer(t *testing.T) {
	answer, replayed := "", []string(nil)
	client := serveRepeats(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header()["Lobster-Replayed"] = replayed
		answerJSON(w, answer)
	})
	write := func(ids, more string, header ...string) (*WriteResult, error) {
		answer, replayed = `{"committed":true,"inserted_ids":`+ids+more+`}`, header
		return client.Write(t.Context(), []Change{insertMark()[0], insertMark()[0]}, nil)
	}
	six, most := int64(6), int64(9223372036854775807)
	for ids, want := range map[string][]*int64{
		`["0","6"]`: {nil, &six}, `["6","0"]`: {&six, nil}, `["0","0"]`: {nil, nil}, `["6","9223372036854775807"]`: {&six, &most},
	} {
		saved, err := write(ids, `,"defaults_complete":false`, "yes")
		if err != nil || !reflect.DeepEqual(saved.InsertedIDs, want) || saved.Defaults != nil {
			t.Errorf("%s: %v", ids, err)
		}
	}
	for _, header := range [][]string{nil, {"no"}, {""}, {"yes", "yes"}, {"Yes"}} {
		_, err := write(`["0","6"]`, "", header...)
		checkError(t, fmt.Sprintf("0 with the header %q", header), err, ErrUnknownOutcome)
	}
	for _, id := range []string{`"00"`, `"-0"`, `"-1"`, `"+1"`, `"01"`, `"9223372036854775808"`, `""`, `" 1"`, `"1.0"`, "0", "1", "null"} {
		for _, header := range [][]string{nil, {"yes"}} {
			_, err := write(`["6",`+id+`]`, "", header...)
			checkError(t, "id "+id, err, ErrUnknownOutcome)
		}
	}
	const defaults = `,"types":{"t":{"l":"link t"}},"defaults":[{"collection":"t","id":"%s","record":{"l":"%s"}}]`
	if _, err := write(`["6"]`, fmt.Sprintf(defaults, "6", "5")); err != nil {
		t.Errorf("defaults: %v", err)
	}
	for name, more := range map[string]string{
		"id 0": fmt.Sprintf(defaults, "0", "5"), "link 0": fmt.Sprintf(defaults, "6", "0"), "link 05": fmt.Sprintf(defaults, "6", "05"),
	} {
		_, err := write(`["6"]`, more)
		checkError(t, "defaults with the "+name, err, ErrUnknownOutcome)
	}
	_, err := write(`["6"]`, fmt.Sprintf(defaults, "6", "5"), "yes")
	checkError(t, "defaults in a repeated answer", err, ErrUnknownOutcome)
}

// TestServer_RepeatedAnswers gets the id 0 from the real server. A proxy gives each write the same key.
func TestServer_RepeatedAnswers(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	admin := server.client(t, "http", "admin")
	mustWrite(t, admin, collection("notes", "owner", "string", "text", "string"),
		Operation("set_roles", map[string]any{"roles": []any{
			map[string]any{"name": "own", "rule": "write notes where owner = me()"},
		}}))
	const key = "test-of-repeated-answers"
	var replayed atomic.Bool
	proxy := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/write" {
			r.Header.Set("Idempotency-Key", key) // Each token has its own keys.
		}
		response, answer, err := server.ask(r)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		replayed.Store(response.Header.Get("Lobster-Replayed") == "yes")
		maps.Copy(w.Header(), response.Header)
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(answer)
	})
	all := keyClient(t, proxy.URL, server.tokenFor(t, "all", "write"), true)
	anna := keyClient(t, proxy.URL, server.tokenFor(t, "anna", "own"), true)
	// write saves two notes the first time, and gets the answer again each other time.
	write := func(client *Client, text string) []*int64 {
		t.Helper()
		note := Insert("notes", Record{"owner": "anna", "text": text})
		return mustWrite(t, client, note, note).InsertedIDs
	}
	isRepeated := func(name string, client *Client, text string, want ...*int64) {
		t.Helper()
		if got := write(client, text); !replayed.Load() || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: a repeated answer: %v, with other ids than expected", name, replayed.Load())
		}
	}
	first, own := write(all, "a"), write(anna, "b")
	if replayed.Load() || first[0] == nil || first[1] == nil || own[0] == nil || own[1] == nil {
		t.Fatal("the first answer has no ids, or it is a repeated one")
	}
	isRepeated("nothing changed", all, "a", first...)
	isRepeated("nothing changed for a role", anna, "b", own...)

	mustWrite(t, admin, Operation("purge", map[string]any{"collection": "notes", "id": *first[0]}))
	isRepeated("purged", all, "a", nil, first[1])
	mustWrite(t, admin, Update("notes", *own[1], Record{"owner": "bob"}))
	isRepeated("hidden from the role", anna, "b", own[0], nil)
	mustWrite(t, admin, Operation("purge", map[string]any{"collection": "notes", "id": *own[0]}))
	isRepeated("purged and hidden", anna, "b", nil, nil)
	if n := readInt64(t, admin, "notes | agg count()"); n != 2 {
		t.Errorf("there are %d notes, not 2", n)
	}
}

func TestLinksOfAnAnswer(t *testing.T) {
	// The caller can ask for a parameter of its own, and a column gets each name from the query.
	result, err := decodeResult([]byte(`{"columns":["id","a","id"],"types":["int","link t","link t"],"rows":[["0","0",null]],` +
		`"stats":{"rows":1,"truncated":false}}`))
	if err != nil || !reflect.DeepEqual(result.Rows[0], []any{int64(0), int64(0), nil}) {
		t.Errorf("got %v", err)
	}
	for _, kind := range []string{"int", "link t"} {
		for _, id := range []string{"01", "-0", "00", "+1"} {
			_, err := decodeResult([]byte(`{"columns":["a"],"types":["` + kind + `"],"rows":[["` + id + `"]],` +
				`"stats":{"rows":1,"truncated":false}}`))
			checkError(t, kind+" "+id, err, ErrProtocol)
		}
	}
	_, err = decodeResult([]byte(`{"columns":["a"],"types":["link t"],"rows":[["-1"]],"stats":{"rows":1,"truncated":false}}`))
	checkError(t, "link -1", err, ErrProtocol)
	reader, _ := newRecordReader([]byte(`{"t":{"l":"link t"}}`), newFieldLimit())
	for text, isGood := range map[string]bool{`"5"`: true, "null": true, `"0"`: false, `"05"`: false, `"-5"`: false} {
		if _, ok := reader.state("t", []byte(`{"l":`+text+`}`)); ok != isGood {
			t.Errorf("a record with the link %s: %t", text, ok)
		}
	}
}

func TestIDsOfARequest(t *testing.T) {
	var count atomic.Int32
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		answerJSON(w, `{"committed":true,"inserted_ids":[]}`)
	})
	client := newClient(t, server.URL)
	good := []any{1, int64(7), uint8(7), "7", "9223372036854775807", json.RawMessage("7"), json.RawMessage(`"7"`)}
	wrong := []any{0, -1, int64(0), uint(0), "0", "07", "00", "+7", "-7", " 7", "7 ", "", "7.0", "9223372036854775808", "\u0667", nil, 7.0, true,
		json.RawMessage("0"), json.RawMessage(`"07"`), json.RawMessage("7.0"), json.RawMessage("-7"), []any{7}}
	changes := func(id any) []Change {
		all := []Change{
			Operation("purge", map[string]any{"collection": "t", "id": id}), Operation("undo", map[string]any{"change": id}),
		}
		if id != nil {
			all = append(all, Insert("t", Record{"id": id}),
				Operation("insert", map[string]any{"collection": "t", "record": map[string]any{"id": id}}))
		}
		return all
	}
	for _, id := range good {
		for _, change := range changes(id) {
			if _, err := client.Write(t.Context(), []Change{change}, nil); err != nil {
				t.Errorf("%T %v: %v", id, id, err)
			}
		}
	}
	sent := count.Load()
	for _, id := range wrong {
		for _, change := range changes(id) {
			_, err := client.Write(t.Context(), []Change{change}, nil)
			checkError(t, fmt.Sprintf("%T %v", id, id), err, ErrRequest)
		}
	}
	for _, id := range []int64{0, -1} {
		_, err := client.Write(t.Context(), []Change{Update("t", id, nil)}, nil)
		checkError(t, "update", err, ErrRequest)
		_, err = client.Query(t.Context(), Query{Text: "t | where l = $l", Params: map[string]any{"l": Link("t", id)}})
		checkError(t, "link", err, ErrRequest)
	}
	if count.Load() != sent {
		t.Error("a request with a wrong id was sent")
	}
}

// nestedResult is an answer to a query with a value of this many levels.
func nestedResult(kind string, levels int, inside string) []byte {
	value := strings.Repeat("[", levels) + inside + strings.Repeat("]", levels)
	return []byte(`{"columns":["a"],"types":["` + kind + `"],"rows":[[` + value + `]],"stats":{"rows":1,"truncated":false}}`)
}

func TestSDK12_LevelsOfAnAnswer(t *testing.T) {
	for _, kind := range []string{"json", "new"} {
		if _, err := decodeResult(nestedResult(kind, maxAnswerDepth-3, "1")); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
		_, err := decodeResult(nestedResult(kind, maxAnswerDepth-2, "1"))
		checkError(t, kind+" with one level more", err, ErrProtocol)
	}
	// The time must not grow with the levels. Before, 120 levels needed 18 times as long as one.
	long := `"` + strings.Repeat("x", 8<<20) + `"`
	least := func(levels int) time.Duration {
		answer, took := nestedResult("new", levels, long), time.Hour
		for range 5 {
			start := time.Now()
			if _, err := decodeResult(answer); err != nil {
				t.Fatal(err)
			}
			took = min(took, time.Since(start))
		}
		return took
	}
	if one, many := least(1), least(120); many > 5*one {
		t.Errorf("one level needs %v, and 120 levels need %v", one, many)
	}
}

// longNumbers have 1,000 digits, with those of the exponent, or a few more.
var longNumbers = []string{
	"-0." + strings.Repeat("9", 999) + "E-0400", "-0." + strings.Repeat("9", 996) + "E-400",
	strings.Repeat("9", 1000), "-" + strings.Repeat("7", 1000), "1." + strings.Repeat("7", 996) + "e+308",
	"1e-" + strings.Repeat("0", 996) + "400", "1e400", "1E+0400", "0e400", "1e-400", "1.50", "-0",
	"18446744073709551617", strings.Repeat("9", 1001), "1e401",
}

func TestSDK12_LongNumbers(t *testing.T) {
	for _, number := range longNumbers {
		name := number[:min(len(number), 9)]
		// The value alone, in a list, and deep in a json value.
		for _, value := range []string{number, "[1," + number + "]", `{"a":[{"b":` + number + `,"` + number + `":[` + number + `]}]}`} {
			for _, kind := range []string{"json", "new"} {
				result, err := decodeResult(nestedResult(kind, 0, value))
				if err != nil {
					t.Fatalf("%s %s: %v", kind, name, err)
				}
				if got := string(result.Rows[0][0].(json.RawMessage)); got != value {
					t.Errorf("%s %s has another text", kind, name)
				}
			}
			reader, ok := newRecordReader([]byte(`{"t":{"j":"json"}}`), newFieldLimit())
			record, isRecord := reader.record("t", []byte(`{"j":`+value+`,"new":`+value+`}`))
			if want := (Record{"j": json.RawMessage(value), "new": json.RawMessage(value)}); !ok || !isRecord || !reflect.DeepEqual(record, want) {
				t.Errorf("the record with %s is different", name)
			}
			sent, err := encodeChange(Insert("t", Record{"j": json.RawMessage(value)}))
			if err != nil {
				t.Fatalf("send %s: %v", name, err)
			}
			if text, err := json.Marshal(sent); err != nil || !strings.Contains(string(text), `"j":`+value+`}`) {
				t.Errorf("%s was sent with another text: %v", name, err)
			}
		}
		exact, ok := new(big.Rat).SetString(number)
		if !ok || exact.Num().BitLen() > 5000 || exact.Denom().BitLen() > 5000 {
			t.Errorf("%s needs much memory", name)
		}
		// A float is the nearest one, or a clear error.
		var near float64
		want, _ := exact.Float64()
		if err := json.Unmarshal([]byte(number), &near); err != nil != math.IsInf(want, 0) || err == nil && near != want {
			t.Errorf("%s as a float is %v, %v", name, near, err)
		}
	}
	result, err := decodeResult(nestedResult("float", 0, longNumbers[0]))
	if err != nil || result.Rows[0][0] != 0.0 {
		t.Errorf("float: %v", err)
	}
	_, err = decodeResult(nestedResult("float", 0, "1e401"))
	checkError(t, "a float that is too large", err, ErrProtocol)
}

// TestServer_NumbersOfJSON works with an older server, which rounds the numbers, and with a newer one, which keeps
// their text.
func TestServer_NumbersOfJSON(t *testing.T) {
	t.Parallel()
	client := startServer(t).client(t, "http", "admin")
	fields := []any{map[string]any{"name": "more", "type": "json"}}
	all := "[1.50,-0." + strings.Repeat("9", 996) + `E-400,[{"a":` + strings.Repeat("7", 300) + "}],1e-400]"
	for _, change := range []Change{
		Operation("create_collection", map[string]any{"collection": "things", "fields": fields}),
		Insert("things", Record{"more": json.RawMessage(all)}),
	} {
		if _, err := client.Write(t.Context(), []Change{change}, nil); err != nil {
			t.Fatal(err)
		}
	}
	result, err := client.Query(t.Context(), Query{Text: "things | select more"})
	if err != nil {
		t.Fatal(err)
	}
	got := string(result.Rows[0][0].(json.RawMessage))
	t.Logf("the server keeps the text of a number: %t", got == all)
	if got != all && !strings.HasPrefix(got, "[1.5,") {
		t.Errorf("got %.60s", got)
	}
}

// TestServer_LevelsOfJSON imports a value with more levels than one in a request can have, because the levels of the
// request count there. TestSDK12_LevelsOfAnAnswer has the deeper values of records from an earlier version.
func TestServer_LevelsOfJSON(t *testing.T) {
	t.Parallel()
	const levels = 64 // The import refuses a value with more.
	value := strings.Repeat("[", levels) + "1" + strings.Repeat("]", levels)
	server := startServerAfter(t, func(s *realServer) {
		file := filepath.Join(filepath.Dir(s.database), "deep.json")
		if err := os.WriteFile(file, []byte(`[{"n":1,"more":`+value+`},{"n":2,"more":{"a":1}}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		s.run(t, "new", s.database)
		s.run(t, "import", s.database, file, "--into", "things")
	})
	client := server.client(t, "http", "admin")
	check := func(name string, got any, err error) {
		t.Helper()
		if err != nil || fmt.Sprintf("%s", got) != value {
			t.Errorf("%s: %v", name, err)
		}
	}
	result, err := client.Query(t.Context(), Query{Text: "things | sort n | select more"})
	if err != nil {
		t.Fatal(err)
	}
	check("query", result.Rows[0][0], err)
	dry, err := client.DryRun(t.Context(), []Change{Delete("things", 1)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	check("dry run", dry.Records[0].Before.Record["more"], err)
	history, err := client.History(t.Context(), HistoryRequest{Collection: "things", ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	check("history", history.Changes[0].After.Record["more"], err)
}

// TestSDK13_ClosedWaitingConnection has a server that closes a connection after its answer. The next write must use
// a new one, and must not end with an unknown result.
func TestSDK13_ClosedWaitingConnection(t *testing.T) {
	for _, isTLS := range []bool{false, true} {
		t.Run(fmt.Sprintf("TLS %t", isTLS), func(t *testing.T) {
			var count atomic.Int32
			server := httptest.NewUnstartedServer(echo(func(w http.ResponseWriter, r *http.Request) {
				count.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				answerJSON(w, `{"committed":true,"inserted_ids":["1"]}`)
			}))
			options := []Option{}
			if isTLS {
				server.StartTLS()
				options = append(options, WithRootCAs(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
			} else {
				server.Start()
			}
			defer server.Close()
			client := newClient(t, server.URL, options...)
			const writes = 20
			for range writes {
				if _, err := client.Write(t.Context(), insertMark(), nil); err != nil {
					t.Fatal(err)
				}
				// With TLS, the server also sends the message that ends TLS.
				server.CloseClientConnections()
				// The client can see the end only after some time, and longer on a busy computer.
				time.Sleep(100 * time.Millisecond)
			}
			if count.Load() != writes {
				t.Errorf("the server got %d writes", count.Load())
			}
		})
	}
}
