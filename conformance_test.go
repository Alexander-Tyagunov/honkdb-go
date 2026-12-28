package honkdb

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The cases come from the repository of HonkDB, and conformance/cases/README.md has their form.
const casesFolder = "conformance/cases"

type conformanceCase struct {
	Name, Method, Path, Token string
	JSON                      json.RawMessage
	Parts                     []any
	Headers                   [][2]*string
	Raw                       bool
	Signed                    bool
	Times                     int
	Answer                    struct {
		Status  int
		Code    string
		JSON    any
		Has     any
		Lacks   []string
		Headers map[string]any
		Text    *string
		SameAs  string `json:"same_as"`
	}
}

type conformanceFile struct {
	Cases   []conformanceCase
	Options []string
	Other   []any
}

// readStrict refuses a member that this runner does not know, because a case would be weaker without it.
func readStrict(t *testing.T, name string, into any) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(casesFolder, name))
	if err != nil {
		t.Fatal(err)
	}
	reader := json.NewDecoder(bytes.NewReader(content))
	reader.DisallowUnknownFields()
	reader.UseNumber()
	if err := reader.Decode(into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// TestConformanceFiles finds a changed, missing or new file in the copy.
func TestConformanceFiles(t *testing.T) {
	source, err := os.ReadFile("conformance/SOURCE")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(source), "\n"), "\n")
	if commit, ok := strings.CutPrefix(lines[0], "commit "); !ok || len(commit) != 64 {
		t.Error("SOURCE has no complete commit")
	}
	want := []string{"conformance/SOURCE"}
	for _, line := range lines[1:] {
		sum, name, _ := strings.Cut(line, "  ")
		name = "conformance/" + name
		want = append(want, name)
		content, err := os.ReadFile(name)
		if err != nil {
			t.Error(err)
		} else if got := fmt.Sprintf("%x", sha256.Sum256(content)); got != sum {
			t.Errorf("%s changed", name)
		}
	}
	got := slices.DeleteFunc(sources(t), func(name string) bool { return !strings.HasPrefix(name, "conformance/") })
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("files: %v", got)
	}
}

type caseServer struct {
	*realServer
	tokens  map[string]string
	people  map[string]*person
	clients map[string]*Client
}

func startCaseServer(t *testing.T, options []string, more []any) *caseServer {
	t.Helper()
	bin := os.Getenv("HONK_BIN")
	if bin == "" {
		t.Skip("HONK_BIN is not set")
	}
	var setup struct {
		Options   []string
		Changes   []any
		Tokens    map[string]string
		People    []string
		Knowledge map[string]string
	}
	readStrict(t, "setup.json", &setup)
	server := &caseServer{
		&realServer{database: filepath.Join(t.TempDir(), "test.honk"), bin: bin},
		map[string]string{}, map[string]*person{}, map[string]*Client{},
	}
	server.run(t, "new", server.database)
	body, err := json.Marshal(map[string]any{"changes": append(setup.Changes, more...)})
	if err != nil {
		t.Fatal(err)
	}
	changes := filepath.Join(filepath.Dir(server.database), "setup.json")
	if err := os.WriteFile(changes, body, 0o600); err != nil {
		t.Fatal(err)
	}
	server.run(t, "schema", "apply", server.database, "--file", changes)
	server.start(t, append(setup.Options, options...)...)
	for name, role := range setup.Tokens {
		notes := cmp.Or(setup.Knowledge[name], "none")
		if slices.Contains(setup.People, name) {
			server.people[name] = server.join(t, name, role, notes)
			server.tokens[name] = server.people[name].token
		} else {
			server.tokens[name] = server.addUser(t, name, role, notes)
		}
		client, err := New("http://"+server.address, server.tokens[name])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		server.clients[name] = client
	}
	return server
}

type caseAnswer struct {
	status  int
	headers map[string]string
	body    string
}

