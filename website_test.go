package honkdb

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func publishMark() Change {
	return Operation("publish", map[string]any{"documents": []any{1}, "expected": nil})
}

func TestWebsite_Requests(t *testing.T) {
	path, sent := "", ""
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		path, sent = r.URL.Path, string(body)
		answerJSON(w, `{"pages":[]}`)
	})
	client, ctx := newClient(t, server.URL), t.Context()
	for _, test := range []struct {
		question string
		members  map[string]any
		want     string
	}{
		{"pages", nil, `{"ask":"pages"}`},
		{"pages", map[string]any{"path": "index", "version": int64(9007199254740993)}, `{"ask":"pages","path":"index","version":9007199254740993}`},
		{"types", map[string]any{"names": []any{"page"}, "schema": false}, `{"ask":"types","names":["page"],"schema":false}`},
		{"a_later_question", map[string]any{"of": json.RawMessage("1.50")}, `{"ask":"a_later_question","of":1.50}`},
	} {
		got, err := client.Content(ctx, test.question, test.members)
		if err != nil || path != "/v1/content" || sent != test.want || string(got.Answer) != `{"pages":[]}` || got.Next != nil {
			t.Errorf("sent %s %s, %v", path, sent, err)
		}
	}
	sent = ""
	for _, value := range []any{
		nil, "", " ", "\u0085", []any{}, json.RawMessage("null"), json.RawMessage(` "" `), json.RawMessage("[ ]"), math.NaN(), func() {},
	} {
		_, err := client.Content(ctx, "pages", map[string]any{"path": value})
		checkError(t, fmt.Sprintf("the type %T", value), err, ErrRequest)
	}
	for _, question := range []string{"", " "} {
		_, err := client.Content(ctx, question, nil)
		checkError(t, "no question", err, ErrRequest)
	}
	_, err := client.Content(ctx, "pages", map[string]any{"ask": "drafts"})
	checkError(t, "another question", err, ErrRequest)
	if sent != "" {
		t.Errorf("sent %s", sent)
	}
}

func TestWebsite_Answers(t *testing.T) {
	answer, sent := "", ""
	client := newClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = string(body)
		answerJSON(w, answer)
	}).URL)
	// The place goes back to the server without a change.
	answer = `{"blocks":[{"id":9007199254740993,"settings":{"n":[0.1,12345678901234567890]}}],"next":{"before":9007199254740993}}`
	got, err := client.Content(t.Context(), "draft", map[string]any{"document": 1})
	if err != nil || string(got.Answer) != answer {
		t.Fatalf("the answer is wrong: %v", err)
	}
	if _, err = client.Content(t.Context(), "versions", got.Next); err != nil || sent != `{"ask":"versions","before":9007199254740993}` {
		t.Errorf("sent %s, %v", sent, err)
	}
	answer = `{"next":null}`
	if got, err = client.Content(t.Context(), "pages", nil); err != nil || got.Next != nil {
		t.Errorf("a complete answer: %v", err)
	}
	// With a wrong place, a program would read the first part again and again.
	for _, answer = range []string{
		"[]", "1", "null", `{"next":1}`, `{"next":"x"}`, `{"next":[]}`, `{"next":{}}`, `{"next":{"after":null}}`, `{"next":false}`,
		`{"Next":{"after":1}}`, `{"pages":[],"pages":[]}`, `{"pages":[{"a":1,"a":2}]}`,
	} {
		_, err := client.Content(t.Context(), "pages", nil)
		checkError(t, answer, err, ErrProtocol)
	}
}

