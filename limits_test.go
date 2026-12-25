package lobsterdb

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// TestSDK13_AnswersOverALimit has answers of the right form that are over one limit of the client.
func TestSDK13_AnswersOverALimit(t *testing.T) {
	answer, length := "", ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		if length != "" {
			w.Header().Set("Content-Length", length)
		}
		answerJSON(w, answer)
	})
	client := newClient(t, server.URL)
	query := func() error { _, err := client.Query(t.Context(), Query{Text: "a"}); return err }
	history := func() error { _, err := client.History(t.Context(), HistoryRequest{}); return err }
	change := func() error { _, err := client.History(t.Context(), HistoryRequest{Change: 1}); return err }
	dryRun := func() error { _, err := client.DryRun(t.Context(), insertMark(), nil); return err }
	write := func() error { _, err := client.Write(t.Context(), insertMark(), nil); return err }
	info := func() error { _, err := client.Info(t.Context()); return err }
	times := func(text string, count int) string { return strings.TrimSuffix(strings.Repeat(text+",", count), ",") }
	table := func(columns, rows int) string {
		return `{"columns":[` + times(`"a"`, columns) + `],"types":[` + times(`"int"`, columns) + `],"rows":[],"stats":{"rows":` +
			fmt.Sprint(rows) + `,"truncated":false}}`
	}
	const entry = `"change":1,"at":"2026-12-24T04:33:42Z","records":1`
	const record = `{"collection":"t","id":"1","before":null,"after":{}}`
	const dry, saved = `{"committed":false,"dry_run":true,"more":0,`, `{"committed":true,"inserted_ids":["1"],`
	var names, types strings.Builder
	for i := range 10_001 {
		_, _ = fmt.Fprintf(&names, `,"%d":0`, i)
	}
	for i := range 101 {
		_, _ = fmt.Fprintf(&types, `,"c%d":{%s}`, i, strings.ReplaceAll(names.String()[1:strings.LastIndex(names.String(), ",")], ":0", `:""`))
	}
	fields, object := `"types":{`+types.String()[1:]+`}`, `{`+names.String()[1:]+`}`
	const advice = ". Ask for fewer rows, fields or entries"
	for _, test := range []struct {
		name, answer string
		call         func() error
		want         string
	}{
		{"rows", table(0, 100_001), query, "rows for this client (limit 100,000)" + advice},
		{"values", table(41, 100_000), query, "values for this client (limit 4,000,000)" + advice},
		{"columns", table(10_001, 0), query, "columns for this client (limit 10,000)" + advice},
		{"names", `{"new":` + object + `,` + table(0, 0)[1:], query, "names in an object for this client (limit 10,000)" + advice},
		{"entries", `{"more":0,"changes":[` + times(`{`+entry+`}`, 10_001) + `]}`, history,
			"history entries for this client (limit 10,000)" + advice},
		{"records of a change", `{` + entry + `,"more":0,"states":[` + times(record, 10_001) + `]}`, change,
			"records for this client (limit 10,000)" + advice},
		{"records of a dry run", dry + `"records":[` + times(record, 10_001) + `]}`, dryRun,
			"records for this client (limit 10,000)" + advice},
		{"fields of a history", `{"more":0,"changes":[],` + fields + `}`, history, "field values for this client (limit 1,000,000)" + advice},
		{"fields of a dry run", dry + `"records":[],` + fields + `}`, dryRun, "field values for this client (limit 1,000,000)" + advice},
		{"fields of a write", saved + fields + `}`, write, "field values for this client (limit 1,000,000)"},
		{"roles of a dry run", dry + `"records":[],"added_fields":[{"collection":"a","field":"b","filled":0,"visible_to_roles":[` +
			times(`"r"`, 1_000_001) + `]}]}`, dryRun, "field values for this client (limit 1,000,000)" + advice},
		{"schema changes", `{"version":"1","schema_changes":[` + times(`"a"`, 10_001) + `]}`, info,
			"schema changes for this client (limit 10,000)"},
		// Nothing shows that this was a dry run, so the program must look at the data and not ask for less.
		{"names in a dry run after a write", dry + `"new":` + object + `}`, dryRun, "names in an object for this client (limit 10,000)"},
		{"names after a write", saved + `"triggers":` + object + `}`, write, "names in an object for this client (limit 10,000)"},
	} {
		answer = test.answer
		err, kind := test.call(), ErrProtocol
		if strings.HasSuffix(test.name, " write") {
			kind = ErrUnknownOutcome
		}
		checkCode(t, test.name, err, kind, "answer_too_large")
		if err != nil && !strings.HasSuffix(err.Error(), "the answer has too many "+test.want) {
			t.Errorf("%s: %v", test.name, err)
		}
	}

	// These are not answers over a limit: the rows and ids do not fit the rest, or there are too many levels.
	for text, call := range map[string]func() error{
		strings.Replace(table(0, 1), `"rows":[]`, `"rows":[[],[]]`, 1):             query,
		strings.Replace(table(0, 0), `{`, `{"new":`+nested(maxAnswerDepth)+`,`, 1): query,
		`{"committed":true,"inserted_ids":["1","2"]}`:                              write,
	} {
		answer = text
		if failed, ok := call().(*Error); !ok || failed.Code != "" {
			t.Errorf("%.80s: %v", text, failed)
		}
	}

	answer = ""
	length = fmt.Sprint(17<<20 + 1)
	for kind, call := range map[Kind]func() error{ErrProtocol: query, ErrUnknownOutcome: write} {
		err := call()
		checkCode(t, "17 MiB and a byte", err, kind, "answer_too_large")
		if err != nil && !strings.HasSuffix(err.Error(), "the answer is too large for this client (limit 17 MiB)") {
			t.Error(err)
		}
	}
}

func nested(levels int) string { return strings.Repeat("[", levels) + strings.Repeat("]", levels) }

// TestConformance_OnlyTheVersionDiffers shows what the comparison of two servers leaves out.
func TestConformance_OnlyTheVersionDiffers(t *testing.T) {
	schema, other := conformanceCase{Path: "/v1/schema"}, conformanceCase{Path: "/v1/info"}
	isSame := func(c conformanceCase, a, b string) bool {
		return c.withoutVersion(caseAnswer{body: a}).body == c.withoutVersion(caseAnswer{body: b}).body
	}
	const first = `{"version":"5f2c","zone":"UTC","collections":[]}`
	if !isSame(schema, first, strings.Replace(first, "5f2c", "9e3f", 1)) {
		t.Error("the version of the schema counts")
	}
	for _, text := range []string{
		strings.Replace(first, "UTC", "GMT", 1), strings.Replace(first, "[]", `[{"name":"secrets"}]`, 1),
		strings.Replace(first, `"version":"5f2c",`, "", 1), strings.Replace(first, `"5f2c"`, `""`, 1),
	} {
		if isSame(schema, first, text) {
			t.Errorf("%s is the same as %s", text, first)
		}
	}
	if isSame(other, first, strings.Replace(first, "5f2c", "9e3f", 1)) {
		t.Error("the version of another answer does not count")
	}
}