// send writes the bytes itself, so it can also send the cases that no HTTP library sends.
func (s *caseServer) send(t *testing.T, c conformanceCase) caseAnswer {
	t.Helper()
	body := string(c.JSON)
	for _, part := range c.Parts {
		if text, ok := part.(string); ok {
			body += text
			continue
		}
		repeat := part.(map[string]any)
		times, _ := strconv.Atoi(repeat["times"].(json.Number).String())
		body += strings.Repeat(repeat["repeat"].(string), times)
	}
	_, port, _ := net.SplitHostPort(s.address)
	fill := func(text string) string {
		text = strings.ReplaceAll(text, "$PORT", port)
		for name, token := range s.tokens {
			text = strings.ReplaceAll(text, "$TOKEN("+name+")", token)
		}
		return text
	}
	method := c.Method
	if method == "" {
		method = "POST"
	}
	head := method + " " + fill(c.Path) + " HTTP/1.1\r\nConnection: close\r\n"
	if c.JSON != nil {
		head += "Content-Type: application/json\r\n"
	}
	if c.Token != "" {
		head += "Authorization: Bearer " + s.tokens[c.Token] + "\r\n"
	}
	if c.Signed {
		head += "Honk-Signature: " + s.sign(t, s.people[c.Token], c.Path, []byte(body)) + "\r\n"
	}
	for name, value := range map[string]string{"Host": s.address, "Content-Length": strconv.Itoa(len(body))} {
		if !slices.ContainsFunc(c.Headers, func(header [2]*string) bool { return *header[0] == name }) {
			head += name + ": " + value + "\r\n"
		}
	}
	for _, header := range c.Headers {
		if header[1] != nil {
			head += *header[0] + ": " + fill(*header[1]) + "\r\n"
		}
	}
	connection, err := net.Dial("tcp", s.address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	_ = connection.SetDeadline(time.Now().Add(40 * time.Second))
	// The server can answer before it has all of the body.
	_, _ = io.WriteString(connection, head+"\r\n"+body)
	response, err := http.ReadResponse(bufio.NewReader(connection), &http.Request{Method: method})
	if err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	content, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s: %v", c.Name, err)
	}
	got := caseAnswer{response.StatusCode, map[string]string{}, string(content)}
	for name, values := range response.Header {
		got.headers[strings.ToLower(name)] = strings.Join(values, " AND ")
	}
	return got
}

// fits compares with the marks $count, $text and $any. With isPart, objects can have more members.
func fits(want, got any, isPart bool) bool {
	switch want := want.(type) {
	case string:
		text, isText := got.(string)
		switch want {
		case "$any":
			return true
		case "$count":
			number, ok := got.(json.Number)
			return ok && isDigits(number.String())
		case "$text":
			return isText && text != ""
		}
		return isText && text == want
	case map[string]any:
		object, ok := got.(map[string]any)
		if !ok || !isPart && len(want) != len(object) {
			return false
		}
		for name, value := range want {
			if other, ok := object[name]; !ok || !fits(value, other, isPart) {
				return false
			}
		}
		return true
	case []any:
		items, ok := got.([]any)
		return ok && slices.EqualFunc(want, items, func(a, b any) bool { return fits(a, b, isPart) })
	}
	if want, ok := want.(json.Number); ok {
		number, isNumber := got.(json.Number)
		return isNumber && isSameNumber(want.String(), number.String())
	}
	return reflect.DeepEqual(want, got)
}

// isSameNumber compares all digits. The server writes 1.7e308 without an exponent.
func isSameNumber(a, b string) bool {
	first, isFirst := new(big.Rat).SetString(a)
	second, isSecond := new(big.Rat).SetString(b)
	return isFirst && isSecond && first.Cmp(second) == 0
}

func hasPath(value any, path string) bool {
	for _, name := range strings.Split(path, ".") {
		if items, ok := value.([]any); ok {
			at, err := strconv.Atoi(name)
			if err != nil || at >= len(items) {
				return false
			}
			value = items[at]
			continue
		}
		object, _ := value.(map[string]any)
		member, ok := object[name]
		if !ok {
			return false
		}
		value = member
	}
	return true
}

