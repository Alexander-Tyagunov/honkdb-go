package honkdb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

// The tests in this file are about names that an answer has twice, and about the requests that the client repeats.

// A name that is missing in the list could come in another form, such as "Content", and take the place of the real one.
func TestNames_TheListIsComplete(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	tag := regexp.MustCompile("json:\"([a-z0-9_]+)")
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, found := range tag.FindAllSubmatch(text, -1) {
			want = append(want, string(found[1]))
		}
	}
	slices.Sort(want)
	if want = slices.Compact(want); len(want) < 100 || !slices.Equal(want, apiNames) {
		t.Errorf("the code reads\n%v\nand the list has\n%v", want, apiNames)
	}
}

const emptyStats = `"stats":{"rows":0,"truncated":false}`

func checkCode(t *testing.T, name string, err error, kind Kind, code string) {
	t.Helper()
	checkError(t, name, err, kind)
	if failed, ok := err.(*Error); ok && failed.Code != code {
		t.Errorf("%s: the code is %q, not %q", name, failed.Code, code)
	}
}

func TestSDK14_RepeatedNamesInAResult(t *testing.T) {
	result := func(kind, value string) string {
		return `{"columns":["a"],"types":["` + kind + `"],"rows":[[` + value + `]],"stats":{"rows":1,"truncated":false}}`
	}
	const start = `{"columns":[],"types":[],"rows":[],`
	for name, text := range map[string]string{
		"known name":        start + emptyStats + `,"rows":[]}`,
		"unknown name":      start + emptyStats + `,"new":1,"new":1}`,
		"escaped name":      start + emptyStats + `,"new":1,"\u006eew":1}`,
		"escaped known":     start + emptyStats + `,"\u0072ows":[]}`,
		"in stats":          start + `"stats":{"rows":0,"truncated":false,"rows":0}}`,
		"unknown in stats":  start + `"stats":{"rows":0,"truncated":false,"new":0,"new":0}}`,
		"in an unknown one": start + emptyStats + `,"new":[{"a":{"b":1,"b":2}}]}`,
		"in another member": start + emptyStats + `,"records":[{"b":1,"b":2}]}`,
		"in a wrong value":  start + `"stats":{"plan":{"b":1,"b":2},"rows":0,"truncated":false}}`,
		"in a file":         result("file", `{"name":"a","name":"b","size":1}`),
		"deep in a file":    result("file", `{"name":"a","size":1,"new":{"b":1,"b":2}}`),
		"in a new type":     result("new", `{"b":1,"b":2}`),
		"in a string":       result("string", `{"b":1,"b":2}`),
		"in a row":          `{"columns":["a"],"types":["int"],"rows":[{"b":1,"b":2}],"stats":{"rows":1,"truncated":false}}`,
	} {
		_, err := decodeResult([]byte(text))
		checkCode(t, name, err, ErrProtocol, "repeated_name")
	}
	for name, text := range map[string]string{
		"new names":       start + emptyStats + `,"new":{"a":[{"b":1},{"b":1}]},"New":1}`,
		"twice in a json": result("json", `{"b":1,"\u0062":2,"c":[{"d":1,"D":2,"d":3}]}`),
		"new type":        result("new", `{"b":1}`),
	} {
		if _, err := decodeResult([]byte(text)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, err := decodeResult([]byte(start + emptyStats + `,"Rows":[]}`))
	checkCode(t, "other letter case", err, ErrProtocol, "")
	var many strings.Builder
	for i := range maxNames + 1 {
		_, _ = fmt.Fprintf(&many, `,"n%d":0`, i)
	}
	for _, text := range []string{start + emptyStats + many.String() + "}", start + emptyStats + `,"new":{` + many.String()[1:] + "}}"} {
		_, err = decodeResult([]byte(text))
		checkCode(t, "too many names", err, ErrProtocol, "answer_too_large")
	}
}

// TestSDK14_JSONKeepsRepeatedNames has a value of the type json in each answer that can have one.
func TestSDK14_JSONKeepsRepeatedNames(t *testing.T) {
	const value = `{"b":1, "b":{"c":[1.50,1.50],"c":null}}`
	const types = `"types":{"t":{"j":"json"}}`
	const change = `{"collection":"t","id":"1","before":{"j":` + value + `},"after":{"j":` + value + `}}`
	const entry = `"change":1,"at":"2026-12-24T04:33:42Z","records":1`
	answer := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) })
	client := newClient(t, server.URL)
	check := func(name string, got any, err error) {
		t.Helper()
		if err != nil || fmt.Sprintf("%s", got) != value {
			t.Errorf("%s: %s, %v", name, got, err)
		}
	}
	answer = `{"committed":true,"inserted_ids":["1"],` + types + `,"defaults":[{"collection":"t","id":"1","record":{"j":` + value + `}}]}`
	saved, err := client.Write(t.Context(), insertMark(), nil)
	if err != nil {
		t.Fatal(err)
	}
	check("write", saved.Defaults[0].Record["j"], err)
	answer = `{"committed":false,"dry_run":true,"more":0,` + types + `,"records":[` + change + `]}`
	dry, err := client.DryRun(t.Context(), insertMark(), nil)
	if err != nil {
		t.Fatal(err)
	}
	check("dry run", dry.Records[0].After.Record["j"], err)
	answer = `{` + entry + `,"more":0,` + types + `,"states":[` + change + `]}`
	history, err := client.History(t.Context(), HistoryRequest{Change: 1})
	if err != nil {
		t.Fatal(err)
	}
	check("history of a change", history.Records[0].Before.Record["j"], err)
	answer = `{"more":0,` + types + `,"changes":[{` + entry + `,"before":null,"after":{"j":` + value + `}}]}`
	history, err = client.History(t.Context(), HistoryRequest{Collection: "t", ID: 1})
	if err != nil {
		t.Fatal(err)
	}
	check("history of a record", history.Changes[0].After.Record["j"], err)
}

