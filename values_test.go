package lobsterdb

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDecimal(t *testing.T) {
	for text, want := range map[string]string{
		"0": "0", "-0": "0", "0.000": "0", "1": "1", "-1.50": "-1.5", "007.1": "7.1", "0.000000001": "0.000000001",
		"17014118346046923173168730371.884105727": "17014118346046923173168730371.884105727",
	} {
		got, err := ParseDecimal(text)
		if err != nil || got.String() != want {
			t.Errorf("%s gave %s, %v", text, got, err)
		}
	}
	for _, text := range []string{"", "-", ".", "1.", ".5", "+1", "1e3", " 1", "1,5", "NaN", "0x1", "--1", "1.0000000001", strings.Repeat("1", 30), "\u0661"} {
		if got, err := ParseDecimal(text); err == nil {
			t.Errorf("%q gave %s", text, got)
		}
	}
	if (Decimal{}).String() != "0" || (Decimal{}).Rat().Sign() != 0 {
		t.Error("the zero value is not 0")
	}
	half, _ := ParseDecimal("0.50")
	if f, _ := half.Rat().Float64(); f != 0.5 {
		t.Errorf("got %v", f)
	}
}

func TestEncode(t *testing.T) {
	price, _ := ParseDecimal("0.10")
	record := Record{
		"a": nil, "b": true, "c": `"; drop | $x`, "d": int64(math.MaxInt64), "e": 0.1, "f": price,
		"g": Date{2026, 1, 31}, "h": time.Date(2026, 1, 2, 3, 4, 5, 678901999, time.FixedZone("", 3600)),
		"i": Appointment{"2027-05-03T09:00", "Europe/Paris"}, "j": json.RawMessage(`{"x":[1]}`),
		"k": NewFile{Name: "a.txt", Content: []byte("hi")}, "l": NewFile{Name: "b", Type: "text/plain"},
	}
	encoded, err := encodeChange(Insert("t", record))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(encoded)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"collection":"t","op":"insert","record":{"a":null,"b":true,"c":"\"; drop | $x","d":9223372036854775807,` +
		`"e":0.1,"f":"0.1","g":"2026-01-31","h":"2026-01-02T02:04:05.678901Z","i":"2027-05-03T09:00:00[Europe/Paris]",` +
		`"j":{"x":[1]},"k":{"content":"aGk=","name":"a.txt"},"l":{"content":"","name":"b","type":"text/plain"}}}`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestEncodeRefuses(t *testing.T) {
	deep := any("x")
	for range maxRequestDepth + 5 {
		deep = []any{deep}
	}
	for name, value := range map[string]any{
		"NaN": math.NaN(), "infinite": math.Inf(1), "large integer": uint64(math.MaxInt64 + 1), "bytes": []byte(markValue),
		"struct": struct{ A string }{markValue}, "pointer": &Date{}, "zero date": Date{}, "wrong date": Date{2026, 2, 30},
		"large year": time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC), "wrong JSON": json.RawMessage(`{"a":` + markValue),
		"two JSON values": json.RawMessage("1 2"), "no JSON": json.RawMessage(nil), "many levels": deep,
		"name twice": json.RawMessage(`[{"a":1,"\u0061":2}]`), "name twice inside": json.RawMessage(` {"b":[1,{"a":{},"a":{}}]}`),
		"path": NewFile{Name: "../" + markValue}, "typed text": Kind(markValue),
	} {
		_, err := encodeChange(Insert("t", Record{"a": value}))
		checkError(t, name, err, ErrRequest)
	}
	for name, change := range map[string]Change{
		"empty": {}, "op": Operation("insert", map[string]any{"op": "purge"}), "id": Delete("t", 0), "undo": Undo(-1),
	} {
		_, err := encodeChange(change)
		checkError(t, name, err, ErrRequest)
	}
	client := newClient(t, "http://127.0.0.1:1")
	// The request adds four levels: itself, the list of changes, the change and the record.
	inside := json.RawMessage(strings.Repeat("[", maxRequestDepth-3) + strings.Repeat("]", maxRequestDepth-3))
	_, err := client.Write(t.Context(), []Change{Insert("t", Record{"a": inside})}, nil)
	checkError(t, "levels of the request", err, ErrRequest)
	_, err = client.Write(t.Context(), []Change{Insert("t", Record{"a": inside[1 : len(inside)-1]})}, nil)
	checkError(t, "one level less", err, ErrConnection)
	for name, change := range map[string]Change{
		"value": Insert("t", Record{"a": "\xff"}), "name": Insert("t", Record{"\xff": 1}),
		"JSON": Insert("t", Record{"a": json.RawMessage("\"\xff\"")}), "collection": Insert("\xff", nil),
	} {
		_, err := client.Write(t.Context(), []Change{change}, nil)
		checkError(t, name, err, ErrRequest)
	}
}

func TestDecodeEachType(t *testing.T) {
	const answer = `{"columns":["a","b","c","d","e","f","g","h","i","j","k","l","m","n"],
		"types":["int","link x","float","decimal","money EUR","bool","string","choice","date","timestamp","appointment","file","json","new"],
		"rows":[["9223372036854775807","2",100000000000000000000,"0.123456789","12.50",true,"a\n\u00fc","b","2026-01-31",
		"2026-01-02T02:04:05.678901Z","2027-05-03T09:00[Europe/Paris]",{"name":"a","type":"b","size":3},{"x":1},[1]],
		[null,null,null,null,null,null,null,null,null,null,null,null,null,null]],
		"stats":{"plan":"p","rows":2,"scanned":5,"truncated":true,"elapsed_us":7}}`
	result, err := decodeResult([]byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	want := []any{
		int64(math.MaxInt64), int64(2), 1e20, Decimal{"0.123456789"}, Decimal{"12.5"}, true, "a\n\u00fc", "b", Date{2026, 1, 31},
		time.Date(2026, 1, 2, 2, 4, 5, 678901000, time.UTC), Appointment{"2027-05-03T09:00", "Europe/Paris"},
		FileInfo{"a", "b", 3, ""}, json.RawMessage(`{"x":1}`), json.RawMessage("[1]"),
	}
	if !reflect.DeepEqual(result.Rows[0], want) || !reflect.DeepEqual(result.Rows[1], make([]any, len(want))) {
		t.Errorf("got %#v", result.Rows[0])
	}
	if result.Stats != (Stats{"p", 2, 5, true, 7 * time.Microsecond}) {
		t.Error("wrong stats")
	}
	records, err := result.Records()
	if err != nil || len(records) != 2 || records[0]["b"] != int64(2) {
		t.Errorf("records: %v", err)
	}
	result.Columns[1] = "a"
	_, err = result.Records()
	checkError(t, "two equal names", err, ErrRequest)
}

func TestDecodeRefuses(t *testing.T) {
	for kind, values := range map[string][]string{
		"int": {"1", "true", `"1.0"`, `"1e3"`, `"9223372036854775808"`, `"+1"`, `""`, `"-"`, `" 1"`}, "float": {"1e999", `"1"`, "{}"},
		"money EUR": {"1.5", "1"}, "link c": {"1"}, "decimal": {"1", `"1e3"`, `"0.1234567891"`}, "bool": {"1", `"true"`}, "string": {"1", "{}", "[]"},
		"date": {`"2026-02-30"`, "1", `"x"`}, "timestamp": {`"2026-01-01"`, "1"}, "appointment": {`"x"`, `"[a]"`, `"a[]"`},
		"file": {"1", `{"size":-1}`, `{"size":"1"}`},
	} {
		for _, value := range values {
			_, err := decodeResult([]byte(`{"columns":["a"],"types":["` + kind + `"],"rows":[[` + value +
				`]],"stats":{"rows":1,"truncated":false}}`))
			checkError(t, kind+" "+value, err, ErrProtocol)
		}
	}
	for _, rows := range []string{"[[1,2]]", "[[]]", "[null]"} {
		_, err := decodeResult([]byte(`{"columns":["a"],"types":["int"],"rows":` + rows + `,"stats":{"rows":1,"truncated":false}}`))
		checkError(t, rows, err, ErrProtocol)
	}
}

func FuzzDecodeResult(f *testing.F) {
	f.Add([]byte(`{"columns":["a"],"types":["string"],"rows":[["\u00fc"]],"stats":{"rows":1,"truncated":false}}`))
	f.Add([]byte(`{"columns":["a"],"types":["file"],"rows":[[{}]],"stats":{"rows":1,"truncated":false}}`))
	f.Add([]byte(`{"columns":["a"],"types":["int"],"rows":[["-1"]],"stats":{"rows":1,"truncated":false}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		result, err := decodeResult(data)
		if err != nil {
			checkError(t, "result", err, ErrProtocol)
			return
		}
		for _, row := range result.Rows {
			if len(row) != len(result.Columns) || len(row) != len(result.Types) {
				t.Error("a row has the wrong width")
			}
		}
	})
}

func FuzzRecords(f *testing.F) {
	f.Add([]byte(`{"a":{"b":"money EUR"}}`), []byte(`[{"collection":"a","id":"1","before":null,"after":{"b":"1.5","c\\n":[{}]}}]`))
	f.Add([]byte(`{}`), []byte(` [ { "collection" : "a" , "id" : "1" , "before" : "purged" , "after" : { } } ] `))
	f.Fuzz(func(_ *testing.T, types, records []byte) {
		if !json.Valid(types) || !json.Valid(records) {
			return
		}
		reader, ok := newRecordReader(types, newFieldLimit())
		if ok {
			_, _ = list(records, newLimit("records", maxEntries), reader.change)
			_, _ = list(records, newLimit("records", maxEntries), reader.defaults)
			_, _ = reader.entry("a", records)
		}
	})
}
