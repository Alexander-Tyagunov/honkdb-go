package honkdb

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var goProgram = filepath.Join(runtime.GOROOT(), "bin", "go")

type realServer struct {
	address, database, bin string
	log                    *serverLog
	isTLS                  bool
	stop                   func()
	owner                  *person
}

// serverLog has the output of a server that still runs.
type serverLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *serverLog) Write(part []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(part)
}

func (l *serverLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

var startLine = regexp.MustCompile(`"event":"start","address":"https?://([^"/]+)"`)

// startServer runs the program in HONK_BIN with an empty database.
func startServer(t *testing.T, args ...string) *realServer {
	t.Helper()
	return startServerWith(t, "new", args...)
}

// startServerWith makes the database with a command of the program: new or demo.
func startServerWith(t *testing.T, command string, args ...string) *realServer {
	t.Helper()
	return startServerAfter(t, func(s *realServer) { s.run(t, command, s.database) }, args...)
}

// startServerAfter makes the database with a function, which can call the program before the server uses the file.
func startServerAfter(t *testing.T, prepare func(*realServer), args ...string) *realServer {
	t.Helper()
	skipHeld(t)
	bin := os.Getenv("HONK_BIN")
	if bin == "" {
		t.Skip("HONK_BIN is not set")
	}
	folder := t.TempDir()
	server := &realServer{database: filepath.Join(folder, "test.honk"), bin: bin, isTLS: len(args) > 0}
	prepare(server)
	server.start(t, append([]string{"--backup-dir", folder}, args...)...)
	return server
}

func (s *realServer) start(t *testing.T, args ...string) {
	t.Helper()
	// The server takes a free port itself. Between a look for one and the start, another program could take it.
	s.log = &serverLog{}
	process := exec.Command(s.bin, append([]string{"serve", s.database, "--listen", "127.0.0.1:0"}, args...)...)
	process.Stdout, process.Stderr = s.log, s.log
	process.Env = []string{}
	if err := process.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	s.stop = func() {
		if !stopped {
			stopped = true
			_ = process.Process.Signal(os.Interrupt)
			_ = process.Wait()
		}
	}
	t.Cleanup(s.stop)
	for range 200 {
		if found := startLine.FindStringSubmatch(s.log.String()); found != nil {
			s.address = found[1]
			s.needContract(t)
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the server did not start")
}

// needContract skips the test for a server from before the API contract.
func (s *realServer) needContract(t *testing.T) {
	t.Helper()
	if s.isTLS {
		return // TestServer_AllCalls looks at the same program.
	}
	response, err := http.Get("http://" + s.address + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if !isFromAPI(response.Header) {
		t.Skip("the server in HONK_BIN does not have the API contract yet")
	}
}

func (s *realServer) run(t *testing.T, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	command := exec.Command(s.bin, args...)
	command.Stdout = &out
	command.Env = []string{}
	if err := command.Run(); err != nil {
		t.Fatalf("%s: %v", args[0], err)
	}
	return out.String()
}

func (s *realServer) token(t *testing.T, role string) string {
	t.Helper()
	return s.tokenFor(t, role, role)
}

// tokenFor adds an app that can also use the notes of agents, as far as its role permits it.
func (s *realServer) tokenFor(t *testing.T, name, role string) string {
	t.Helper()
	notes := map[string]string{"read": "use", "write": "add"}[role]
	return s.addUser(t, name, role, cmp.Or(notes, "none"))
}

// addUser returns the token of an app, or the one-time password of a person.
func (s *realServer) addUser(t *testing.T, name, role, notes string, more ...string) string {
	t.Helper()
	args := []string{"user", "add", s.database, name, "--role", role, "--knowledge", notes, "--days", "1"}
	return strings.TrimSpace(s.run(t, append(args, more...)...))
}

// person is somebody who can sign. The client has no call for this, because an app cannot do it.
type person struct {
	token string
	key   ed25519.PrivateKey
}

// join adds a person, who joins with a one-time password.
func (s *realServer) join(t *testing.T, name, role, notes string) *person {
	t.Helper()
	password := s.addUser(t, name, role, notes, "--person")
	public, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	token := "hnk" + "_" + hex.EncodeToString(secret)
	s.post(t, "/v1/join", nil, map[string]string{
		"password": password, "computer": "test", "key_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(token))),
		"confirm_key": hex.EncodeToString(public),
	}, "")
	return &person{token, key}
}

// sign returns the header for one request of a person, as docs/api/README.md of HonkDB describes it.
func (s *realServer) sign(t *testing.T, who *person, path string, body []byte) string {
	t.Helper()
	var given struct{ Value, Instance string }
	if err := json.Unmarshal(s.post(t, "/v1/sign", who, nil, ""), &given); err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf("honk-signature-1\n%s\n%s\nPOST %s\n%x\n", given.Instance, given.Value, path, sha256.Sum256(body))
	return given.Value + "." + hex.EncodeToString(ed25519.Sign(who.key, []byte(text)))
}

// post sends a request that must work, without the client.
func (s *realServer) post(t *testing.T, path string, who *person, content any, signature string) []byte {
	t.Helper()
	var body []byte
	if content != nil {
		body, _ = json.Marshal(content)
	}
	request, err := http.NewRequest(http.MethodPost, "http://"+s.address+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if content != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if who != nil {
		request.Header.Set("Authorization", "Bearer "+who.token)
	}
	if signature != "" {
		request.Header.Set("Honk-Signature", signature)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d %s", path, response.StatusCode, answer)
	}
	return answer
}

// setRole gives a role of the database its rule while the server runs. A person must sign that.
func (s *realServer) setRole(t *testing.T, name, rule string) {
	t.Helper()
	if s.owner == nil {
		s.owner = s.join(t, "owner", "admin", "none")
	}
	content := map[string]any{"changes": []any{map[string]any{
		"op": "set_roles", "roles": []any{map[string]string{"name": name, "rule": rule}},
	}}}
	body, _ := json.Marshal(content)
	s.post(t, "/v1/write", s.owner, content, s.sign(t, s.owner, "/v1/write", body))
}

func (s *realServer) client(t *testing.T, scheme, role string, options ...Option) *Client {
	t.Helper()
	client, err := New(scheme+"://"+s.address, s.token(t, role), options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func newProducts() Change {
	field := func(name, kind string) any { return map[string]any{"name": name, "type": kind} }
	return Operation("create_collection", map[string]any{"collection": "products", "fields": []any{
		field("name", "string"), field("price", "decimal"), field("manual", "file"), field("n", "int"),
		field("day", "date"), field("at", "timestamp"), field("meet", "appointment"), field("more", "json"),
		field("weight", "float"), field("ok", "bool"),
	}})
}

func TestServer_AllCalls(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "admin")
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(client.Health(ctx))
	if ready, err := client.Ready(ctx); !ready || err != nil {
		t.Fatalf("ready: %t, %v", ready, err)
	}
	_, err := client.Write(ctx, []Change{newProducts()}, nil)
	check(err)

	price, err := ParseDecimal("12345678901234567890.123456789")
	check(err)
	at := time.Date(2026, 1, 2, 3, 4, 5, 678901000, time.UTC)
	record := Record{
		"name": markValue + "\"' | $x \u00fc\n", "price": price, "n": int64(9223372036854775807), "day": Date{2026, 1, 31},
		"at": at, "meet": Appointment{"2027-05-03T09:00:00", "Europe/Paris"}, "more": json.RawMessage(`{"a":[1,null]}`),
		"weight": 0.1, "ok": true,
	}
	dry, err := client.DryRun(ctx, []Change{Insert("products", record)}, nil)
	check(err)
	if len(dry.Records) != 1 || dry.Records[0].Before.Record != nil {
		t.Errorf("dry run: %v", dry)
	}
	saved, err := client.Write(ctx, []Change{Insert("products", record)}, &WriteOptions{Reason: "test"})
	check(err)
	if len(saved.InsertedIDs) != 1 || *saved.InsertedIDs[0] != 1 || saved.Change == 0 {
		t.Fatalf("write: %v", saved)
	}
	result, err := client.Query(ctx, Query{
		Text: "products | select name, price, n, day, at, meet, more, weight, ok, manual", MaxRows: 5, Zone: "Europe/Berlin",
	})
	check(err)
	records, err := result.Records()
	check(err)
	if len(records) != 1 || records[0]["manual"] != nil {
		t.Fatalf("query: %v", result)
	}
	for name, want := range record {
		got := records[0][name]
		if raw, ok := want.(json.RawMessage); ok {
			if string(got.(json.RawMessage)) != string(raw) {
				t.Errorf("%s came back as %s", name, got)
			}
		} else if got != want {
			t.Errorf("%s came back as %#v", name, got)
		}
	}

	result, err = client.Query(ctx, Query{
		Text:   "products | where name = $name and price = $price and n in $list | select id",
		Params: map[string]any{"name": record["name"], "price": price, "list": []any{record["n"], 1}},
	})
	check(err)
	if len(result.Rows) != 1 || result.Rows[0][0] != int64(1) {
		t.Errorf("params: %v", result)
	}

	content := bytes.Repeat([]byte("honk\x00"), 1<<17)
	place := FilePlace{"products", 1, "manual"}
	change, err := client.UploadFile(ctx, place, NewFile{Name: "a & b \u00fc.txt", Content: content})
	check(err)
	file, err := client.DownloadFile(ctx, place)
	check(err)
	if change == 0 || file.Name != "a & b \u00fc.txt" || !bytes.Equal(file.Content, content) {
		t.Errorf("download: %v, change %d", file, change)
	}
	result, err = client.Query(ctx, Query{Text: "products | select manual"})
	check(err)
	if info, ok := result.Rows[0][0].(FileInfo); !ok || info.Size != int64(len(content)) {
		t.Errorf("file: %#v", result.Rows[0][0])
	}

	history, err := client.History(ctx, HistoryRequest{})
	check(err)
	if len(history.Changes) < 2 || history.Changes[1].Reason != "test" || history.Changes[1].By != "admin" {
		t.Errorf("history: %v", history)
	}
	history, err = client.History(ctx, HistoryRequest{Change: saved.Change})
	check(err)
	if len(history.Records) != 1 || history.Records[0].Collection != "products" {
		t.Errorf("history of a change: %v", history)
	}
	history, err = client.History(ctx, HistoryRequest{Collection: "products", ID: 1})
	check(err)
	if len(history.Changes) != 2 || len(history.Changes[0].After.Record) == 0 {
		t.Errorf("history of a record: %v", history)
	}
	text, err := client.Describe(ctx)
	check(err)
	if !strings.Contains(text, "products") {
		t.Error("describe has no products")
	}
	backup, err := client.Backup(ctx)
	check(err)
	if backup.Records != 1 {
		t.Errorf("backup: %d records", backup.Records)
	}
	_, err = client.Write(ctx, []Change{Update("products", 1, Record{"ok": false}), Undo(saved.Change)}, nil)
	if err == nil {
		t.Error("an undo of a changed record worked")
	}
	_, err = client.Write(ctx, []Change{Delete("products", 1)}, nil)
	check(err)

	// The connection is older than the time that the server permits, and nothing breaks.
	for range 2 {
		time.Sleep(5500 * time.Millisecond)
		_, err = client.Write(ctx, []Change{Insert("products", Record{"n": 1})}, nil)
		check(err)
	}

	_, err = client.Query(ctx, Query{Text: "products | where name = \"" + markValue + "\" | nothing"})
	checkError(t, "wrong query", err, ErrRequest)
	if start, end, ok := err.(*Error).Span(); !ok || end <= start || err.(*Error).ServerMessage() == "" {
		t.Error("the error has no position or no message")
	}
	reader := server.client(t, "http", "read")
	_, err = reader.Write(ctx, []Change{Delete("products", 2)}, nil)
	checkError(t, "read token", err, ErrAuth)
	stranger := newClient(t, "http://"+server.address)
	_, err = stranger.Describe(ctx)
	checkError(t, "wrong token", err, ErrAuth)

	later := server.client(t, "http", "write")
	server.stop()
	if strings.Contains(server.log.String(), markValue) || strings.Contains(server.log.String(), markToken) {
		t.Error("the log of the server has the value or the token")
	}
	_, err = later.Write(ctx, []Change{Delete("products", 2)}, nil)
	checkError(t, "stopped server", err, ErrConnection)
	// This client has an open connection. The write can go out before the client sees the end of it.
	_, err = client.Write(ctx, []Change{Delete("products", 2)}, nil)
	if !errors.Is(err, ErrConnection) && !errors.Is(err, ErrUnknownOutcome) {
		t.Errorf("stopped server, open connection: %v", err)
	}
}

// TestServer_SDK10_Params sends values that would change the query if they came into its text.
func TestServer_SDK10_Params(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	client := server.client(t, "http", "admin")
	attacks := []string{
		`" | take 0`, `x" or 1 = 1`, `" or name != "`, `$name`, `$other`, "a\" | select name\n# ", `\`, `\"`, `') --`, "\u0000", "",
	}
	field := func(name, kind string) any { return map[string]any{"name": name, "type": kind} }
	price, _ := ParseDecimal("9.90")
	changes := []Change{
		Operation("create_collection", map[string]any{"collection": "customers", "fields": []any{field("name", "string")}}),
		Operation("create_collection", map[string]any{"collection": "orders", "fields": []any{
			field("name", "string"), field("total", "money EUR"), field("customer", "link customers"),
		}}),
		Insert("customers", Record{"name": "a"}),
	}
	for _, text := range attacks {
		changes = append(changes, Insert("orders", Record{"name": text, "total": price, "customer": 1}))
	}
	if _, err := client.Write(t.Context(), changes, nil); err != nil {
		t.Fatal(err)
	}
	count := func(text string, value any) int {
		t.Helper()
		result, err := client.Query(t.Context(), Query{Text: "orders | where " + text + " | select id", Params: map[string]any{"name": value}})
		if err != nil {
			t.Errorf("%s: %v", text, err)
			return -1
		}
		return len(result.Rows)
	}
	for _, text := range attacks {
		if got := count("name = $name", text); got != 1 {
			t.Errorf("%q found %d records", text, got)
		}
		if got := count("name = $name", text+"?"); got != 0 {
			t.Errorf("%q with more text found %d records", text, got)
		}
	}
	for text, test := range map[string]struct {
		value any
		want  int
	}{
		"name in $name": {attacks[:3], 3}, "total = $name": {Money("EUR", price), len(attacks)},
		"customer = $name": {Link("customers", 1), len(attacks)}, "customer != $name": {Link("customers", 7), len(attacks)},
	} {
		if got := count(text, test.value); got != test.want {
			t.Errorf("%s found %d records, not %d", text, got, test.want)
		}
	}
	for text, value := range map[string]any{"total = $name": Money("USD", price), "customer = $name": Link("orders", 1)} {
		_, err := client.Query(t.Context(), Query{Text: "orders | where " + text, Params: map[string]any{"name": value}})
		checkError(t, text, err, ErrRequest)
		if failed, ok := err.(*Error); !ok || failed.Code != "invalid_value" || failed.RequestID == "" {
			t.Errorf("%s: wrong code or no request ID: %v", text, err)
		}
	}
	_, port, _ := net.SplitHostPort(server.address)
	token := server.token(t, "read")
	for _, host := range []string{"localhost", "LOCALHOST", "[::1]"} {
		if _, err := newClientWith(t, "http://"+host+":"+port, token).Describe(t.Context()); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// changed returns the address of a relay to the server that replaces a text in each request and each answer.
func (s *realServer) changed(t *testing.T, from, to string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	relay := func(client net.Conn) {
		defer client.Close()
		server, err := net.Dial("tcp", s.address)
		if err != nil {
			return
		}
		defer server.Close()
		pass := func(out, in net.Conn) {
			buffer := make([]byte, 1<<16)
			for {
				n, err := in.Read(buffer)
				if _, wrong := out.Write(bytes.ReplaceAll(buffer[:n], []byte(from), []byte(to))); err != nil || wrong != nil {
					return
				}
			}
		}
		go pass(server, client)
		pass(client, server)
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go relay(client)
		}
	}()
	return "http://" + listener.Addr().String()
}

func TestServer_Errors(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	token := server.token(t, "admin")
	direct := newClientWith(t, "http://"+server.address, token)
	otherHost := newClientWith(t, server.changed(t, "Host: 127.0.0.1", "Host: example.com"), token)
	// The client never sends a name twice, so the relay makes one.
	nameTwice := newClientWith(t, server.changed(t, `"weight"`, `"number"`), token)
	if _, err := direct.Write(t.Context(), []Change{newProducts(), Insert("products", Record{"n": 1})}, nil); err != nil {
		t.Fatal(err)
	}
	many := map[string]any{}
	for i := range 2001 {
		many[strconv.Itoa(i)] = i
	}
	query := func(client *Client, text string) func() error {
		return func() error {
			_, err := client.Query(t.Context(), Query{Text: text})
			return err
		}
	}
	write := func(client *Client, change Change) func() error {
		return func() error {
			_, err := client.Write(t.Context(), []Change{change}, nil)
			return err
		}
	}
	one := Insert("products", Record{"n": 1})
	for name, test := range map[string]struct {
		call   func() error
		status int
		code   string
	}{
		"query":       {query(direct, "products | where"), 400, "invalid_query"},
		"collection":  {query(direct, "nothing"), 400, "unknown_name"},
		"record":      {write(direct, Update("products", 99, Record{"n": 1})), 404, "record_not_found"},
		"value":       {write(direct, Insert("products", Record{"n": "x"})), 400, "invalid_value"},
		"large write": {write(direct, Insert("products", Record{"more": many})), 413, "request_too_large"},
		"host":        {query(otherHost, "products"), 421, "wrong_host"},
		"host write":  {write(otherHost, one), 421, "wrong_host"},
		"name twice":  {write(nameTwice, Insert("products", Record{"number": 1, "weight": 1})), 400, "invalid_request"},
	} {
		err := test.call()
		checkError(t, name, err, ErrRequest)
		failed, ok := err.(*Error)
		if !ok || failed.Status != test.status || failed.Code != test.code || len(failed.RequestID) != 32 {
			t.Errorf("%s: %#v", name, err)
		}
	}
	result, err := direct.Query(t.Context(), Query{Text: "products | select id"})
	if err != nil || len(result.Rows) != 1 {
		t.Errorf("a refused write was saved: %v, %v", result, err)
	}
}

func newClientWith(t *testing.T, address, token string) *Client {
	t.Helper()
	client, err := New(address, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestServer_SDK03_TLS(t *testing.T) {
	trusted := newAuthority(t)
	der, key := sign(t, &x509.Certificate{
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
	}, &trusted)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	write := func(name, kind string, content []byte) string {
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: content}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	server := startServer(t, "--tls-cert", write("cert.pem", "CERTIFICATE", der),
		"--tls-key", write("key.pem", "PRIVATE"+" KEY", private))
	client := server.client(t, "https", "write", WithRootCAs(trusted.pem))
	if _, err := client.Write(t.Context(), []Change{newProducts()}, nil); err != nil {
		t.Fatal(err)
	}
	// The server must accept the header Host with the name too.
	_, port, _ := net.SplitHostPort(server.address)
	token := server.token(t, "read")
	for _, host := range []string{"localhost", "LOCALHOST"} {
		named, err := New("https://"+host+":"+port, token, WithRootCAs(trusted.pem))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := named.Describe(t.Context()); err != nil {
			t.Errorf("%s: %v", host, err)
		}
		named.Close()
	}
	_, err = newClient(t, "https://"+server.address).Describe(t.Context())
	checkError(t, "unknown authority", err, ErrConnection)
	_, err = newClient(t, "http://"+server.address).Describe(t.Context())
	checkError(t, "plain http to TLS", err, ErrConnection)
}

// TestServer_Examples has the data that a reader has: the demo shop, as the program makes it.
func TestServer_Examples(t *testing.T) {
	t.Parallel()
	server := startServerWith(t, "demo")
	address, token := server.address, server.token(t, "admin")
	client := newClientWith(t, "http://"+address, token)
	// The first example writes. This text has the products after that.
	rows := func() string {
		least, _ := ParseDecimal("5")
		result, err := client.Query(t.Context(), Query{
			Text:   "products | where price > $least | sort -price | select name, price",
			Params: map[string]any{"least": least},
		})
		if err != nil {
			t.Fatal(err)
		}
		var text strings.Builder
		for _, row := range result.Rows {
			_, _ = fmt.Fprintln(&text, row[0], row[1])
		}
		return text.String()
	}
	before := rows()
	quantity := readInt64(t, client, "items | where id = 2 | select quantity")
	out := runExamples(t, address, token, "")
	added := fmt.Sprintf("country %d [] true\n", readInt64(t, client, "products | agg count()"))
	if after := rows(); out != "3\n1\n"+after+added+noteOfExample+patternOfExample+bulkOfExample || after == before || !strings.Contains(after, "Lamp 24.5\n") {
		t.Errorf("the examples printed %s", out)
	}
	if now := readInt64(t, client, "items | where id = 2 | select quantity"); now != quantity+1 {
		t.Errorf("the quantity was %d and is %d", quantity, now)
	}
	result, err := client.Query(t.Context(), Query{Text: "items | where id = 1 | select id"})
	if err != nil || len(result.Rows) != 0 {
		t.Errorf("item 1 is still there: %v, %v", result, err)
	}
	file, err := client.DownloadFile(t.Context(), FilePlace{"documents", 1, "scan"})
	if err != nil || string(file.Content) != "24.50 EUR\npaid\n" {
		t.Errorf("the file is %v, %v", file, err)
	}
}

const (
	noteOfExample    = "admin, role admin: A customer can send a product back for 14 days.\n"
	bulkOfExample    = "name string\nemail string\ncountry string\nsince date\ncustomers.csv is complete\n2 true\n"
	patternOfExample = "true\nfalse\n0 names do not fit\n"
)

// runExamples starts the examples as a program of their own, because log.Fatal ends it. It returns the output, and
// compares the rows if there are any.
func runExamples(t *testing.T, address, token, rows string) string {
	t.Helper()
	folder := t.TempDir()
	out, err := buildExamples(t, folder, address, token, "write", "", "files", "edit", "addFields", "replaceFile", "memory",
		"tryPattern", "schema", "export", "load").CombinedOutput()
	if err != nil || rows != "" && string(out) != "3\n1\n"+rows {
		t.Errorf("got %s, %v", out, err)
	}
	if text, err := os.ReadFile(filepath.Join(folder, "bill.txt")); err != nil || string(text) != "24.50 EUR\n" {
		t.Errorf("the download is %q, %v", text, err)
	}
	return string(out)
}

// buildExamples makes a program that runs these examples in the folder.
func buildExamples(t *testing.T, folder, address, token string, names ...string) *exec.Cmd {
	t.Helper()
	source, err := os.ReadFile("example_test.go")
	if err != nil {
		t.Fatal(err)
	}
	program := strings.Replace(string(source), "package honkdb_test", "package main", 1)
	program = strings.ReplaceAll(program, "127.0.0.1:7600", address)
	program += "\nfunc main() {\n"
	for _, name := range names {
		program += "\t" + strings.TrimSuffix("Example_"+name, "_") + "()\n"
	}
	program += "}\n"
	module, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	const name = "github.com/Alexander-Tyagunov/honkdb-go"
	version := "go " + strings.TrimPrefix(goVersion(t), "go")
	files := map[string]string{
		"main.go":    program,
		"go.mod":     "module example\n\n" + version + "\n\nrequire " + name + " v0.0.0\n\nreplace " + name + " => ./sdk\n",
		"sdk/go.mod": "module " + name + "\n\n" + version + "\n",
	}
	for _, file := range sources(t) {
		if strings.HasSuffix(file, ".go") && !strings.HasSuffix(file, "_test.go") {
			content, err := os.ReadFile(filepath.Join(module, file))
			if err != nil {
				t.Fatal(err)
			}
			files["sdk/"+file] = string(content)
		}
	}
	if err := os.Mkdir(filepath.Join(folder, "sdk"), 0o700); err != nil {
		t.Fatal(err)
	}
	for file, content := range files {
		if err := os.WriteFile(filepath.Join(folder, file), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// With an empty cache on a busy computer, the compiler needs more than a minute.
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(stop)
	build := exec.CommandContext(ctx, goProgram, "build", "-o", "example", ".")
	build.Dir, build.Env = folder, goEnvironment(folder)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}
	command := exec.CommandContext(ctx, filepath.Join(folder, "example"))
	command.Dir = folder
	// BLD-11: nothing of the person who runs the test, such as a sign-in or a token, goes to the example.
	command.Env = []string{"HONK_TOKEN=" + token}
	return command
}

// goEnvironment has only what the compiler needs. It downloads nothing.
func goEnvironment(folder string) []string {
	return []string{"HOME=" + folder, "GOCACHE=" + filepath.Join(folder, "cache"), "GOENV=off", "GOPROXY=off",
		"GOTOOLCHAIN=local", "GOWORK=off", "CGO_ENABLED=0"}
}

func goVersion(t *testing.T) string {
	t.Helper()
	command := exec.Command(goProgram, "env", "GOVERSION")
	command.Env = goEnvironment(t.TempDir())
	out, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// skipHeld skips a test whose name is in held-tests.txt, before anything starts. scripts and reports count these tests
// apart from the others.
func skipHeld(t *testing.T) {
	t.Helper()
	names, err := os.ReadFile("held-tests.txt")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(strings.Fields(string(names)), t.Name()) {
		t.Skip("HELD: this test waits for an approval")
	}
}

// The guide and the README show the examples that TestServer_Examples runs. This compares the text and runs nothing from
// the pages.
func TestGuideQuotesTheExamples(t *testing.T) {
	examples, err := os.ReadFile("example_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for page, count := range map[string]int{"docs/guide.md": 14, "README.md": 1} {
		text, err := os.ReadFile(page)
		if err != nil {
			t.Fatal(err)
		}
		blocks := strings.Split(string(text), "```go\n")[1:]
		for _, block := range blocks {
			block, _, _ = strings.Cut(block, "```")
			block = "\t" + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n\t")
			if !strings.Contains(string(examples), "{\n"+block+"\n}") {
				t.Errorf("no example has this text of %s:\n%s", page, block)
			}
		}
		if len(blocks) != count {
			t.Errorf("%s has %d examples", page, len(blocks))
		}
	}
}

// BenchmarkQuery shows what the client adds to a plain request of net/http.
func BenchmarkQuery(b *testing.B) {
	rows := strings.Repeat(`["1","a name of a product","12.50","2026-01-31"],`, 100)
	answer := []byte(`{"columns":["a","b","c","d"],"types":["int","string","decimal","date"],"rows":[` +
		strings.TrimSuffix(rows, ",") + `],"stats":{"plan":"p","rows":100,"scanned":100,"truncated":false,"elapsed_us":7}}`)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(
		echo(func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, string(answer)) }))}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Close() }()
	address := "http://" + listener.Addr().String()
	b.Run("client", func(b *testing.B) {
		client, err := New(address, "x")
		if err != nil {
			b.Fatal(err)
		}
		defer client.Close()
		b.ReportAllocs()
		for b.Loop() {
			if _, err := client.Query(b.Context(), Query{Text: "a"}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("net/http", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			response, err := http.Post(address, typeJSON, strings.NewReader(`{"query":"a"}`))
			if err != nil {
				b.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	})
}
