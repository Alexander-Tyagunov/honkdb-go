package lobsterdb

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// savingCall is a call that can save something. Its limit is that of the client.
type savingCall struct {
	name  string
	limit time.Duration
	run   func(context.Context, *Client) error
}

var savingCalls = []savingCall{
	{"write", 40 * time.Second, func(ctx context.Context, c *Client) error {
		_, err := c.Write(ctx, insertMark(), nil)
		return err
	}},
	{"edit", 40 * time.Second, func(ctx context.Context, c *Client) error {
		_, err := c.Edit(ctx, "products", 7, []string{"stock"}, sell(new(int)), nil)
		return err
	}},
	{"upload", 150 * time.Second, func(ctx context.Context, c *Client) error {
		_, err := c.UploadFile(ctx, FilePlace{"notes", 1, "scan"}, NewFile{Name: "a.txt"})
		return err
	}},
	{"backup", 40 * time.Second, func(ctx context.Context, c *Client) error {
		_, err := c.Backup(ctx)
		if errors.Is(err, ErrUnknownOutcome) {
			err = nil // The server of these tests gives the answer to a write.
		}
		return err
	}},
}

// savingServer counts the calls that can save something. onSave runs before their answer, and lost of them get none.
type savingServer struct {
	saves, lost atomic.Int32
	onSave      func()
}

func (s *savingServer) client(t *testing.T, useKeys bool) *Client {
	reads := stockServer()
	return newClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/query":
			reads.ServeHTTP(w, r)
			return
		case "/v1/info":
			answerJSON(w, withKeys)
			return
		}
		s.saves.Add(1)
		if s.onSave != nil {
			s.onSave()
		}
		if s.lost.Add(-1) >= 0 {
			panic(http.ErrAbortHandler)
		}
		answerJSON(w, savedAnswer)
	}).URL, WithWriteKeys(useKeys))
}

func checkNotSent(t *testing.T, name string, err error, kind Kind) {
	t.Helper()
	checkError(t, name, err, kind)
	if err != nil && strings.Count(err.Error(), "nothing was sent") != 1 {
		t.Errorf("%s: %v", name, err)
	}
}

// The clock jumps over the time limit at each place where the client looks at it, one after the other.
func TestSDK13_TimeIsOver(t *testing.T) {
	for _, call := range savingCalls {
		for _, useKeys := range []bool{false, true} {
			for _, clock := range []string{"steady", "computer"} {
				isRepeated := useKeys && (call.name == "write" || call.name == "edit")
				places := 0
				for place := int32(2); ; place++ {
					name := fmt.Sprintf("%s, keys %v, %s clock, place %d", call.name, useKeys, clock, place)
					server := &savingServer{}
					if isRepeated {
						server.lost.Store(1)
					}
					client := server.client(t, useKeys)
					var looks, savesAtJump atomic.Int32
					client.calls.set.now = func() moment {
						now := thisMoment()
						look := looks.Add(1)
						if look == place {
							savesAtJump.Store(server.saves.Load())
						}
						if look >= place && clock == "steady" {
							now.steady = now.steady.Add(call.limit)
						} else if look >= place {
							now.wall = now.wall.Add(call.limit)
						}
						return now
					}
					err := call.run(t.Context(), client)
					if looks.Load() < place {
						if err != nil {
							t.Errorf("%s: %v", name, err)
						}
						break
					}
					places++
					if savesAtJump.Load() == 0 {
						checkNotSent(t, name, err, ErrTimeout)
					} else {
						checkOpen(t, name, err)
					}
					if got := server.saves.Load(); got != savesAtJump.Load() {
						t.Errorf("%s: %d calls were sent, %d of them before the jump", name, got, savesAtJump.Load())
					}
				}
				if places < 2 || isRepeated && places < 6 {
					t.Errorf("%s, keys %v: only %d places", call.name, useKeys, places)
				}
			}
		}
	}
}

