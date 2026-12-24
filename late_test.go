package lobsterdb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"go/version"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestBLD03_VersionOfGo fails with versions that have known vulnerabilities in packages of the client.
func TestBLD03_VersionOfGo(t *testing.T) {
	isOld := func(v string) bool {
		return version.Compare(v, "go1.26.12") < 0 || version.Lang(v) == "go1.27" && version.Compare(v, "go1.27.5") < 0
	}
	for v, want := range map[string]bool{
		"go1.25.9": true, "go1.26.11": true, "go1.26.12": false, "go1.26.13": false, "go1.27rc1": true,
		"go1.27.0": true, "go1.27.4": true, "go1.27.5": false, "go1.28.0": false,
	} {
		if isOld(v) != want {
			t.Errorf("%s: old is %t", v, !want)
		}
	}
	running, _, _ := strings.Cut(runtime.Version(), " ")
	if version.IsValid(running) && isOld(running) {
		t.Errorf("%s has known vulnerabilities. Use Go 1.26.12 or a later 1.26, or 1.27.5 or later", running)
	}
}

// answerWith is an answer to a query or a write. The column of a result tells which request it is for.
func answerWith(id, column string, isWrite bool) string {
	text := `{"columns":["` + column + `"],"types":["int"],"rows":[],"stats":{"rows":0,"truncated":false}}`
	if isWrite {
		text = `{"committed":true,"inserted_ids":["1"]}`
	}
	head := jsonHead
	if id != "" {
		head += "Lobster-Request-Id: " + id + "\r\n"
	}
	return fmt.Sprintf("%sContent-Length: %d\r\n\r\n%s", head, len(text), text)
}

// lateServer sends an answer that no request asked for, in a way that when names.
func lateServer(when, lateID string, count *atomic.Int32) http.HandlerFunc {
	var first sync.Map
	return func(w http.ResponseWriter, r *http.Request) {
		text, _ := io.ReadAll(r.Body)
		isWrite := r.URL.Path == "/v1/write"
		c, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		for {
			count.Add(1)
			isFirst := strings.Contains(string(text), "first")
			_, isLateHere := first.Load(c)
			late := answerWith(lateID, markValue, isWrite)
			good := answerWith("", "second", isWrite)
			switch {
			case isFirst:
				first.Store(c, true)
				good = answerWith(markID, "first", false)
				if when == "one piece" {
					good += late
				}
			case isLateHere && when == "joined":
				good = late + good
			case isLateHere && when == "joined refusal":
				const refusal = `{"error":{"code":"not_unique","message":"x"}}`
				good = fmt.Sprintf("%sContent-Length: %d\r\n\r\n%s%s",
					strings.Replace(jsonHead, "200 OK", "409 Conflict", 1), len(refusal), refusal, good)
			case isLateHere && when == "same ID":
				_, _ = io.WriteString(c, late)
				time.Sleep(20 * time.Millisecond)
			}
			_, _ = io.WriteString(c, good)
			if isFirst && when == "delayed" {
				time.Sleep(5 * time.Millisecond)
				_, _ = io.WriteString(c, late)
			}
			next, err := readRequest(c)
			if err != nil {
				return
			}
			text, isWrite = next.body, next.path == "/v1/write"
		}
	}
}

type rawRequest struct {
	path string
	body []byte
}

// readRequest reads a request without a buffer that could keep bytes of the next one.
func readRequest(c net.Conn) (rawRequest, error) {
	var head []byte
	for !strings.HasSuffix(string(head), "\r\n\r\n") {
		var one [1]byte
		if _, err := io.ReadFull(c, one[:]); err != nil {
			return rawRequest{}, err
		}
		head = append(head, one[0])
	}
	length := 0
	for _, line := range strings.Split(string(head), "\r\n") {
		if name, value, _ := strings.Cut(line, ": "); strings.EqualFold(name, "Content-Length") {
			_, _ = fmt.Sscan(value, &length)
		}
	}
	body := make([]byte, length)
	_, err := io.ReadFull(c, body)
	return rawRequest{strings.Fields(string(head))[1], body}, err
}

