package lobsterdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func addNote() Change {
	return AddFields("notes", []map[string]any{{"name": "note", "type": "string"}})
}

func TestAddFields_Request(t *testing.T) {
	sent := ""
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent += r.URL.Path + string(body)
		answerJSON(w, savedAnswer)
	})
	client := newClient(t, server.URL)
	const start = `/v1/write{"changes":[{"collection":"notes","fields":[{"name":"note","type":"string"}],`
	for want, change := range map[string]Change{
		`"op":"add_fields"}]}`:                                                  addNote(),
		`"fill":{"note":"a"},"op":"add_fields"}]}`:                              addNote().Fill(Record{"note": "a"}),
		`"op":"add_fields","roles_can_use":true}]}`:                             addNote().RolesCanUse(true),
		`"fill":{"note":{"a":null}},"op":"add_fields","roles_can_use":false}]}`: addNote().RolesCanUse(false).Fill(Record{"note": map[string]any{"a": nil}}),
	} {
		sent = ""
		if _, err := client.Write(t.Context(), []Change{change}, nil); err != nil || sent != start+want {
			t.Errorf("sent %s, %v", sent, err)
		}
	}
	sent = ""
	fields := map[string]any{"collection": "a", "fields": []any{}}
	operation := func(fill any) Change {
		fields := map[string]any{"collection": "a", "fields": []any{}, "fill": fill}
		return Operation("add_fields", fields)
	}
	for name, change := range map[string]Change{
		"no fill": addNote().Fill(nil), "empty fill": addNote().Fill(Record{}), "null": addNote().Fill(Record{"a": 1, "note": nil}),
		"null as JSON": addNote().Fill(Record{"note": json.RawMessage(" null ")}), "operation, nil": operation(nil),
		"operation, empty": operation(map[string]any{}), "operation, null": operation(map[string]any{"a": nil}),
		"operation, JSON null": operation(json.RawMessage("null")), "operation, empty JSON": operation(json.RawMessage(" { } ")),
		"operation, null in JSON": operation(json.RawMessage(`{"a":1,"b": null}`)),
		"fill of an insert":       Insert("a", Record{"b": 1}).Fill(Record{"b": 1}),
		"roles of an update":      Update("a", 1, Record{"b": 1}).RolesCanUse(true),
		"fill of another one":     Operation("create_collection", fields).Fill(Record{"b": 1}),
	} {
		_, err := client.Write(t.Context(), []Change{change}, nil)
		checkError(t, name, err, ErrRequest)
		_, err = client.DryRun(t.Context(), []Change{change}, nil)
		checkError(t, name, err, ErrRequest)
	}
	if sent != "" {
		t.Errorf("a wrong change was sent: %s", sent)
	}
}