func TestSDK14_RepeatedNamesInOtherAnswers(t *testing.T) {
	answer, status := "", http.StatusOK
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Honk-Api-Version", "1")
		w.Header().Set("Content-Type", typeJSON)
		w.Header().Set("Honk-Request-Id", fmt.Sprintf("%032x", lastID.Add(1)))
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	})
	client := newClient(t, server.URL)
	const twice = `{"a":1,"a":2}`
	for _, answer = range []string{
		`{"committed":true,"committed":true,"inserted_ids":["1"]}`,
		`{"committed":true,"inserted_ids":["1"],"triggers":[` + twice + `]}`,
		`{"committed":true,"inserted_ids":["1"],"types":{"t":{"a":"int","a":"int"}}}`,
		`{"committed":true,"inserted_ids":["1"],"types":{"t":{},"t":{}}}`,
		`{"committed":true,"inserted_ids":["1"],"defaults":[{"collection":"t","id":"1","id":"1","record":{}}]}`,
		`{"committed":true,"inserted_ids":["1"],"defaults":[{"collection":"t","id":"1","record":` + twice + `}]}`,
	} {
		_, err := client.Write(t.Context(), insertMark(), nil)
		checkCode(t, answer, err, ErrUnknownOutcome, "repeated_name")
	}
	answer = `{"committed":true,"change":1,"change":1}`
	_, err := client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: "a"})
	checkCode(t, "upload", err, ErrUnknownOutcome, "repeated_name")
	answer = `{"file":"a","file":"a","records":1}`
	_, err = client.Backup(t.Context())
	checkCode(t, "backup", err, ErrUnknownOutcome, "repeated_name")
	for _, answer = range []string{
		`{"committed":false,"dry_run":true,"more":0,"records":[],"triggers":[` + twice + `]}`,
		`{"committed":false,"dry_run":true,"more":0,"records":[{"collection":"t","id":"1","before":null,"after":` + twice + `}]}`,
	} {
		_, err = client.DryRun(t.Context(), insertMark(), nil)
		checkCode(t, answer, err, ErrProtocol, "repeated_name")
	}
	for _, answer = range []string{`{"more":0,"changes":[],"states":[` + twice + `]}`, `{"more":0,"changes":[` + twice + `]}`} {
		_, err = client.History(t.Context(), HistoryRequest{})
		checkCode(t, answer, err, ErrProtocol, "repeated_name")
	}
	answer = `{"change":1,"at":"2026-12-24T04:33:42Z","records":1,"more":0,"states":[],"changes":[` + twice + `]}`
	_, err = client.History(t.Context(), HistoryRequest{Change: 1})
	checkCode(t, answer, err, ErrProtocol, "repeated_name")

	for _, status = range []int{400, 409, 503} {
		for _, answer = range []string{
			`{"error":{"code":"internal","code":"not_unique"}}`,
			`{"error":{"code":"internal","\u0063ode":"not_unique"}}`,
			`{"error":{"code":"not_unique","new":{"a":1,"a":2}}}`,
			`{"error":{"code":"not_unique"},"error":{"code":"internal"}}`,
			`{"error":{"code":"not_unique"},"new":[` + twice + `]}`,
		} {
			_, err = client.Write(t.Context(), insertMark(), nil)
			checkCode(t, answer, err, ErrUnknownOutcome, "repeated_name")
			_, err = client.Query(t.Context(), Query{Text: "t"})
			checkCode(t, answer, err, ErrProtocol, "repeated_name")
			if failed := err.(*Error); failed.Status != status || len(failed.RequestID) != 32 {
				t.Errorf("%s: %#v", answer, failed)
			}
		}
		// These two names are different, but another program could take the second one for the code.
		answer = `{"error":{"code":"internal","Code":"not_unique"}}`
		_, err = client.Write(t.Context(), insertMark(), nil)
		checkCode(t, answer, err, ErrUnknownOutcome, "")
	}
}