func TestSDK13_UnrequestedAnswers(t *testing.T) {
	other := strings.Repeat("f", 32)
	const refusal = "joined refusal"
	for _, isTLS := range []bool{false, true} {
		for _, when := range []string{"one piece", "delayed", "joined", refusal, "same ID"} {
			ids := []string{markID, other, ""}
			if when == "same ID" {
				ids = ids[:1]
			}
			for _, id := range ids {
				for _, isWrite := range []bool{false, true} {
					for _, isNew := range []bool{false, true} {
						lateID := id
						if isNew {
							lateID = other
						}
						name := fmt.Sprintf("TLS %t, %s, ID %.1s, write %t, new %t", isTLS, when, lateID, isWrite, isNew)
						t.Run(name, func(t *testing.T) { checkLate(t, isTLS, when, lateID, isWrite, isNew) })
					}
				}
			}
		}
	}
}

// standardLog gets what the program writes to its standard log during a test.
type standardLog struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *standardLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(data)
}

func catchLog(t *testing.T) *standardLog {
	caught, before := &standardLog{}, log.Writer()
	log.SetOutput(caught)
	t.Cleanup(func() { log.SetOutput(before) })
	return caught
}

// settled returns the text after the time that net/http needs to look at a free connection.
func (l *standardLog) settled() string {
	time.Sleep(20 * time.Millisecond)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// TestSDK10_CheckOfTheLog shows that the check of the log in TestSDK13_UnrequestedAnswers can fail.
func TestSDK10_CheckOfTheLog(t *testing.T) {
	caught := catchLog(t)
	extra := answerWith("", markValue, false)
	address := rawServer(t, func(c net.Conn, _ *http.Request) bool {
		_, _ = io.WriteString(c, answerWith("", "first", false)+extra)
		return true
	})
	library := &http.Transport{}
	defer library.CloseIdleConnections()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := library.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if !strings.Contains(caught.settled(), markValue) {
		t.Error("the log is empty, so the check in the other test shows nothing")
	}
}

// TestSDK13_FormsOfAnAnswer has each way in which net/http reads a body.
func TestSDK13_FormsOfAnAnswer(t *testing.T) {
	var opened atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text, _ := io.ReadAll(r.Body)
		column := strings.Repeat(`a\n`, strings.Count(string(text), "x"))
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Content-Type", typeJSON)
		body := `{"columns":["` + column + `"],"types":["int"],"rows":[],"stats":{"rows":0,"truncated":false}}`
		if strings.Contains(string(text), "parts") {
			_, _ = io.WriteString(w, body[:20])
			_ = http.NewResponseController(w).Flush()
			body = body[20:]
		} else {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		}
		_, _ = io.WriteString(w, body)
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			opened.Add(1)
		}
	}
	server.StartTLS()
	defer server.Close()
	roots := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	client := newClient(t, server.URL, WithRootCAs(roots))
	for _, size := range []int{0, 1, 10, 20, 40, 100, 2000, 100_000} {
		for _, form := range []string{"whole", "parts"} {
			for range 2 {
				result, err := client.Query(t.Context(), Query{Text: form + strings.Repeat("x", size)})
				if err != nil || result.Columns[0] != strings.Repeat("a\n", size) {
					t.Errorf("%s, %d: %v", form, size, err)
				}
			}
		}
	}
	if opened.Load() != 1 {
		t.Errorf("the client opened %d connections", opened.Load())
	}
}

// TestSDK13_LastAnswerOfAConnection has a second answer after one that closes the connection.
func TestSDK13_LastAnswerOfAConnection(t *testing.T) {
	good := body(`{"columns":["good"],"types":["int"],"rows":[],"stats":{"rows":0,"truncated":false}}`)
	last := strings.Replace(good, "\r\n", "\r\nConnection: close\r\n", 1)
	var requests atomic.Int32
	address := rawServer(t, func(c net.Conn, _ *http.Request) bool {
		if requests.Add(1) == 2 {
			_, _ = io.WriteString(c, strings.Replace(last, "good", "late", 1)+good)
			return false
		}
		_, _ = io.WriteString(c, good)
		return true
	})
	client := newClient(t, address)
	for range 2 {
		result, err := client.Query(t.Context(), Query{Text: "a"})
		if err != nil || result.Columns[0] != "good" {
			t.Errorf("got %v, %v", result, err)
		}
	}
	if requests.Load() != 3 {
		t.Errorf("the server got %d requests", requests.Load())
	}
}

