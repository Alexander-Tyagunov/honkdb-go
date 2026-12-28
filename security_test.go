package honkdb

import (
	"bytes"
	"context"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The names of the tests have the IDs of the rules in docs/security/rules.md.

const (
	markToken = "MARKTOKEN-0123456789"
	markValue = "MARKVALUE-9876543210"
	markID    = "0123456789abcdef0123456789abcdef"
)

// newClient makes a client for a server of a test. Its writes have no keys, because most tests look at one request.
func newClient(t *testing.T, address string, options ...Option) *Client {
	t.Helper()
	client, err := New(address, markToken, append([]Option{WithWriteKeys(false)}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func serve(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(echo(handler))
	t.Cleanup(server.Close)
	return server
}

func insertMark() []Change { return []Change{Insert("notes", Record{"text": markValue})} }

// noMarks looks for the token and the value in each form of an object.
func noMarks(t *testing.T, name string, object any) {
	t.Helper()
	texts := []string{}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		texts = append(texts, fmt.Sprintf(verb, object))
	}
	if text, err := json.Marshal(object); err == nil {
		texts = append(texts, string(text))
	}
	var binary bytes.Buffer
	_ = gob.NewEncoder(&binary).Encode(object)
	texts = append(texts, binary.String())
	for _, text := range texts {
		for _, mark := range []string{markToken, markValue} {
			if strings.Contains(text, mark) || strings.Contains(text, fmt.Sprintf("%x", mark)) {
				t.Errorf("%s shows %s: %s", name, mark, text)
			}
		}
	}
}

func checkError(t *testing.T, name string, err error, want Kind) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Errorf("%s: want %q, got %v", name, string(want), err)
	}
	for ; err != nil; err = errors.Unwrap(err) {
		noMarks(t, name, err)
	}
}

func TestSDK01_SDK08_Addresses(t *testing.T) {
	good := []string{
		"https://db.example.com", "https://db.example.com/", "https://db.example.com:7600", "https://[2001:db8::1]:1",
		"http://127.0.0.1:7600", "http://127.9.9.9", "http://[::1]:7600", "http://localhost:7600", "http://LOCALHOST:7600",
		"https://localhost", "https://localhost.",
	}
	for _, address := range good {
		if _, err := New(address, "x"); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
	bad := []string{
		"", "db.example.com", "ftp://127.0.0.1", "HTTPS//x", "https://", "https://:7600", "https:127.0.0.1",
		"http://db.example.com", "http://localhost.example.com", "http://127.0.0.1.example.com",
		"http://localhost.", "http://localhost.:7600", "http://a.localhost", "http://localhost.localdomain", "http://LOCALHOST.evil", "http://0.0.0.0", "http://[::]", "http://10.0.0.1",
		"http://[::ffff:127.0.0.1]", "http://127.1", "http://2130706433", "http://0x7f.0.0.1", "http://[::1%25lo0]",
		"https://" + markValue + "@db.example.com", "https://user:" + markValue + "@db.example.com",
		"https://@db.example.com", "http://127.0.0.1@evil.example.com", "http://evil.example.com#@127.0.0.1",
		"https://db.example.com?token=" + markValue, "https://db.example.com?", "https://db.example.com#" + markValue,
		"https://db.example.com/" + markValue, "https://db.example.com/..", "https://db.example.com:0",
		"https://db.example.com:65536", "https://db.example.com:x", "https://db_.example.com", "https://db.example.com\r\nX: y",
		"https://db%2eexample.com/%2e", "https://exa mple.com", "https://b\u00fccher.example",
	}
	for _, address := range bad {
		_, err := New(address, markToken)
		if err == nil {
			t.Errorf("%q was accepted", address)
			continue
		}
		checkError(t, address, err, ErrConfig)
		if len(address) > 12 && strings.Contains(err.Error(), address) {
			t.Errorf("the error shows the address: %v", err)
		}
	}
}

func TestSDK02_NameThatGivesAnotherAddress(t *testing.T) {
	// 192.0.2.1 is for documents, so nobody answers. Without the check, this ends with a timeout.
	client := newClient(t, "http://localhost:7600", WithConnectTimeout(time.Second))
	client.calls.host = "192.0.2.1:7600"
	_, err := client.Describe(t.Context())
	checkError(t, "another address", err, ErrConnection)
	if err == nil || !strings.Contains(err.Error(), "the name gives another one") {
		t.Errorf("the check did not run: %v", err)
	}
}

func TestSDK04_Redirect(t *testing.T) {
	second := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("the second server got a request") })
	for _, status := range []int{300, 301, 302, 303, 304, 307, 308} {
		server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", second.URL+"/v1/describe")
			w.WriteHeader(status)
		})
		client := newClient(t, server.URL)
		_, err := client.Describe(t.Context())
		checkError(t, "read", err, ErrProtocol)
		_, err = client.Write(t.Context(), insertMark(), nil)
		checkError(t, "write", err, ErrUnknownOutcome)
	}
}