func TestWebsite_ResultsOfAWrite(t *testing.T) {
	answer := ""
	client := newClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) }).URL)
	publish, other := publishMark(), Delete("a", 1)
	// The hash of a type or of shared settings is not a comparison with a record.
	shared := []Change{
		Operation("set_settings", map[string]any{"name": "spacing", "settings": []any{}, "expected": nil}),
		Operation("delete_settings", map[string]any{"name": "spacing", "expected": "a hash"}),
		Operation("delete_type", map[string]any{"name": "hero", "expected": "a hash"}),
	}
	for _, test := range []struct {
		name    string
		changes []Change
		content string
		// want is the number of results, -1 for "not told" and -2 for an error.
		want int
	}{
		{"one", []Change{publish, other}, `[{"version":1}]`, 1},
		{"two", []Change{publish, publish}, `[{"version":1},{"version":2}]`, 2},
		{"none sent", []Change{other}, "", 0},
		{"without a result", []Change{Operation("create_content", nil)}, "", 0},
		// The write can be saved, so a missing member is not an error.
		{"missing", []Change{publish}, "", -1},
		{"shared settings", shared, `[{"a":1},{"a":2},{"a":3}]`, 3},
		{"one of three", shared, `[{"a":1}]`, -2},
		{"one of two", []Change{publish, publish}, `[{"version":1}]`, -2},
		{"too many", []Change{publish}, `[{"version":1},{"version":2}]`, -2},
		{"a number", []Change{publish}, "[1]", -2},
		{"null", []Change{publish}, "null", -2},
		{"a name twice", []Change{publish}, `[{"a":1,"a":2}]`, -2},
		{"a later operation", []Change{Operation("later", nil), publish}, `[{"version":1},{"version":2}]`, 2},
	} {
		check := func(name string, list ToldList[json.RawMessage], err error, kind Kind) {
			t.Helper()
			if test.want == -2 {
				checkError(t, name, err, kind)
				return
			}
			got, isTold := list.Get()
			if err != nil || isTold != (test.want >= 0) || len(got) != max(test.want, 0) {
				t.Errorf("%s: %s, told: %t, %v", name, got, isTold, err)
			}
		}
		content := ""
		if test.content != "" {
			content = `,"content":` + test.content
		}
		answer = `{"committed":true,"inserted_ids":[]` + content + "}"
		saved, err := client.Write(t.Context(), test.changes, nil)
		if saved == nil {
			saved = &WriteResult{}
		}
		check(test.name, saved.Content, err, ErrUnknownOutcome)
		answer = `{"committed":false,"dry_run":true,"more":0,"records":[]` + content + "}"
		dry, err := client.DryRun(t.Context(), test.changes, nil)
		if dry == nil {
			dry = &DryRunResult{}
		}
		check("dry run, "+test.name, dry.Content, err, ErrProtocol)
	}
	// The library of Go would take the second one.
	answer = `{"committed":true,"inserted_ids":[],"content":[{"version":1}],"Content":[{"version":2}]}`
	_, err := client.Write(t.Context(), []Change{publish}, nil)
	checkError(t, "in another form", err, ErrUnknownOutcome)
}

func typesMark() []Change {
	return []Change{
		Operation("set_type", map[string]any{"name": "page", "definition": json.RawMessage(`{"document":true,"slots":[{"name":"main"}],` +
			`"settings":[{"name":"title","type":"text"}],"head":{"title":"title","lang":"en"},"template":[{"slot":"main"}]}`)}),
		Operation("set_type", map[string]any{"name": "text", "expected": nil, "definition": json.RawMessage(
			`{"settings":[{"name":"text","type":"text"}],"template":[{"tag":"p","children":[{"value":"text"}]}]}`)}),
	}
}

func pageMark(path, text string) Change {
	inner := map[string]any{"type": "text", "as": path, "settings": map[string]any{"text": text}}
	return Operation("add_document", map[string]any{"path": path, "block": map[string]any{
		"type": "page", "settings": map[string]any{"title": path}, "slots": map[string]any{"main": []any{inner}},
	}})
}