// TestSDK13_WhenAReadIsRepeated has each status that is not 200, with and without the header.
func TestSDK13_WhenAReadIsRepeated(t *testing.T) {
	for _, test := range []struct {
		status int
		after  []string
		want   int32
	}{
		{429, []string{"0"}, 3}, {503, []string{"0"}, 3},
		{429, nil, 1}, {503, nil, 1},
		{429, []string{""}, 1}, {503, []string{"-1"}, 1}, {503, []string{"soon"}, 1},
		{503, []string{"0", "0"}, 1}, {503, []string{"Thu, 24 Dec 2026 00:00:00 GMT"}, 1},
		{400, []string{"0"}, 1}, {408, []string{"0"}, 1}, {409, []string{"0"}, 1}, {500, []string{"0"}, 1},
		{502, []string{"0"}, 1}, {502, nil, 1}, {504, []string{"0"}, 1}, {507, []string{"0"}, 1},
	} {
		t.Run(fmt.Sprint(test.status, test.after), func(t *testing.T) {
			t.Parallel()
			var count atomic.Int32
			server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				count.Add(1)
				for _, value := range test.after {
					w.Header().Add("Retry-After", value)
				}
				w.WriteHeader(test.status)
			})
			if _, err := newClient(t, server.URL).Describe(t.Context()); err == nil {
				t.Error("there is no error")
			}
			if count.Load() != test.want {
				t.Errorf("sent %d times, not %d", count.Load(), test.want)
			}
		})
	}
	var count atomic.Int32
	server := serve(t, func(http.ResponseWriter, *http.Request) {
		count.Add(1)
		panic(http.ErrAbortHandler)
	})
	_, err := newClient(t, server.URL).Describe(t.Context())
	checkError(t, "broken connection", err, ErrConnection)
	if count.Load() != 3 {
		t.Errorf("after a broken connection, it was sent %d times", count.Load())
	}
}

func TestDryRunWithoutAnID(t *testing.T) {
	answer := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) })
	client := newClient(t, server.URL)
	dry := func(change string) (*DryRunResult, error) {
		answer = `{"committed":false,"dry_run":true,"more":0,"types":{},"records":[` + change + `]}`
		return client.DryRun(t.Context(), insertMark(), nil)
	}
	got, err := dry(`{"collection":"a","before":null,"after":{}},{"collection":"a","id":"7","before":{},"after":null}`)
	if err != nil || got.Records[0].ID != nil || got.Records[1].ID == nil || *got.Records[1].ID != 7 {
		t.Errorf("got %v, %v", got, err)
	}
	for _, change := range []string{
		`{"collection":"a","before":{},"after":{}}`, `{"collection":"a","before":"purged","after":{}}`,
		`{"collection":"a","id":null,"before":null,"after":{}}`, `{"collection":"a","id":"0","before":null,"after":{}}`,
	} {
		_, err = dry(change)
		checkError(t, change, err, ErrProtocol)
	}
	answer = `{"change":1,"at":"2026-12-24T04:33:42Z","records":1,"more":0,"states":[{"collection":"a","before":null,"after":{}}]}`
	_, err = client.History(t.Context(), HistoryRequest{Change: 1})
	checkError(t, "history", err, ErrProtocol)
}

