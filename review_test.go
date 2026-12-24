package lobsterdb

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The tests in this file show defects that a security review found.

// TestSDK12_ConnectionStaysOpen has servers that send a part of an answer and then nothing.
func TestSDK12_ConnectionStaysOpen(t *testing.T) {
	const length = "Content-Length: 1000\r\n\r\n"
	for name, answer := range map[string]string{
		"new protocol":        "HTTP/1.1 101 Switching Protocols\r\nUpgrade: x\r\nConnection: upgrade\r\n\r\n",
		"new protocol, body":  "HTTP/1.1 101 Switching Protocols\r\nUpgrade: x\r\nConnection: upgrade\r\n\r\nabc",
		"head for ever":       "HTTP/1.1 103 Early Hints\r\n\r\n",
		"good body":           jsonHead + length + "{",
		"chunk":               jsonHead + "Transfer-Encoding: chunked\r\n\r\n100\r\n{",
		"redirect body":       "HTTP/1.1 302 Found\r\nLocation: /\r\n" + length + "a",
		"body of another 2xx": "HTTP/1.1 201 Created\r\n" + length + "a",
		"error body":          "HTTP/1.1 400 Bad Request\r\nLobster-Api-Version: 1\r\n" + length + "a",
		"error chunk":         "HTTP/1.1 500 Error\r\nLobster-Api-Version: 1\r\nTransfer-Encoding: chunked\r\n\r\n100\r\na",
		"error, no length":    "HTTP/1.1 500 Error\r\nLobster-Api-Version: 1\r\n\r\na",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			closed := make(chan struct{}, 10)
			address := rawServer(t, func(c net.Conn, _ *http.Request) bool {
				_, _ = io.WriteString(c, answer)
				_, _ = c.Read(make([]byte, 1))
				closed <- struct{}{}
				return false
			})
			for _, isWrite := range []bool{false, true} {
				for _, byCaller := range []bool{false, true} {
					client := newClient(t, address, WithTimeout(300*time.Millisecond))
					ctx := t.Context()
					if byCaller {
						client = newClient(t, address)
						var stop context.CancelFunc
						ctx, stop = context.WithTimeout(ctx, 300*time.Millisecond)
						defer stop()
					}
					start := time.Now()
					var err error
					if isWrite {
						_, err = client.Write(ctx, insertMark(), nil)
					} else {
						_, err = client.Query(ctx, Query{Text: "a"})
					}
					if took := time.Since(start); err == nil || took > 2*time.Second {
						t.Fatalf("write %t, limit of the caller %t: %v after %v", isWrite, byCaller, err, took)
					}
					select {
					case <-closed:
					case <-time.After(2 * time.Second):
						t.Fatal("the client did not close the connection")
					}
				}
			}
		})
	}
}

func TestSDK13_StoppedBeforeSending(t *testing.T) {
	var got atomic.Int32
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		got.Add(1)
		answerJSON(w, `{"committed":true,"inserted_ids":[]}`)
	})
	client := newClient(t, server.URL)
	if _, err := client.Write(t.Context(), insertMark(), nil); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	for range 3000 {
		_, err := client.Write(ctx, insertMark(), nil)
		if e, ok := err.(*Error); !ok || e.Kind != ErrTimeout || !strings.Contains(e.Error(), "nothing was sent") {
			t.Fatalf("got %v", err)
		}
	}
	if got.Load() != 1 {
		t.Errorf("the server got %d writes that the caller had stopped", got.Load()-1)
	}
}

func TestSDK13_StoppedBeforeARepetition(t *testing.T) {
	var got atomic.Int32
	ctx, stop := context.WithCancel(t.Context())
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		got.Add(1)
		w.Header().Set("Retry-After", "1") // The client waits at least this long.
		w.WriteHeader(http.StatusServiceUnavailable)
		time.AfterFunc(20*time.Millisecond, stop)
	})
	start := time.Now()
	_, err := newClient(t, server.URL).Describe(ctx)
	if took := time.Since(start); err == nil || took > 900*time.Millisecond {
		t.Errorf("got %v after %v", err, took)
	}
	if got.Load() != 1 {
		t.Errorf("the server got %d requests", got.Load())
	}
}