// problems tells what is wrong with an answer.
func (c conformanceCase) problems(got caseAnswer) []string {
	var found []string
	check := func(isRight bool, what string) {
		if !isRight {
			found = append(found, what)
		}
	}
	want := c.Answer
	check(want.Status == got.status, "status")
	for name, value := range map[string]string{
		"cache-control": "no-store", "x-content-type-options": "nosniff", "honk-api-version": "1",
	} {
		check(got.headers[name] == value, "header "+name)
	}
	id := got.headers["honk-request-id"]
	check(len(id) == 32 && strings.Trim(id, "0123456789abcdef") == "", "header honk-request-id")
	for name := range got.headers {
		check(!strings.HasPrefix(name, "access-control"), "a CORS header")
	}
	var body any
	reader := json.NewDecoder(strings.NewReader(got.body))
	reader.UseNumber()
	_ = reader.Decode(&body)
	if got.status >= 400 {
		object, _ := body.(map[string]any)
		failed, _ := object["error"].(map[string]any)
		check(len(object) == 1 && failed["message"] != nil, "the form of the error")
		for name := range failed {
			check(slices.Contains([]string{"code", "message", "hint", "start", "end", "position", "detail"}, name), name)
		}
		check(want.Code == "" || failed["code"] == want.Code, "code")
	}
	check(want.JSON == nil || fits(want.JSON, body, false), "json")
	check(want.Has == nil || fits(want.Has, body, true), "has")
	check(want.Text == nil || *want.Text == got.body, "text")
	for _, path := range want.Lacks {
		check(!hasPath(body, path), "it has "+path)
	}
	for name, value := range want.Headers {
		text, ok := got.headers[name]
		check(value == nil && !ok || value != nil && ok && fits(value, text, false), "header "+name)
	}
	return found
}

// stable leaves out what is different each time.
func (a caseAnswer) stable() caseAnswer {
	a.headers = maps.Clone(a.headers)
	delete(a.headers, "date")
	delete(a.headers, "honk-request-id")
	return a
}

// withoutVersion is for the answers of two servers. Each server has another version of the schema for a role.
func (c conformanceCase) withoutVersion(got caseAnswer) caseAnswer {
	var body struct{ Version string }
	if strings.HasPrefix(c.Path, "/v1/schema") && json.Unmarshal([]byte(got.body), &body) == nil && body.Version != "" {
		got.body = strings.Replace(got.body, `"`+body.Version+`"`, `"$version"`, 1)
	}
	return got.stable()
}

// withoutID puts a mark in place of the id that the case sent. An error can repeat it.
func (c conformanceCase) withoutID(got caseAnswer) caseAnswer {
	var body struct{ Changes []struct{ ID any } }
	id := ""
	if json.Unmarshal(c.JSON, &body) == nil && len(body.Changes) > 0 {
		id, _ = body.Changes[0].ID.(string)
	}
	if _, after, ok := strings.Cut(c.Path, "id="); ok && id == "" {
		id, _, _ = strings.Cut(after, "&")
	}
	if len(c.Parts) > 0 && id == "" {
		text, _ := c.Parts[0].(string)
		if at := strings.LastIndex(text, `"id": "`); at >= 0 {
			id, _, _ = strings.Cut(text[at+len(`"id": "`):], `"`)
		}
	}
	if id != "" {
		got.body = strings.NewReplacer("record "+id, "record $id", "orders "+id, "orders $id").Replace(got.body)
	}
	return got
}

// plain makes a value for the client from one of a case.
func plain(value any) any {
	switch value := value.(type) {
	case json.Number:
		if number, err := value.Int64(); err == nil {
			return number
		}
		number, _ := value.Float64()
		return number
	case map[string]any:
		object := map[string]any{}
		for name, member := range value {
			object[name] = plain(member)
		}
		return object
	case []any:
		items := make([]any, len(value))
		for i, item := range value {
			items[i] = plain(item)
		}
		return items
	}
	return value
}

// callLoad sends a load whose lines are objects that the client can make.
func (s *caseServer) callLoad(ctx context.Context, client *Client, c conformanceCase) (rows int, err error, ok bool) {
	text, isText := c.Parts[0].(string)
	if len(c.Parts) != 1 || !isText || len(c.Headers) > 0 {
		return 0, nil, false
	}
	var changes []Change
	var options []LoadOption
	isDryRun := false
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		reader := json.NewDecoder(strings.NewReader(line))
		reader.UseNumber()
		var members map[string]any
		if !hasUniqueNames([]byte(line)) || reader.Decode(&members) != nil {
			return 0, nil, false
		}
		members, _ = plain(members).(map[string]any)
		op, isChange := members["op"].(string)
		if isChange != (i > 0) {
			return 0, nil, false
		}
		if isChange {
			delete(members, "op")
			changes = append(changes, Operation(op, members))
			continue
		}
		for name, value := range members {
			switch name {
			case "dry_run":
				isDryRun = value.(bool)
			case "reason":
				options = append(options, LoadReason(value.(string)))
			case "create":
				options = append(options, LoadCreate(value.(map[string]any)))
			default:
				return 0, nil, false
			}
		}
	}
	if isDryRun {
		_, err = client.DryRunLoad(ctx, changes, options...)
	} else {
		_, err = client.Load(ctx, changes, options...)
	}
	return 0, err, true
}