// TestServer_SDK14_JSONWithRepeatedNames changes one letter in the answers of the server. A value that a person typed in
// the app can have a name twice, but the server refuses it in a request.
func TestServer_SDK14_JSONWithRepeatedNames(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	token := server.token(t, "admin")
	direct := newClientWith(t, "http://"+server.address, token)
	const levels = 29 // Each one is an object and a list, so a request has 63 levels.
	sent := []string{`{"xa":[1,2],"xb":2}`, strings.Repeat(`{"xa":1,"xb":[`, levels) + strings.Repeat("]}", levels)}
	fields := []any{map[string]any{"name": "n", "type": "int"}, map[string]any{"name": "more", "type": "json"}}
	saved, err := direct.Write(t.Context(), []Change{
		Operation("create_collection", map[string]any{"collection": "things", "fields": fields}),
		Insert("things", Record{"n": 1, "more": json.RawMessage(sent[0])}),
		Insert("things", Record{"n": 2, "more": json.RawMessage(sent[1])}),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	client := newClientWith(t, server.changed(t, `"xb"`, `"xa"`), token)
	check := func(name string, i int, got any) {
		t.Helper()
		if want := strings.ReplaceAll(sent[i], "xb", "xa"); fmt.Sprintf("%s", got) != want {
			t.Errorf("%s: got %s", name, got)
		}
	}
	result, err := client.Query(t.Context(), Query{Text: "things | sort n | select more"})
	if err != nil {
		t.Fatal(err)
	}
	check("query", 0, result.Rows[0][0])
	check("deep in a query", 1, result.Rows[1][0])
	dry, err := client.DryRun(t.Context(), []Change{Delete("things", 1), Delete("things", 2)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	check("dry run", 0, dry.Records[0].Before.Record["more"])
	check("deep in a dry run", 1, dry.Records[1].Before.Record["more"])
	history, err := client.History(t.Context(), HistoryRequest{Change: saved.Change})
	if err != nil {
		t.Fatal(err)
	}
	check("history", 0, history.Records[0].After.Record["more"])
	check("deep in a history", 1, history.Records[1].After.Record["more"])
	twice := Update("things", 1, Record{"more": json.RawMessage(`{"a":1,"a":2}`)})
	_, err = client.Write(t.Context(), []Change{twice}, nil)
	checkError(t, "repeated name in a request", err, ErrRequest)
}

// TestServer_RoleOfTheDatabase uses a token that must not learn which id would be the next.
func TestServer_RoleOfTheDatabase(t *testing.T) {
	t.Parallel()
	server := startServerAfter(t, func(s *realServer) {
		s.run(t, "demo", s.database)
		s.run(t, "role", s.database, "sales", "write products")
	})
	admin := server.client(t, "http", "admin")
	sales := server.client(t, "http", "sales")
	changes := []Change{Insert("products", Record{"name": "Lamp"}), Update("products", 1, Record{"name": "Chair"})}
	for name, client := range map[string]*Client{"admin": admin, "sales": sales} {
		dry, err := client.DryRun(t.Context(), changes, nil)
		if err != nil || len(dry.Records) != 2 {
			t.Fatalf("%s: %v, %v", name, dry, err)
		}
		// A server from before this rule sends an id to each token.
		if id := dry.Records[0].ID; name == "admin" && id == nil || id != nil && *id <= 0 {
			t.Errorf("%s: the id of the new record is not valid", name)
		} else if name == "sales" {
			t.Logf("the server leaves out the id: %t", id == nil)
		}
		if id := dry.Records[1].ID; id == nil || *id != 1 {
			t.Errorf("%s: the changed record has no id", name)
		}
	}
	saved, err := sales.Write(t.Context(), changes, nil)
	if err != nil || len(saved.InsertedIDs) != 1 || saved.Change != 0 || saved.Triggers != nil {
		t.Errorf("write: %v, %v", saved, err)
	}
	_, err = sales.Query(t.Context(), Query{Text: "customers"})
	checkCode(t, "hidden collection", err, ErrRequest, "unknown_name")
	_, err = sales.History(t.Context(), HistoryRequest{})
	checkError(t, "history", err, ErrAuth)
}
