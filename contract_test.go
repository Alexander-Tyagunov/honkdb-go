package lobsterdb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The tests in this file follow docs/api/README.md.

const savedOne = `{"committed":true,"inserted_ids":["1"]}`

// TestSDK13_OutcomeOfAWrite has the table of "When to send a request again".
func TestSDK13_OutcomeOfAWrite(t *testing.T) {
	const both, onlyHeader, onlyCode, none = 0, 1, 2, 3
	for _, test := range []struct {
		status, marks int
		code          string
		write, read   Kind
	}{
		{400, both, "invalid_query", ErrRequest, ErrRequest},
		{401, both, "unauthorized", ErrAuth, ErrAuth},
		{403, both, "not_allowed", ErrAuth, ErrAuth},
		{404, both, "record_not_found", ErrRequest, ErrRequest},
		{408, both, "request_timeout", ErrTimeout, ErrTimeout},
		{409, both, "not_unique", ErrRequest, ErrRequest},
		{409, both, "key_reused", ErrRequest, ErrRequest},
		{409, both, "roles_can_use", ErrRolesCanUse, ErrRolesCanUse},
		{400, both, "roles_can_use", ErrRequest, ErrRequest},
		{409, both, "note_exists", ErrNoteExists, ErrNoteExists},
		{400, both, "note_exists", ErrRequest, ErrRequest},
		{400, both, "same_name", ErrRequest, ErrRequest},
		{403, both, "owner_only", ErrAuth, ErrAuth},
		{409, both, "name_retired", ErrRequest, ErrRequest},
		{422, both, "too_many_renames", ErrRequest, ErrRequest},
		{409, both, "saved_answer_unavailable", ErrUnknownOutcome, ErrRequest}, // No try had a key.
		{400, both, "internal", ErrUnknownOutcome, ErrRequest},
		{503, both, "internal", ErrUnknownOutcome, ErrBusy},
		{507, both, "internal", ErrUnknownOutcome, ErrServer},
		{400, both, "some_later_code", ErrUnknownOutcome, ErrRequest},
		{403, both, "some_later_code", ErrUnknownOutcome, ErrAuth},
		{408, both, "some_later_code", ErrUnknownOutcome, ErrTimeout},
		{409, both, "some_later_code", ErrUnknownOutcome, ErrRequest},
		{429, both, "some_later_code", ErrUnknownOutcome, ErrBusy},
		{503, both, "some_later_code", ErrUnknownOutcome, ErrBusy},
		{507, both, "some_later_code", ErrUnknownOutcome, ErrServer},
		{413, both, "request_too_large", ErrRequest, ErrRequest},
		{421, both, "wrong_host", ErrRequest, ErrRequest},
		{422, both, "query_timeout", ErrRequest, ErrRequest},
		{422, both, "write_too_large", ErrRequest, ErrRequest},
		{429, both, "rate_limited", ErrBusy, ErrBusy},
		{500, both, "internal", ErrUnknownOutcome, ErrServer},
		{502, both, "some_later_code", ErrUnknownOutcome, ErrServer},
		{503, both, "busy", ErrBusy, ErrBusy},
		{507, both, "disk_full", ErrServer, ErrServer},
		{200, onlyCode, "busy", ErrUnknownOutcome, ErrProtocol},
		{302, both, "busy", ErrUnknownOutcome, ErrProtocol},
		{400, none, "", ErrUnknownOutcome, ErrRequest},
		{400, onlyCode, "invalid_query", ErrUnknownOutcome, ErrRequest},
		{408, none, "", ErrUnknownOutcome, ErrTimeout},
		{414, none, "", ErrUnknownOutcome, ErrRequest},
		{431, none, "", ErrUnknownOutcome, ErrRequest},
		{502, none, "", ErrUnknownOutcome, ErrServer},
		{503, none, "", ErrUnknownOutcome, ErrBusy},
		{503, onlyHeader, "", ErrUnknownOutcome, ErrBusy},
		{503, onlyCode, "busy", ErrUnknownOutcome, ErrBusy},
		{504, none, "", ErrUnknownOutcome, ErrServer},
		{507, onlyHeader, "", ErrUnknownOutcome, ErrServer},
	} {
		t.Run(fmt.Sprintf("%d %s %d", test.status, test.code, test.marks), func(t *testing.T) {
			t.Parallel()
			var count atomic.Int32
			server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				count.Add(1)
				if test.marks == both || test.marks == onlyHeader {
					w.Header().Set("Lobster-Api-Version", "1")
				}
				if test.marks == both {
					w.Header().Set("Lobster-Request-Id", fmt.Sprintf("%032x", count.Load()))
				}
				w.Header().Set("Content-Type", typeJSON)
				w.WriteHeader(test.status)
				if test.marks == both || test.marks == onlyCode {
					_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, test.code, markValue)
				}
			})
			client := newClient(t, server.URL)
			_, err := client.Write(t.Context(), insertMark(), nil)
			checkError(t, "write", err, test.write)
			if failed := err.(*Error); test.marks == both && test.status >= 400 &&
				(failed.Code != test.code || failed.RequestID != fmt.Sprintf("%032x", 1)) {
				t.Errorf("the code is %q, the request ID is %q", failed.Code, failed.RequestID)
			}
			isNew := test.code == "some_later_code" || test.code == codeSaved
			if strings.Contains(err.Error(), "Look at what is saved") != isNew || strings.Contains(err.Error(), "nothing was saved") {
				t.Errorf("write: %v", err)
			}
			_, err = client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: "a"})
			checkError(t, "upload", err, test.write)
			_, err = client.Backup(t.Context())
			checkError(t, "backup", err, test.write)
			if count.Load() != 3 {
				t.Errorf("three writes were sent %d times", count.Load())
			}
			_, err = client.DryRun(t.Context(), insertMark(), nil)
			checkError(t, "dry run", err, test.read)
			if count.Load() != 4 {
				t.Error("the dry run was sent again")
			}
			_, err = client.Describe(t.Context())
			checkError(t, "read", err, test.read)
			want := ""
			if test.marks == both && test.status >= 400 {
				want = test.code
			}
			if code := err.(*Error).Code; code != want {
				t.Errorf("the code is %q", code)
			}
		})
	}
}

