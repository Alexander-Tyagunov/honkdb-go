package honkdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const oneNote = `{"id":"9007199254740993","topic":"a","text":"` + markValue + `","by":"b","role":"write","version":2,` +
	`"created":"2026-12-25T18:00:00Z","updated":"2026-12-25T18:00:01.5Z"}`

func noteMark() Note {
	return Note{Topic: markValue, Text: markValue, Also: markValue, About: markValue, Space: markValue, Source: markValue, By: markValue, Role: markValue}
}

func TestMemory_Requests(t *testing.T) {
	path, sent := "", ""
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		path, sent = r.URL.Path, string(body)
		if path == "/v1/recall" {
			answerJSON(w, `{"notes":[],"more":0,"from_others":0}`)
		} else if strings.Contains(sent, opRemember) {
			answerJSON(w, `{"committed":true,"inserted_ids":[],"notes":[{"id":"1","version":1,"changed":true}]}`)
		} else {
			answerJSON(w, `{"committed":true,"inserted_ids":[]}`)
		}
	})
	client, ctx := newClient(t, server.URL), t.Context()
	check := func(err error, wantPath, want string) {
		t.Helper()
		if err != nil || path != wantPath || sent != want {
			t.Errorf("sent %s %s, %v", path, sent, err)
		}
	}
	saved, err := client.Remember(ctx, "a", "b")
	check(err, "/v1/write", `{"changes":[{"op":"remember","text":"b","topic":"a"}]}`)
	if saved == nil || *saved.ID != 1 || saved.Version != 1 || !saved.Changed {
		t.Error("the result is wrong")
	}
	end := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	_, err = client.Remember(ctx, "a", "b", NoteAlso("c"), NoteAbout("d"), NoteSpace("e"), NoteSource("f"), NotePinned(false),
		NoteUntil(end), NoteReplaces(3), NoteReason("g"), NoteLinks(4, 5), NoteVector(Vector{"m", []float32{0.1, -2}}),
		NoteRecord(6), NoteCites("orders/17"))
	check(err, "/v1/write", `{"changes":[{"about":"d","also":"c","cites":["orders/17"],"links":[4,5],"op":"remember","pinned":false,"record":6,"replaces":3,"source":"f",`+
		`"space":"e","text":"b","topic":"a","until":"2027-01-02T03:04:05Z","vector":{"model":"m","values":[0.1,-2]}}],"reason":"g"}`)
	_, err = client.Remember(ctx, "a", "b", NoteLinks())
	check(err, "/v1/write", `{"changes":[{"links":[],"op":"remember","text":"b","topic":"a"}]}`)
	check(client.Forget(ctx, 7, 2, &WriteOptions{"g"}), "/v1/write", `{"changes":[{"id":7,"op":"forget","version":2}],"reason":"g"}`)
	_, err = client.Recall(ctx)
	check(err, "/v1/recall", `{}`)
	_, err = client.Recall(ctx, RecallText("a"), RecallTopic("b"), RecallAbout("c"), RecallSpace("d"), RecallPinned(),
		RecallFromOthers(), RecallLimit(60), RecallMaxBytes(0), RecallVector(Vector{"m", []float32{1}}), RecallRecord(7), RecallIDs(1, 2), RecallSteps())
	check(err, "/v1/recall", `{"about":"c","from_others":true,"ids":[1,2],"limit":60,"max_bytes":0,"pinned":true,"record":7,"space":"d","steps":true,"text":"a","topic":"b",`+
		`"vector":{"model":"m","values":[1]}}`)

	// What a program has lost is refused, and not left out.
	sent = ""
	refused := func(name string, err error) {
		t.Helper()
		checkError(t, name, err, ErrRequest)
		if sent != "" {
			t.Errorf("%s was sent: %s", name, sent)
			sent = ""
		}
	}
	for _, vector := range []Vector{
		{}, {"m", nil}, {" ", []float32{1}}, {"m", []float32{float32(math.NaN())}}, {"m", []float32{1, float32(math.Inf(-1))}},
	} {
		_, err = client.Recall(ctx, RecallVector(vector))
		refused("a vector", err)
		_, err = client.Remember(ctx, "a", "b", NoteVector(vector))
		refused("a vector of a note", err)
	}
	_, err = client.Remember(ctx, "a", "b", NoteLinks(4, 0))
	refused("a link", err)
	for _, option := range []RecallOption{
		RecallText(""), RecallTopic(" "), RecallAbout("\t"), RecallSpace(""), RecallLimit(-1), RecallMaxBytes(-1),
		RecallRecord(0), RecallRecord(-1), RecallIDs(), RecallIDs(1, 0), recallPart("ids", []any{nil}), recallPart("record", nil),
	} {
		_, err = client.Recall(ctx, option)
		refused("a filter", err)
	}
	for _, option := range []NoteOption{
		NoteAlso(""), NoteAbout(" "), NoteSpace(""), NoteSource("\n"), NoteUntil(time.Time{}), NoteReplaces(0), NoteReplaces(-1),
		NoteRecord(0), NoteRecord(-1), NoteCites("orders/17", " "),
	} {
		_, err = client.Remember(ctx, "a", "b", option)
		refused("an option", err)
		_, err = client.DryRun(ctx, []Change{Remember("a", "b", option)}, nil)
		refused("an option of a dry run", err)
	}
	_, err = client.Write(ctx, []Change{Remember("a", "b", NoteReason("c"))}, nil)
	refused("a reason in a write", err)
	for name, values := range map[string][]any{
		"also": {nil, "", " ", 1, json.RawMessage("null"), json.RawMessage(` "" `)}, "about": {nil, ""}, "space": {nil, " "},
		"source": {nil, ""}, "until": {nil, ""}, "pinned": {nil, json.RawMessage(" null ")},
		"record": {nil, "", 0, -1, "01", "orders/17", true, 1.0, []any{1}, map[string]any{}, json.RawMessage("null")},
		"cites":  {nil, "orders/17", []any{1}, []any{nil}, []any{""}, []any{" "}, map[string]any{}, json.RawMessage("null")},
		"links":  {nil, 4, "4", []any{nil}, []any{true}, []any{"x"}, json.RawMessage("null"), json.RawMessage("[4, 0]")},
		"vector": {
			nil, "m", []any{1}, map[string]any{"model": "m"}, map[string]any{"values": []any{1}}, json.RawMessage("null"),
			map[string]any{"model": "m", "values": []any{nil}}, map[string]any{"model": "m", "values": []any{math.NaN()}},
			json.RawMessage(`{"model":"m","values":["1"]}`),
		},
		"replaces": {nil, "", "3", 0, -1, true, 1.0, json.RawMessage(`"3"`), json.RawMessage("null")},
	} {
		for _, value := range values {
			_, err = client.Write(ctx, []Change{Operation(opRemember, map[string]any{"topic": "a", "text": "b", name: value})}, nil)
			refused(fmt.Sprintf("%s %v", name, value), err)
		}
	}
	changes := []Change{Forget(7, 0), Forget(0, 1), Operation(opForget, map[string]any{"id": 7})}
	for _, version := range []any{nil, "", "3", 0, true, json.RawMessage("null"), json.RawMessage(`"3"`)} {
		changes = append(changes, Operation(opForget, map[string]any{"id": 7, "version": version}))
	}
	for i, change := range changes {
		_, err = client.Write(ctx, []Change{change}, nil)
		refused(fmt.Sprintf("version %d", i), err)
		_, err = client.DryRun(ctx, []Change{change}, nil)
		refused(fmt.Sprintf("version %d in a dry run", i), err)
	}
	refused("Forget", client.Forget(ctx, 7, 0, nil))
}

