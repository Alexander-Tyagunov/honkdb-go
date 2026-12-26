package lobsterdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRename_Request(t *testing.T) {
	sent := ""
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent += string(body)
		answerJSON(w, savedAnswer)
	})
	client := newClient(t, server.URL)
	for want, change := range map[string]Change{
		`{"collection":"a","field":"b","op":"rename_field","to":"c"}`:                         RenameField("a", "b", "c"),
		`{"collection":"a","field":"b","op":"rename_field","reuse_names":["c","d"],"to":"c"}`: RenameField("a", "b", "c").ReuseNames("c", "d"),
		`{"collection":"a","op":"rename_collection","to":"b"}`:                                RenameCollection("a", "b"),
		`{"collection":"a","op":"rename_collection","reuse_names":["b"],"to":"b"}`:            RenameCollection("a", "b").ReuseNames("b"),
		`{"collection":"a","fields":[],"op":"add_fields","reuse_names":["b"]}`:                AddFields("a", nil).ReuseNames("b"),
		`{"collection":"a","op":"create_collection","reuse_names":[ "b" ]}`:                   Operation("create_collection", map[string]any{"collection": "a", "reuse_names": json.RawMessage(`[ "b" ]`)}),
		`{"collection":"a","op":"set_computed","reuse_names":["b"]}`:                          Operation("set_computed", map[string]any{"collection": "a"}).ReuseNames("b"),
	} {
		sent = ""
		if _, err := client.Write(t.Context(), []Change{change}, nil); err != nil || sent != `{"changes":[`+want+`]}` {
			t.Errorf("sent %s, %v", sent, err)
		}
	}
	sent = ""
	for _, names := range []any{
		nil, []any{}, "b", []any{""}, []any{"b", " "}, []any{nil}, []any{1}, map[string]any{}, true,
		json.RawMessage("null"), json.RawMessage(" [ ] "), json.RawMessage(`"b"`), json.RawMessage(`["b",null]`),
	} {
		change := Operation("rename_field", map[string]any{"collection": "a", "field": "b", "to": "c", "reuse_names": names})
		_, err := client.Write(t.Context(), []Change{change}, nil)
		checkError(t, fmt.Sprint(names), err, ErrRequest)
		_, err = client.DryRun(t.Context(), []Change{change}, nil)
		checkError(t, fmt.Sprint(names), err, ErrRequest)
	}
	_, err := client.Write(t.Context(), []Change{RenameField("a", "b", "c").ReuseNames()}, nil)
	checkError(t, "no names", err, ErrRequest)
	if sent != "" {
		t.Errorf("a wrong change was sent: %s", sent)
	}
}