func TestSDK07_CodeOfAnError(t *testing.T) {
	code := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Lobster-Request-Id", code)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = fmt.Fprintf(w, `{"error":{"code":%q}}`, code)
	})
	for _, code = range []string{markValue, "a b", "A", "a\n", strings.Repeat("a", 41), ""} {
		_, err := newClient(t, server.URL).Describe(t.Context())
		if failed := err.(*Error); failed.Code != "" || failed.RequestID != "" {
			t.Errorf("accepted: %q", code)
		}
	}
}

func TestSDK10_Params(t *testing.T) {
	var body []byte
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		answerJSON(w, `{"columns":[],"types":[],"rows":[],"stats":{"rows":0,"truncated":false}}`)
	})
	client := newClient(t, server.URL)
	price, _ := ParseDecimal("99.50")
	const attack = `x" | drop $a`
	_, err := client.Query(t.Context(), Query{Text: "t | where a = $a", Zone: "Europe/Berlin", MaxRows: 5, Params: map[string]any{
		"a": attack, "b": int64(9007199254740993), "c": true, "d": nil, "e": 1.5, "f": price, "g": Date{2026, 1, 31},
		"h": time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), "i": Appointment{"2027-05-03T09:00", "Europe/Paris"},
		"j": Money("EUR", price), "k": Link("customers", 981), "l": Choice("new"), "m": []any{"a", price, nil},
		"n": []string{"x"}, "o": []int64{}, "p": 7,
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := `{"max_rows":5,"params":{"a":"x\" | drop $a","b":9007199254740993,"c":true,"d":null,` +
		`"e":{"type":"float","value":1.5},"f":{"type":"decimal","value":"99.5"},"g":{"type":"date","value":"2026-01-31"},` +
		`"h":{"type":"timestamp","value":"2026-01-02T03:04:05Z"},` +
		`"i":{"type":"appointment","value":"2027-05-03T09:00:00[Europe/Paris]"},"j":{"type":"money EUR","value":"99.5"},` +
		`"k":{"type":"link customers","value":"981"},"l":{"type":"choice","value":"new"},` +
		`"m":["a",{"type":"decimal","value":"99.5"},null],"n":["x"],"o":[],"p":7},` +
		`"query":"t | where a = $a","zone":"Europe/Berlin"}`
	if string(body) != want {
		t.Errorf("got  %s\nwant %s", body, want)
	}
	many := map[string]any{}
	for i := range maxParams + 1 {
		many[fmt.Sprintf("p%d", i)] = i
	}
	body = nil
	for name, params := range map[string]map[string]any{
		"JSON": {"a": json.RawMessage("1")}, "record": {"a": Record{"b": markValue}}, "file": {"a": NewFile{Name: "a"}},
		"struct": {"a": struct{ A string }{markValue}}, "bytes": {"a": []byte(markValue)}, "list in a list": {"a": []any{[]any{1}}},
		"currency": {"a": Money("eur", price)}, "long currency": {"a": Money("EURO", price)}, "link": {"a": Link("", 1)},
		"id": {"a": Link("c", 0)}, "empty": {"a": Param{}}, "sign": {"$a": 1}, "no name": {"": 1}, "UTF-8": {"a": "\xff"},
		"choice": {"a": Choice("\xff")}, "many": many, "long list": {"a": make([]any, maxListItems+1)},
	} {
		_, err := client.Query(t.Context(), Query{Text: "t", Params: params})
		checkError(t, name, err, ErrRequest)
	}
	if body != nil {
		t.Error("a wrong parameter was sent")
	}
}

func TestSDK11_HeadersOfAnUpload(t *testing.T) {
	var got http.Header
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.Header
		answerJSON(w, `{"committed":true,"change":12}`)
	})
	client := newClient(t, server.URL)
	place := FilePlace{"bills", 7, "scan"}
	change, err := client.UploadFile(t.Context(), place, NewFile{Name: "M\u00e4rz 2026+%2F~.pdf", Type: "application/pdf"})
	if err != nil || change != 12 {
		t.Errorf("got %d, %v", change, err)
	}
	if name := got["Lobster-File-Name"]; len(name) != 1 || name[0] != "M%C3%A4rz%202026%2B%252F~.pdf" {
		t.Errorf("the name is %q", name)
	}
	if got.Get("Content-Type") != "application/pdf" {
		t.Errorf("the type is %q", got.Get("Content-Type"))
	}
	if _, err := client.UploadFile(t.Context(), place, NewFile{Name: "a"}); err != nil || got.Get("Content-Type") != typeFile {
		t.Errorf("got %q, %v", got.Get("Content-Type"), err)
	}
	for _, kind := range []string{"text", "a/b\r\nX: y", "a/b\u00fc", "/", strings.Repeat("a", 300) + "/b"} {
		_, err := client.UploadFile(t.Context(), place, NewFile{Name: "a", Type: kind})
		checkError(t, "type", err, ErrRequest)
	}
}

