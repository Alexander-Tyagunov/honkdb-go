package lobsterdb

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	mathrand "math/rand/v2"
	"net/http"
	"sync"
	"time"
)

const (
	// usesWriteKeys is the default of WithWriteKeys.
	usesWriteKeys = false
	keyHeader     = "Idempotency-Key"
	// supportTime is how long the client keeps the answer of /v1/info about keys.
	supportTime = 10 * time.Minute
)

// moment is a time on two clocks. The steady one can stop while the computer sleeps, and a person can change the other.
type moment struct{ steady, wall time.Time }

func thisMoment() moment {
	now := time.Now()
	return moment{now, now.Round(0)} // Round takes the steady clock out.
}

// passed returns the longer time of the two clocks. isClear is false when the clock of the computer went back.
func (m moment) passed(now moment) (longest time.Duration, isClear bool) {
	wall := now.wall.Sub(m.wall)
	return max(now.steady.Sub(m.steady), wall), wall >= 0
}

// keySupport is what the client knows about the keys of its server.
type keySupport struct {
	mu      sync.Mutex
	isKnown bool
	// life is how long the server keeps a key. It is 0 when the server has no keys.
	life    time.Duration
	at      moment
	reading *infoRead
}

// infoRead is a request for /v1/info that several writes wait for.
type infoRead struct {
	done   chan struct{}
	life   time.Duration
	failed *Error
}

// keyLife returns how long the server keeps a key. Writes that start together ask one time.
func (t *transport) keyLife(ctx context.Context) (time.Duration, *Error) {
	s := &t.keys
	for {
		s.mu.Lock()
		if s.isKnown {
			if passed, isClear := s.at.passed(t.set.now()); isClear && passed < supportTime {
				defer s.mu.Unlock()
				return s.life, nil
			}
			s.isKnown = false
		}
		read := s.reading
		if read == nil {
			read = &infoRead{done: make(chan struct{})}
			s.reading = read
			s.mu.Unlock()
			t.lead(ctx, read)
			return read.life, copied(read.failed)
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return 0, ended("info", ctx.Err())
		case <-read.done:
		}
		// The time limit of another call, or its caller, says nothing about this one.
		if read.failed == nil || read.failed.cause == nil {
			return read.life, copied(read.failed)
		}
	}
}

// lead reads for all writes that wait.
func (t *transport) lead(ctx context.Context, read *infoRead) {
	read.failed = protocolError("info", "the client failed with the answer")
	defer func() {
		t.keys.mu.Lock()
		t.keys.reading = nil
		t.keys.mu.Unlock()
		close(read.done)
	}()
	read.life, read.failed = t.readKeyLife(ctx)
}

// readKeyLife asks the server now, and keeps only a clear answer.
func (t *transport) readKeyLife(ctx context.Context) (time.Duration, *Error) {
	at := t.set.now()
	got, _, failed := t.attempts(ctx, call{
		op: "info", method: http.MethodGet, path: "/v1/info", want: typeJSON, max: maxResponse,
		isRead: true, canRepeat: true,
	})
	var life time.Duration
	if failed == nil {
		if life, failed = lifeOf(got.body); failed != nil {
			return 0, failed
		}
	} else if failed.Status != http.StatusForbidden && failed.Status != http.StatusNotFound {
		return 0, failed
	}
	t.keys.mu.Lock()
	defer t.keys.mu.Unlock()
	t.keys.isKnown, t.keys.life, t.keys.at = true, life, at
	return life, nil
}

// lifeOf returns 0 for a server without keys.
func lifeOf(body []byte) (time.Duration, *Error) {
	var info struct {
		Keys json.RawMessage `json:"idempotency"`
	}
	if decode("info", body, &info) != nil {
		return 0, wrongAnswer("info", body)
	}
	if info.Keys == nil || string(info.Keys) == "null" {
		return 0, nil
	}
	var keys struct {
		Seconds int64 `json:"seconds"`
	}
	const most = 365 * 24 * 60 * 60 // More than each real value, and far from the limit of a time.Duration.
	if !readObject(info.Keys, &keys) || keys.Seconds <= 0 {
		return 0, notLobster("info")
	}
	return time.Duration(min(keys.Seconds, most)) * time.Second, nil
}

// forget makes the next write ask the server again.
func (s *keySupport) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.isKnown = false
}

// newKey returns 128 random bits as 22 characters.
func newKey() (string, error) {
	var value [16]byte
	if _, err := io.ReadFull(rand.Reader, value[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}

// write sends a write. When the server keeps keys and the answer is lost, it sends the same bytes with the same key
// again, and the server saves them only one time.
func (t *transport) write(caller context.Context, call call) (got answer, failed *Error) {
	caller = fromCaller(caller)
	if !t.set.writeKeys {
		got, _, failed = t.attempts(caller, call)
		return got, failed
	}
	ctx, stop := context.WithTimeout(caller, t.set.call)
	defer stop()
	// attempts looks at the time again before the first byte.
	if end, _ := ctx.Deadline(); isOver(call.start, end, t.set.now()) {
		return answer{}, notSent(timeIsOver(call.op))
	}
	life, failed := t.keyLife(ctx)
	if failed != nil {
		return answer{}, writeNotSent(call.op, failed)
	}
	if life > 0 {
		key, err := newKey()
		if err != nil {
			return answer{}, notSent(refuseConfig("the random source of this computer failed"))
		}
		call.key = key
	}
	first := t.set.now()
	// open is the first error after which the write can be saved. Then only a clear 200 is a success.
	var open *Error
	defer func() {
		// A program can replace the random source. A panic in it before a later try must not hide the open write.
		if open != nil && recover() != nil {
			got, failed = answer{}, open
		}
	}()
	for try := 1; ; try++ {
		got, again, failed := t.attempts(ctx, call)
		if failed == nil {
			return got, nil
		}
		if open == nil && failed.Kind == ErrUnknownOutcome {
			open = failed
		}
		if try == 1 && call.key != "" && failed.Status == http.StatusBadRequest {
			t.keys.forget() // Another server can be behind the address now, one that does not know keys.
		}
		// An answer with a status had the right check value, so it is for this request.
		canRepeat := call.key != "" && failed.Status == 0 && again != -1 && try < maxAttempts
		lifeNow := time.Duration(0)
		if canRepeat {
			lifeNow = t.keyLifeNow(ctx, try)
		}
		if lifeNow == 0 {
			if open != nil {
				return answer{}, open
			}
			return answer{}, failed
		}
		call.isFresh = true
		// The time limit of the call also counts. This is a second limit, for a server that forgets keys early.
		call.isTooOld = func(now moment) bool {
			passed, isClear := first.passed(now)
			return !isClear || passed > min(life, lifeNow)/2
		}
	}
}

// keyLifeNow waits, and then asks the server how long it keeps a key now. It returns 0 when no other try can follow.
func (t *transport) keyLifeNow(ctx context.Context, try int) time.Duration {
	select {
	case <-ctx.Done():
		return 0
	case <-time.After(mathrand.N(firstDelay << try)):
	}
	life, failed := t.readKeyLife(ctx)
	if failed != nil || ctx.Err() != nil {
		return 0
	}
	return life
}

// writeNotSent makes the error of a write from that of the request before it.
func writeNotSent(op string, failed *Error) *Error {
	failed.Op = op
	const reason = "the client could not ask the server about keys, nothing was sent"
	if failed.reason == "" {
		failed.reason = reason
	} else {
		failed.reason += ": " + reason
	}
	return failed
}

func copied(failed *Error) *Error {
	if failed == nil {
		return nil
	}
	other := *failed
	return &other
}