func TestSDK06_SDK07_NoTokenOrValueInText(t *testing.T) {
	status := 400
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+markToken {
			t.Error("the token did not arrive")
		}
		w.Header().Set("Honk-Api-Version", "1")
		w.Header().Set("Honk-Request-Id", markID)
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"code":"some_code","detail":"%[1]s","message":"%[1]s %[2]s","hint":"%[1]s","start":2,"end":5,"position":3}}`,
			markValue, markToken)
	})
	// The server repeats its request ID, so each request needs a new connection.
	client := newClient(t, server.URL, WithReuseConnections(false))
	noMarks(t, "client", client)
	noMarks(t, "client in a struct", struct{ C *Client }{client})
	noMarks(t, "client in a private field", struct{ c *Client }{client})
	noMarks(t, "copy of the client", *client)
	kinds := map[int]Kind{
		400: ErrRequest, 401: ErrAuth, 403: ErrAuth, 404: ErrRequest, 409: ErrRequest, 413: ErrRequest,
		500: ErrServer, 507: ErrServer,
	}
	for code, kind := range kinds {
		status = code
		_, err := client.Query(t.Context(), Query{Text: markValue})
		checkError(t, "query", err, kind)
		noMarks(t, "wrapped error", fmt.Errorf("more: %w", err))
		noMarks(t, "error in a struct", struct{ E error }{err})
		noMarks(t, "error in a private field", struct{ e *Error }{err.(*Error)})
		var failed *Error
		if !errors.As(err, &failed) || failed.Status != code ||
			!strings.Contains(failed.ServerMessage(), markValue) || failed.ServerHint() != markValue {
			t.Errorf("%d: the accessors do not have the text", code)
		}
		if start, end, ok := failed.Span(); start != 2 || end != 5 || !ok || failed.Position() != 3 ||
			failed.Code != "some_code" || failed.RequestID != markID {
			t.Errorf("%d: wrong details", code)
		}
		_, err = client.Write(t.Context(), insertMark(), nil)
		checkError(t, "write", err, ErrUnknownOutcome)
		noMarks(t, "error of a write", err)
	}
	// JSON is for data that the caller asked for, so only fmt must hide it here.
	for _, object := range append(dataObjects(), insertMark(), []RecordChange{{After: State{Record: Record{"a": markValue}}}}) {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
			if text := fmt.Sprintf(verb, object); strings.Contains(text, markValue) ||
				strings.Contains(text, fmt.Sprint([]byte(markValue))) {
				t.Errorf("%T with %s shows the value: %s", object, verb, text)
			}
		}
	}
}

func TestSDK06_TraceOfTheCallerSeesNoToken(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) { answerText(w, "ok") })
	seen := false
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		WroteHeaderField: func(string, []string) { seen = true },
		Got1xxResponse:   func(int, textproto.MIMEHeader) error { return nil },
	})
	if _, err := newClient(t, server.URL).Describe(ctx); err != nil || seen {
		t.Errorf("the trace saw the headers: %t, %v", seen, err)
	}
}

func TestSDK09_Tokens(t *testing.T) {
	for _, token := range []string{
		"", " ", markToken + "\n", markToken + "\r\nX: y", "\x00" + markToken, markToken + " ", markToken + "\t",
		markToken + "\x7f", markToken + "\u00e9", strings.Repeat(markToken, 60),
	} {
		_, err := New("https://db.example.com", token)
		checkError(t, "token", err, ErrConfig)
	}
}

func TestSDK03_SDK10_PublicFunctions(t *testing.T) {
	// A new function must be looked at here: no option may turn a check off, and nothing may put a
	// value into the text of a query.
	want := strings.Fields(`AddFields AddedField.Format AddedField.LogValue Change.Fill Change.ReuseNames Change.RolesCanUse Client.Forget Client.Info Client.Recall Client.Remember Client.TryPattern ExpectFile
		Change.Ref Client.DryRunLoad Client.Export Client.Load Client.Schema Export.Close Export.Format Export.LogValue Export.Rows
		LoadCreate LoadDryRun.Format LoadDryRun.LogValue LoadReason LoadRefs.Format LoadRefs.Get LoadRefs.LogValue LoadRefs.MarshalJSON
		LoadResult.Format LoadResult.LogValue RecordRef.Format RecordRef.LogValue Ref Schema.Format Schema.LogValue SchemaCaller.Format
		SchemaCaller.LogValue SchemaCheck.Format SchemaCheck.LogValue SchemaCollection.Format SchemaCollection.LogValue
		SchemaComputed.Format SchemaComputed.LogValue SchemaField.Format SchemaField.LogValue
		ExpectNoFile ExpectedFile.Format ExpectedFile.LogValue Info.Format Info.LogValue RoleAccess.Any RoleAccess.Format
		RoleAccess.LogValue RoleAccess.MarshalJSON RoleAccess.Names SecondLink.Format SecondLink.LogValue ToldList.Format
		ToldList.Get ToldList.LogValue ToldList.MarshalJSON
		Appointment.String Backup.Format Backup.LogValue Change.Expect Change.Format Change.LogValue Choice Client.Backup Client.Close Client.Content Client.Describe
		Client.DownloadFile Client.DryRun Client.Edit Client.Format Client.Health Client.History Client.LogValue
		Client.Query Client.Ready Client.UploadFile Client.UploadFileExpecting Client.Write Content.Format Content.LogValue Date.String Decimal.Rat Decimal.String
		Defaults.Format Defaults.LogValue Delete DryRunResult.Format DryRunResult.LogValue Error.Error
		Error.Format Error.Is Error.LogValue Error.Position Error.ServerHint Error.ServerMessage Error.Span
		Error.Unwrap File.Format File.LogValue FileInfo.Format FileInfo.LogValue History.Format
		History.LogValue HistoryEntry.Format HistoryEntry.LogValue Insert Kind.Error Link Money New
		NewFile.Format NewFile.LogValue Operation Param.Format Param.LogValue ParseDate ParseDecimal
		Query.Format Query.LogValue Record.Format Record.LogValue RecordChange.Format RecordChange.LogValue
		RecordView.Appointment RecordView.Bool RecordView.Date RecordView.Decimal RecordView.Float RecordView.Format
		RecordView.Int RecordView.IsNull RecordView.Link RecordView.LogValue RecordView.Text RecordView.Time
		Forget Note.Format Note.LogValue NoteAbout NoteAlso NoteCites NoteLinks NotePinned NoteReason NoteRecord NoteReplaces NoteSource NoteSpace NoteUntil NoteVector
		PatternColumn.Format PatternColumn.LogValue PatternExample.Format PatternExample.LogValue PatternField PatternPart.Format
		PatternPart.LogValue PatternResult.Format PatternResult.LogValue PatternValues
		RecallAbout RecallFromOthers RecallIDs RecallLimit RecallMaxBytes RecallPinned RecallRecord RecallSpace RecallStep.Format RecallStep.LogValue RecallSteps RecallText RecallTopic RecallVector Vector.Format Vector.LogValue
		Recalled.Format Recalled.LogValue Remember SavedNote.Format SavedNote.LogValue
		RenameCollection RenameField Renamed.Format Renamed.LogValue
		Result.Format Result.LogValue Result.Records State.Format State.LogValue Stats.Format Stats.LogValue
		Undo Update WithConnectTimeout WithReuseConnections WithRootCAs WithTimeout WithWriteKeys WriteOptions.Format WriteOptions.LogValue
		WriteResult.Format WriteResult.LogValue`)
	var got []string
	for _, file := range sources(t) {
		if strings.HasSuffix(file, "_test.go") || !strings.HasSuffix(file, ".go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || !function.Name.IsExported() {
				continue
			}
			name := function.Name.Name
			if function.Recv != nil {
				owner := function.Recv.List[0].Type
				if star, ok := owner.(*ast.StarExpr); ok {
					owner = star.X
				}
				if generic, ok := owner.(*ast.IndexExpr); ok {
					owner = generic.X
				}
				// Nobody else can call a method of a type with a small letter.
				if !owner.(*ast.Ident).IsExported() {
					continue
				}
				name = owner.(*ast.Ident).Name + "." + name
			}
			got = append(got, name)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the public functions changed:\n got %v\nwant %v", got, want)
	}
}

func TestSDK11_PartsOfAnAddress(t *testing.T) {
	var got []string
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		got = []string{r.URL.EscapedPath(), q.Get("collection"), q.Get("field"), q.Get("id")}
		if len(q) != 3 {
			t.Errorf("the address has %v", q)
		}
		if r.Method == http.MethodPut {
			name, _ := url.PathUnescape(r.Header.Get("Honk-File-Name"))
			got = append(got, name)
			answerJSON(w, `{"committed":true,"change":null}`)
			return
		}
		w.Header().Set("Honk-Api-Version", "1")
		w.Header().Set("Content-Type", typeFile)
		w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''a%20b.txt")
	})
	client := newClient(t, server.URL)
	for _, name := range []string{
		"/", "..", ".", "a/../b", "a&id=9", "a#b", "a%2e%2e", "a?b", "a=b", "a;b", "a+b c", "\u00fc\u4e16", `"'\`,
	} {
		_, err := client.DownloadFile(t.Context(), FilePlace{name, 7, name})
		if want := []string{"/v1/file", name, name, "7"}; err != nil || !slices.Equal(got, want) {
			t.Errorf("%q arrived as %q, %v", name, got, err)
		}
	}
	name := "a&b=#%..\u00fc?.txt"
	_, err := client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: name})
	if err != nil || got[4] != name {
		t.Errorf("%q arrived as %q, %v", name, got, err)
	}
	got = nil
	for _, name := range []string{"", "a\nb", "a\r\nX: y", "a\x00", "a\x7f", "a\u0085", "\xff", strings.Repeat("a", 256)} {
		_, err := client.DownloadFile(t.Context(), FilePlace{name, 1, "f"})
		checkError(t, "collection", err, ErrRequest)
		_, err = client.DownloadFile(t.Context(), FilePlace{"c", 1, name})
		checkError(t, "field", err, ErrRequest)
		_, err = client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: name})
		checkError(t, "name", err, ErrRequest)
	}
	for _, name := range []string{"..", ".", "../a", `..\a`, "/etc/a", "C:a", " . ", "a\u202egnp.exe", "a\u200b"} {
		_, err = client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: name})
		checkError(t, "name that is a path", err, ErrRequest)
	}
	_, err = client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: "a", Type: "a\r\nb"})
	checkError(t, "type", err, ErrRequest)
	if got != nil {
		t.Error("a wrong name was sent")
	}
}

