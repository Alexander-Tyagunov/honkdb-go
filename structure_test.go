package lobsterdb

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func schemaMark() Schema {
	return Schema{Version: markValue, Zone: markValue, Caller: SchemaCaller{Name: markValue}, Collections: []SchemaCollection{{
		Name: markValue, Fields: []SchemaField{{Name: markValue, Default: json.RawMessage(`"` + markValue + `"`)}},
		Computed: []SchemaComputed{{Expression: markValue}}, Checks: []SchemaCheck{{Condition: markValue}},
	}}}
}

const schemaAnswer = `{"version":"5f","zone":"Europe/Berlin","history":{"days":90},` +
	`"caller":{"name":"website","role":"write","database_role":null},` +
	`"collections":[{"name":"bills","access":"write","is_filtered":false,"count":1200,` +
	`"fields":[{"name":"status","type":"choice","choices":["draft","paid"],"indexed":true,"required":true,"unique":false,"default":"draft"}],` +
	`"computed":[{"name":"late","type":"bool","expression":"status = 1"}],"checks":[{"condition":"total >= 0"}],` +
	`"unique_together":[["customer","month"]]}]}`

func TestSchema(t *testing.T) {
	answer := schemaAnswer
	client := newClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/schema" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
		answerJSON(w, answer)
	}).URL)
	count, days := int64(1200), int64(90)
	want := Schema{
		Version: "5f", Zone: "Europe/Berlin", History: &SchemaHistory{&days}, IsHistoryTold: true,
		Caller: SchemaCaller{Name: "website", Role: "write"},
		Collections: []SchemaCollection{{
			Name: "bills", Access: "write", Count: &count,
			Fields: []SchemaField{{
				Name: "status", Type: "choice", Choices: []string{"draft", "paid"}, Indexed: true, Required: true,
				Default: json.RawMessage(`"draft"`),
			}},
			Computed: []SchemaComputed{{"late", "bool", "status = 1"}}, Checks: []SchemaCheck{{Condition: "total >= 0"}},
			UniqueTogether: [][]string{{"customer", "month"}},
		}},
	}
	got, err := client.Schema(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want.RequestID = got.RequestID
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("got %#v", *got)
	}

	for _, test := range []struct {
		name, from, to string
		isRight        func(*Schema) bool
	}{
		{"history not told", `"history":{"days":90},`, "", func(s *Schema) bool { return s.History == nil && !s.IsHistoryTold }},
		{"no history", `{"days":90}`, "null", func(s *Schema) bool { return s.History == nil && s.IsHistoryTold }},
		{"all history", "90", "null", func(s *Schema) bool { return s.IsHistoryTold && s.History != nil && s.History.Days == nil }},
		{"default null", `"default":"draft"`, `"default":null`, func(s *Schema) bool {
			return string(s.Collections[0].Fields[0].Default) == "null"
		}},
		{"no default", `,"default":"draft"`, "", func(s *Schema) bool { return s.Collections[0].Fields[0].Default == nil }},
		{"filtered", `"is_filtered":false,"count":1200`, `"is_filtered":true,"count":null`, func(s *Schema) bool {
			return s.Collections[0].IsFiltered && s.Collections[0].Count == nil
		}},
		{"new access", `"access":"write"`, `"access":"new"`, func(s *Schema) bool { return s.Collections[0].Access == "new" }},
		{"role of the database", `"database_role":null`, `"database_role":"shop","can_remember":true`, func(s *Schema) bool {
			return s.Caller.DatabaseRole == "shop" && s.Caller.CanRemember
		}},
		{"new member", `"zone"`, `"new":[{"a":1}],"zone"`, func(s *Schema) bool { return s.Zone != "" }},
		{"no optional lists", `,"checks":[{"condition":"total >= 0"}],"unique_together":[["customer","month"]]`, "", func(s *Schema) bool {
			return len(s.Collections[0].Checks) == 0 && len(s.Collections[0].UniqueTogether) == 0
		}},
	} {
		answer = replaceOnce(t, schemaAnswer, test.from, test.to)
		if got, err := client.Schema(t.Context()); err != nil || !test.isRight(got) {
			t.Errorf("%s: %#v, %v", test.name, got, err)
		}
	}
	for _, member := range []string{
		`"version":"5f",`, `"zone":"Europe/Berlin",`, `"days":90`, `"name":"website",`, `"role":"write",`, `,"database_role":null`,
		`"name":"bills",`, `"access":"write",`, `"is_filtered":false,`, `"count":1200,`, `"name":"status",`, `"type":"choice",`,
		`"indexed":true,`, `"required":true,`, `"unique":false,`, `"name":"late",`, `"type":"bool",`, `,"expression":"status = 1"`,
		`"condition":"total >= 0"`, `"computed":[{"name":"late","type":"bool","expression":"status = 1"}],`,
	} {
		answer = replaceOnce(t, schemaAnswer, member, "")
		_, err := client.Schema(t.Context())
		checkError(t, "without "+member, err, ErrProtocol)
	}
	for from, to := range map[string]string{
		"90": "-1", "1200": `"1200"`, `"indexed":true`: `"indexed":null`, `["draft","paid"]`: `["draft",1]`, `[["customer","month"]]`: `["customer"]`,
		`"collections":[`: `"collections":[null,`, `"zone":`: `"zone":"a","zone":`,
	} {
		answer = replaceOnce(t, schemaAnswer, from, to)
		_, err := client.Schema(t.Context())
		checkError(t, to, err, ErrProtocol)
	}
}

func replaceOnce(t *testing.T, text, from, to string) string {
	t.Helper()
	if strings.Count(text, from) != 1 {
		t.Fatalf("%s is there %d times", from, strings.Count(text, from))
	}
	return strings.Replace(text, from, to, 1)
}

func TestServer_Schema(t *testing.T) {
	t.Parallel()
	server := startServerWith(t, "demo")
	schema, err := server.client(t, "http", "admin").Schema(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !schema.IsHistoryTold || schema.Caller.Role != "admin" || schema.Version == "" || len(schema.Collections) == 0 {
		t.Errorf("got %#v", schema)
	}
	for _, collection := range schema.Collections {
		if collection.Count == nil || len(collection.Fields) == 0 || collection.Access != "write" {
			t.Errorf("got %#v", collection)
		}
	}
}