// heldConn keeps what TLS writes, so many records can arrive in one piece.
type heldConn struct {
	net.Conn
	isHeld bool
	held   []byte
}

func (c *heldConn) Write(data []byte) (int, error) {
	if c.isHeld {
		c.held = append(c.held, data...)
		return len(data), nil
	}
	return c.Conn.Write(data)
}

// TestSDK13_TwoRecordsOfTLS has an extra answer that only TLS has in its memory.
func TestSDK13_TwoRecordsOfTLS(t *testing.T) {
	trusted := newAuthority(t)
	der, key := sign(t, &x509.Certificate{DNSNames: []string{"db.example.com"}}, &trusted)
	for _, hasExtra := range []bool{false, true} {
		here, there := net.Pipe()
		held := &heldConn{Conn: there}
		own := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
		server := tls.Server(held, &tls.Config{Certificates: []tls.Certificate{own}})
		sent := make(chan error, 1)
		go func() {
			err := server.HandshakeContext(t.Context())
			held.isHeld = true
			_, _ = io.WriteString(server, "ab")
			if hasExtra {
				_, _ = io.WriteString(server, markValue)
			}
			if err == nil {
				_, err = there.Write(held.held)
			}
			sent <- err
		}()
		roots := x509.NewCertPool()
		roots.AddCert(trusted.certificate)
		dial := func(context.Context, string, string) (net.Conn, error) { return here, nil }
		conn, err := secured(dial, &tls.Config{RootCAs: roots}, time.Second)(t.Context(), "tcp", "db.example.com:443")
		if err != nil {
			t.Fatal(err)
		}
		c := newQuietConn(conn)
		c.isAnswering = true
		var body [2]byte
		if _, err := io.ReadFull(c, body[:]); err != nil || string(body[:]) != "ab" {
			t.Errorf("got %q, %v", body, err)
		}
		if err := <-sent; err != nil {
			t.Error(err)
		}
		if got := c.rest(); got != hasExtra {
			t.Errorf("extra bytes: got %t, want %t", got, hasExtra)
		}
		_ = here.Close()
		_ = there.Close()
	}
}