// TestRename_Answers has each new member of an answer, and answers without them.
func TestRename_Answers(t *testing.T) {
	answer, isRepeated := "", false
	client := serveRepeats(t, func(w http.ResponseWriter, _ *http.Request) {
		if isRepeated {
			w.Header().Set("Lobster-Replayed", "yes")
		}
		answerJSON(w, answer)
	})
	dryRun := func(changes []Change, members string) (*DryRunResult, error) {
		answer = `{"committed":false,"dry_run":true,"more":0,"records":[]` + members + "}"
		return client.DryRun(t.Context(), changes, nil)
	}
	write := func(changes []Change, members string) (*WriteResult, error) {
		answer = `{"committed":true,"inserted_ids":["1"]` + members + "}"
		return client.Write(t.Context(), changes, nil)
	}
	const line = `{"collection":"a","field":"b","to":"c","rules_changed":2,"links_changed":1`
	const named = `,"renamed":[` + line + `,"rules":["r","s"],"roles_not_changed":["q"]},` +
		`{"collection":"a","field":null,"to":"d","rules_changed":0,"links_changed":0}]`
	renames := []Change{RenameField("a", "b", "c"), RenameCollection("a", "d")}
	isRight := func(list ToldList[Renamed]) bool {
		all, isTold := list.Get()
		if !isTold || len(all) != 2 {
			return false
		}
		rules, _ := all[0].Rules.Get()
		roles, _ := all[0].RolesNotChanged.Get()
		_, hasRules := all[1].Rules.Get()
		_, hasRoles := all[1].RolesNotChanged.Get()
		return all[0].Collection+all[0].Field+all[0].To == "abc" && all[0].RulesChanged == 2 && all[0].LinksChanged == 1 &&
			slices.Equal(rules, []string{"r", "s"}) && slices.Equal(roles, []string{"q"}) &&
			all[1].Collection+all[1].To == "ad" && all[1].Field == "" && !hasRules && !hasRoles
	}
	const texts = `,"outside":"` + markValue + `1","older_versions":"` + markValue + `2","reuse_risk":"` + markValue + `3"`
	dry, err := dryRun(renames, named+texts+`,"roles_changed":["r"],"schema_kept":true`)
	if err != nil {
		t.Fatal(err)
	}
	if roles, isTold := dry.RolesChanged.Get(); !isRight(dry.Renamed) || !isTold || !slices.Equal(roles, []string{"r"}) || !dry.SchemaKept ||
		dry.Outside != markValue+"1" || dry.OlderVersions != markValue+"2" || dry.ReuseRisk != markValue+"3" || len(dry.Other) != 0 {
		t.Error("the dry run is wrong")
	}
	saved, err := write(renames, named+`,"schema_kept":true,"note":"`+markValue+`"`)
	if err != nil {
		t.Fatal(err)
	}
	if !isRight(saved.Renamed) || saved.SchemaKept == nil || !*saved.SchemaKept || saved.Note != markValue || len(saved.Other) != 0 {
		t.Error("the write is wrong")
	}
	secret := Renamed{Collection: markValue, Field: markValue, To: markValue, Rules: ToldList[string]{[]string{markValue}, true}}
	for _, object := range []any{dry, *dry, saved, *saved, secret, &secret, dry.Renamed, HistoryEntry{Renamed: secret.Rules}} {
		if text := fmt.Sprintf("%v %+v %#v %s", object, object, object, object); strings.Contains(text, markValue) {
			t.Errorf("%T shows a text of the server", object)
		}
	}

	raw := Operation("rename_collection", map[string]any{"collection": "a", "to": "b"})
	for _, test := range []struct {
		name               string
		changes            []Change
		members            string
		isTold, isRepeated bool
	}{
		{"insert", insertMark(), "", true, false},
		{"insert, repeated", insertMark(), "", false, true},
		{"rename", renames, "", false, false},
		{"rename, repeated", renames, "", false, true},
		{"raw rename after another change", append(insertMark(), raw), "", false, false},
		{"insert with the member", insertMark(), named, true, false},
	} {
		isRepeated = test.isRepeated
		got, err := write(test.changes, test.members)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		if _, isTold := got.Renamed.Get(); isTold != test.isTold || (got.SchemaKept == nil) != isRepeated || got.Note != "" {
			t.Errorf("%s: told %t, schema kept %v", test.name, isTold, got.SchemaKept)
		}
		if isRepeated {
			continue
		}
		preview, err := dryRun(test.changes, test.members)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		_, isTold := preview.Renamed.Get()
		if _, hasRoles := preview.RolesChanged.Get(); isTold != test.isTold || hasRoles || preview.SchemaKept || preview.Outside != "" {
			t.Errorf("dry run, %s: told %t", test.name, isTold)
		}
	}
	isRepeated = true
	if got, err := write(insertMark(), `,"note":"a"`); err != nil || got.Note != "a" {
		t.Errorf("the note of a repeated answer: %v", err)
	}
	isRepeated = false

	for _, members := range []string{
		`"renamed":null`, `"renamed":{}`, `"renamed":[1]`, `"renamed":[{}]`, `"renamed":[` + line + `,"rules":null}]`,
		`"renamed":[` + line + `,"rules":[1]}]`, `"renamed":[` + line + `,"roles_not_changed":true}]`,
		`"renamed":[{"collection":"a","to":"c","rules_changed":0,"links_changed":0}]`,
		`"renamed":[{"collection":"a","field":"","to":"c","rules_changed":0,"links_changed":0}]`,
		`"renamed":[{"collection":"a","field":"b","rules_changed":0,"links_changed":0}]`,
		`"renamed":[{"collection":"a","field":"b","to":"c","links_changed":0}]`,
		`"renamed":[{"collection":"a","field":"b","to":"c","rules_changed":0,"links_changed":-1}]`,
		`"schema_kept":1`, `"Renamed":[]`,
	} {
		_, err := write(renames, ","+members)
		checkError(t, members, err, ErrUnknownOutcome)
		_, err = dryRun(renames, ","+members)
		if err == nil {
			t.Errorf("the dry run accepted %s", members)
		}
	}
	_, err = write(renames, `,"note":[]`)
	checkError(t, "note", err, ErrUnknownOutcome)
	_, err = dryRun(renames, `,"roles_changed":null`)
	checkError(t, "roles_changed", err, ErrProtocol)

	const entry = `{"more":0,"changes":[{"change":4,"at":"2026-12-25T00:00:00Z","by":"a","records":0,"schema":true`
	for members, want := range map[string]string{"": "[] false", `,"renamed":["` + markValue + `"]`: "[" + markValue + "] true"} {
		answer = entry + members + "}]}"
		history, err := client.History(t.Context(), HistoryRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if texts, isTold := history.Changes[0].Renamed.Get(); fmt.Sprint(texts, isTold) != want {
			t.Errorf("history: got %v %t", texts, isTold)
		}
	}
	answer = entry + `,"renamed":"a"}]}`
	_, err = client.History(t.Context(), HistoryRequest{})
	checkError(t, "history", err, ErrProtocol)
}

// The code tells that an earlier try saved the write. So it ends the tries, and no program can take it for another error.
func TestKeys_SavedAnswerUnavailable(t *testing.T) {
	const saved = "error 409 saved_answer_unavailable"
	for _, steps := range [][]string{{saved}, {"lost", saved}, {"lost", "lost", saved}} {
		server := newKeyServer(t, withKeys, steps...)
		_, err := writeMark(server.client())
		checkCode(t, "saved", err, ErrSavedAnswerUnavailable, codeSaved)
		for _, other := range []error{ErrRequest, ErrUnknownOutcome, ErrRecordChanged, context.DeadlineExceeded} {
			if errors.Is(err, other) {
				t.Errorf("the error is also %v", other)
			}
		}
		if err.Error() != "lobsterdb: saved, answer unavailable: write: status 409, code saved_answer_unavailable: "+isSaved {
			t.Errorf("the error is %v", err)
		}
		server.want("saved", len(steps), len(steps), min(len(steps)-1, 1))
	}
	for _, step := range []string{
		"error 400 saved_answer_unavailable", "error 403 saved_answer_unavailable", "error 503 saved_answer_unavailable",
	} {
		_, err := writeMark(newKeyServer(t, withKeys, step).client())
		checkCode(t, step, err, ErrUnknownOutcome, codeSaved)
	}
	for _, client := range []*Client{
		newKeyServer(t, withKeys, saved).client(WithWriteKeys(false)), newKeyServer(t, withoutKeys, saved).client(),
	} {
		_, err := writeMark(client)
		checkCode(t, "without a key", err, ErrUnknownOutcome, codeSaved)
	}
	for _, step := range []string{
		"error 400 same_name", "error 403 owner_only", "error 409 name_retired", "error 422 too_many_renames",
	} {
		_, err := writeMark(newKeyServer(t, withKeys, "lost", step).client())
		checkOpen(t, step, err)
	}
}

// loseFirst makes a client with keys. The server saves its first write, then runs meanwhile, and the answer is lost.
func loseFirst(t *testing.T, server *realServer, token string, meanwhile func()) (*Client, *losingProxy) {
	proxy := &losingProxy{server: server, lose: func(n int) int {
		if n > 1 {
			return 0
		}
		meanwhile()
		return -1
	}}
	return keyClient(t, proxy.start(t), token, true), proxy
}

func TestServer_Rename(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	admin, token := server.client(t, "http", "admin"), server.token(t, "write")
	writer := newClientWith(t, "http://"+server.address, token)
	mustWrite(t, admin, collection("notes", "text", "string"), collection("links", "note", "link notes"),
		Operation("set_roles", map[string]any{"roles": []any{map[string]any{"name": "reader", "rule": "read notes"}}}))
	info, err := writer.Info(t.Context())
	if err != nil || !slices.Contains(info.SchemaChanges, "rename_field") || !slices.Contains(info.SchemaChanges, "rename_collection") {
		t.Fatalf("info: %v, %v", info, err)
	}

	change := RenameCollection("notes", "papers")
	dry, err := admin.DryRun(t.Context(), []Change{change}, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines, _ := dry.Renamed.Get()
	if len(lines) != 1 || lines[0].Field != "" || lines[0].LinksChanged != 1 || dry.Outside == "" || dry.OlderVersions == "" ||
		dry.ReuseRisk != "" || len(dry.Other) != 0 {
		t.Errorf("dry run: %v, others %d", lines, len(dry.Other))
	} else if rules, isTold := lines[0].Rules.Get(); !isTold || len(rules) != 1 {
		t.Errorf("rules: %d, %t", len(rules), isTold)
	}
	_, err = writer.Write(t.Context(), []Change{change}, nil)
	checkCode(t, "a changed role", err, ErrAuth, "owner_only")

	// A repeated write gets its answer, also when the collection and the field have other names now.
	client, proxy := loseFirst(t, server, token, func() {
		mustWrite(t, admin, change, RenameField("papers", "text", "body"))
	})
	saved, err := client.Write(t.Context(), []Change{Insert("notes", Record{"text": "a"})}, nil)
	if err != nil || !saved.Replayed || *saved.InsertedIDs[0] != 1 || proxy.writes.Load() != 2 {
		t.Errorf("after a rename: %v, %d writes", err, proxy.writes.Load())
	}
	if _, isTold := saved.Renamed.Get(); isTold || saved.SchemaKept != nil {
		t.Error("a repeated answer tells about renames")
	}
	if count := readInt64(t, writer, "papers | agg count()"); count != 1 {
		t.Errorf("%d records", count)
	}
	history, err := admin.History(t.Context(), HistoryRequest{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if texts, isTold := history.Changes[0].Renamed.Get(); !isTold || len(texts) != 2 {
		t.Errorf("history: %d texts, %t", len(texts), isTold)
	}

	_, err = writer.Write(t.Context(), []Change{collection("notes", "text", "string")}, nil)
	checkCode(t, "an old name", err, ErrRequest, "name_retired")
	if strings.Contains(err.Error(), "reuse") {
		t.Errorf("the error advises to use the name again: %v", err)
	}
	again := collection("notes", "text", "string").ReuseNames("notes")
	_, err = writer.Write(t.Context(), []Change{again}, nil)
	checkCode(t, "an old name without the role admin", err, ErrAuth, "owner_only")
	mustWrite(t, admin, again)
	_, err = writer.Write(t.Context(), []Change{RenameField("notes", "text", "text")}, nil)
	checkCode(t, "the same name", err, ErrRequest, "same_name")
}

func TestServer_SchemaKept(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	admin := server.client(t, "http", "admin")
	mustWrite(t, admin, collection("notes", "text", "string"), collection("links", "text", "string"))
	saved := mustWrite(t, admin, AddFields("notes", []map[string]any{{"name": "new", "type": "string"}}),
		Insert("links", Record{"text": "a"}))
	if saved.SchemaKept == nil || *saved.SchemaKept {
		t.Error("an insert keeps a schema")
	}
	dry, err := admin.DryRun(t.Context(), []Change{Undo(saved.Change)}, nil)
	if err != nil || !dry.SchemaKept {
		t.Errorf("dry run: %v", err)
	}
	undone := mustWrite(t, admin, Undo(saved.Change))
	if undone.SchemaKept == nil || !*undone.SchemaKept || readInt64(t, admin, "links | agg count()") != 0 {
		t.Error("the undo did not tell that the schema stays")
	}
}

// Between the two tries, the token loses its right. The answer then tells only that the write is saved.
func TestServer_Keys_RightIsGone(t *testing.T) {
	t.Parallel()
	server := startServerAfter(t, func(s *realServer) {
		s.run(t, "demo", s.database)
		s.run(t, "role", s.database, "worker", "write products")
	})
	admin, token := server.client(t, "http", "admin"), server.token(t, "worker")
	products := readInt64(t, admin, "products | agg count()")
	give := func(rule string) {
		mustWrite(t, admin, Operation("set_roles", map[string]any{"roles": []any{map[string]any{"name": "worker", "rule": rule}}}))
	}
	take := func() { give("read products") }

	client, proxy := loseFirst(t, server, token, take)
	_, err := client.Write(t.Context(), []Change{Insert("products", Record{"name": "Lamp", "price": "1"})}, nil)
	checkCode(t, "write", err, ErrSavedAnswerUnavailable, codeSaved)
	if count := readInt64(t, admin, "products | agg count()"); count != products+1 || proxy.writes.Load() != 2 {
		t.Errorf("%d new records after %d writes", count-products, proxy.writes.Load())
	}

	// Without the complete role, the client does not learn if the server keeps keys. So it repeats nothing.
	give("write products")
	client, proxy = loseFirst(t, server, token, func() {
		mustWrite(t, admin, Operation("set_roles", map[string]any{"roles": []any{}}))
	})
	_, err = client.Write(t.Context(), []Change{Insert("products", Record{"name": "Lamp", "price": "1"})}, nil)
	checkError(t, "without the role", err, ErrUnknownOutcome)
	if count := readInt64(t, admin, "products | agg count()"); count != products+2 || proxy.writes.Load() != 1 {
		t.Errorf("without the role: %d new records after %d writes", count-products, proxy.writes.Load())
	}

	give("write products")
	client, proxy = loseFirst(t, server, token, take)
	var runs atomic.Int32
	_, err = client.Edit(t.Context(), "products", 1, []string{"name"}, func(context.Context, *RecordView) (Record, error) {
		return Record{"name": fmt.Sprint("run ", runs.Add(1))}, nil
	}, nil)
	checkCode(t, "edit", err, ErrSavedAnswerUnavailable, codeSaved)
	if count := readInt64(t, admin, `products | where name = "run 1" | agg count()`); count != 1 || runs.Load() != 1 || proxy.writes.Load() != 2 {
		t.Errorf("edit: %d records, %d runs, %d writes", count, runs.Load(), proxy.writes.Load())
	}
}
