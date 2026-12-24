package lobsterdb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// rawServer gives each request to answer, which writes bytes to the connection. The connection stays
// open while answer returns true.
func rawServer(t *testing.T, answer func(net.Conn, *http.Request) bool) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var running sync.WaitGroup
	t.Cleanup(func() {
		_ = listener.Close()
		running.Wait()
	})
	running.Go(func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			running.Go(func() {
				defer func() { _ = connection.Close() }()
				_ = connection.SetDeadline(time.Now().Add(20 * time.Second))
				reader := bufio.NewReader(connection)
				for {
					request, err := http.ReadRequest(reader)
					if err != nil {
						return
					}
					if _, err := io.Copy(io.Discard, request.Body); err != nil ||
						!answer(echoConn{connection, request.Header.Get(checkHeader)}, request) {
						return
					}
				}
			})
		}
	})
	return "http://" + listener.Addr().String()
}

func send(text string) func(net.Conn, *http.Request) bool {
	return func(c net.Conn, _ *http.Request) bool {
		_, _ = io.WriteString(c, text)
		return false
	}
}

const jsonHead = "HTTP/1.1 200 OK\r\nLobster-Api-Version: 1\r\nContent-Type: application/json\r\n"

func TestSDK12_BrokenAnswers(t *testing.T) {
	const good = `{"columns":[],"types":[],"rows":[],"stats":{"rows":0,"truncated":false}}`
	// Each of these is good but for one thing, so only the check for that thing can refuse it.
	deep := strings.Replace(good, `"columns":[]`, `"columns":[],"x":`+strings.Repeat("[", 5000)+strings.Repeat("]", 5000), 1)
	for name, test := range map[string]struct {
		answer string
		want   Kind
	}{
		"cut body":           {jsonHead + "Content-Length: 500\r\n\r\n" + good, ErrConnection},
		"cut chunks":         {jsonHead + "Transfer-Encoding: chunked\r\n\r\n48\r\n" + good + "\r\n", ErrConnection},
		"no length":          {jsonHead + "\r\n" + good, ErrProtocol},
		"no answer":          {"", ErrConnection},
		"not HTTP":           {"hello " + markValue + "\r\n\r\n", ErrConnection},
		"cut head":           {"HTTP/1.1 200 OK\r\nContent-", ErrConnection},
		"two lengths":        {jsonHead + "Content-Length: 1\r\nContent-Length: 2\r\n\r\n{}", ErrConnection},
		"wrong length":       {jsonHead + "Content-Length: -1\r\n\r\n{}", ErrConnection},
		"too long":           {jsonHead + "Content-Length: 99999999999\r\n\r\n", ErrProtocol},
		"large head":         {jsonHead + "X: " + strings.Repeat("a", 1<<20) + "\r\n\r\n", ErrConnection},
		"other type":         {strings.Replace(body(good), typeJSON, "text/html", 1), ErrProtocol},
		"no type":            {strings.Replace(body(good), "Content-Type", "Other", 1), ErrProtocol},
		"no version":         {strings.Replace(body(good), "Lobster-Api-Version", "Other", 1), ErrProtocol},
		"other version":      {strings.Replace(body(good), "Version: 1", "Version: 2", 1), ErrProtocol},
		"two versions":       {strings.Replace(body(good), "\r\n", "\r\nLobster-Api-Version: 1\r\n", 1), ErrProtocol},
		"compressed":         {jsonHead + fmt.Sprintf("Content-Encoding: gzip\r\nContent-Length: %d\r\n\r\n%s", len(good), good), ErrProtocol},
		"no content":         {"HTTP/1.1 204 No Content\r\n\r\n", ErrProtocol},
		"new protocol":       {"HTTP/1.1 101 Switching Protocols\r\nUpgrade: x\r\nConnection: upgrade\r\n\r\n", ErrProtocol},
		"not JSON":           {body(markValue), ErrProtocol},
		"text after JSON":    {body(good + "{}"), ErrProtocol},
		"many levels":        {body(deep), ErrProtocol},
		"not UTF-8":          {body(strings.Replace(good, `"columns":[]`, "\"columns\":[],\"x\":\"\xff\"", 1)), ErrProtocol},
		"empty object":       {body("{}"), ErrProtocol},
		"fewer rows":         {body(strings.Replace(good, `"rows":0`, `"rows":3`, 1)), ErrProtocol},
		"null":               {body("null"), ErrProtocol},
		"no mark of the end": {body(strings.Replace(good, `,"truncated":false`, "", 1)), ErrProtocol},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, rawServer(t, send(test.answer)), WithTimeout(5*time.Second))
			_, err := client.Query(t.Context(), Query{Text: markValue})
			checkError(t, "query", err, test.want)
			_, err = client.Write(t.Context(), insertMark(), nil)
			checkError(t, "write", err, ErrUnknownOutcome)
			if errors.Is(err, test.want) {
				t.Errorf("an unknown outcome is also %q", string(test.want))
			}
		})
	}
	client := newClient(t, rawServer(t, send(body(good))))
	if _, err := client.Query(t.Context(), Query{Text: "a"}); err != nil {
		t.Errorf("the good answer failed: %v", err)
	}
}