func checkLate(t *testing.T, isTLS bool, when, id string, isWrite, isNew bool) {
	caught := catchLog(t)
	var count atomic.Int32
	server := httptest.NewUnstartedServer(lateServer(when, id, &count))
	var options []Option
	if isTLS {
		server.StartTLS()
		roots := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
		options = append(options, WithRootCAs(roots))
	} else {
		server.Start()
	}
	defer server.Close()
	if isNew {
		options = append(options, WithReuseConnections(false))
	}
	client := newClient(t, server.URL, options...)
	pauses := []time.Duration{0, 30 * time.Millisecond}
	if when == "delayed" {
		pauses = pauses[1:]
	}
	defer func() {
		if text := caught.settled(); strings.Contains(text, markValue) || strings.Contains(text, "Unsolicited") {
			t.Errorf("the log has %q", text)
		}
	}()
	for _, pause := range pauses {
		if _, err := client.Query(t.Context(), Query{Text: "first"}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(pause)
		count.Store(0)
		isInTheCall := !isNew && slices.Contains([]string{"joined", "joined refusal", "same ID"}, when)
		if isWrite {
			_, err := client.Write(t.Context(), insertMark(), nil)
			if isInTheCall {
				checkError(t, "write", err, ErrUnknownOutcome)
			} else if err != nil {
				t.Errorf("write: %v", err)
			}
			if count.Load() != 1 {
				t.Errorf("the write was sent %d times", count.Load())
			}
			continue
		}
		result, err := client.Query(t.Context(), Query{Text: "second"})
		if isInTheCall && when == "joined refusal" {
			// It is an error either way, and the code of the wrong answer must not be in it.
			var failed *Error
			if !errors.As(err, &failed) || failed.Code != "" {
				t.Errorf("got %v", err)
			}
		} else if err != nil || !slices.Equal(result.Columns, []string{"second"}) {
			t.Errorf("got %v, %v", result, err)
		}
	}
}

// TestSDK13_ManyCallsAtOnce has many calls that wait for a connection. No answer may go to another call, and the
// checks must not refuse a good answer.
func TestSDK13_ManyCallsAtOnce(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, r *http.Request) {
		text, _ := io.ReadAll(r.Body)
		_, name, _ := strings.Cut(string(text), "call")
		name, _, _ = strings.Cut(name, `"`)
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Content-Type", typeJSON)
		_, _ = fmt.Fprintf(w, `{"columns":["%s"],"types":["int"],"rows":[],"stats":{"rows":0,"truncated":false}}`, name)
	})
	client := newClient(t, server.URL)
	var running sync.WaitGroup
	for i := range 150 {
		running.Go(func() {
			for j := range 20 {
				name := fmt.Sprintf("%d-%d", i, j)
				result, err := client.Query(t.Context(), Query{Text: "call" + name})
				if err != nil || result.Columns[0] != name {
					t.Errorf("call %s got %v, %v", name, result, err)
				}
			}
		})
	}
	running.Wait()
}

func TestSDK13_NothingToRepeatInAnUnknownOutcome(t *testing.T) {
	silent := rawServer(t, func(c net.Conn, _ *http.Request) bool {
		_, _ = c.Read(make([]byte, 1))
		return false
	})
	closed := rawServer(t, send(""))
	cut := rawServer(t, send(jsonHead+"Content-Length: 500\r\n\r\n{"))
	calls := map[string]func(context.Context, *Client) error{
		"write": func(ctx context.Context, c *Client) error {
			_, err := c.Write(ctx, insertMark(), nil)
			return err
		},
		"upload": func(ctx context.Context, c *Client) error {
			_, err := c.UploadFile(ctx, FilePlace{"c", 1, "f"}, NewFile{Name: "a"})
			return err
		},
		"backup": func(ctx context.Context, c *Client) error {
			_, err := c.Backup(ctx)
			return err
		},
	}
	for op, call := range calls {
		check := func(name string, err error) {
			t.Helper()
			checkError(t, op+", "+name, err, ErrUnknownOutcome)
			for _, target := range []error{
				context.DeadlineExceeded, context.Canceled, os.ErrDeadlineExceeded, io.EOF, io.ErrUnexpectedEOF,
				ErrTimeout, ErrConnection,
			} {
				if errors.Is(err, target) {
					t.Errorf("%s, %s: it is also %v", op, name, target)
				}
			}
			var network net.Error
			var address *url.Error
			if errors.As(err, &network) || errors.As(err, &address) || errors.Unwrap(err) != nil {
				t.Errorf("%s, %s: it wraps an error", op, name)
			}
		}
		err := call(t.Context(), newClient(t, silent, WithTimeout(100*time.Millisecond)))
		check("limit of the client", err)
		if !strings.Contains(err.Error(), "in time") {
			t.Errorf("the text does not name the timeout: %v", err)
		}
		ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
		check("deadline", call(ctx, newClient(t, silent)))
		stop()
		ctx, stop = context.WithCancel(t.Context())
		time.AfterFunc(100*time.Millisecond, stop)
		err = call(ctx, newClient(t, silent))
		check("cancellation", err)
		if !strings.Contains(err.Error(), "stopped") {
			t.Errorf("the text does not name the cancellation: %v", err)
		}
		// Nothing is sent with this context, so a program can see the reason and try again.
		err = call(ctx, newClient(t, silent))
		checkError(t, "stopped before", err, ErrTimeout)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("stopped before: %v", err)
		}
		check("closed", call(t.Context(), newClient(t, closed)))
		check("cut", call(t.Context(), newClient(t, cut)))
	}
}