// onDial runs a function before each new connection of a library, with its number. An error of it is that of the dial.
func onDial(library *http.Transport, run func(n int32) error) {
	var count atomic.Int32
	dial := library.DialContext
	library.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if err := run(count.Add(1)); err != nil {
			return nil, err
		}
		return dial(ctx, network, address)
	}
}

// The computer sleeps while a connection opens.
func TestSDK13_TimeIsOverWhileConnecting(t *testing.T) {
	for _, wall := range []bool{false, true} {
		sleep := func(clock *keyClock, limit time.Duration) func(int32) error {
			return func(int32) error {
				if wall {
					clock.move(0, limit)
				} else {
					clock.move(limit, 0)
				}
				return nil
			}
		}
		for _, call := range savingCalls {
			if call.name == "edit" {
				continue // Its write uses the connection of its query.
			}
			server, clock := &savingServer{}, &keyClock{}
			client := clock.in(server.client(t, false))
			onDial(client.calls.http, sleep(clock, call.limit))
			checkNotSent(t, call.name, call.run(t.Context(), client), ErrTimeout)
			if server.saves.Load() != 0 {
				t.Errorf("%s was sent", call.name)
			}
		}

		// A dry run saves nothing.
		server, clock := &savingServer{}, &keyClock{}
		client := clock.in(server.client(t, false))
		onDial(client.calls.http, sleep(clock, time.Hour))
		_, _ = client.DryRun(t.Context(), insertMark(), nil)
		if server.saves.Load() != 1 {
			t.Error("the dry run was not sent")
		}

		// A repeat has its own connection.
		server, clock = &savingServer{}, &keyClock{}
		server.lost.Store(1)
		client = clock.in(server.client(t, true))
		onDial(client.calls.fresh, sleep(clock, 40*time.Second))
		_, err := writeMark(client)
		checkOpen(t, "repeat", err)
		if got := server.saves.Load(); got != 1 {
			t.Errorf("%d writes were sent", got)
		}
	}
}

// A complete 200 that the client cannot read is never sent again.
func TestSDK13_UnreadableAnswers(t *testing.T) {
	for _, useKeys := range []bool{false, true} {
		for _, body := range []string{"", "{", "[]", "{}", `{"committed":"yes"}`, `{"committed":false}`, "text/plain"} {
			var writes atomic.Int32
			client := newClient(t, serve(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/info" {
					answerJSON(w, withKeys)
					return
				}
				writes.Add(1)
				if body == "text/plain" {
					answerText(w, savedAnswer)
					return
				}
				answerJSON(w, body)
			}).URL, WithWriteKeys(useKeys))
			_, err := writeMark(client)
			checkError(t, body, err, ErrUnknownOutcome)
			if writes.Load() != 1 {
				t.Errorf("keys %v, %q: %d writes", useKeys, body, writes.Load())
			}
		}
	}
}

func TestSDK13_RefusedConnections(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	for _, isFirstSent := range []bool{false, true} {
		server := newKeyServer(t, withKeys, "lost")
		client := server.client()
		tries := int32(0)
		onDial(client.calls.fresh, func(n int32) error {
			tries = n
			return refused
		})
		if !isFirstSent {
			// The client knows the server already, so the first connection is for the write.
			client.calls.keys.isKnown, client.calls.keys.life, client.calls.keys.at = true, time.Hour, thisMoment()
			onDial(client.calls.http, func(n int32) error {
				if n == 1 {
					return refused
				}
				return nil
			})
		}
		_, err := writeMark(client)
		if isFirstSent {
			checkOpen(t, "one was sent", err)
			server.want("one was sent", 3, 1, 1)
		} else {
			checkNotSent(t, "none was sent", err, ErrConnection)
			server.want("none was sent", 2, 0, 0)
		}
		if tries != 2 {
			t.Errorf("%d later tries", tries)
		}
	}
}

// brokenContext is a context of a program with a defect. Its methods panic from a moment on.
type brokenContext struct {
	context.Context
	isBroken atomic.Bool
}

func (c *brokenContext) look() {
	if c.isBroken.Load() {
		panic(markValue)
	}
}