// callClient sends the request of a case with the public methods of the client. It returns false for a request that they
// cannot make, such as one with an unknown member.
func (s *caseServer) callClient(ctx context.Context, c conformanceCase) (rows int, err error, ok bool) {
	client := s.clients[c.Token]
	if client == nil || c.Raw || c.Signed || c.Times > 1 {
		return 0, nil, false
	}
	address, err := url.Parse(c.Path)
	if err != nil {
		return 0, nil, false
	}
	var body map[string]any
	if c.JSON != nil {
		reader := json.NewDecoder(bytes.NewReader(c.JSON))
		reader.UseNumber()
		if reader.Decode(&body) != nil {
			return 0, nil, false
		}
		body, _ = plain(body).(map[string]any)
	}
	only := func(names ...string) bool {
		for name := range body {
			if !slices.Contains(names, name) {
				return false
			}
		}
		return len(c.Parts) == 0 && len(c.Headers) == 0
	}
	switch c.Method + " " + address.Path {
	case " /v1/query":
		if !only("query", "params", "max_rows") {
			return 0, nil, false
		}
		params, _ := body["params"].(map[string]any)
		for _, value := range params {
			// The client writes the type of a value itself, also for each float64.
			items, isList := value.([]any)
			if !isList {
				items = []any{value}
			}
			for _, item := range items {
				switch item.(type) {
				case map[string]any, float64:
					return 0, nil, false
				}
			}
		}
		most, _ := body["max_rows"].(int64)
		result, err := client.Query(ctx, Query{Text: body["query"].(string), Params: params, MaxRows: int(most)})
		if err != nil {
			return 0, err, true
		}
		return len(result.Rows), nil, true
	case " /v1/write":
		if !only("changes", "dry_run") {
			return 0, nil, false
		}
		var changes []Change
		for _, change := range body["changes"].([]any) {
			members := change.(map[string]any)
			operation := members["op"].(string)
			delete(members, "op")
			changes = append(changes, Operation(operation, members))
		}
		if body["dry_run"] == true {
			_, err = client.DryRun(ctx, changes, nil)
		} else {
			_, err = client.Write(ctx, changes, nil)
		}
		return 0, err, true
	case " /v1/recall":
		if !only("text", "topic", "about", "space", "pinned", "from_others", "limit", "max_bytes", "vector",
			"record", "ids", "steps") {
			return 0, nil, false
		}
		var options []RecallOption
		for name, value := range body {
			if value == nil {
				return 0, nil, false
			}
			options = append(options, recallPart(name, value))
		}
		_, err = client.Recall(ctx, options...)
		return 0, err, true
	case " /v1/pattern":
		if !only("pattern", "values", "column") {
			return 0, nil, false
		}
		var options []PatternOption
		if values, hasValues := body["values"].([]any); hasValues {
			options = append(options, func(request map[string]any) { request["values"] = values })
		}
		if column, hasColumn := body["column"].(map[string]any); hasColumn {
			options = append(options, PatternField(column["collection"].(string), column["field"].(string)))
		}
		_, err = client.TryPattern(ctx, body["pattern"].(string), options...)
		return 0, err, true
	case "GET /v1/schema":
		_, err = client.Schema(ctx)
		return 0, err, true
	case " /v1/export":
		if !only("query", "params", "zone") {
			return 0, nil, false
		}
		params, _ := body["params"].(map[string]any)
		zone, _ := body["zone"].(string)
		export, err := client.Export(ctx, Query{Text: body["query"].(string), Params: params, Zone: zone})
		if err != nil {
			return 0, err, true
		}
		for _, failed := range export.Rows() {
			if failed != nil {
				return rows, failed, true
			}
			rows++
		}
		return rows, nil, true
	case " /v1/load":
		return s.callLoad(ctx, client, c)
	case " /v1/history":
		number, _ := body["limit"].(int64)
		if !only("limit", "collection", "id") || body["limit"] != nil && number == 0 {
			return 0, nil, false
		}
		collection, _ := body["collection"].(string)
		text, hasID := body["id"].(string)
		if hasID && !isRecordID(text) {
			return 0, nil, false // The client has a number here, which has no other text.
		}
		id, _ := strconv.ParseInt(text, 10, 64)
		_, err = client.History(ctx, HistoryRequest{Collection: collection, ID: id, Limit: int(number)})
		return 0, err, true
	case " /v1/backup":
		_, err = client.Backup(ctx)
		return 0, err, true
	case "GET /healthz":
		return 0, client.Health(ctx), len(c.Headers) == 0
	case "GET /v1/file", "PUT /v1/file":
		query := address.Query()
		id, _ := strconv.ParseInt(query.Get("id"), 10, 64)
		place := FilePlace{query.Get("collection"), id, query.Get("field")}
		mode, isCompared := query.Get("expected"), len(query["expected"]) == 1
		delete(query, "expected")
		if len(query) != 3 || len(query["id"]) != 1 || !isRecordID(query.Get("id")) || isCompared && c.Method == "GET" {
			return 0, nil, false
		}
		if c.Method == "GET" {
			if len(c.Headers) > 0 {
				return 0, nil, false
			}
			_, err = client.DownloadFile(ctx, place)
			return 0, err, true
		}
		file := NewFile{Content: []byte(c.Parts[0].(string))}
		var hash *string
		for _, header := range c.Headers {
			switch *header[0] {
			case "Honk-File-Expected":
				hash = header[1]
			case "Honk-File-Name":
				file.Name, _ = url.PathUnescape(*header[1])
			case "Content-Type":
				file.Type = *header[1]
			}
		}
		if !isNewFileName(file.Name) {
			return 0, nil, false
		}
		switch {
		case mode == "null" && hash == nil:
			_, err = client.UploadFileExpecting(ctx, place, file, ExpectNoFile())
		case mode == "sha256" && hash != nil:
			_, err = client.UploadFileExpecting(ctx, place, file, ExpectFile(*hash))
		case !isCompared && hash == nil:
			_, err = client.UploadFile(ctx, place, file)
		default:
			return 0, nil, false
		}
		return 0, err, true
	case "GET /v1/info":
		_, err = client.Info(ctx)
		return 0, err, len(c.Headers) == 0
	}
	return 0, nil, false
}

