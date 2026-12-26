package lobsterdb

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// losingProxy passes requests on to a server, and can lose the answer to a write after the server saved it.
type losingProxy struct {
	server *realServer
	// lose gets the number of the write, starting with 1. It returns 0 to pass the answer on, a status to answer with
	// that and no check value, or -1 to close the connection.
	lose func(n int) int

	writes atomic.Int64
	// replayed counts the answers that the server repeated.
	replayed atomic.Int64
}

func (p *losingProxy) start(t *testing.T) string {
	library := &http.Transport{DisableKeepAlives: true}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		// Without GetBody, net/http does not repeat the write itself.
		request, err := http.NewRequestWithContext(r.Context(), r.Method, "http://"+p.server.address+r.URL.Path,
			io.NopCloser(bytes.NewReader(body)))
		if err != nil {
			t.Error(err)
			return
		}
		request.Header, request.ContentLength = r.Header.Clone(), int64(len(body))
		response, err := library.RoundTrip(request)
		if err != nil {
			panic(http.ErrAbortHandler)
		}
		answer, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		action := 0
		if r.URL.Path == "/v1/write" {
			if isReplayed(response.Header) {
				p.replayed.Add(1)
			}
			action = p.lose(int(p.writes.Add(1)))
		}
		switch {
		case action < 0:
			panic(http.ErrAbortHandler)
		case action > 0:
			w.WriteHeader(action)
			return
		}
		for name, values := range response.Header {
			w.Header()[name] = values
		}
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(answer)
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL
}

func keyClient(t *testing.T, address, token string, use bool) *Client {
	t.Helper()
	client, err := New(address, token, WithWriteKeys(use))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

// The server saves the first try, and a proxy hides its answer.
func TestServer_Keys_LostAnswer(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	token := server.token(t, "write")
	direct := newClientWith(t, "http://"+server.address, token)
	mustWrite(t, direct, collection("notes", "n", "int"))
	count := int64(0)
	for _, status := range []int{-1, 200, 400, 409, 503} {
		for _, use := range []bool{false, true} {
			proxy := &losingProxy{server: server, lose: func(n int) int {
				if n == 1 {
					return status
				}
				return 0
			}}
			client := keyClient(t, proxy.start(t), token, use)
			saved, err := client.Write(t.Context(), []Change{Insert("notes", Record{"n": 1})}, nil)
			count++
			if got := readInt64(t, direct, "notes | agg count()"); got != count {
				t.Fatalf("status %d, keys %v: %d records, want %d", status, use, got, count)
			}
			if !use {
				checkOpen(t, "without keys", err)
				continue
			}
			if err != nil {
				t.Errorf("status %d: %v", status, err)
			} else if !saved.Replayed || len(saved.InsertedIDs) != 1 || saved.InsertedIDs[0] == nil ||
				*saved.InsertedIDs[0] != count || proxy.writes.Load() != 2 || proxy.replayed.Load() != 1 {
				t.Errorf("status %d: %d writes, %d repeated answers", status, proxy.writes.Load(), proxy.replayed.Load())
			}
		}
	}
	// Nothing is lost, so the answer is a new one.
	if saved, err := keyClient(t, "http://"+server.address, token, true).
		Write(t.Context(), []Change{Insert("notes", Record{"n": 1})}, nil); err != nil || saved.Replayed {
		t.Errorf("without a loss: %v", err)
	}
}

// The server stops after it saved and before the client has the answer. Another process then opens the same file.
func TestServer_Keys_Restart(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	token := server.token(t, "write")
	mustWrite(t, newClientWith(t, "http://"+server.address, token), collection("notes", "n", "int"))
	proxy := &losingProxy{server: server, lose: func(n int) int {
		if n > 1 {
			return 0
		}
		server.stop()
		server.start(t, "--backup-dir", filepath.Dir(server.database))
		return -1
	}}
	saved, err := keyClient(t, proxy.start(t), token, true).Write(t.Context(), []Change{Insert("notes", Record{"n": 1})}, nil)
	if err != nil || !saved.Replayed {
		t.Errorf("after a restart: %v", err)
	}
	if got := readInt64(t, newClientWith(t, "http://"+server.address, token), "notes | agg count()"); got != 1 {
		t.Errorf("%d records", got)
	}
}

// Two programs use one token, and the first answer to each write of them is lost.
func TestServer_Keys_TwoPrograms(t *testing.T) {
	t.Parallel()
	server := startServer(t)
	token := server.token(t, "write")
	direct := newClientWith(t, "http://"+server.address, token)
	mustWrite(t, direct, collection("notes", "n", "int"), collection("counters", "n", "int"), Insert("counters", Record{"n": 0}))
	const writes = 10
	var all sync.WaitGroup
	for range 2 {
		proxy := &losingProxy{server: server, lose: func(n int) int { return -(n % 2) }}
		client := keyClient(t, proxy.start(t), token, true)
		all.Go(func() {
			for i := range writes {
				if saved, err := client.Write(context.Background(), []Change{Insert("notes", Record{"n": i})}, nil); err != nil ||
					!saved.Replayed {
					t.Errorf("write %d: %v", i, err)
				}
			}
			addOne := func(_ context.Context, record *RecordView) (Record, error) {
				n, err := record.Int("n")
				return Record{"n": n + 1}, err
			}
			for tries, done := 0, 0; done < writes; tries++ {
				if tries == 20*writes {
					t.Errorf("%d edits of %d after %d tries", done, writes, tries)
					return
				}
				_, err := client.Edit(context.Background(), "counters", 1, []string{"n"}, addOne, nil)
				// The lost answer can be that of a refused write. The client cannot know this, so the result is unknown,
				// and the total shows that nothing was saved.
				if err == nil {
					done++
				} else if !errors.Is(err, ErrRecordChanged) && !errors.Is(err, ErrUnknownOutcome) {
					t.Errorf("edit: %v", err)
					return
				}
			}
		})
	}
	all.Wait()
	if notes, n := readInt64(t, direct, "notes | agg count()"), readInt64(t, direct, "counters | agg sum(n)"); notes != 2*writes ||
		n != 2*writes {
		t.Errorf("%d records and the counter %d, want %d", notes, n, 2*writes)
	}
}
