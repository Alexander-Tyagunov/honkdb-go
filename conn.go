package lobsterdb

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"time"
)

// This file gives net/http only the bytes of an answer that a request asked for.

const (
	// readSize is the size of the buffer of net/http. A read for more goes directly to the memory of the body,
	// and never asks for more than the rest of the answer. Each other read gets one byte. So net/http never
	// has bytes that come after the answer.
	readSize = 128
	// settleTime is far more than net/http needs between the end of an answer and its report about that.
	settleTime = time.Second
)

var errNotAsked = errors.New("the server sent data without a request")

// quietConn gives net/http only bytes that belong to an answer. With https, it is above TLS.
type quietConn struct {
	net.Conn

	// free has a value when no call uses the connection.
	free chan struct{}

	mu sync.Mutex
	// isAnswering: from the first byte of a request to the last byte of its answer.
	isAnswering bool
	hasAnswered bool
	isClosed    bool
	// unread is the part of buffer that net/http did not get yet.
	unread []byte
	buffer [4096]byte
}

type dialFunc func(ctx context.Context, network, address string) (net.Conn, error)

func quiet(dial dialFunc) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return newQuietConn(conn), nil
	}
}

func newQuietConn(conn net.Conn) *quietConn {
	c := &quietConn{Conn: conn, free: make(chan struct{}, 1)}
	c.free <- struct{}{}
	return c
}

// secured adds TLS as net/http does it. crypto/tls checks the certificate and its name.
func secured(dial dialFunc, config *tls.Config, timeout time.Duration) dialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return nil, err
		}
		raw, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		named := config.Clone()
		named.ServerName = host
		ctx, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		conn := tls.Client(raw, named)
		if err := conn.HandshakeContext(ctx); err != nil {
			_ = raw.Close()
			return nil, err
		}
		return conn, nil
	}
}

func (c *quietConn) Read(into []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.unread) == 0 {
		isDirect := c.isAnswering && len(into) > readSize
		target := c.buffer[:]
		if isDirect {
			target = into
		}
		c.mu.Unlock()
		n, err := c.Conn.Read(target)
		c.mu.Lock()
		if n == 0 || isDirect {
			return n, err
		}
		c.unread = target[:n]
	}
	if c.isClosed || !c.isAnswering {
		c.drop()
		return 0, errNotAsked
	}
	if len(into) <= readSize {
		into = into[:min(1, len(into))]
	}
	n := copy(into, c.unread)
	c.unread = c.unread[n:]
	return n, nil
}

// Write sends nothing on a connection that got data without a request, because drop closed it. Then net/http
// can use another one.
func (c *quietConn) Write(data []byte) (int, error) {
	c.mu.Lock()
	c.isAnswering = true
	c.mu.Unlock()
	return c.Conn.Write(data)
}

func (c *quietConn) Close() error {
	c.mu.Lock()
	c.isClosed = true
	c.mu.Unlock()
	return c.Conn.Close()
}

// drop runs with the lock.
func (c *quietConn) drop() {
	c.unread, c.isClosed = nil, true
	_ = c.Conn.Close()
}

// take waits for the end of the last answer. net/http can give a connection to a call a moment before that.
func (c *quietConn) take() (isReused bool) {
	select {
	case <-c.free:
	case <-time.After(settleTime):
		_ = c.Close()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hasAnswered
}

// rest marks the end of an answer. It returns true when more bytes came with it, and closes the connection.
// No read can run at the same time.
func (c *quietConn) rest() (hasExtra bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if secure, ok := c.Conn.(*tls.Conn); ok && len(c.unread) == 0 && !c.isClosed {
		// TLS can have a second record in its memory. With a time that is over, it reads only that.
		_ = secure.SetReadDeadline(time.Unix(1, 0))
		n, _ := secure.Read(c.buffer[:])
		_ = secure.SetReadDeadline(time.Time{})
		c.unread = c.buffer[:n]
	}
	c.isAnswering, c.hasAnswered = false, true
	if hasExtra = len(c.unread) > 0; hasExtra {
		c.drop()
	}
	select {
	case c.free <- struct{}{}:
	default:
	}
	return hasExtra
}

func (c *quietConn) hasUnread() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.unread) > 0
}

// connUse is the use of a connection for one request.
type connUse struct {
	// isLate is that of the call, or nil.
	isLate func() bool

	mu       sync.Mutex
	conn     *quietConn
	isSent   bool
	isReused bool
	// isKept: the answer is complete, and net/http keeps the connection.
	isKept   bool
	hasExtra bool
	// isOver: isLate was true, so the connection was closed before the first byte.
	isOver bool
}

func (u *connUse) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		// net/http calls this before it writes the request.
		GotConn: func(info httptrace.GotConnInfo) {
			conn, _ := info.Conn.(*quietConn)
			isReused := conn != nil && conn.take()
			// The computer can sleep while a connection opens. net/http cannot write to a closed one.
			isOver := u.isLate != nil && u.isLate()
			if isOver {
				_ = info.Conn.Close()
			}
			u.mu.Lock()
			defer u.mu.Unlock()
			if isOver {
				u.isOver = true
				return
			}
			u.conn, u.isSent, u.isReused, u.isKept, u.hasExtra = conn, true, isReused, false, false
		},
		// net/http calls this before it looks for more bytes, and before the caller sees the end of the body.
		PutIdleConn: func(err error) {
			u.mu.Lock()
			defer u.mu.Unlock()
			if err == nil && u.conn != nil {
				u.isKept, u.hasExtra = true, u.conn.rest()
			}
		},
	}
}

func (u *connUse) wasLate() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.isOver
}

func (u *connUse) wasSent() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.isSent
}

const (
	// checkHeader has a random value in each request, and the server sends it back. So an answer to another request,
	// from a server or a proxy with a defect, is found. It does not show who the server is: TLS does that.
	checkHeader    = "Lobster-Request-Check"
	codeWrongCheck = "request_check_failed"
)

func newCheck() (string, error) {
	var value [16]byte
	if _, err := io.ReadFull(rand.Reader, value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

// isFor tells if the head of an answer has the value of this request, exactly one time.
func isFor(header http.Header, check string) bool {
	values := header[checkHeader]
	return len(values) == 1 && values[0] == check
}

// isAlone returns false when more bytes came with the answer. Then it is not clear which answer is the right
// one. Call it after the end of the body.
func (u *connUse) isAlone() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	switch {
	case u.conn == nil || !u.isReused:
		return true
	case u.isKept:
		return !u.hasExtra
	default:
		return !u.conn.hasUnread()
	}
}

func (u *connUse) close() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.conn != nil {
		_ = u.conn.Close()
	}
}