func isRecordID(text string) bool {
	id, err := strconv.ParseInt(text, 10, 64)
	return err == nil && id > 0 && strconv.FormatInt(id, 10) == text
}

// hasWrongID tells if a write has an id that no record can have. The client refuses it, and the server has several answers.
func (c conformanceCase) hasWrongID() bool {
	var body struct {
		Changes []struct {
			ID     any
			Record struct{ ID any }
		}
	}
	reader := json.NewDecoder(bytes.NewReader(c.JSON))
	reader.UseNumber()
	if reader.Decode(&body) != nil {
		return false
	}
	for _, change := range body.Changes {
		for _, id := range []any{change.ID, change.Record.ID} {
			if id != nil && !isRecordID(fmt.Sprint(id)) {
				return true
			}
		}
	}
	return false
}

// loadLines returns the changes of a load.
func (c conformanceCase) loadLines() (lines []map[string]any) {
	for _, part := range c.Parts {
		text, _ := part.(string)
		for line := range strings.SplitSeq(text, "\n") {
			var change map[string]any
			if json.Unmarshal([]byte(line), &change) == nil {
				lines = append(lines, change)
			}
		}
	}
	return lines
}

// hasEmptyExpected tells if a write has an expected without a value. The client refuses it before the server can.
func (c conformanceCase) hasEmptyExpected() bool {
	var body struct{ Changes []map[string]any }
	_ = json.Unmarshal(c.JSON, &body)
	for _, change := range append(body.Changes, c.loadLines()...) {
		if expected, isGiven := change["expected"]; isGiven {
			if values, ok := expected.(map[string]any); expected == nil || ok && len(values) == 0 {
				return true
			}
		}
	}
	return false
}

// isRefusedByClient tells about the other requests that the client refuses before the server can: a fill without a value
// or with a null, a hash of another form, a part of a note that is blank, and a forget without a version.
func (c conformanceCase) isRefusedByClient() bool {
	var body struct {
		Changes []map[string]any
		Space   *string
	}
	_ = json.Unmarshal(c.JSON, &body)
	if body.Space != nil && isBlank(*body.Space) {
		return true
	}
	for _, change := range body.Changes {
		if fill, isGiven := change["fill"]; isGiven && hasWrongFill(fill) {
			return true
		}
		for _, name := range []string{"also", "space", "source"} {
			if text, isText := change[name].(string); isText && isBlank(text) {
				return true
			}
		}
		if change["op"] == opForget && change["version"] == nil {
			return true
		}
	}
	return slices.ContainsFunc(c.Headers, func(header [2]*string) bool {
		return *header[0] == "Honk-File-Expected" && !isHash(*header[1])
	})
}