func TestSDK13_WrongAnswersToAWrite(t *testing.T) {
	deep := strings.Repeat("[", 100_000) + strings.Repeat("]", 100_000)
	bodies := []string{"", "null", "[]", "1", "{}", `{"committed":true`, deep, `{"committed":true,"x":` + deep + `}`}
	for _, member := range []string{
		`"committed":1`, `"committed":null`, `"committed":"true"`, `"committed":false`, `"committed":true,"change":"x"`,
		`"committed":true,"change":1.5`, `"committed":true,"change":-1`, `"committed":true,"change":1e99`,
		`"committed":true,"change":99999999999999999999`, `"committed":true,"change":{}`, `"Committed":true`,
		`"committed":true,"committed":true`, `"committed":true,"Committed":true`, `"committed":true,"CHANGE":1`,
		`"committed":true,"def\u0061ults":[],"defaults":[]`,
	} {
		bodies = append(bodies, `{"inserted_ids":["1"],`+member+`}`)
	}
	shared := len(bodies)
	for _, member := range []string{
		`"inserted_ids":1`, `"inserted_ids":[1]`, `"inserted_ids":["x"]`, `"inserted_ids":["0"]`, `"inserted_ids":["-1"]`,
		`"inserted_ids":["99999999999999999999"]`, `"inserted_ids":[null]`, `"x":1`, `"inserted_ids":["1"],"defaults":7`,
		`"inserted_ids":["1"],"defaults":[1]`, `"inserted_ids":["1"],"types":[]`,
		`"inserted_ids":["1"],"types":{"a":{},"a":{}}`, `"inserted_ids":["1"],"types":{"a":{"b":"int","b":"int"}}`,
		`"inserted_ids":["1"],"defaults":[{"collection":"a","id":"1","record":{"id":"-1"}}]`,
		`"inserted_ids":["1"],"types":{"a":{"f":"file"}},"defaults":[{"collection":"a","id":"1","record":{"f":{"size":1}}}]`,
	} {
		bodies = append(bodies, `{"committed":true,`+member+`}`)
	}
	answer := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Lobster-Api-Version", "1")
		w.Header().Set("Content-Type", typeJSON)
		_, _ = io.WriteString(w, answer)
	})
	client := newClient(t, server.URL)
	for i, text := range bodies {
		answer = text
		name := text[:min(len(text), 120)]
		_, err := client.Write(t.Context(), insertMark(), nil)
		checkError(t, "write: "+name, err, ErrUnknownOutcome)
		if i < shared {
			_, err = client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: "a"})
			checkError(t, "upload: "+name, err, ErrUnknownOutcome)
		}
	}
	answer = `{"committed":true,"inserted_ids":["1"],"change":1,"New":1,"new":1}`
	if _, err := client.Write(t.Context(), insertMark(), nil); err != nil {
		t.Errorf("the good answer failed: %v", err)
	}
}

// TestSDK13_RefusalsOfOtherPrograms has answers of the HTTP library of the server or of a proxy.
func TestSDK13_RefusalsOfOtherPrograms(t *testing.T) {
	for _, status := range []int{400, 408, 413, 414, 431, 502, 503, 504} {
		address := rawServer(t, send(fmt.Sprintf("HTTP/1.1 %d Bad\r\nContent-Length: 0\r\n\r\n", status)))
		_, err := newClient(t, address).Write(t.Context(), insertMark(), nil)
		checkError(t, fmt.Sprint(status), err, ErrUnknownOutcome)
	}
}

// TestSDK13_DefectAfterAWrite makes the defect itself, because no answer is known to cause one.
func TestSDK13_DefectAfterAWrite(t *testing.T) {
	got, err := written("write", nil, func() (*WriteResult, bool) { panic(markValue) })
	checkError(t, "panic", err, ErrUnknownOutcome)
	if got != nil || errors.Unwrap(err) != nil {
		t.Errorf("got %v, %v", got, err)
	}
}