func TestSDK15_NameOfADownload(t *testing.T) {
	header := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Honk-Api-Version", "1")
		w.Header().Set("Content-Type", typeFile)
		w.Header().Set("Content-Disposition", header)
	})
	client := newClient(t, server.URL)
	for _, name := range []string{"..%2F..%2Fa", "%2Fetc%2Fpasswd", "..%5Ca", "C%3Aa", "..", "a%00b", "a%0Ab", "", "%FF", "a%", "a;b", "a\"", "a~"} {
		header = "attachment; filename*=UTF-8''" + name
		_, err := client.DownloadFile(t.Context(), FilePlace{"c", 1, "f"})
		checkError(t, name, err, ErrProtocol)
	}
	header = "attachment; filename*=UTF-8''%C3%BC%20a.txt"
	file, err := client.DownloadFile(t.Context(), FilePlace{"c", 1, "f"})
	if err != nil || file.Name != "\u00fc a.txt" {
		t.Errorf("got %v", err)
	}
}

func TestSDK18_OnlyOneHost(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) { answerText(w, "ok") })
	client := newClient(t, server.URL)
	dial := client.calls.http.DialContext
	var hosts []string
	client.calls.http.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		hosts = append(hosts, address)
		return dial(ctx, network, address)
	}
	for range 3 {
		if _, err := client.Describe(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if want := strings.TrimPrefix(server.URL, "http://"); !slices.Equal(hosts, []string{want}) {
		t.Errorf("connections to %v", hosts)
	}
}

// sources are all files of the module, without the folder of git.
func sources(t *testing.T) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(".", func(path string, entry os.DirEntry, err error) error {
		if path == ".git" && entry.IsDir() {
			return filepath.SkipDir
		}
		// In a worktree of git, .git is a file.
		if err == nil && !entry.IsDir() && path != ".git" {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestSDK17_BLD01_BLD06_FilesOfTheModule(t *testing.T) {
	want := strings.Fields(`.gitattributes .github/workflows/release.yml .gitignore CHANGELOG.md COMPATIBILITY.md LICENSE README.md SECURITY.md address.go
		caller.go caller_test.go check_test.go client.go conformance_test.go conn.go content.go contract_test.go decode.go docs/banner.webp docs/guide.md edit.go edit_server_test.go
		edit_test.go encode.go errors.go example_test.go export.go export_test.go files.go files_test.go go.mod held-tests.txt http_test.go ids_test.go info.go info_test.go keys.go
		keys_server_test.go keys_test.go late_test.go limits_test.go load.go load_test.go memory.go memory_test.go names.go names_test.go params.go pattern.go pattern_test.go proxy_test.go records.go rename.go rename_test.go review_test.go schema.go schema_test.go scripts/check.sh security_test.go
		server_test.go structure.go structure_test.go tls_test.go transport.go types.go values.go values_test.go view.go website_test.go`)
	// TestConformanceFiles looks at these: they are a copy, and their tokens are not real.
	files := slices.DeleteFunc(sources(t), func(name string) bool { return strings.HasPrefix(name, "conformance/") })
	slices.Sort(files)
	if !slices.Equal(files, want) {
		t.Errorf("the files changed: %v", files)
	}
	// In two parts, so this file does not have them.
	secrets := []string{"hnk" + "_", "PRIVATE " + "KEY-----", "/Use" + "rs/", "/ho" + "me/", "Bearer" + " ey"}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range secrets {
			if bytes.Contains(content, []byte(secret)) {
				t.Errorf("%s has %q", file, secret)
			}
		}
		if file == "go.mod" && bytes.Contains(content, []byte("require")) {
			t.Error("the module has a dependency")
		}
	}
}

func answerText(w http.ResponseWriter, text string) {
	w.Header().Set("Honk-Api-Version", "1")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(text))
}

var lastID atomic.Uint64

// answerJSON gives each answer a new ID, as the server does.
func answerJSON(w http.ResponseWriter, text string) {
	if w.Header().Get("Honk-Request-Id") == "" {
		w.Header().Set("Honk-Request-Id", fmt.Sprintf("%032x", lastID.Add(1)))
	}
	w.Header().Set("Honk-Api-Version", "1")
	w.Header().Set("Content-Type", typeJSON)
	_, _ = w.Write([]byte(text))
}

// dataObjects has one object of each type with data.
func dataObjects() []any {
	raw := json.RawMessage(`"` + markValue + `"`)
	state := State{Record: Record{"a": markValue}}
	return []any{
		Query{Text: markValue, Params: map[string]any{"a": markValue}}, Record{"a": markValue}, insertMark()[0],
		WriteOptions{markValue}, &WriteOptions{markValue}, NewFile{markValue, markValue, []byte(markValue)},
		File{Name: markValue, Content: []byte(markValue)}, FileInfo{Name: markValue}, Stats{Plan: markValue},
		Result{Rows: [][]any{{markValue}}}, &Result{Rows: [][]any{{markValue}}}, WriteResult{Triggers: raw},
		WriteResult{Defaults: []Defaults{{Record: Record{"a": markValue}}}}, Defaults{Record: Record{"a": markValue}}, state,
		Choice(markValue), Param{reason: markValue},
		DryRunResult{Triggers: raw}, RecordChange{Before: state},
		History{Changes: []HistoryEntry{{Reason: markValue}}}, HistoryEntry{Before: state},
		Backup{File: markValue}, &Backup{File: markValue},
		RecordView{map[string]viewValue{"a": {"string", markValue}}}, insertMark()[0].Expect(Record{"a": markValue}),
		FileInfo{SHA256: markValue}, File{SHA256: markValue}, ExpectFile(markValue), struct{ e ExpectedFile }{ExpectFile(markValue)},
		AddFields(markValue, []map[string]any{{"name": markValue}}).Fill(Record{"a": markValue}),
		AddedField{Field: markValue, VisibleToRoles: RoleAccess{true, true, true, []string{markValue}}},
		RoleAccess{true, true, true, []string{markValue}}, SecondLink{Use: markValue}, Info{Version: markValue},
		ToldList[SecondLink]{[]SecondLink{{Use: markValue}}, true}, Remember(markValue, markValue, NoteAbout(markValue)),
		noteMark(), RecallStep{Record: markValue}, Recalled{Steps: []RecallStep{{Record: markValue}}}, NoteCites(markValue),
		Content{Answer: raw, Next: map[string]any{"a": raw}}, &Content{Answer: raw}, ToldList[json.RawMessage]{[]json.RawMessage{raw}, true}, Recalled{Notes: []Note{noteMark()}}, NoteAbout(markValue), RecallAbout(markValue),
		Vector{markValue, []float32{1}}, Remember("a", "b", NoteVector(Vector{markValue, []float32{1}})),
		RecordRef{markValue}, Insert("notes", nil).Ref(markValue), LoadCreate(map[string]any{"name": markValue}), LoadReason(markValue),
		LoadRefs{map[string]int64{markValue: 1}, true}, LoadResult{Refs: LoadRefs{map[string]int64{markValue: 1}, true}},
		LoadDryRun{RolesChanged: ToldList[string]{[]string{markValue}, true}}, &Export{Columns: []string{markValue}},
		schemaMark(), schemaMark().Caller, schemaMark().Collections[0], schemaMark().Collections[0].Fields[0],
		schemaMark().Collections[0].Computed[0], schemaMark().Collections[0].Checks[0],
		patternMark(), *patternMark().Column, patternMark().Column.Examples[0], patternMark().Parts[0],
		PatternValues(markValue), PatternField(markValue, markValue),
		WriteResult{Other: map[string]json.RawMessage{"a": raw}}, DryRunResult{Other: map[string]json.RawMessage{"a": raw}},
	}
}