// clientProblem compares the result of the client with the answer that the case wants.
func (c conformanceCase) clientProblem(rows int, err error) string {
	var failed *Error
	errors.As(err, &failed)
	if c.Answer.Status == http.StatusOK {
		if err != nil {
			return fmt.Sprintf("the client failed: %v", err)
		}
		want, _ := c.Answer.Has.(map[string]any)
		if want == nil {
			want, _ = c.Answer.JSON.(map[string]any)
		}
		if list, ok := want["rows"].([]any); ok && len(list) != rows {
			return fmt.Sprintf("the client has %d rows", rows)
		}
		return ""
	}
	if failed == nil {
		return "the client has no error"
	}
	isRefusal := c.Answer.Status == http.StatusBadRequest && c.Answer.Code == "" || c.hasWrongID() || c.hasEmptyExpected() ||
		c.isRefusedByClient()
	if failed.Status == 0 && failed.Kind == ErrRequest && isRefusal {
		return "" // The client refused the request itself and sent nothing.
	}
	if failed.Status != c.Answer.Status || c.Answer.Code != "" && failed.Code != c.Answer.Code {
		return fmt.Sprintf("the client has the status %d and the code %q", failed.Status, failed.Code)
	}
	kind := kindOf(c.Answer.Status)
	switch c.Answer.Code {
	case codeChanged:
		kind = ErrRecordChanged
	case codeRoles:
		kind = ErrRolesCanUse
	case codeNote:
		kind = ErrNoteExists
	}
	if !errors.Is(err, kind) {
		return fmt.Sprintf("the client has the kind %v", failed.Kind)
	}
	return ""
}

// TestServer_Conformance sends each case as the file has it. A second server gets the same cases from the methods of the
// client, as far as they can make the request.
func TestServer_Conformance(t *testing.T) {
	t.Parallel()
	names, err := filepath.Glob(casesFolder + "/*.json")
	if err != nil || len(names) < 2 {
		t.Fatal("there are no cases")
	}
	var mu sync.Mutex
	found, passed, byClient := 0, 0, 0
	t.Run("files", func(t *testing.T) {
		for _, path := range names {
			name := filepath.Base(path)
			if name == "setup.json" {
				continue
			}
			t.Run(strings.TrimSuffix(name, ".json"), func(t *testing.T) {
				var file conformanceFile
				readStrict(t, name, &file)
				server, second := startCaseServer(t, file.Options, nil), startCaseServer(t, file.Options, nil)
				var other *caseServer
				if file.Other != nil {
					other = startCaseServer(t, file.Options, file.Other)
				}
				earlier := map[string]caseAnswer{}
				for _, c := range file.Cases {
					var got caseAnswer
					for range max(c.Times, 1) {
						got = server.send(t, c)
					}
					wrong := c.problems(got)
					same := c.withoutID(got.stable())
					if c.Answer.SameAs != "" && !reflect.DeepEqual(earlier[c.Answer.SameAs], same) {
						wrong = append(wrong, "it is not the same as "+c.Answer.SameAs)
					}
					if other != nil && !reflect.DeepEqual(c.withoutVersion(other.send(t, c)), c.withoutVersion(got)) {
						wrong = append(wrong, "hidden data changes the answer")
					}
					rows, err, isSent := second.callClient(t.Context(), c)
					if !isSent {
						second.send(t, c)
					} else if problem := c.clientProblem(rows, err); problem != "" {
						wrong = append(wrong, problem)
					}
					if _, isThere := earlier[c.Name]; isThere {
						t.Errorf("two cases have the name %s", c.Name)
					}
					earlier[c.Name] = same
					mu.Lock()
					found++
					if isSent {
						byClient++
					}
					if len(wrong) == 0 {
						passed++
					}
					mu.Unlock()
					if len(wrong) > 0 {
						t.Errorf("%s: %s\n%d %.500s", c.Name, strings.Join(wrong, "; "), got.status, got.body)
					}
				}
			})
		}
	})
	t.Logf("conformance cases: %d found, %d run, %d passed, %d of them also with the methods of the client",
		found, found, passed, byClient)
}