// peakHeap runs a call and returns the most memory that the heap had more than before.
func peakHeap(call func()) uint64 {
	runtime.GC()
	var before, now runtime.MemStats
	runtime.ReadMemStats(&before)
	done, peak := make(chan struct{}), make(chan uint64)
	go func() {
		highest := uint64(0)
		for {
			runtime.ReadMemStats(&now)
			highest = max(highest, now.HeapAlloc)
			select {
			case <-done:
				peak <- highest - min(highest, before.HeapAlloc)
				return
			case <-time.After(2 * time.Millisecond):
			}
		}
	}()
	call()
	close(done)
	return <-peak
}

func TestSDK12_ManySmallValues(t *testing.T) {
	const size = 16 << 20
	fill := func(before, item, after string) string {
		count := (size - len(before) - len(after)) / (len(item) + 1)
		return before + strings.Repeat(item+",", count-1) + item + after
	}
	// The same name twice is wrong for another reason, so each name here is new.
	names := func(before, value, after string) string {
		var text strings.Builder
		text.WriteString(before)
		for i := 0; text.Len() < size-len(after)-20; i++ {
			fmt.Fprintf(&text, `"%06x":%s,`, i, value)
		}
		return text.String() + `"last":` + value + after
	}
	const stats = `],"stats":{"rows":1,"truncated":false}}`
	text := ""
	server := serve(t, func(w http.ResponseWriter, _ *http.Request) { answerJSON(w, text) })
	client := newClient(t, server.URL)
	query := func() error {
		_, err := client.Query(t.Context(), Query{Text: "a"})
		return err
	}
	dryRun := func() error {
		_, err := client.DryRun(t.Context(), insertMark(), nil)
		return err
	}
	history := func() error {
		_, err := client.History(t.Context(), HistoryRequest{})
		return err
	}
	write := func() error {
		_, err := client.Write(t.Context(), insertMark(), nil)
		return err
	}
	for name, test := range map[string]struct {
		text string
		call func() error
	}{
		"rows":         {fill(`{"columns":["a"],"types":["float"],"rows":[`, "[1]", stats), query},
		"empty rows":   {fill(`{"columns":[],"types":[],"rows":[`, "[]", stats), query},
		"wide row":     {fill(`{"columns":["a"],"types":["float"],"rows":[[`, "1", "]"+stats), query},
		"columns":      {fill(`{"columns":[`, `""`, `],"types":[],"rows":[`+stats), query},
		"history":      {fill(`{"more":0,"changes":[`, "{}", "]}"), history},
		"dry run":      {fill(`{"committed":false,"dry_run":true,"more":0,"records":[`, "{}", "]}"), dryRun},
		"inserted ids": {fill(`{"committed":true,"inserted_ids":[`, `"1"`, "]}"), write},
		"defaults":     {fill(`{"committed":true,"inserted_ids":[],"defaults":[`, "{}", "]}"), write},
		"types":        {names(`{"more":0,"changes":[],"types":{"a":{`, `"int"`, "}}}"), history},
		"collections":  {names(`{"more":0,"changes":[],"types":{`, "{}", "}}"), history},
		"fields": {names(`{"committed":false,"dry_run":true,"more":0,"records":[{"collection":"a","id":"1","before":null,"after":{`,
			"1", "}}]}"), dryRun},
	} {
		text = test.text
		var err error
		peak := peakHeap(func() { err = test.call() })
		t.Logf("%s: %d MiB, %v", name, peak>>20, err)
		if peak > 256<<20 {
			t.Errorf("%s: %d MiB of memory for an answer of 16 MiB", name, peak>>20)
		}
		if err == nil {
			t.Errorf("%s: the answer was accepted", name)
		}
	}
}

func TestSDK06_SDK07_ErrorsAsValues(t *testing.T) {
	err := &Error{Kind: ErrRequest, Op: "query", details: &serverText{message: markValue, hint: markToken}}
	for _, object := range []any{err, *err, &err, []*Error{err}, []Error{*err}, map[string]Error{"a": *err}} {
		noMarks(t, fmt.Sprintf("%T", object), object)
	}
}

func TestSDK06_Slog(t *testing.T) {
	failed := &Error{Kind: ErrRequest, details: &serverText{message: markValue}}
	for _, object := range append(dataObjects(), failed, *failed, newClient(t, "http://127.0.0.1:1")) {
		var out bytes.Buffer
		for _, handler := range []slog.Handler{slog.NewTextHandler(&out, nil), slog.NewJSONHandler(&out, nil)} {
			slog.New(handler).With("a", object).Info("x", "b", object, slog.Group("g", "c", object))
		}
		for _, mark := range []string{markValue, markToken, "TUFSS1ZBTFVF"} {
			if strings.Contains(out.String(), mark) {
				t.Errorf("%T shows the value in a log: %s", object, out.String())
			}
		}
	}
}

