package lobsterdb

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

const loadAnswer3 = `{"committed":true,"change":7,"inserted":1,"updated":1,"deleted":1}`

func loadChanges() []Change {
	return []Change{
		Insert("bills", Record{"number": "R-9", "more": json.RawMessage("{\"a\":\r\n1}")}),
		Update("bills", 17, Record{"paid": true}), Delete("bills", 18),
	}
}

func TestLoad_Requests(t *testing.T) {
	var sent, kind string
	answer := loadAnswer3
	client := newClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent, kind = r.Method+" "+r.URL.Path+" "+string(body), r.Header.Get("Content-Type")
		answerJSON(w, answer)
	}).URL)
	const lines = `{"collection":"bills","op":"insert","record":{"more":{"a":  1},"number":"R-9"}}` + "\n" +
		`{"collection":"bills","id":17,"op":"update","record":{"paid":true}}` + "\n" +
		`{"collection":"bills","id":18,"op":"delete"}` + "\n"
	got, err := client.Load(t.Context(), loadChanges(), LoadReason("import"))
	if err != nil || sent != "POST /v1/load "+`{"reason":"import"}`+"\n"+lines || kind != "application/x-ndjson" {
		t.Errorf("sent %s as %s, %v", sent, kind, err)
	}
	if got.Change != 7 || got.Inserted != 1 || got.Updated != 1 || got.Deleted != 1 || got.Replayed || got.RequestID == "" {
		t.Errorf("got %+v", *got)
	}
	if ids, isTold := got.Refs.Get(); !isTold || len(ids) != 0 {
		t.Errorf("without labels: %v, %v", ids, isTold)
	}

	answer = `{"committed":false,"dry_run":true,"inserted":1,"updated":1,"deleted":1,"roles_changed":["shop"],"new":1}`
	dry, err := client.DryRunLoad(t.Context(), loadChanges(), LoadCreate(map[string]any{"collection": "bills", "fields": []any{}}))
	if err != nil || sent != "POST /v1/load "+`{"create":{"collection":"bills","fields":[]},"dry_run":true}`+"\n"+lines {
		t.Fatalf("sent %s, %v", sent, err)
	}
	if roles, isTold := dry.RolesChanged.Get(); !isTold || !slices.Equal(roles, []string{"shop"}) || string(dry.Other["new"]) != "1" {
		t.Errorf("got %+v", *dry)
	}

	answer = `{"committed":true,"inserted":0,"updated":0,"deleted":0}`
	if _, err := client.Load(t.Context(), nil); err != nil || sent != "POST /v1/load {}\n" {
		t.Errorf("sent %s, %v", sent, err)
	}

	sent = ""
	for name, load := range map[string]func() error{
		"empty create": func() error { _, err := client.Load(t.Context(), nil, LoadCreate(nil)); return err },
		"empty label":  func() error { _, err := client.Load(t.Context(), []Change{Insert("a", nil).Ref("")}); return err },
		"empty link": func() error {
			_, err := client.Load(t.Context(), []Change{Insert("a", Record{"b": Ref("")})})
			return err
		},
		"id 0": func() error { _, err := client.Load(t.Context(), []Change{Delete("a", 0)}); return err },
		"wrong UTF-8": func() error {
			_, err := client.Load(t.Context(), []Change{Insert("a", Record{"b": "\xff"})})
			return err
		},
		"wrong JSON": func() error {
			_, err := client.DryRunLoad(t.Context(), []Change{Insert("a", Record{"b": json.RawMessage(`1}` + "\n" + `{"a":1`)})})
			return err
		},
	} {
		checkError(t, name, load(), ErrRequest)
	}
	if sent != "" {
		t.Errorf("sent %s", sent)
	}
}

func TestLoad_Labels(t *testing.T) {
	var sent, answer string
	isReplayed := false
	client := serveKeys(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" {
			answerJSON(w, withKeys)
			return
		}
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
		if isReplayed {
			w.Header().Set("Lobster-Replayed", "yes")
		}
		answerJSON(w, answer)
	})
	changes := []Change{
		Insert("trips", Record{"n": 1}).Ref("t1"), Insert("trips", Record{"n": 2}).Ref("t2"),
		Insert("days", Record{"trip": Ref("t1"), "next": Ref("t2")}),
	}
	const start = `{"committed":true,"inserted":3,"updated":0,"deleted":0`
	for name, test := range map[string]struct {
		refs   string
		want   map[string]int64
		isTold bool
	}{
		"both":       {`,"refs":{"t1":"981","t2":"982"}`, map[string]int64{"t1": 981, "t2": 982}, true},
		"not read":   {`,"refs":{"t2":"982"}`, map[string]int64{"t2": 982}, true},
		"none read":  {`,"refs":{}`, map[string]int64{}, true},
		"incomplete": {`,"refs_complete":false`, nil, false},
		"both words": {`,"refs":{"t1":"981"},"refs_complete":false`, nil, false},
		"no member":  {``, nil, false},
	} {
		answer = start + test.refs + "}"
		got, err := client.Load(t.Context(), changes)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if ids, isTold := got.Refs.Get(); isTold != test.isTold || !maps.Equal(ids, test.want) {
			t.Errorf("%s: %v, %v", name, ids, isTold)
		}
	}
	const want = "{}\n" + `{"collection":"trips","op":"insert","record":{"n":1},"ref":"t1"}` + "\n" +
		`{"collection":"trips","op":"insert","record":{"n":2},"ref":"t2"}` + "\n" +
		`{"collection":"days","op":"insert","record":{"next":{"ref":"t2"},"trip":{"ref":"t1"}}}` + "\n"
	if sent != want {
		t.Errorf("sent %s", sent)
	}
	for _, refs := range []string{
		`{"t3":"1"}`, `{"t1":"0"}`, `{"t1":1}`, `{"t1":"1","t1":"2"}`, `[]`, `null`, `{"t1":null}`,
	} {
		answer = start + `,"refs":` + refs + "}"
		_, err := client.Load(t.Context(), changes)
		checkError(t, refs, err, ErrUnknownOutcome)
	}
	isReplayed, answer = true, start+`,"refs_complete":false}`
	got, err := client.Load(t.Context(), changes)
	if err != nil || !got.Replayed {
		t.Fatalf("got %v, %v", got, err)
	}
	if _, isTold := got.Refs.Get(); isTold {
		t.Error("a repeated answer tells the ids")
	}
}