func TestTypesOfRecords(t *testing.T) {
	answer := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Lobster-Request-Id", markID)
		answerJSON(w, answer)
	})
	// The server repeats its request ID, so each request needs a new connection.
	client := newClient(t, server.URL, WithReuseConnections(false))
	const types = `"types":{"orders":{"total":"money EUR","customer":"link customers","n":"int","day":"date"}}`
	const record = `{"id":"9","total":"24.50","customer":"981","n":"9007199254740993","day":"2026-12-24","new":[1]}`
	want := Record{"id": int64(9), "total": Decimal{"24.5"}, "customer": int64(981), "n": int64(9007199254740993),
		"day": Date{2026, 12, 24}, "new": json.RawMessage("[1]")}

	answer = `{"committed":true,"inserted_ids":["9"],"change":41,` + types +
		`,"defaults":[{"collection":"orders","id":"9","record":` + record + `}],"defaults_complete":false}`
	nine := int64(9)
	saved, err := client.Write(t.Context(), insertMark(), nil)
	if err != nil || saved.Change != 41 || saved.RequestID != markID || !saved.AreDefaultsCut || !reflect.DeepEqual(saved.InsertedIDs, []*int64{&nine}) ||
		!reflect.DeepEqual(saved.Defaults, []Defaults{{"orders", 9, want}}) {
		t.Errorf("write: %v", err)
	}

	answer = `{"committed":false,"dry_run":true,"more":2,` + types + `,"records":[` +
		`{"collection":"orders","id":"9","before":null,"after":` + record + `},` +
		`{"collection":"orders","id":"8","before":"purged","after":{"total":null}}]}`
	ids := []int64{9, 8}
	changes := []RecordChange{
		{"orders", &ids[0], State{}, State{Record: want}},
		{"orders", &ids[1], State{IsPurged: true}, State{Record: Record{"total": nil}}},
	}
	dry, err := client.DryRun(t.Context(), insertMark(), nil)
	if err != nil || dry.More != 2 || dry.RequestID != markID || !reflect.DeepEqual(dry.Records, changes) {
		t.Errorf("dry run: %v", err)
	}

	at := time.Date(2026, 12, 24, 4, 33, 42, 500000000, time.UTC)
	const entry = `"change":41,"at":"2026-12-24T04:33:42.5Z","by":"web","reason":"r","records":1`
	answer = strings.Replace(answer, `"records":[`, entry+`,"states":[`, 1)
	history, err := client.History(t.Context(), HistoryRequest{Change: 41})
	first := HistoryEntry{Change: 41, At: at, By: "web", Reason: "r", Records: 1}
	if err != nil || !reflect.DeepEqual(history.Records, changes) || !reflect.DeepEqual(history.Changes, []HistoryEntry{first}) {
		t.Errorf("history of a change: %v", err)
	}

	answer = `{"more":0,` + types + `,"changes":[{` + entry + `,"undoes":40,"before":null,"after":` + record + `}]}`
	history, err = client.History(t.Context(), HistoryRequest{Collection: "orders", ID: 9})
	first.Undoes, first.After = 40, State{Record: want}
	if err != nil || !reflect.DeepEqual(history.Changes, []HistoryEntry{first}) {
		t.Errorf("history of a record: %v", err)
	}
	answer = `{"more":0,"changes":[{` + entry + `,"schema":true}]}`
	history, err = client.History(t.Context(), HistoryRequest{})
	if err != nil || history.RequestID != markID || !history.Changes[0].IsSchema {
		t.Errorf("history: %v", err)
	}

	for name, text := range map[string]string{
		"number for a decimal": `{"total":24.5}`, "number for an int": `{"n":1}`, "number for an id": `{"id":1}`,
		"wrong date": `{"day":"x"}`, "name twice": `{"a":1,"a":2}`, "list": `[]`, "text": `"other"`,
	} {
		answer = `{"committed":false,"dry_run":true,"more":0,` + types + `,"records":[{"collection":"orders","id":"9","before":null,"after":` + text + `}]}`
		_, err := client.DryRun(t.Context(), insertMark(), nil)
		checkError(t, name, err, ErrProtocol)
		answer = `{"committed":true,"inserted_ids":["9"],` + types + `,"defaults":[{"collection":"orders","id":"9","record":` + text + `}]}`
		_, err = client.Write(t.Context(), insertMark(), nil)
		checkError(t, name, err, ErrUnknownOutcome)
	}
}