func (c *brokenContext) Deadline() (time.Time, bool) { c.look(); return c.Context.Deadline() }
func (c *brokenContext) Done() <-chan struct{}       { c.look(); return c.Context.Done() }
func (c *brokenContext) Err() error                  { c.look(); return c.Context.Err() }
func (c *brokenContext) Value(key any) any           { c.look(); return c.Context.Value(key) }

func TestSDK13_BrokenContext(t *testing.T) {
	for _, call := range savingCalls {
		for _, useKeys := range []bool{false, true} {
			for _, end := range []string{"answered", "lost", "stopped"} {
				name := fmt.Sprintf("%s, keys %v, %s", call.name, useKeys, end)
				parent, stop := context.WithCancel(t.Context())
				ctx := &brokenContext{Context: parent}
				server := &savingServer{onSave: func() {
					ctx.isBroken.Store(true)
					if end == "stopped" {
						stop()
						time.Sleep(100 * time.Millisecond)
					}
				}}
				if end == "lost" {
					server.lost.Store(1)
				}
				err := call.run(ctx, server.client(t, useKeys))
				stop()
				isRepeated := useKeys && (call.name == "write" || call.name == "edit")
				saves := int32(1)
				switch {
				case end == "lost" && isRepeated:
					// The context tells nothing any more, so the client can go on.
					saves = 2
					if err != nil {
						t.Errorf("%s: %v", name, err)
					}
				case call.name == "backup" || end == "answered":
					if err != nil {
						t.Errorf("%s: %v", name, err)
					}
				default:
					checkOpen(t, name, err)
				}
				if got := server.saves.Load(); got != saves {
					t.Errorf("%s: %d were sent", name, got)
				}
			}
		}
	}
	// Before anything is sent, the program sees its own panic.
	ctx, server := &brokenContext{Context: t.Context()}, &savingServer{}
	ctx.isBroken.Store(true)
	func() {
		defer func() {
			if recover() != markValue {
				t.Error("the panic is lost")
			}
		}()
		_, _ = server.client(t, false).Write(ctx, insertMark(), nil)
	}()
	if server.saves.Load() != 0 {
		t.Error("a write was sent")
	}
}

type brokenReader struct {
	io.Reader
	isBroken atomic.Bool
}

func (r *brokenReader) Read(to []byte) (int, error) {
	if r.isBroken.Load() {
		panic(markValue)
	}
	return r.Reader.Read(to)
}

// A program can replace the random source. A panic in it must not replace the result of a write that is open.
func TestSDK13_BrokenRandomSource(t *testing.T) {
	source := &brokenReader{Reader: rand.Reader}
	rand.Reader = source
	defer func() { rand.Reader = source.Reader }()
	server := &savingServer{onSave: func() { source.isBroken.Store(true) }}
	server.lost.Store(1)
	_, err := writeMark(server.client(t, true))
	checkOpen(t, "random source", err)
	if server.saves.Load() != 1 {
		t.Errorf("%d writes", server.saves.Load())
	}
}

// A function that panics leaves nothing behind that later calls wait for.
func TestEdit_PanicOfTheFunction(t *testing.T) {
	for _, useKeys := range []bool{false, true} {
		server := &savingServer{}
		client := server.client(t, useKeys)
		var all sync.WaitGroup
		for range 3 * maxConns {
			all.Go(func() {
				defer func() {
					if recover() != markValue {
						t.Error("the panic is lost")
					}
				}()
				_, _ = client.Edit(t.Context(), "products", 7, []string{"stock"},
					func(context.Context, *RecordView) (Record, error) { panic(markValue) }, nil)
			})
		}
		all.Wait()
		for range 2 * maxConns {
			all.Go(func() {
				if _, err := writeMark(client); err != nil {
					t.Error(err)
				}
			})
		}
		all.Wait()
		if got := server.saves.Load(); got != 2*maxConns {
			t.Errorf("%d writes", got)
		}
	}
}