func TestLoad_WrongAnswers(t *testing.T) {
	answer, status := "", 200
	client := newClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) {
		if status != 200 {
			w.Header().Set("Lobster-Api-Version", "1")
			w.WriteHeader(status)
		}
		answerJSON(w, answer)
	}).URL)
	dry := replaceOnce(t, loadAnswer3, `"committed":true,"change":7`, `"committed":false,"dry_run":true`)
	for from, to := range map[string]string{
		`"inserted":1`: `"inserted":2`, `"updated":1`: `"updated":0`, `"deleted":1`: `"deleted":null`, `,"deleted":1`: "",
		`"inserted"`: `"inserted":1,"inserted"`,
	} {
		answer = replaceOnce(t, loadAnswer3, from, to)
		_, err := client.Load(t.Context(), loadChanges())
		checkError(t, to, err, ErrUnknownOutcome)
		answer = replaceOnce(t, dry, from, to)
		_, err = client.DryRunLoad(t.Context(), loadChanges())
		if !errors.Is(err, ErrProtocol) && !strings.Contains(to, `"inserted":1,`) {
			t.Errorf("dry run, %s: %v", to, err)
		}
	}
	for _, answer = range []string{loadAnswer3, `{"committed":false,"inserted":1,"updated":1,"deleted":1}`, "{}"} {
		_, err := client.DryRunLoad(t.Context(), loadChanges())
		checkError(t, answer, err, ErrUnknownOutcome)
	}
	for _, answer = range []string{dry, `{"committed":false,"inserted":1,"updated":1,"deleted":1}`, "{}"} {
		_, err := client.Load(t.Context(), loadChanges())
		checkError(t, answer, err, ErrUnknownOutcome)
	}
	answer, status = `{"error":{"code":"invalid_input","message":"`+markValue+`","position":3}}`, 400
	_, err := client.Load(t.Context(), loadChanges())
	checkCode(t, "a refused line", err, ErrRequest, "invalid_input")
	var failed *Error
	if errors.As(err, &failed) {
		if line := failed.Position(); line != 3 {
			t.Errorf("the line is %v", line)
		}
	}
}

func TestLoad_Tries(t *testing.T) {
	load := func(client *Client) error {
		_, err := client.Load(t.Context(), []Change{Insert("notes", Record{"n": 1})})
		return err
	}
	server := newKeyServer(t, withoutKeys, "lost")
	checkOpen(t, "without a key", load(server.client()))
	if writes := server.got()[1]; writes != 1 {
		t.Errorf("%d tries without a key", writes)
	}
	server = newKeyServer(t, withKeys, "lost", "good")
	_ = load(server.client()) // The second answer has no counts.
	if server.got()[1] != 2 {
		t.Errorf("%d tries with a key", server.got()[1])
	}
	checkTries(t, server.writes)
}

func TestServer_Load(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "write")
	create := LoadCreate(map[string]any{"collection": "trips", "fields": []any{
		map[string]any{"name": "name", "type": "string"}, map[string]any{"name": "after", "type": "link trips"},
	}})
	changes := []Change{Insert("trips", Record{"name": "A"}).Ref("a"), Insert("trips", Record{"name": "B", "after": Ref("a")}).Ref("b")}
	dry, err := client.DryRunLoad(t.Context(), changes, create)
	if err != nil || dry.Inserted != 2 {
		t.Fatalf("got %v, %v", dry, err)
	}
	got, err := client.Load(t.Context(), changes, create, LoadReason("import"))
	if err != nil {
		t.Fatal(err)
	}
	ids, isTold := got.Refs.Get()
	if !isTold || len(ids) != 2 {
		t.Fatalf("the ids are %v, %v", ids, isTold)
	}
	result, err := client.Query(t.Context(), Query{Text: `trips | where name = "B" | select id, after`})
	if err != nil || result.Rows[0][0] != ids["b"] || result.Rows[0][1] != ids["a"] {
		t.Errorf("got %v, %v", result, err)
	}
	_, err = client.Load(t.Context(), []Change{Insert("trips", Record{"name": "C"}), Update("trips", 99, Record{"name": "D"})})
	var failed *Error
	if !errors.As(err, &failed) {
		t.Fatalf("got %v", err)
	}
	if line := failed.Position(); line != 3 {
		t.Errorf("the line is wrong: %v", err)
	}
	if n := readInt64(t, client, "trips | agg count()"); n != 2 {
		t.Errorf("%d records", n)
	}
}