// TestHiddenStats has the answer for a token with a role of the database.
func TestHiddenStats(t *testing.T) {
	result, err := decodeResult([]byte(`{"columns":["id"],"types":["int"],"rows":[["1"]],"stats":{"rows":1,"truncated":true}}`))
	if err != nil || result.Stats != (Stats{Rows: 1, Truncated: true}) {
		t.Errorf("got %v", err)
	}
}

// TestExamples runs the functions of example_test.go. It never takes a program from a document.
func TestExamples(t *testing.T) {
	t.Parallel()
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		want := ""
		switch r.Method + " " + r.URL.String() {
		case "POST /v1/query":
			if bytes.Contains(body, []byte("quantity")) {
				want = `{"params":{"id":2},"query":"items | where id = $id | select id, quantity"}`
				answerJSON(w, `{"columns":["id","quantity"],"types":["int","int"],"rows":[["2","3"]],"stats":{"rows":1,"truncated":false}}`)
				break
			}
			want = `{"params":{"least":{"type":"decimal","value":"5"}},"query":"products | where price \u003e $least | sort -price | select name, price"}`
			answerJSON(w, `{"columns":["name","price"],"types":["string","decimal"],"rows":[["Pen","24.50"],["Lamp","24.50"]],"stats":{"rows":2,"truncated":false}}`)
		case "POST /v1/write":
			if bytes.Contains(body, []byte("documents")) {
				want = `{"changes":[{"collection":"documents","fields":[{"name":"title","type":"string"},` +
					`{"name":"scan","type":"file"}],"op":"create_collection"},{"collection":"documents","op":"insert",` +
					`"record":{"scan":{"content":"MjQuNTAgRVVSCg==","name":"march.txt"},"title":"Bill of March"}}]}`
				answerJSON(w, savedOne)
				break
			}
			if bytes.Contains(body, []byte("quantity")) {
				want = `{"changes":[{"collection":"items","expected":{"quantity":"3"},"id":2,"op":"update","record":{"quantity":4}}]}`
				answerJSON(w, savedAnswer)
				break
			}
			if bytes.Contains(body, []byte("add_fields")) {
				want = `{"changes":[{"collection":"products","fields":[{"name":"country","type":"string"}],"fill":{"country":"DE"},"op":"add_fields"}]`
				if bytes.Contains(body, []byte(`"dry_run":true`)) {
					want += `,"dry_run":true}`
					answerJSON(w, `{"committed":false,"dry_run":true,"types":{},"more":0,"records":[],"added_fields":[{"collection":"products",`+
						`"field":"country","filled":2,"visible_to_roles":[],"writable_by_roles":[]}]}`)
					break
				}
				want += "}"
				answerJSON(w, savedAnswer)
				break
			}
			if bytes.Contains(body, []byte(opRemember)) {
				want = `{"changes":[{"about":"products","op":"remember","text":"A customer can send a product back for 14 days.","topic":"refund rule"}]}`
				answerJSON(w, `{"committed":true,"inserted_ids":[],"notes":[{"id":"1","version":1,"changed":true}]}`)
				break
			}
			want = `{"changes":[{"collection":"products","op":"insert","record":{"name":"Lamp","price":"24.5"}},` +
				`{"collection":"products","id":1,"op":"update","record":{"price":"24.5"}},` +
				`{"collection":"items","id":1,"op":"delete"}],`
			if bytes.Contains(body, []byte(`"dry_run":true`)) {
				want += `"dry_run":true}`
				change := `{"collection":"products","id":"1","before":null,"after":null}`
				answerJSON(w, `{"committed":false,"dry_run":true,"types":{},"more":0,"records":[`+change+","+change+","+change+`]}`)
				break
			}
			want += `"reason":"new prices"}`
			answerJSON(w, savedOne)
		case "POST /v1/recall":
			want = `{"text":"How long can I send a product back?"}`
			answerJSON(w, `{"more":0,"from_others":0,"notes":[{"id":"1","topic":"refund rule","text":"A customer can send a product back for 14 days.",`+
				`"by":"admin","role":"admin","version":1,"created":"2026-12-25T18:00:00Z","updated":"2026-12-25T18:00:00Z"}]}`)
		case "GET /v1/schema":
			field := `{"name":"%s","type":"%s","indexed":false,"required":false,"unique":false}`
			answerJSON(w, `{"version":"1","zone":"UTC","history":null,"caller":{"name":"a","role":"admin","database_role":null},`+
				`"collections":[{"name":"customers","access":"write","is_filtered":false,"count":1,"computed":[],"fields":[`+
				fmt.Sprintf(field+","+field+","+field+","+field, "name", "string", "email", "string", "country", "string", "since", "date")+`]}]}`)
		case "POST /v1/export":
			want = `{"query":"customers | select id, name"}`
			w.Header().Set("Lobster-Api-Version", "1")
			w.Header().Set("Content-Type", typeLines)
			_, _ = io.WriteString(w, `{"columns":["id","name"],"types":["int","string"]}`+"\n"+`["1","Ann"]`+"\n"+`{"end":true,"rows":1}`+"\n")
		case "POST /v1/load":
			want = `{"reason":"import"}` + "\n" +
				`{"collection":"orders","op":"insert","record":{"customer":1,"status":"new"},"ref":"first"}` + "\n" +
				`{"collection":"items","op":"insert","record":{"order":{"ref":"first"},"product":1,"quantity":3}}` + "\n"
			answerJSON(w, `{"committed":true,"inserted":2,"updated":0,"deleted":0,"refs":{"first":"9"}}`)
		case "POST /v1/pattern":
			want = `{"column":{"collection":"products","field":"name"},"pattern":"[A-Z][A-Za-z ]*","values":["Lamp","lamp"]}`
			answerJSON(w, `{"parts":[],"values":[{"fits":true},{"fits":false,"stops_at":0}],`+
				`"column":{"fits":3,"breaks":0,"empty":0,"examples":[],"condition":""}}`)
		case "GET /v1/file?collection=documents&field=scan&id=1":
			w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''a.txt")
			w.Header().Set("Lobster-Api-Version", "1")
			w.Header().Set("Content-Type", typeFile)
			w.Header().Set("Lobster-File-Sha256", billHash)
			_, _ = w.Write([]byte("24.50 EUR\n"))
		case "PUT /v1/file?collection=documents&expected=sha256&field=scan&id=1":
			want = "24.50 EUR\npaid\n"
			if got := r.Header["Lobster-File-Expected"]; len(got) != 1 || got[0] != billHash {
				t.Errorf("the example sent the hash %q", got)
			}
			answerJSON(w, `{"committed":true}`)
		case "GET /v1/info": // Only when usesWriteKeys is true.
			answerJSON(w, withoutKeys)
		default:
			t.Errorf("%s %s", r.Method, r.URL)
		}
		if !bytes.Equal(body, []byte(want)) || r.Header.Get("Authorization") != "Bearer "+markToken {
			t.Errorf("the example sent %s", body)
		}
	})
	runExamples(t, strings.TrimPrefix(server.URL, "http://"), markToken, "Pen 24.5\nLamp 24.5\ncountry 2 [] true\n"+noteOfExample+patternOfExample+bulkOfExample)
}