// TestConformanceCodes compares the codes after which a write saved nothing with x-known-codes in openapi.yaml. After
// "internal", the server does not know what it saved, and after "saved_answer_unavailable" the write is saved.
func TestConformanceCodes(t *testing.T) {
	contract, err := os.ReadFile("conformance/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(contract), "x-known-codes:\n")
	codes := []string{}
	for line := range strings.Lines(text) {
		status, list, _ := strings.Cut(strings.TrimSpace(line), ": [")
		list, isList := strings.CutSuffix(list, "]")
		if !isList || !strings.HasPrefix(status, `"`) {
			break
		}
		codes = append(codes, strings.Split(list, ", ")...)
	}
	want := append([]string{codeInternal, codeSaved}, knownCodes...)
	slices.Sort(codes)
	slices.Sort(want)
	if !slices.Equal(codes, want) {
		t.Errorf("openapi.yaml has %v, and the client %v", codes, want)
	}
}

// TestConformanceReads makes each call fail with an answer that asks for another try. The client can repeat only the calls
// that openapi.yaml marks as x-read.
func TestConformanceReads(t *testing.T) {
	t.Parallel()
	contract, err := os.ReadFile("conformance/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	isRead := map[string]bool{}
	path, method := "", ""
	for _, line := range strings.Split(string(contract), "\n") {
		text := strings.TrimSpace(line)
		switch indent := len(line) - len(strings.TrimLeft(line, " ")); {
		case indent == 2 && strings.HasPrefix(text, "/"):
			path = strings.TrimSuffix(text, ":")
		case indent == 4:
			method = strings.ToUpper(strings.TrimSuffix(text, ":"))
		case indent == 6 && strings.HasPrefix(text, "x-read: "):
			isRead[method+" "+path] = text == "x-read: true"
		}
	}
	if len(isRead) != 25 {
		t.Errorf("openapi.yaml has %d calls with x-read", len(isRead))
	}
	var mu sync.Mutex
	sent := []string{}
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Retry-After", "0")
		w.Header().Set("Honk-Api-Version", "1")
		w.Header().Set("Content-Type", typeJSON)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"busy","message":"a"}}`)
	})
	client := newClient(t, server.URL)
	ctx, place := t.Context(), FilePlace{"a", 1, "b"}
	calls := map[string]func() error{
		"info":     func() error { _, err := client.Info(ctx); return err },
		"describe": func() error { _, err := client.Describe(ctx); return err },
		"query":    func() error { _, err := client.Query(ctx, Query{Text: "a"}); return err },
		"write":    func() error { _, err := client.Write(ctx, []Change{Delete("a", 1)}, nil); return err },
		"dry run":  func() error { _, err := client.DryRun(ctx, []Change{Delete("a", 1)}, nil); return err },
		"history":  func() error { _, err := client.History(ctx, HistoryRequest{}); return err },
		"recall":   func() error { _, err := client.Recall(ctx); return err },
		"content":  func() error { _, err := client.Content(ctx, "pages", nil); return err },
		"pattern":  func() error { _, err := client.TryPattern(ctx, "a"); return err },
		"schema":   func() error { _, err := client.Schema(ctx); return err },
		"export":   func() error { _, err := client.Export(ctx, Query{Text: "a"}); return err },
		"load":     func() error { _, err := client.Load(ctx, nil); return err },
		"dry load": func() error { _, err := client.DryRunLoad(ctx, nil); return err },
		"remember": func() error { _, err := client.Remember(ctx, "a", "b"); return err },
		"forget":   func() error { return client.Forget(ctx, 1, 1, nil) },
		"upload":   func() error { _, err := client.UploadFile(ctx, place, NewFile{Name: "a"}); return err },
		"download": func() error { _, err := client.DownloadFile(ctx, place); return err },
		"backup":   func() error { _, err := client.Backup(ctx); return err },
		"health":   func() error { return client.Health(ctx) },
		"ready":    func() error { _, err := client.Ready(ctx); return err },
	}
	repeated := 0
	for name, call := range calls {
		sent = sent[:0]
		err := call()
		if name != "ready" {
			checkError(t, name, err, ErrBusy)
		}
		read, isKnown := isRead[sent[0]]
		if !isKnown || !read && len(sent) != 1 {
			t.Errorf("%s: sent %v", name, sent)
		}
		if len(sent) > 1 {
			repeated++
		}
	}
	if repeated != 11 {
		t.Errorf("the client repeated %d calls", repeated)
	}
}
