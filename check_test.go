package lobsterdb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
)

// echo sends the value of Lobster-Request-Check back, as the server does.
func echo(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if value := r.Header.Get(checkHeader); value != "" {
			w.Header().Set(checkHeader, value)
		}
		handler(w, r)
	}
}

var statusLine = regexp.MustCompile(`HTTP/1\.1 [0-9]{3}[^\r\n]*\r\n`)

// echoConn does the same for a test that writes the bytes of an answer. Each head must come in one piece.
type echoConn struct {
	net.Conn
	check string
}

func (c echoConn) Write(data []byte) (int, error) {
	if c.check == "" || !statusLine.Match(data) {
		return c.Conn.Write(data)
	}
	_, err := c.Conn.Write(statusLine.ReplaceAll(data, []byte("${0}"+checkHeader+": "+c.check+"\r\n")))
	return len(data), err
}

// otherCheck has the right form, but it belongs to another request.
func otherCheck(check string) string {
	if check[0] == 'a' {
		return "b" + check[1:]
	}
	return "a" + check[1:]
}

// wrongChecks are the values that an answer has in place of the right one.
var wrongChecks = map[string]func(check string) []string{
	"missing":       func(string) []string { return nil },
	"empty":         func(string) []string { return []string{""} },
	"different":     func(c string) []string { return []string{otherCheck(c)} },
	"twice":         func(c string) []string { return []string{c, c} },
	"two values":    func(c string) []string { return []string{c, otherCheck(c)} },
	"a list":        func(c string) []string { return []string{c + ", " + c} },
	"large letters": func(c string) []string { return []string{strings.ToUpper("a" + c[1:])} },
	"too long":      func(c string) []string { return []string{c + "0"} },
	"cut":           func(c string) []string { return []string{c[:31]} },
}

// checkServer answers the requests that isWrong selects with a wrong value, and with an error when the status is not 200.
type checkServer struct {
	*httptest.Server
	count, opened atomic.Int32
	mu            sync.Mutex
	checks        []string
	closes        []bool
}

func newCheckServer(t *testing.T, status int, wrong func(string) []string, isWrong func(n int32) bool) *checkServer {
	s := &checkServer{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := s.count.Add(1)
		values := r.Header[checkHeader]
		s.mu.Lock()
		s.checks, s.closes = append(s.checks, strings.Join(values, " AND ")), append(s.closes, r.Close)
		s.mu.Unlock()
		if len(values) != 1 {
			t.Errorf("%s has %d values", r.URL.Path, len(values))
			return
		}
		h := w.Header()
		h[checkHeader] = values
		if isWrong(n) {
			h[checkHeader] = wrong(values[0])
		}
		h.Set("Lobster-Api-Version", "1")
		h.Set("Lobster-Request-Id", fmt.Sprintf("%032x", n))
		h.Set("Content-Type", typeJSON)
		switch {
		case r.URL.Path == "/healthz":
			answerText(w, "ok")
		case isWrong(n) && status != http.StatusOK:
			h.Set("Retry-After", "0")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":{"code":"not_unique","message":%q}}`, markValue)
		case r.URL.Path == "/v1/query":
			_, _ = fmt.Fprintf(w, `{"columns":["n%d"],"types":["int"],"rows":[],"stats":{"rows":0,"truncated":false}}`, n)
		default:
			_, _ = io.WriteString(w, `{"committed":true,"inserted_ids":["1"]}`)
		}
	}))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			s.opened.Add(1)
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	return s
}

func checkWrongCheck(t *testing.T, name string, err error, want Kind) {
	t.Helper()
	checkError(t, name, err, want)
	var failed *Error
	if !errors.As(err, &failed) {
		return
	}
	if failed.Code != codeWrongCheck || failed.Status != 0 || failed.RequestID != "" || failed.ServerMessage() != "" {
		t.Errorf("%s: the error has parts of the answer: %v, %q", name, err, failed.RequestID)
	}
	if !strings.Contains(err.Error(), minServer) {
		t.Errorf("%s: the text does not name the version of the server: %v", name, err)
	}
}

func TestSDK13_RequestCheck(t *testing.T) {
	for name, wrong := range wrongChecks {
		for _, status := range []int{200, 401, 409, 500, 503} {
			t.Run(fmt.Sprint(name, " ", status), func(t *testing.T) {
				t.Parallel()
				always := func(n int32) bool { return n > 1 }
				for _, isWarm := range []bool{false, true} {
					start := func(isWrong func(int32) bool) (*checkServer, *Client) {
						s := newCheckServer(t, status, wrong, isWrong)
						c := newClient(t, s.URL)
						if !isWarm {
							s.count.Store(1)
						} else if err := c.Health(t.Context()); err != nil {
							t.Fatal(err)
						}
						return s, c
					}
					for op, call := range map[string]func(context.Context, *Client) error{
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
						"dry run": func(ctx context.Context, c *Client) error {
							_, err := c.DryRun(ctx, insertMark(), nil)
							return err
						},
					} {
						s, c := start(always)
						want := ErrUnknownOutcome
						if op == "dry run" {
							want = ErrProtocol
						}
						checkWrongCheck(t, op, call(t.Context(), c), want)
						if s.count.Load() != 2 {
							t.Errorf("%s was sent %d times", op, s.count.Load()-1)
						}
					}

					s, c := start(always)
					_, err := c.Query(t.Context(), Query{Text: "a"})
					checkWrongCheck(t, "query", err, ErrProtocol)
					if s.count.Load() != 3 || s.opened.Load() != 2 {
						t.Errorf("sent %d times on %d connections", s.count.Load()-1, s.opened.Load())
					}

					s, c = start(func(n int32) bool { return n == 2 })
					result, err := c.Query(t.Context(), Query{Text: "a"})
					if err != nil || result.Columns[0] != "n3" || s.opened.Load() != 2 {
						t.Errorf("the repeated query got %v, %v, on %d connections", result, err, s.opened.Load())
					}
					if last := len(s.closes) - 1; !s.closes[last] || s.closes[last-1] {
						t.Errorf("only the repeated query must have a connection for itself: %v", s.closes)
					}
				}
			})
		}
	}
}

// TestSDK13_RequestCheckIsNew looks at each request of the client, also at the repeated ones.
func TestSDK13_RequestCheckIsNew(t *testing.T) {
	s := newCheckServer(t, http.StatusServiceUnavailable, func(c string) []string { return []string{c} },
		func(n int32) bool { return n%3 != 0 })
	client := newClient(t, s.URL)
	for range 3 {
		if _, err := client.Query(t.Context(), Query{Text: "a"}); err != nil {
			t.Fatal(err)
		}
	}
	form, seen := regexp.MustCompile(`^[0-9a-f]{32}$`), map[string]bool{}
	for _, check := range s.checks {
		if !form.MatchString(check) || seen[check] {
			t.Errorf("the value %q is wrong or not new", check)
		}
		seen[check] = true
	}
	if len(seen) != 9 {
		t.Errorf("there are %d values", len(seen))
	}
}

func TestSDK13_NoRandomValue(t *testing.T) {
	server := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("it was sent") })
	client := newClient(t, server.URL)
	before := rand.Reader
	defer func() { rand.Reader = before }()
	rand.Reader = iotest.ErrReader(errors.New(markValue))
	_, err := client.Write(t.Context(), insertMark(), nil)
	checkError(t, "write", err, ErrConfig)
	if err == nil || !strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("got %v", err)
	}
}