func TestMemory_Recall(t *testing.T) {
	answer := ""
	client := newClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) }).URL)
	full := strings.TrimSuffix(oneNote, "}") + `,"also":"c","about":"d","space":"e","source":"f","pinned":true,"until":"2027-01-01T00:00:00Z","links":["5","6"],"record":"8","cites":["orders/17"],"new":[1]}`
	answer = `{"notes":[` + oneNote + "," + full + `],"more":3,"from_others":4,"new":1}`
	got, err := client.Recall(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := Note{
		ID: 9007199254740993, Topic: "a", Text: markValue, By: "b", Role: "write", Version: 2,
		Created: time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC), Updated: time.Date(2026, 12, 25, 18, 0, 1, 5e8, time.UTC), Links: []int64{},
		Cites: []string{},
	}
	other := want
	other.Also, other.About, other.Space, other.Source, other.Pinned = "c", "d", "e", "f", true
	other.Links, other.Record, other.Cites = []int64{5, 6}, 8, []string{"orders/17"}
	other.Until = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if !reflect.DeepEqual(got.Notes, []Note{want, other}) || got.More != 3 || got.FromOthers != 4 {
		t.Error("the notes are wrong")
	}
	// A program needs the text in its own JSON.
	if text, err := json.Marshal(got.Notes[0]); err != nil || !strings.Contains(string(text), markValue) {
		t.Errorf("JSON: %v", err)
	}
	wrong := []string{
		`{}`, `{"notes":null,"more":0,"from_others":0}`, `{"notes":[],"from_others":0}`, `{"notes":[],"more":0}`,
		`{"notes":[],"more":-1,"from_others":0}`, `{"notes":[1],"more":0,"from_others":0}`,
	}
	for _, part := range [][2]string{
		{`"id":"9007199254740993"`, `"id":"0"`}, {`"id":"9007199254740993"`, `"id":null`}, {`"by":"b",`, ""}, {`"by":"b"`, `"by":""`},
		{`"role":"write",`, ""}, {`"version":2,`, ""}, {`"version":2`, `"version":0`}, {`"version":2`, `"version":"2"`},
		{`"text":"` + markValue + `",`, ""}, {`"topic":"a",`, ""}, {`"created":"2026-12-25T18:00:00Z",`, ""},
		{`2026-12-25T18:00:00Z`, "today"}, {`"by":"b"`, `"by":"b","by":"c"`}, {`"by":"b"`, `"By":"b"`},
		{`"by"`, `"links":["0"],"by"`}, {`"by"`, `"links":null,"by"`}, {`"by"`, `"Links":[],"by"`},
		{`"by"`, `"record":"0","by"`}, {`"by"`, `"record":7,"by"`}, {`"by"`, `"record":null,"by"`}, {`"by"`, `"record":"orders/7","by"`},
		{`"by"`, `"cites":null,"by"`}, {`"by"`, `"cites":"a/1","by"`}, {`"by"`, `"cites":[1],"by"`},
	} {
		wrong = append(wrong, `{"notes":[`+strings.Replace(oneNote, part[0], part[1], 1)+`],"more":0,"from_others":0}`)
	}
	for _, answer = range wrong {
		if _, err := client.Recall(t.Context()); err == nil {
			t.Errorf("accepted %s", answer)
		} else {
			checkError(t, answer, err, ErrProtocol)
		}
	}
}