// result reads one result of a write into a map.
func resultOf(t *testing.T, list ToldList[json.RawMessage], at int) map[string]any {
	t.Helper()
	all, isTold := list.Get()
	if !isTold || at >= len(all) {
		t.Fatal("the result is missing")
	}
	var got map[string]any
	if err := json.Unmarshal(all[at], &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestServer_Website(t *testing.T) {
	t.Parallel()
	server, ctx := startServer(t), t.Context()
	admin, writer, reader := server.client(t, "http", "admin"), server.client(t, "http", "write"), server.client(t, "http", "read")
	if _, err := admin.Content(ctx, "documents", nil); err == nil {
		t.Error("a database without content has documents")
	}
	mustWrite(t, admin, Operation("create_content", nil))
	made, err := admin.Write(ctx, append(typesMark(), pageMark("index", "Hello"), pageMark("about", "Us")), nil)
	if err != nil {
		t.Fatal(err)
	}
	index, about := resultOf(t, made.Content, 2), resultOf(t, made.Content, 3)
	block := index["names"].(map[string]any)["index"]
	outline, err := writer.Content(ctx, "outline", map[string]any{"path": "index"})
	if err != nil || !strings.Contains(string(outline.Answer), "Hello") {
		t.Fatalf("the outline: %v", err)
	}
	var read struct{ Revision int64 }
	if err := json.Unmarshal(outline.Answer, &read); err != nil {
		t.Fatal(err)
	}
	set := func(text string) Change {
		return Operation("set_block", map[string]any{"block": block, "seen": read.Revision, "settings": map[string]any{"text": text}})
	}
	mustWrite(t, writer, set("Hi & bye"))
	_, err = writer.Write(ctx, []Change{set("Lost")}, nil)
	checkError(t, "an old revision", err, ErrRecordChanged)
	_, err = reader.Content(ctx, "pages", nil)
	checkCode(t, "nothing is published", err, ErrRequest, codeNotFound)

	publish := map[string]any{"documents": []any{index["document"], about["document"]}, "expected": nil}
	tried, err := writer.DryRun(ctx, []Change{Operation("publish", publish)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	publish["sha256"] = resultOf(t, tried.Content, 0)["sha256"]
	_, err = writer.Write(ctx, []Change{Operation("publish", publish)}, nil)
	checkError(t, "a writer publishes", err, ErrAuth)
	done, err := admin.Write(ctx, []Change{Operation("publish", publish)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := reader.Content(ctx, "pages", nil)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Version float64
		Pages   []struct{ Path, HTML string }
	}
	if err := json.Unmarshal(pages.Answer, &got); err != nil || pages.Next != nil || len(got.Pages) != 2 ||
		got.Version != resultOf(t, done.Content, 0)["version"] || got.Pages[1].Path != "index" ||
		!strings.Contains(got.Pages[1].HTML, "<p>Hi &amp; bye</p>") {
		t.Errorf("the pages are wrong: %v", err)
	}
	for question, members := range map[string]map[string]any{"nothing": nil, "pages": {"paht": "index"}} {
		_, err = reader.Content(ctx, question, members)
		checkError(t, question, err, ErrRequest)
	}

	// The server gives at most 20 blocks that have the words.
	many := make([]Change, 45)
	for i := range many {
		many[i] = pageMark(fmt.Sprintf("page%d", i), "same words")
	}
	mustWrite(t, admin, many...)
	sizes, seen, members := []int{}, map[int64]bool{}, map[string]any{}
	for members != nil {
		members["words"] = "same words"
		part, err := reader.Content(ctx, "find", members)
		if err != nil {
			t.Fatal(err)
		}
		var found struct{ Blocks []struct{ Block int64 } }
		if err := json.Unmarshal(part.Answer, &found); err != nil {
			t.Fatal(err)
		}
		for _, one := range found.Blocks {
			seen[one.Block] = true
		}
		sizes, members = append(sizes, len(found.Blocks)), part.Next
	}
	if !slices.Equal(sizes, []int{20, 20, 5}) || len(seen) != 45 {
		t.Errorf("parts of %v with %d blocks", sizes, len(seen))
	}
}

// TestServer_WebsiteExamples runs the examples about the website and about a note of one record.
func TestServer_WebsiteExamples(t *testing.T) {
	t.Parallel()
	server := startServerAfter(t, func(s *realServer) { s.run(t, "demo", s.database) })
	token := server.token(t, "admin")
	admin := newClientWith(t, "http://"+server.address, token)
	mustWrite(t, admin, Operation("create_content", nil), Operation("create_memory", nil))
	mustWrite(t, admin, append(typesMark(), pageMark("index", "Hello"), pageMark("about", "Us"))...)
	publish := map[string]any{"documents": []any{1, 2}, "expected": nil}
	tried, err := admin.DryRun(t.Context(), []Change{Operation("publish", publish)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	publish = maps.Clone(publish)
	publish["sha256"] = resultOf(t, tried.Content, 0)["sha256"]
	mustWrite(t, admin, Operation("publish", publish))
	draft, err := admin.Content(t.Context(), "draft", map[string]any{"document": 1})
	if err != nil {
		t.Fatal(err)
	}
	var read struct{ Blocks []struct{ ID int64 } }
	if err := json.Unmarshal(draft.Answer, &read); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, admin, Operation("set_block", map[string]any{
		"block": read.Blocks[0].ID, "seen": 1, "settings": map[string]any{"title": "Home"},
	}))
	folder := t.TempDir()
	out, err := buildExamples(t, folder, server.address, token, "pages", "publish", "memoryRecord").CombinedOutput()
	const want = "/about true\n/ true\nindex changed\nversion 2\nPays each invoice after the first reminder. [orders/1]\n" +
		"orders/1 start\ncustomers/1029 data\na note about\n"
	if err != nil || string(out) != want {
		t.Errorf("the examples printed %s, %v", out, err)
	}
}

func TestMemory_Steps(t *testing.T) {
	answer := ""
	client := newClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) }).URL)
	const start = `{"record":"orders/17","by":"start"}`
	with := func(steps string) string { return `{"notes":[],"more":0,"from_others":0,"steps":[` + steps + `]}` }
	answer = with(start + `,{"record":"customers/3","by":"data","from":0},{"note":"9007199254740993","by":"words","from":1,"score":4.21},` +
		`{"note":"5","by":"a later way","score":0,"new":1}`)
	got, err := client.Recall(t.Context(), RecallSteps())
	if err != nil {
		t.Fatal(err)
	}
	first, second, score, zero := 0, 1, 4.21, 0.0
	want := []RecallStep{
		{Record: "orders/17", By: "start"}, {Record: "customers/3", By: "data", From: &first},
		{Note: 9007199254740993, By: "words", From: &second, Score: &score}, {Note: 5, By: "a later way", Score: &zero},
	}
	if !reflect.DeepEqual(got.Steps, want) {
		t.Error("the steps are wrong")
	}
	// The server leaves out an empty list.
	answer = `{"notes":[],"more":0,"from_others":0}`
	if got, err := client.Recall(t.Context(), RecallSteps()); err != nil || len(got.Steps) != 0 {
		t.Errorf("no steps: %v", err)
	}
	for _, step := range []string{
		"null", "1", `{"by":"start"}`, `{"record":"a/1"}`, `{"record":"a/1","note":"1","by":"x"}`, `{"record":1,"by":"x"}`,
		`{"record":"","by":"x"}`, `{"note":1,"by":"x"}`, `{"note":"0","by":"x"}`, `{"record":"a/1","by":null}`,
		`{"record":"a/1","by":"x","score":"1"}`, `{"record":"a/1","by":"x","score":null}`,
		// A program follows the steps back, so this must come to an end.
		`{"record":"a/1","by":"x","from":1}`, `{"record":"a/1","by":"x","from":2}`, `{"record":"a/1","by":"x","from":-1}`,
		`{"record":"a/1","by":"x","from":"0"}`, `{"record":"a/1","by":"x","from":null}`,
	} {
		answer = with(start + "," + step)
		_, err := client.Recall(t.Context(), RecallSteps())
		checkError(t, step, err, ErrProtocol)
	}
}

func TestServer_NotesAboutARecord(t *testing.T) {
	t.Parallel()
	server, ctx := startServerAfter(t, func(s *realServer) { s.run(t, "demo", s.database) }), t.Context()
	admin, writer := server.client(t, "http", "admin"), server.client(t, "http", "write")
	mustWrite(t, admin, Operation("create_memory", nil))
	result, err := writer.Query(ctx, Query{Text: "orders | sort id | take 1 | select id, customer"})
	if err != nil {
		t.Fatal(err)
	}
	order, customer := result.Rows[0][0].(int64), result.Rows[0][1].(int64)
	place := fmt.Sprintf("orders/%d", order)
	habit, err := writer.Remember(ctx, "habit", "Pays late.", NoteAbout("customers"), NoteRecord(customer), NoteCites(place))
	if err != nil {
		t.Fatal(err)
	}
	general, err := writer.Remember(ctx, "habit", "Most pay on time.", NoteAbout("customers"))
	if err != nil || *general.ID == *habit.ID {
		t.Fatalf("a note about all customers: %v", err)
	}
	got, err := writer.Recall(ctx, RecallAbout("orders"), RecallRecord(order), RecallSteps())
	if err != nil || len(got.Notes) == 0 || len(got.Steps) < 3 {
		t.Fatalf("recall: %v, %v", got, err)
	}
	if note := got.Notes[0]; note.ID != *habit.ID || note.Record != customer || !slices.Equal(note.Cites, []string{place}) {
		t.Error("the note is wrong")
	}
	start, link, found := got.Steps[0], got.Steps[1], got.Steps[2]
	if start.Record != place || start.From != nil || link.Record != fmt.Sprintf("customers/%d", customer) || *link.From != 0 ||
		found.Note != *habit.ID || *found.From != 1 {
		t.Error("the steps are wrong")
	}
	if got, err := writer.Recall(ctx, RecallIDs(*general.ID, 999)); err != nil || len(got.Notes) != 1 || got.Notes[0].ID != *general.ID {
		t.Errorf("ids: %v, %v", got, err)
	}
	_, err = writer.Recall(ctx, RecallRecord(order))
	checkCode(t, "a record without a collection", err, ErrRequest, "invalid_value")
	_, err = writer.Remember(ctx, "a", "b", NoteCites("orders/999999"))
	checkCode(t, "a missing record", err, ErrRequest, codeNotFound)
}