func body(text string) string {
	return fmt.Sprintf("%sContent-Length: %d\r\n\r\n%s", jsonHead, len(text), text)
}

func TestSDK12_EndlessAnswers(t *testing.T) {
	var sent atomic.Int64
	endless := func(head string) string {
		return rawServer(t, func(c net.Conn, _ *http.Request) bool {
			_, _ = io.WriteString(c, head)
			chunk := "10000\r\n" + strings.Repeat("a", 0x10000) + "\r\n"
			for sent.Store(0); ; sent.Add(0x10000) {
				if _, err := io.WriteString(c, chunk); err != nil {
					return false
				}
			}
		})
	}
	const chunked = "Transfer-Encoding: chunked\r\n\r\n"
	client := newClient(t, endless(jsonHead+chunked))
	_, err := client.Query(t.Context(), Query{Text: "a"})
	checkError(t, "answer", err, ErrProtocol)
	client = newClient(t, endless("HTTP/1.1 400 Bad\r\nLobster-Api-Version: 1\r\n"+chunked))
	_, err = client.Query(t.Context(), Query{Text: "a"})
	checkError(t, "error", err, ErrRequest)
	// The kernel holds some more than the client read.
	if size := sent.Load(); size > 16<<20 {
		t.Errorf("the client read %d bytes of an error", size)
	}
}

