package lobsterdb

import (
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func patternMark() PatternResult {
	example := PatternExample{Value: markValue}
	column := PatternColumn{Examples: []PatternExample{example}, Condition: markValue}
	return PatternResult{Parts: []PatternPart{{Text: markValue}}, Column: &column}
}

func TestPattern_Requests(t *testing.T) {
	sent := ""
	client := newClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent = r.URL.Path + " " + string(body)
		answerJSON(w, `{"parts":[],"values":[]}`)
	}).URL)
	for want, options := range map[string][]PatternOption{
		`{"pattern":"\\d"}`: nil, `{"pattern":"\\d","values":[]}`: {PatternValues()},
	} {
		if got, err := client.TryPattern(t.Context(), `\d`, options...); err != nil || sent != "/v1/pattern "+want || got.Column != nil {
			t.Errorf("sent %s, %v", sent, err)
		}
	}
	sent = ""
	for _, option := range []PatternOption{PatternField("", "a"), PatternField("a", " "), PatternField("", "")} {
		_, err := client.TryPattern(t.Context(), "a", option)
		checkError(t, "a lost name", err, ErrRequest)
	}
	_, err := client.TryPattern(t.Context(), "a", PatternValues("\xff"))
	checkError(t, "a text that is not UTF-8", err, ErrRequest)
	if sent != "" {
		t.Errorf("a wrong request was sent: %s", sent)
	}
}

func TestPattern_Answers(t *testing.T) {
	answer := ""
	client := newClient(t, serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, answer) }).URL)
	const (
		parts  = `{"start":0,"end":2,"level":1,"text":"b","new":1}`
		values = `{"fits":true},{"fits":false},{"fits":false,"stops_at":4}`
		column = `{"fits":1,"breaks":2,"empty":3,"examples":[{"id":"5","value":"c","cut":true,"fits":false,"stops_at":300}],"condition":"d"}`
		good   = `{"parts":[` + parts + `],"values":[` + values + `],"column":` + column + `}`
	)
	try := func(options ...PatternOption) (*PatternResult, error) {
		return client.TryPattern(t.Context(), "é", append(options, PatternValues("a", "b", "éé"))...)
	}
	field, at, far := PatternField("a", "b"), int64(4), int64(300)
	answer = good
	got, err := try(field)
	if err != nil {
		t.Fatal(err)
	}
	want := PatternResult{[]PatternPart{{0, 2, 1, "b"}}, []PatternFit{{Fits: true}, {}, {StopsAt: &at}},
		&PatternColumn{1, 2, 3, []PatternExample{{5, "c", true, PatternFit{StopsAt: &far}}}, "d"}, got.RequestID}
	if !reflect.DeepEqual(*got, want) {
		t.Error("the result is wrong")
	}
	_, err = try()
	checkError(t, "a field without a question", err, ErrProtocol)
	for _, part := range [][2]string{
		{`,"column":` + column, ""}, {column, "null"}, {parts, "1"}, {`"parts":[` + parts + `],`, ""}, {`"start":0`, `"start":-1`},
		{`"start":0`, `"start":3`}, {`"end":2`, `"end":3`}, {`"level":1,`, ""}, {`"text":"b"`, `"text":null`}, {values, `{"fits":true}`},
		{values, values + `,{"fits":true}`}, {`{"fits":true}`, `{}`}, {`{"fits":true}`, `{"fits":true,"stops_at":0}`},
		{`"stops_at":4`, `"stops_at":5`}, {`"stops_at":4`, `"stops_at":-1`}, {`"stops_at":4`, `"stops_at":null`},
		{`"stops_at":4`, `"stops_at":"4"`}, {`"stops_at":4`, `"Stops_at":4`}, {`"breaks":2,`, ""}, {`"empty":3`, `"empty":-3`},
		{`"id":"5"`, `"id":"0"`}, {`"cut":true,`, ""}, {`"value":"c",`, ""}, {`,"condition":"d"`, ""}, {`"examples":[`, `"more":[`},
	} {
		if answer = strings.Replace(good, part[0], part[1], 1); answer == good {
			t.Fatalf("%s is not in the answer", part[0])
		}
		_, err := try(field)
		checkError(t, part[1]+" and not "+part[0], err, ErrProtocol)
	}
}