func TestMemory_NotesOfAWrite(t *testing.T) {
	answer, isRepeated := "", false
	client := serveRepeats(t, func(w http.ResponseWriter, _ *http.Request) {
		if isRepeated {
			w.Header().Set("Honk-Replayed", "yes")
		}
		answerJSON(w, answer)
	})
	const one, wrongID, noID = `{"id":"5","version":2,"changed":false}`, `{"id":"0","version":2,"changed":true}`, `{"id":null,"version":1,"changed":true}`
	note, insert := Remember("a", "b"), insertMark()[0]
	for _, test := range []struct {
		name       string
		changes    []Change
		notes      string
		isRepeated bool
		// count is the number of notes, -1 for "not told" and -2 for an error.
		saved, dry int
	}{
		{"insert", []Change{insert}, "", false, 0, 0},
		{"insert, repeated", []Change{insert}, "", true, 0, 0},
		{"two notes", []Change{note, insert, note}, one + "," + one, false, 2, 2},
		{"repeated", []Change{note}, "", true, -1, -2},
		{"raw", []Change{Operation(opRemember, map[string]any{"topic": "a", "text": "b"})}, "", true, -1, -2},
		{"none", []Change{note}, "", false, -2, -2},
		{"one of two", []Change{note, note}, one, false, -2, -2},
		{"too many", []Change{note}, one + "," + one, false, -2, -2},
		{"without a note", []Change{insert}, one, false, -2, -2},
		{"the id 0", []Change{note}, wrongID, false, -2, -2},
		{"no id", []Change{note}, noID, false, -2, 1},
		{"no version", []Change{note}, `{"id":"5","changed":true}`, false, -2, -2},
		{"no word about a change", []Change{note}, `{"id":"5","version":1}`, false, -2, -2},
	} {
		notes := ""
		if test.notes != "" {
			notes = `,"notes":[` + test.notes + "]"
		}
		check := func(name string, list ToldList[SavedNote], err error, want int, kind Kind) {
			t.Helper()
			if want == -2 {
				checkError(t, name, err, kind)
				return
			}
			got, isTold := list.Get()
			if err != nil || isTold != (want >= 0) || len(got) != max(want, 0) {
				t.Errorf("%s: %d notes, told: %t, %v", name, len(got), isTold, err)
			}
		}
		isRepeated, answer = test.isRepeated, `{"committed":true,"inserted_ids":[]`+notes+"}"
		saved, err := client.Write(t.Context(), test.changes, nil)
		if saved == nil {
			saved = &WriteResult{}
		}
		check(test.name, saved.Notes, err, test.saved, ErrUnknownOutcome)
		isRepeated, answer = false, `{"committed":false,"dry_run":true,"more":0,"records":[]`+notes+"}"
		dry, err := client.DryRun(t.Context(), test.changes, nil)
		if dry == nil {
			dry = &DryRunResult{}
		}
		check("dry run, "+test.name, dry.Notes, err, test.dry, ErrProtocol)
	}
	// A note has no key, so its answer is never a repeated one.
	isRepeated, answer = true, `{"committed":true,"inserted_ids":[]}`
	_, err := client.Remember(t.Context(), "a", "b")
	checkError(t, "an answer that says it is repeated", err, ErrUnknownOutcome)
	answer = `{"error":{"code":"note_exists","message":"` + markValue + `"}}`
	exists := newClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Honk-Api-Version", "1")
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, answer)
	}).URL)
	_, err = exists.Remember(t.Context(), markValue, markValue, NoteAbout(markValue))
	checkCode(t, "another text", err, ErrNoteExists, codeNote)
	if !errors.Is(err, ErrRequest) || !strings.Contains(err.Error(), "Read it with Recall") {
		t.Errorf("another text: %v", err)
	}
}