// TestSDK12_WrongNumberOfRows has numbers that would need too much memory before the first row is read.
func TestSDK12_WrongNumberOfRows(t *testing.T) {
	for _, columns := range []string{"", `"a"`, `"a","b"`} {
		for _, rows := range []string{"-1", "1", "100001", "4611686018427387904", "9223372036854775807"} {
			text := `{"columns":[` + columns + `],"types":[` + columns + `],"rows":[],"stats":{"truncated":false,"rows":` + rows + `}}`
			if _, err := decodeResult([]byte(text)); err == nil {
				t.Errorf("accepted: %s", text)
			}
		}
	}
}

// listenOnBoth gives a listener for each loopback address, with the same port.
func listenOnBoth(t *testing.T) (v4, v6 net.Listener) {
	t.Helper()
	for range 50 {
		v6, err := net.Listen("tcp", "[::1]:0")
		if err != nil {
			t.Fatal(err)
		}
		_, port, _ := net.SplitHostPort(v6.Addr().String())
		if v4, err := net.Listen("tcp", "127.0.0.1:"+port); err == nil {
			return v4, v6
		}
		_ = v6.Close()
	}
	t.Fatal("no port is free on both addresses")
	return nil, nil
}

func TestSDK02_AddressOfLocalhost(t *testing.T) {
	trusted := newAuthority(t)
	der, key := sign(t, &x509.Certificate{
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}, &trusted)
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	for name, test := range map[string]struct {
		address      string
		header       string
		hasV4, hasV6 bool
		want         [2]int32
	}{
		"localhost":                {"http://localhost", "127.0.0.1", true, true, [2]int32{1, 0}},
		"capital letters":          {"http://LocalHost", "127.0.0.1", true, true, [2]int32{1, 0}},
		"localhost, no server":     {"http://localhost", "", false, true, [2]int32{0, 0}},
		"127.0.0.1, no server":     {"http://127.0.0.1", "", false, true, [2]int32{0, 0}},
		"the other one":            {"http://[::1]", "[::1]", true, true, [2]int32{0, 1}},
		"the other one, no server": {"http://[::1]", "", true, false, [2]int32{0, 0}},
		"TLS":                      {"https://localhost", "localhost", true, true, [2]int32{1, 0}},
		"TLS, capital letters":     {"https://LocalHost", "LocalHost", true, true, [2]int32{1, 0}},
		"TLS, no server":           {"https://localhost", "", false, true, [2]int32{0, 0}},
		"TLS, address, no server":  {"https://127.0.0.1", "", false, true, [2]int32{0, 0}},
		"TLS, the other one":       {"https://[::1]", "[::1]", true, true, [2]int32{0, 1}},
		"TLS, other, no server":    {"https://[::1]", "", true, false, [2]int32{0, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			v4, v6 := listenOnBoth(t)
			_, port, _ := net.SplitHostPort(v4.Addr().String())
			var connections [2]atomic.Int32
			for i, listener := range []net.Listener{v4, v6} {
				if i == 0 && !test.hasV4 || i == 1 && !test.hasV6 {
					_ = listener.Close()
					continue
				}
				if strings.HasPrefix(test.address, "https:") {
					listener = tls.NewListener(listener, config)
				}
				server := &http.Server{
					ReadHeaderTimeout: time.Second,
					ConnState: func(_ net.Conn, state http.ConnState) {
						if state == http.StateNew {
							connections[i].Add(1)
						}
					},
					Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if r.Host != test.header+":"+port {
							t.Errorf("the header Host is %q", r.Host)
						}
						answerText(w, "ok")
					}),
				}
				go func() { _ = server.Serve(listener) }()
				defer func() { _ = server.Close() }()
			}
			_, err := newClient(t, test.address+":"+port, WithRootCAs(trusted.pem)).Describe(t.Context())
			if isAnswered := test.want != [2]int32{}; isAnswered != (err == nil) {
				t.Errorf("got %v", err)
			}
			if got := [2]int32{connections[0].Load(), connections[1].Load()}; got != test.want {
				t.Errorf("connections to 127.0.0.1 and ::1: %v, not %v", got, test.want)
			}
		})
	}
}