// TestAddFields_NobodyDecidesForThePerson looks at the bytes after a dry run, after a refusal and with write keys.
func TestAddFields_NobodyDecidesForThePerson(t *testing.T) {
	writes := 0
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "roles_can_use") {
			t.Errorf("the client sent %s", body)
		}
		switch {
		case r.URL.Path == "/v1/info":
			answerJSON(w, withKeys)
		case strings.Contains(string(body), "dry_run"):
			answerJSON(w, `{"committed":false,"dry_run":true,"more":0,"records":[],"added_fields":[`+
				`{"collection":"notes","field":"note","filled":0,"visible_to_roles":true,"writable_by_roles":true}]}`)
		default:
			if writes++; writes == 1 {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Lobster-Api-Version", "1")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":{"code":"roles_can_use","message":"`+markValue+`","position":1}}`)
		}
	})
	client := newClient(t, server.URL, WithWriteKeys(true))
	changes := []Change{addNote()}
	if _, err := client.DryRun(t.Context(), changes, nil); err != nil {
		t.Error(err)
	}
	_, err := client.Write(t.Context(), changes, nil)
	checkError(t, "after a lost answer", err, ErrUnknownOutcome)
	_, err = client.Write(t.Context(), changes, nil)
	checkCode(t, "refused", err, ErrRolesCanUse, "roles_can_use")
	checkError(t, "refused", err, ErrRequest)
	if err == nil || !strings.HasSuffix(err.Error(), askPerson) || strings.Contains(err.Error(), "true") || err.(*Error).Position() != 1 {
		t.Errorf("the error is %v", err)
	}
	if writes != 3 {
		t.Errorf("%d writes were sent", writes)
	}
}

func TestAddFields_Answers(t *testing.T) {
	answer, isRepeated := "", false
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		if isRepeated {
			w.Header().Set("Lobster-Replayed", "yes")
		}
		answerJSON(w, answer)
	})
	client := newClient(t, server.URL)
	const dry, saved = `{"committed":false,"dry_run":true,"more":0,"records":[]`, `{"committed":true,"inserted_ids":["1"]`
	dryRun := func(members string) (*DryRunResult, error) {
		answer = dry + members + "}"
		return client.DryRun(t.Context(), insertMark(), nil)
	}
	write := func(members string) (*WriteResult, error) {
		answer = saved + members + "}"
		return client.Write(t.Context(), insertMark(), nil)
	}
	const field = `{"collection":"a","field":"b","filled":2`
	for roles, want := range map[string]string{
		"": "[] false, false false", `,"visible_to_roles":true`: "[] false, true true", `,"visible_to_roles":false`: "[] false, false true",
		`,"visible_to_roles":[]`: "[] true, false true", `,"visible_to_roles":["r","s"]`: "[r s] true, true true",
	} {
		got, err := dryRun(`,"added_fields":[` + field + roles + `}]`)
		if err != nil || len(got.AddedFields) != 1 {
			t.Errorf("%s: %v", roles, err)
			continue
		}
		added := got.AddedFields[0]
		names, hasNames := added.VisibleToRoles.Names()
		isAny, isTold := added.VisibleToRoles.Any()
		if text := fmt.Sprintf("%v %t, %t %t", names, hasNames, isAny, isTold); text != want || added.Filled != 2 ||
			added.Collection+added.Field != "ab" {
			t.Errorf("%s: got %s", roles, text)
		}
		if _, isTold = added.WritableByRoles.Any(); isTold {
			t.Errorf("%s: writable_by_roles was not there", roles)
		}
		text, err := json.Marshal(added.VisibleToRoles)
		if _, sent, _ := strings.Cut(roles, ":"); err != nil || string(text) != sent && (sent != "" || string(text) != "null") {
			t.Errorf("%s: JSON %s, %v", roles, text, err)
		}
	}
	const link = `{"collection":"a","field":"b","target":"c","use":"has(a.b)"}`
	if got, err := dryRun(`,"second_links":[` + link + `]`); err != nil || !slices.Equal(got.SecondLinks, []SecondLink{{"a", "b", "c", "has(a.b)"}}) {
		t.Errorf("second links: %v", err)
	}
	if got, err := dryRun(""); err != nil || got.AddedFields == nil || len(got.AddedFields) != 0 || got.SecondLinks == nil || len(got.SecondLinks) != 0 {
		t.Errorf("empty lists: %v, %v", got, err)
	}

	// A list that is missing is empty after a write, and not told after a repeated one.
	for _, isRepeated = range []bool{false, true} {
		got, err := write("")
		if err != nil {
			t.Fatal(err)
		}
		fields, isTold := got.AddedFields.Get()
		links, areTold := got.SecondLinks.Get()
		if isTold == isRepeated || areTold == isRepeated || len(fields)+len(links) != 0 {
			t.Errorf("repeated %t: told %t and %t", isRepeated, isTold, areTold)
		}
		text, err := json.Marshal(got.AddedFields)
		if want := map[bool]string{false: "[]", true: "null"}[isRepeated]; err != nil || string(text) != want {
			t.Errorf("repeated %t: JSON %s, %v", isRepeated, text, err)
		}
		got, err = write(`,"added_fields":[` + field + `}],"second_links":[` + link + `]`)
		if err != nil {
			t.Fatal(err)
		}
		fields, isTold = got.AddedFields.Get()
		links, areTold = got.SecondLinks.Get()
		if !isTold || !areTold || len(fields) != 1 || len(links) != 1 {
			t.Errorf("repeated %t: %v, %v", isRepeated, fields, links)
		}
	}
	isRepeated = false

	for _, members := range []string{
		`"added_fields":null`, `"added_fields":{}`, `"added_fields":[null]`, `"added_fields":[{}]`,
		`"added_fields":[{"collection":"a","field":"b"}]`, `"added_fields":[{"collection":"a","field":"b","filled":-1}]`,
		`"added_fields":[{"collection":"a","field":"b","filled":"1"}]`, `"added_fields":[{"field":"b","filled":1}]`,
		`"added_fields":[` + field + `,"visible_to_roles":null}]`, `"added_fields":[` + field + `,"visible_to_roles":"r"}]`,
		`"added_fields":[` + field + `,"visible_to_roles":[1]}]`, `"added_fields":[` + field + `,"writable_by_roles":0}]`,
		`"second_links":null`, `"second_links":[1]`, `"second_links":[{"collection":"a","field":"b","target":"c"}]`,
	} {
		_, err := dryRun("," + members)
		checkError(t, members, err, ErrProtocol)
		_, err = write("," + members)
		checkError(t, members, err, ErrUnknownOutcome)
	}
}

// TestOtherMembers has members of a later server.
func TestOtherMembers(t *testing.T) {
	answer := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) })
	client := newClient(t, server.URL)
	const more = `,"new":{"a":[1.50,null]},"n\u0065w2":"` + markValue + `","new3":null}`
	check := func(name string, object any, other map[string]json.RawMessage, err error) {
		t.Helper()
		if err != nil || len(other) != 3 || string(other["new"]) != `{"a":[1.50,null]}` ||
			string(other["new2"]) != `"`+markValue+`"` || string(other["new3"]) != "null" {
			t.Errorf("%s: %d members, %v", name, len(other), err)
		}
		if text := fmt.Sprintf("%v %+v %#v", object, object, object); strings.Contains(text, markValue) {
			t.Errorf("%s shows a value: %s", name, text)
		}
	}
	answer = ` {"committed":true,"inserted_ids":["1"],"change":1,"types":{},"defaults":[],"defaults_complete":true,"triggers":[],` +
		`"added_fields":[],"second_links":[]` + more
	saved, err := client.Write(t.Context(), insertMark(), nil)
	if err != nil {
		t.Fatal(err)
	}
	check("write", saved, saved.Other, err)
	answer = `{"committed":false,"dry_run":true,"types":{},"records":[],"more":0,"triggers":[],"added_fields":[],"second_links":[]` + more
	dry, err := client.DryRun(t.Context(), insertMark(), nil)
	if err != nil {
		t.Fatal(err)
	}
	check("dry run", dry, dry.Other, err)
	answer = savedOne
	if saved, err = client.Write(t.Context(), insertMark(), nil); err != nil || saved.Other == nil || len(saved.Other) != 0 {
		t.Errorf("without others: %v, %v", saved, err)
	}
}

// TestUnknownTypes has fields of a type that this version does not know, with each form of JSON.
func TestUnknownTypes(t *testing.T) {
	answer := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) })
	client := newClient(t, server.URL)
	for _, value := range []string{`1.50`, `1e400`, `"a\u0041"`, `true`, `[1, {"a":null}]`, `{"b": 1, "a":[ ]}`, `null`} {
		isRight := func(got any) bool {
			raw, isRaw := got.(json.RawMessage)
			return isRaw && string(raw) == value || value == "null" && got == nil
		}
		answer = `{"columns":["a"],"types":["planet x"],"rows":[[` + value + `]],"stats":{"rows":1,"truncated":false}}`
		result, err := client.Query(t.Context(), Query{Text: "a"})
		if err != nil || !isRight(result.Rows[0][0]) {
			t.Errorf("query, %s: %v", value, err)
		}
		answer = `{"committed":false,"dry_run":true,"more":0,"types":{"t":{"a":"planet x"}},"records":[` +
			`{"collection":"t","id":"1","before":null,"after":{"a":` + value + `}}]}`
		dry, err := client.DryRun(t.Context(), insertMark(), nil)
		if err != nil || !isRight(dry.Records[0].After.Record["a"]) {
			t.Errorf("dry run, %s: %v", value, err)
		}
	}
}

func TestServer_AddFields(t *testing.T) {
	t.Parallel()
	server := startServerAfter(t, func(s *realServer) {
		s.run(t, "demo", s.database)
		s.run(t, "role", s.database, "sales", "write products")
	})
	admin, writer := server.client(t, "http", "admin"), server.client(t, "http", "write")
	change := AddFields("products", []map[string]any{{"name": "country", "type": "string"}}).Fill(Record{"country": "DE"})
	dry, err := admin.DryRun(t.Context(), []Change{change}, nil)
	if err != nil || len(dry.AddedFields) != 1 || len(dry.Other) != 0 {
		t.Fatalf("dry run: %v, %v", dry, err)
	}
	if names, isTold := dry.AddedFields[0].VisibleToRoles.Names(); !isTold || !slices.Equal(names, []string{"sales"}) {
		t.Errorf("the roles are %v, %t", names, isTold)
	}
	dry, err = writer.DryRun(t.Context(), []Change{change}, nil)
	if err != nil || len(dry.AddedFields) != 1 {
		t.Fatalf("dry run: %v, %v", dry, err)
	}
	if _, isTold := dry.AddedFields[0].WritableByRoles.Names(); isTold {
		t.Error("a token without the role admin got the names")
	}
	if isAny, isTold := dry.AddedFields[0].WritableByRoles.Any(); !isAny || !isTold {
		t.Errorf("a role can write: %t, %t", isAny, isTold)
	}
	_, err = writer.Write(t.Context(), []Change{change}, nil)
	checkCode(t, "without a decision", err, ErrRolesCanUse, "roles_can_use")
	saved, err := writer.Write(t.Context(), []Change{change.RolesCanUse(true)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	fields, isTold := saved.AddedFields.Get()
	if products := readInt64(t, admin, "products | agg count()"); !isTold || len(fields) != 1 || fields[0].Filled != products {
		t.Errorf("added: %v, %t", fields, isTold)
	}
	link := AddFields("items", []map[string]any{{"name": "gift", "type": "link products"}}).RolesCanUse(true)
	saved, err = writer.Write(t.Context(), []Change{link}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if links, isTold := saved.SecondLinks.Get(); !isTold || len(links) != 1 || links[0].Target != "products" || links[0].Use == "" {
		t.Errorf("second links: %v, %t", links, isTold)
	}
	info, err := writer.Info(t.Context())
	if err != nil || info.Version == "" || !slices.Contains(info.SchemaChanges, "add_fields") || info.RequestID == "" {
		t.Errorf("info: %v, %v", info, err)
	}
	var failed *Error
	_, err = server.client(t, "http", "sales").Write(t.Context(), []Change{link}, nil)
	if checkError(t, "a role", err, ErrAuth); !errors.As(err, &failed) || failed.Code != "not_allowed" {
		t.Errorf("a role: %v", err)
	}
}
