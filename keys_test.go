package lobsterdb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	withKeys    = `{"idempotency":{"seconds":3600}}`
	withoutKeys = `{"idempotency":null}`
)

// keyWrite is one write that the server got.
type keyWrite struct {
	key, check, body, from, token string
	isLast                        bool
}

// keyServer saves the changes of a key one time, as LobsterDB does. Its steps tell what happens to each answer.
type keyServer struct {
	*testing.T
	// info is the answer of /v1/info: a body, a number for a status, or "lost". steps are for the writes. After the
	// last one, each answer arrives.
	info  string
	steps []string
	// onInfo and onWrite run before the answer.
	onInfo, onWrite func()

	mu     sync.Mutex
	infos  int
	writes []keyWrite
	saved  int
	keys   map[string]bool
}

func (s *keyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/v1/info" {
		s.mu.Lock()
		s.infos++
		info := s.info
		s.mu.Unlock()
		if s.onInfo != nil {
			s.onInfo()
		}
		var status int
		if _, err := fmt.Sscanf(info, "%d", &status); err == nil {
			w.Header().Set("Lobster-Api-Version", "1")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":{"code":"other"}}`)
			return
		}
		if info == "lost" {
			panic(http.ErrAbortHandler)
		}
		answerJSON(w, info)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	step := ""
	if len(s.writes) < len(s.steps) {
		step = s.steps[len(s.writes)]
	}
	key := r.Header.Get(keyHeader)
	if len(r.Header[keyHeader]) > 1 || r.URL.Path != "/v1/write" && r.URL.Path != "/v1/load" {
		s.Errorf("%s with the keys %q", r.URL.Path, r.Header[keyHeader])
	}
	s.writes = append(s.writes, keyWrite{
		key, r.Header.Get(checkHeader), string(body), r.RemoteAddr, r.Header.Get("Authorization"), r.Close,
	})
	if s.onWrite != nil {
		s.onWrite()
	}
	if step == "not saved" {
		panic(http.ErrAbortHandler)
	}
	kind, _, _ := strings.Cut(step, " ")
	isReplayed := key != "" && s.keys[key]
	if kind != "error" && !isReplayed {
		s.saved++
		s.keys[key] = true
	}
	var status int
	switch {
	case step == "lost":
		panic(http.ErrAbortHandler)
	case step == "cut":
		w.Header().Set("Content-Length", "500")
	case step == "extra":
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			s.Error(err)
			return
		}
		_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nLobster-Api-Version: 1\r\n%s: %s\r\nContent-Type: %s\r\n"+
			"Content-Length: %d\r\n\r\n%sHTTP/1.1 200 OK\r\n\r\n",
			checkHeader, r.Header.Get(checkHeader), typeJSON, len(savedAnswer), savedAnswer)
		_ = conn.Close()
		return
	case kind == "unproven": // An answer that a proxy makes after the server saved.
		_, _ = fmt.Sscanf(step, "unproven %d", &status)
		w.Header().Del(checkHeader)
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Location", "/v1/other")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"error":{"code":"not_unique"}}`)
		return
	case kind == "error":
		var code string
		_, _ = fmt.Sscanf(step, "error %d %s", &status, &code)
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Retry-After", "0")
		w.Header().Set("Location", "/v1/other")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"code":%q}}`, code)
		return
	}
	if isReplayed {
		w.Header().Set("Lobster-Replayed", "yes")
	}
	answerJSON(w, savedAnswer)
}

// got returns the numbers of requests for the information, of writes and of saved changes.
func (s *keyServer) got() [3]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return [3]int{s.infos, len(s.writes), s.saved}
}

func (s *keyServer) want(name string, infos, writes, saved int) {
	s.Helper()
	if got, want := s.got(), [3]int{infos, writes, saved}; got != want {
		s.Errorf("%s: %v questions, writes and saved changes, want %v", name, got, want)
	}
}

func (s *keyServer) setInfo(info string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.info = info
}

func newKeyServer(t *testing.T, info string, steps ...string) *keyServer {
	return &keyServer{T: t, info: info, steps: steps, keys: map[string]bool{}}
}

func (s *keyServer) client(options ...Option) *Client {
	s.Helper()
	return serveKeys(s.T, s.ServeHTTP, options...)
}

// withReads answers queries as reads does, and all other requests as s does.
func (s *keyServer) withReads(reads *editServer) *Client {
	s.Helper()
	return serveKeys(s.T, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/query" {
			reads.ServeHTTP(w, r)
			return
		}
		s.ServeHTTP(w, r)
	})
}

// serveKeys returns a client with keys for a handler.
func serveKeys(t *testing.T, handler http.HandlerFunc, options ...Option) *Client {
	t.Helper()
	return newClient(t, serve(t, handler).URL, append([]Option{WithWriteKeys(true)}, options...)...)
}

// serveRepeats is serveKeys with an answer that the server keeps keys. The handler gets all other requests.
func serveRepeats(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	return serveKeys(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" {
			answerJSON(w, withKeys)
			return
		}
		handler(w, r)
	})
}

func writeMark(client *Client) (*WriteResult, error) {
	return client.Write(context.Background(), insertMark(), nil)
}

// checkOpen looks for the error of a write that can be saved. It has nothing of a later try.
func checkOpen(t *testing.T, name string, err error) {
	t.Helper()
	checkError(t, name, err, ErrUnknownOutcome)
	var failed *Error
	if errors.As(err, &failed) && failed.Status != 0 {
		t.Errorf("%s: the error has the status %d of a later try", name, failed.Status)
	}
}

func TestKeys_LostAnswers(t *testing.T) {
	for _, step := range []string{
		"lost", "not saved", "cut", "unproven 200", "unproven 307", "unproven 400", "unproven 409", "unproven 500", "unproven 503",
	} {
		t.Run(step, func(t *testing.T) {
			off := newKeyServer(t, withKeys, step)
			_, err := writeMark(off.client(WithWriteKeys(false)))
			checkOpen(t, "off", err)
			saved := 1
			if step == "not saved" {
				saved = 0
			}
			off.want("off", 0, 1, saved)
			if len(off.writes) > 0 && off.writes[0].key != "" {
				t.Error("a write has a key without the option")
			}

			for losses := 1; losses <= 3; losses++ {
				steps := make([]string, losses)
				for i := range steps {
					steps[i] = step
				}
				on := newKeyServer(t, withKeys, steps...)
				result, err := writeMark(on.client())
				if losses == 3 {
					checkOpen(t, "3 lost answers", err)
					on.want("3 lost answers", 3, 3, saved)
				} else if err != nil {
					t.Errorf("%d lost answers: %v", losses, err)
				} else {
					on.want("on", 1+losses, 1+losses, 1)
					if result.Replayed != (saved == 1) || result.Change != 7 {
						t.Errorf("replayed: %v, change %d", result.Replayed, result.Change)
					}
				}
				checkTries(t, on.writes)
			}
		})
	}
}

var keyForm = regexp.MustCompile(`^[A-Za-z0-9_-]{22}$`)

// checkTries compares the tries of one write. Only the check value and the connection are new.
func checkTries(t *testing.T, writes []keyWrite) {
	t.Helper()
	checks, places := map[string]bool{}, map[string]bool{}
	for i, write := range writes {
		checks[write.check], places[write.from] = true, true
		if !keyForm.MatchString(write.key) || write.key != writes[0].key || write.body != writes[0].body ||
			write.token != "Bearer "+markToken || write.isLast != (i > 0) {
			t.Errorf("try %d is another request", i+1)
		}
	}
	if len(checks) != len(writes) || len(places) != len(writes) {
		t.Errorf("%d tries with %d check values on %d connections", len(writes), len(checks), len(places))
	}
}

// After a clear answer, the client sends no write again. The extra bytes come after an answer with the right check value.
func TestKeys_ClearAnswers(t *testing.T) {
	for step, kind := range map[string]Kind{
		"error 400 invalid_input": ErrRequest, "error 409 key_reused": ErrRequest, "error 409 not_unique": ErrRequest,
		"error 409 record_changed": ErrRecordChanged, "error 401 unauthorized": ErrAuth, "error 403 not_allowed": ErrAuth,
		"error 429 busy": ErrBusy, "error 503 busy": ErrBusy, "error 507 disk_full": ErrServer, "error 500 internal": ErrUnknownOutcome,
		"error 502 -": ErrUnknownOutcome, "error 307 other": ErrUnknownOutcome, "extra": ErrUnknownOutcome,
		"error 409 some_later_code": ErrUnknownOutcome, "error 503 some_later_code": ErrUnknownOutcome,
	} {
		first := newKeyServer(t, withKeys, step)
		_, err := writeMark(first.client())
		checkError(t, step, err, kind)
		first.want(step, 1, 1, first.saved)

		if step == "extra" {
			continue // The later try has its own connection, so extra bytes cannot come from another request.
		}
		// After a lost answer, each of them is unknown, and has no code of the later try.
		second := newKeyServer(t, withKeys, "lost", step)
		_, err = writeMark(second.client())
		checkOpen(t, "lost, "+step, err)
		second.want("lost, "+step, 2, 2, 1)
	}
}

// TestKeys_OtherMembers has answers with another form of a member that is not about keys. Only Info refuses them.
func TestKeys_OtherMembers(t *testing.T) {
	for _, members := range []string{
		`"schema_changes":null`, `"schema_changes":"add_fields"`, `"schema_changes":[1,""]`, `"schema_changes":{"a":[]}`,
		`"version":7`, `"version":null`, `"version":""`, `"version":{"a":1}`, `"name":[1]`, `"new":{"seconds":0}`,
	} {
		for keys, saved := range map[string]int{`"idempotency":{"seconds":3600,"new":[1]}`: 1, `"idempotency":null`: 2} {
			info := "{" + members + "," + keys + "}"
			server := newKeyServer(t, info, "", "")
			client := server.client()
			for range 2 {
				if _, err := writeMark(client); err != nil {
					t.Errorf("%s: %v", info, err)
				}
			}
			if hasKey := server.writes[0].key != ""; hasKey != (saved == 1) {
				t.Errorf("%s: a write has a key: %t", info, hasKey)
			}
			server.want(info, 1, 2, 2)
			_, err := client.Info(t.Context())
			checkError(t, info, err, ErrProtocol)
		}
	}
}

func TestKeys_Support(t *testing.T) {
	for _, info := range []string{withoutKeys, `{}`, `{"name":"lobsterdb"}`, "403", "404"} {
		server := newKeyServer(t, info, "", "lost")
		client := server.client()
		if _, err := writeMark(client); err != nil {
			t.Errorf("%s: %v", info, err)
		}
		_, err := writeMark(client)
		checkOpen(t, info, err)
		server.want(info, 1, 2, 2)
		if server.writes[0].key+server.writes[1].key != "" {
			t.Errorf("%s: a write has a key", info)
		}
	}
	for info, kind := range map[string]Kind{
		"401": ErrAuth, "400": ErrRequest, "429": ErrBusy, "500": ErrServer, "503": ErrBusy, "302": ErrProtocol, "lost": ErrConnection,
		`[]`: ErrProtocol, `{"idempotency":true}`: ErrProtocol, `{"idempotency":{}}`: ErrProtocol,
		`{"idempotency":{"seconds":0}}`: ErrProtocol, `{"idempotency":{"seconds":-1}}`: ErrProtocol,
		`{"idempotency":{"seconds":"3600"}}`: ErrProtocol, `{"idempotency":null,"idempotency":{"seconds":3600}}`: ErrProtocol,
	} {
		server := newKeyServer(t, info)
		client := server.client()
		_, err := writeMark(client)
		checkError(t, info, err, kind)
		if err == nil || !strings.Contains(err.Error(), "nothing was sent") {
			t.Errorf("%s: %v", info, err)
		}
		if server.got()[1] != 0 {
			t.Errorf("%s: a write was sent", info)
		}
		// The client does not keep a failure.
		server.setInfo(withKeys)
		if result, err := writeMark(client); err != nil || result.Replayed || server.got()[2] != 1 {
			t.Errorf("after %s: %v", info, err)
		}
	}
}

// The server behind the address can change between two tries.
func TestKeys_SupportEnds(t *testing.T) {
	for _, info := range []string{withoutKeys, "403", "404", "500", "lost", `{"idempotency":{"seconds":0}}`} {
		server := newKeyServer(t, withKeys, "lost")
		server.onWrite = func() { server.info = info }
		_, err := writeMark(server.client())
		checkOpen(t, info, err)
		if got := server.got(); got[1] != 1 || got[2] != 1 {
			t.Errorf("%s: %v", info, got)
		}
	}
	// An older server refuses the header. The next write asks again and has no key.
	server := newKeyServer(t, withKeys, "error 400 invalid_request")
	client := server.client()
	_, err := writeMark(client)
	checkError(t, "older server", err, ErrRequest)
	server.setInfo(withoutKeys)
	if _, err := writeMark(client); err != nil || server.writes[1].key != "" {
		t.Errorf("after an older server: %v", err)
	}
	server.want("older server", 2, 2, 1)
}

// keyClock is a clock that a test moves.
type keyClock struct {
	mu           sync.Mutex
	steady, wall time.Duration
}

func (c *keyClock) move(steady, wall time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.steady, c.wall = c.steady+steady, c.wall+wall
}

func (c *keyClock) now() moment {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := thisMoment()
	return moment{now.steady.Add(c.steady), now.wall.Add(c.wall)}
}

func (c *keyClock) in(client *Client) *Client {
	client.calls.set.now = c.now
	return client
}

func TestKeys_ClocksBeforeAnotherTry(t *testing.T) {
	const more, less = 41 * time.Second, 30 * time.Second
	for _, test := range []struct {
		name         string
		info         string
		steady, wall time.Duration
		isSentAgain  bool
	}{
		{"in the limit of the call", withKeys, less, less, true},
		{"only the steady clock", withKeys, more, 0, false},
		{"only the clock of the computer", withKeys, 0, more, false},
		{"the clock of the computer went back", withKeys, 0, -time.Minute, false},
		{"back, and the steady clock went on", withKeys, less, -time.Hour, false},
		// The server keeps a key for a shorter time than two calls.
		{"less than half", `{"idempotency":{"seconds":70}}`, less, less, true},
		{"more than half, steady clock", `{"idempotency":{"seconds":50}}`, less, 0, false},
		{"more than half, clock of the computer", `{"idempotency":{"seconds":50}}`, 0, less, false},
	} {
		// The clock moves after the write, or after the later question about keys.
		for _, place := range []string{"write", "question"} {
			clock := &keyClock{}
			server := newKeyServer(t, test.info, "lost")
			move := func() { clock.move(test.steady, test.wall) }
			if place == "write" {
				server.onWrite = sync.OnceFunc(move)
			} else {
				server.onInfo = func() {
					if server.got()[0] == 2 {
						move()
					}
				}
			}
			result, err := writeMark(clock.in(server.client()))
			if test.isSentAgain {
				if err != nil || !result.Replayed {
					t.Errorf("%s, %s: %v", test.name, place, err)
				}
				server.want(test.name, 2, 2, 1)
				continue
			}
			checkOpen(t, test.name, err)
			server.want(test.name+", "+place, 2, 1, 1)
		}
	}
}

func TestKeys_ClocksBeforeTheFirstTry(t *testing.T) {
	for _, test := range []struct {
		name         string
		steady, wall time.Duration
		isSent       bool
	}{
		{"in time", 30 * time.Second, 30 * time.Second, true},
		{"only the steady clock", 41 * time.Second, 0, false},
		{"only the clock of the computer", 0, 41 * time.Second, false},
		{"the clock of the computer went back", 0, -time.Hour, true},
		{"back, and the steady clock went on", 41 * time.Second, -time.Hour, false},
	} {
		check := func(place string, server *keyServer, infos int, err error) {
			t.Helper()
			sent := 0
			if test.isSent {
				sent, infos = 1, 1
				if err != nil {
					t.Errorf("%s, %s: %v", test.name, place, err)
				}
			} else {
				checkError(t, test.name, err, ErrTimeout)
				if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "nothing was sent") {
					t.Errorf("%s, %s: %v", test.name, place, err)
				}
			}
			server.want(test.name+", "+place, infos, sent, sent)
		}
		clock := &keyClock{}
		server := newKeyServer(t, withKeys)
		server.onInfo = func() { clock.move(test.steady, test.wall) }
		_, err := writeMark(clock.in(server.client()))
		check("in the question", server, 1, err)

		// The function of an edit runs before the write. Its time counts from the start of the edit.
		clock = &keyClock{}
		server = newKeyServer(t, withKeys)
		client := clock.in(server.withReads(stockServer()))
		_, err = client.Edit(t.Context(), "products", 7, []string{"stock"}, func(context.Context, *RecordView) (Record, error) {
			clock.move(test.steady, test.wall)
			return Record{"stock": 4}, nil
		}, nil)
		check("in an edit", server, 0, err)
	}
}

func TestKeys_KeptAnswer(t *testing.T) {
	server := newKeyServer(t, withKeys)
	client := server.client()
	for i, test := range []struct {
		steady, wall time.Duration // How much time the two clocks add to the age of the answer.
		infos        int
	}{
		{0, 0, 1}, {9 * time.Minute, 9 * time.Minute, 1}, {time.Minute, 0, 2}, {0, 10 * time.Minute, 3}, {0, -time.Minute, 4}, {0, 0, 4},
	} {
		at := &client.calls.keys.at
		at.steady, at.wall = at.steady.Add(-test.steady), at.wall.Add(-test.wall)
		if _, err := writeMark(client); err != nil {
			t.Fatal(err)
		}
		server.want(fmt.Sprintf("write %d", i+1), test.infos, i+1, i+1)
	}
	keys := map[string]bool{}
	for _, write := range server.writes {
		keys[write.key] = true
	}
	if len(keys) != 6 {
		t.Errorf("%d keys for 6 writes", len(keys))
	}
}

// Writes that start together ask one time. When the first caller stops, another one asks.
func TestKeys_OneQuestion(t *testing.T) {
	server := newKeyServer(t, withKeys)
	server.onInfo = func() { time.Sleep(200 * time.Millisecond) }
	client := server.client()
	together := func(want Kind) {
		var all sync.WaitGroup
		for range 20 {
			all.Go(func() {
				if _, err := writeMark(client); want == "" && err != nil || want != "" && !errors.Is(err, want) {
					t.Errorf("got %v", err)
				}
			})
		}
		all.Wait()
	}
	server.setInfo("500")
	together(ErrServer)
	server.want("a failure", 1, 0, 0)
	server.setInfo(withKeys)
	together("")
	server.want("together", 2, 20, 20)

	asked := make(chan struct{})
	server = newKeyServer(t, withKeys)
	server.onInfo = sync.OnceFunc(func() {
		close(asked)
		time.Sleep(300 * time.Millisecond)
	})
	client = server.client()
	ctx, stop := context.WithCancel(t.Context())
	var first sync.WaitGroup
	first.Go(func() {
		_, err := client.Write(ctx, insertMark(), nil)
		checkError(t, "the stopped caller", err, ErrTimeout)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
	})
	<-asked
	time.AfterFunc(50*time.Millisecond, stop)
	if _, err := writeMark(client); err != nil {
		t.Errorf("the other caller: %v", err)
	}
	first.Wait()
	server.want("a stopped caller", 2, 1, 1)
}

// A caller that stops between two tries gets the answer that the write can be saved.
func TestKeys_StoppedBetweenTries(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	server := newKeyServer(t, withKeys, "lost")
	server.onWrite = stop
	_, err := server.client().Write(ctx, insertMark(), nil)
	checkOpen(t, "stopped", err)
	if errors.Is(err, context.Canceled) {
		t.Error("the error of an open write wraps another one")
	}
	server.want("stopped", 1, 1, 1)
}

func TestKeys_Edit(t *testing.T) {
	// The first run meets a changed record, and the answer of the second is lost.
	server, runs := newKeyServer(t, withKeys, "error 409 record_changed", "lost"), 0
	client := server.withReads(stockServer())
	result, err := client.Edit(t.Context(), "products", 7, []string{"stock"}, sell(&runs), nil)
	if err != nil || !result.Replayed || runs != 2 {
		t.Fatalf("%d runs: %v", runs, err)
	}
	server.want("edit", 2, 3, 1)
	if server.writes[0].key == server.writes[1].key {
		t.Error("two runs have the same key")
	}
	checkTries(t, server.writes[1:])
}

func TestKeys_OnlyForWrites(t *testing.T) {
	var with []string
	client := serveKeys(t, func(_ http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/info" || len(r.Header[keyHeader]) > 0 {
			with = append(with, r.URL.Path)
		}
		panic(http.ErrAbortHandler)
	})
	_, _ = client.DryRun(t.Context(), insertMark(), nil)
	_, _ = client.UploadFile(t.Context(), FilePlace{"notes", 1, "scan"}, NewFile{Name: "a.txt"})
	_, _ = client.Backup(t.Context())
	_, _ = client.Query(t.Context(), Query{Text: "notes"})
	if len(with) > 0 {
		t.Errorf("with a key or a question about keys: %v", with)
	}
}

func TestKeys_Secret(t *testing.T) {
	server := newKeyServer(t, withKeys, "lost", "lost", "lost", "lost")
	client := server.client()
	_, failed := writeMark(client)
	checkOpen(t, "lost", failed)
	result, err := writeMark(client)
	if err != nil {
		t.Fatal(err)
	}
	for _, object := range []any{failed, *failed.(*Error), result, *result, client, *client} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			text := fmt.Sprintf(verb, object)
			for _, write := range server.writes {
				if strings.Contains(text, write.key) {
					t.Errorf("%T shows a key with %s", object, verb)
				}
			}
		}
	}
}

func TestKeys_Default(t *testing.T) {
	for _, use := range []bool{true, false} {
		client, err := New("https://db.example.com", markToken, WithWriteKeys(use))
		if err != nil || client.calls.set.writeKeys != use {
			t.Errorf("the option %v has no effect", use)
		}
	}
	if client, err := New("https://db.example.com", markToken); err != nil || client.calls.set.writeKeys != usesWriteKeys {
		t.Error("New does not use the default")
	}
}