func TestSDK12_SlowServers(t *testing.T) {
	wait := func(head string) string {
		return rawServer(t, func(c net.Conn, _ *http.Request) bool {
			_, _ = io.WriteString(c, head)
			_, _ = c.Read(make([]byte, 1))
			return false
		})
	}
	drip := rawServer(t, func(c net.Conn, _ *http.Request) bool {
		_, _ = io.WriteString(c, jsonHead+"Content-Length: 1000\r\n\r\n")
		for {
			if _, err := io.WriteString(c, " "); err != nil {
				return false
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	for name, address := range map[string]string{
		"no head": wait(""), "no body": wait(jsonHead + "Content-Length: 5\r\n\r\n"), "one byte at a time": drip,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, address, WithTimeout(300*time.Millisecond))
			start := time.Now()
			_, err := client.Query(t.Context(), Query{Text: "a"})
			checkError(t, "read", err, ErrTimeout)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("got %v", err)
			}
			_, err = client.Write(t.Context(), insertMark(), nil)
			checkError(t, "write", err, ErrUnknownOutcome)
			if took := time.Since(start); took > 3*time.Second {
				t.Errorf("it took %v", took)
			}

			client = newClient(t, address)
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(100*time.Millisecond, cancel)
			_, err = client.Query(ctx, Query{Text: "a"})
			checkError(t, "stopped", err, ErrTimeout)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestSDK12_Defaults(t *testing.T) {
	set := newClient(t, "https://db.example.com").calls.set
	if set.connect != 5*time.Second || set.call != 40*time.Second || set.file != 150*time.Second {
		t.Errorf("got %+v", set)
	}
	for _, option := range []Option{WithTimeout(0), WithTimeout(-1), WithConnectTimeout(0)} {
		_, err := New("https://db.example.com", "x", option)
		checkError(t, "no limit", err, ErrConfig)
	}
}

func TestSDK13_WritesAreSentOnce(t *testing.T) {
	writes := map[string]func(*Client) error{
		"write": func(c *Client) error {
			_, err := c.Write(t.Context(), insertMark(), nil)
			return err
		},
		"upload": func(c *Client) error {
			_, err := c.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: "a", Content: []byte("b")})
			return err
		},
		"backup": func(c *Client) error {
			_, err := c.Backup(t.Context())
			return err
		},
	}
	const busy = "HTTP/1.1 503 Busy\r\nRetry-After: 0\r\nContent-Length: 0\r\n\r\n"
	for name, write := range writes {
		for _, last := range []string{"", busy, "HTTP/1.1 200 OK\r\n", body(`{"committed":false}`)} {
			var count atomic.Int32
			address := rawServer(t, func(c net.Conn, r *http.Request) bool {
				if r.URL.Path == "/healthz" {
					_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nLobster-Api-Version: 1\r\nContent-Type: text/plain\r\nContent-Length: 3\r\n\r\nok\n")
					return true
				}
				count.Add(1)
				_, _ = io.WriteString(c, last)
				return false
			})
			client := newClient(t, address)
			// The library sends some requests again when a used connection breaks, so use one.
			if err := client.Health(t.Context()); err != nil {
				t.Fatal(err)
			}
			checkError(t, name, write(client), ErrUnknownOutcome)
			time.Sleep(20 * time.Millisecond)
			if count.Load() != 1 {
				t.Errorf("%s after %q was sent %d times", name, last, count.Load())
			}
		}
	}
}

func TestSDK13_ReadsAreRepeatedAtMostTwice(t *testing.T) {
	var count atomic.Int32
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	client := newClient(t, server.URL)
	_, err := client.Describe(t.Context())
	checkError(t, "describe", err, ErrBusy)
	if count.Load() != 3 {
		t.Errorf("sent %d times", count.Load())
	}
	count.Store(0)
	_, err = client.DryRun(t.Context(), insertMark(), nil)
	checkError(t, "dry run", err, ErrBusy)
	if ready, err := client.Ready(t.Context()); ready || err != nil {
		t.Errorf("ready: %t, %v", ready, err)
	}
	if count.Load() != 2 {
		t.Errorf("a dry run and ready were sent %d times", count.Load())
	}
}

func TestSDK13_RetryAfterDoesNotPassTheLimit(t *testing.T) {
	var count atomic.Int32
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		w.Header().Set("Retry-After", "60000")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	start := time.Now()
	_, err := newClient(t, server.URL, WithTimeout(2*time.Second)).Describe(t.Context())
	checkError(t, "describe", err, ErrBusy)
	if count.Load() != 1 || time.Since(start) > time.Second {
		t.Errorf("sent %d times in %v", count.Load(), time.Since(start))
	}
}

func TestSDK13_NoServer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := "http://" + listener.Addr().String()
	_ = listener.Close()
	_, err = newClient(t, address).Write(t.Context(), insertMark(), nil)
	// Nothing was sent, so the outcome is clear.
	checkError(t, "write", err, ErrConnection)
}

func TestSDK13_DryRunThatWasSaved(t *testing.T) {
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		answerJSON(w, `{"committed":true,"inserted_ids":["1"],"change":1}`)
	})
	_, err := newClient(t, server.URL).DryRun(t.Context(), insertMark(), nil)
	checkError(t, "dry run", err, ErrUnknownOutcome)
}

func TestLargeRequestsAreNotSent(t *testing.T) {
	server := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("it was sent") })
	client := newClient(t, server.URL)
	_, err := client.Query(t.Context(), Query{Text: strings.Repeat("a", maxRequest)})
	checkError(t, "query", err, ErrRequest)
	_, err = client.UploadFile(t.Context(), FilePlace{"c", 1, "f"}, NewFile{Name: "a", Content: make([]byte, maxFile+1)})
	checkError(t, "file", err, ErrRequest)
}