// A note is sent one time and without a key. A forget is a normal write.
func TestMemory_Keys(t *testing.T) {
	for _, step := range []string{"lost", "not saved", "cut"} {
		server := newKeyServer(t, withKeys, step)
		client := server.client()
		_, err := client.Remember(t.Context(), "a", markValue)
		checkOpen(t, step, err)
		server.want(step, 0, 1, map[string]int{"lost": 1, "not saved": 0, "cut": 1}[step])
		if server.writes[0].key != "" {
			t.Error("a note has a key")
		}
	}
	// The connection of an earlier call breaks.
	server := newKeyServer(t, withKeys, "", "lost")
	client := server.client()
	if _, err := writeMark(client); err != nil {
		t.Fatal(err)
	}
	_, err := client.Remember(t.Context(), "a", markValue)
	checkOpen(t, "a connection that is used again", err)
	server.want("a connection that is used again", 1, 2, 2)

	server = newKeyServer(t, withKeys, "lost")
	if err := server.client().Forget(t.Context(), 7, 2, nil); err != nil {
		t.Error(err)
	}
	server.want("forget", 2, 2, 1)
}

func TestServer_Memory(t *testing.T) {
	t.Parallel()
	server := startServerAfter(t, func(s *realServer) {
		s.run(t, "demo", s.database)
		s.run(t, "role", s.database, "worker", "read products")
	})
	admin, token, ctx := server.client(t, "http", "admin"), server.token(t, "write"), t.Context()
	writer, reader := newClientWith(t, "http://"+server.address, token), server.client(t, "http", "read")
	if info, err := reader.Info(ctx); err != nil || !info.HasMemory {
		t.Fatalf("the server has no memory: %v", err)
	}
	_, err := writer.Remember(ctx, "refund rule", "14 days")
	checkCode(t, "without a memory", err, ErrAuth, "not_allowed")
	mustWrite(t, admin, Operation("create_memory", nil))

	parts := []NoteOption{NoteAbout("products"), NoteSpace("user:42"), NoteAlso("money back"), NoteSource("Anna"),
		NotePinned(true), NoteUntil(time.Now().Add(time.Hour))}
	first, err := writer.Remember(ctx, "Refund_Rule", "14 days", parts...)
	if err != nil || !first.Changed || first.Version != 1 {
		t.Fatalf("the first note: %v, %v", first, err)
	}
	_, err = writer.Remember(ctx, "refund rule", "30 days", parts...)
	checkCode(t, "another text", err, ErrNoteExists, codeNote)
	got, err := reader.Recall(ctx, RecallText("Can I get my money back?"), RecallAbout("products"), RecallSpace("user:42"))
	if err != nil || len(got.Notes) != 1 {
		t.Fatalf("recall: %v, %v", got, err)
	}
	note := got.Notes[0]
	if note.ID != *first.ID || note.Topic != "refund rule" || note.Text != "14 days" || note.About != "products" || note.Space != "user:42" ||
		note.Also != "money back" || note.Source != "Anna" || !note.Pinned || note.Until.IsZero() || note.By == "" || note.Role != "write" {
		t.Error("the note is wrong")
	}
	if got, err := reader.Recall(ctx, RecallTopic("refund rule")); err != nil || len(got.Notes) != 0 {
		t.Errorf("a note of a space came without its space: %v", err)
	}
	second, err := writer.Remember(ctx, "refund rule", "30 days", append(parts, NoteReplaces(note.Version))...)
	if err != nil || second.Version != 2 {
		t.Fatalf("replace: %v, %v", second, err)
	}
	_, err = writer.Remember(ctx, "refund rule", "60 days", append(parts, NoteReplaces(note.Version))...)
	checkError(t, "an old version", err, ErrRecordChanged)
	checkError(t, "forget an old version", writer.Forget(ctx, note.ID, note.Version, nil), ErrRecordChanged)

	// Links and vectors.
	cats, err := writer.Remember(ctx, "cats", "They sleep.", NoteVector(Vector{"m", []float32{0.9, 0.1}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = writer.Remember(ctx, "cars", "They drive.", NoteVector(Vector{"m", []float32{0.1, 0.9}}), NoteLinks(*cats.ID)); err != nil {
		t.Fatal(err)
	}
	for first, meaning := range map[string][]float32{"cats": {1, 0}, "cars": {0, 1}} {
		got, err := reader.Recall(ctx, RecallVector(Vector{"m", meaning}))
		if err != nil || len(got.Notes) != 2 || got.Notes[0].Topic != first {
			t.Errorf("the vector of %s: %v, %v", first, got, err)
		}
	}
	if got, err := reader.Recall(ctx, RecallTopic("cars")); err != nil || len(got.Notes) != 1 || !slices.Equal(got.Notes[0].Links, []int64{*cats.ID}) {
		t.Errorf("a link: %v, %v", got, err)
	}
	_, err = writer.Remember(ctx, "dogs", "They bark.", NoteLinks(999))
	checkCode(t, "a link to a missing note", err, ErrRequest, codeNotFound)
	_, err = reader.Recall(ctx, RecallVector(Vector{"m", []float32{0, 0}}))
	checkCode(t, "a vector without a direction", err, ErrRequest, "invalid_value")

	// A lost answer: the note is saved one time, and nothing is sent again.
	client, proxy := loseFirst(t, server, token, func() {})
	_, err = client.Remember(ctx, "tone", "be polite")
	checkError(t, "a lost answer", err, ErrUnknownOutcome)
	if got, err := reader.Recall(ctx, RecallTopic("tone")); err != nil || len(got.Notes) != 1 || got.Notes[0].Version != 1 ||
		proxy.writes.Load() != 1 {
		t.Errorf("a lost answer: %v, %d writes", err, proxy.writes.Load())
	}
	// In a write with a key, the answer is repeated without the notes.
	client, proxy = loseFirst(t, server, token, func() {})
	saved, err := client.Write(ctx, []Change{Remember("vat", "19%"), Remember("vat", "7%", NoteSpace("books"))}, nil)
	if err != nil || !saved.Replayed || proxy.writes.Load() != 2 {
		t.Fatalf("a repeated write: %v, %d writes", err, proxy.writes.Load())
	} else if _, isTold := saved.Notes.Get(); isTold {
		t.Error("a repeated answer tells about notes")
	}
	client, proxy = loseFirst(t, server, token, func() {})
	if err := client.Forget(ctx, note.ID, 2, nil); err != nil || proxy.writes.Load() != 2 {
		t.Errorf("forget after a lost answer: %v, %d writes", err, proxy.writes.Load())
	}
	checkCode(t, "forget again", writer.Forget(ctx, note.ID, 2, nil), ErrRequest, codeNotFound)

	dry, err := writer.DryRun(ctx, []Change{Remember("new", "text")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if notes, isTold := dry.Notes.Get(); !isTold || len(notes) != 1 || notes[0].ID != nil || len(dry.Other) != 0 {
		t.Errorf("dry run: %d notes, %d other members", len(notes), len(dry.Other))
	}
	// A client with a role of the database.
	worker := server.client(t, "http", "worker")
	_, err = worker.Remember(ctx, "a", "b")
	checkCode(t, "a role without the memory", err, ErrAuth, "not_allowed")
	server.setRole(t, "worker", "read products; write memories")
	if _, err = worker.Remember(ctx, "vat for me", "0%"); err != nil {
		t.Fatal(err)
	}
	if got, err := admin.Recall(ctx, RecallText("vat")); err != nil || got.FromOthers != 1 || len(got.Notes) != 1 {
		t.Errorf("others: %v, %v", got, err)
	}
	if got, err := admin.Recall(ctx, RecallText("vat"), RecallFromOthers()); err != nil || got.FromOthers != 0 || len(got.Notes) != 2 {
		t.Errorf("with others: %v, %v", got, err)
	}
}
