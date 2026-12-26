package lobsterdb

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/rand/v2"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// The server closes an idle connection after 10 s. Close it earlier, so no request meets that.
	idleTime     = 5 * time.Second
	maxConns     = 64
	maxHead      = 32 << 10
	maxErrorBody = 64 << 10
	maxAttempts  = 3
	// The server asks for 5 s. A wrong value must not hold the caller for long.
	maxRetryAfter = 10 * time.Second
	firstDelay    = 200 * time.Millisecond
	// onNewConnection is a time before the next try: the client can try one time more, but not on a connection that
	// had another request.
	onNewConnection time.Duration = -2
)

type transport struct {
	scheme, host string
	// Only this function has the token, and fmt shows a function as an address.
	authorize func(http.Header)
	set       settings
	http      *http.Transport
	// fresh opens a connection for each request.
	fresh *http.Transport
	keys  keySupport
}

func newTransport(scheme, host, token string, set settings) *transport {
	dial := newDialer(set.connect, scheme == "http")
	config := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: set.roots}
	t := &transport{
		scheme:    scheme,
		host:      host,
		authorize: func(h http.Header) { h.Set("Authorization", "Bearer "+token) },
		set:       set,
		http: &http.Transport{
			// No Proxy: a variable of the environment must not send data to another computer.
			DialContext:    quiet(dial),
			DialTLSContext: quiet(secured(dial, config, set.connect)),
			ReadBufferSize: readSize,
			// An empty map turns HTTP/2 off. The server has only HTTP/1.1.
			TLSNextProto:           map[string]func(string, *tls.Conn) http.RoundTripper{},
			DisableCompression:     true,
			DisableKeepAlives:      !set.reuse,
			MaxIdleConnsPerHost:    maxConns,
			MaxConnsPerHost:        maxConns,
			IdleConnTimeout:        idleTime,
			MaxResponseHeaderBytes: maxHead,
		},
	}
	t.fresh = t.http.Clone()
	t.fresh.DisableKeepAlives = true
	return t
}

// call is one request, and what the client can do when it fails.
type call struct {
	op, method, path string
	query            url.Values
	body             []byte
	sends, want      string
	fileName         string
	// fileHash is the hash of the file that an upload replaces, or empty.
	fileHash string
	max      int64
	// isFile: it has the time limit of a file.
	isFile bool
	// isStream: the caller gets the first line of the answer, and reads the others itself.
	isStream bool
	// isRead: it changes nothing, so a lost answer is not an unknown outcome.
	isRead bool
	// canRepeat: the client can send it again itself.
	canRepeat bool
	// isPublic: it needs no token.
	isPublic bool
	// key is for a write that the server saves only one time.
	key string
	// isOnce: it has no key, also when the client uses keys.
	isOnce bool
	// isFresh: it needs a new connection.
	isFresh bool
	// start is the start of a call that can save something, or of the whole edit.
	start moment
	// isTooOld is a second limit for a repeat, or nil.
	isTooOld func(now moment) bool
	// isLate runs before the first byte of a call that can save something. When it returns true, nothing is sent.
	// attempts makes it.
	isLate func() bool
}

type answer struct {
	header http.Header
	body   []byte
	// isReplayed: the server repeats the answer to an earlier write with the same key.
	isReplayed bool
	// stream has the lines after body when the call has isStream. The caller must close it.
	stream *stream
}

func (a answer) requestID() string { return requestID(a.header) }

// requestID returns nothing for a text of another form, because it can come into a log.
func requestID(header http.Header) string {
	id := header.Get("Lobster-Request-Id")
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return ""
	}
	return id
}

// do sends a call, and sends a read again after an error that can go away.
func (t *transport) do(caller context.Context, call call) (answer, error) {
	got, _, failed := t.attempts(fromCaller(caller), call)
	if failed != nil {
		return got, failed
	}
	return got, nil
}

// isOver tells if a call that began at start must have ended. Timers can stop while the computer sleeps, so this looks at
// two clocks. When that of the computer went back, only the steady one counts.
func isOver(start moment, end time.Time, now moment) bool {
	passed, _ := start.passed(now)
	return passed >= end.Sub(start.steady)
}

func timeIsOver(op string) *Error {
	return &Error{Kind: ErrTimeout, Op: op, reason: "the time is over", cause: context.DeadlineExceeded}
}

func (t *transport) limitOf(call call) time.Duration {
	switch {
	case call.isStream:
		return t.set.export
	case call.isFile:
		return t.set.file
	}
	return t.set.call
}

// attempts is do, and also returns again of the last try, as once does.
func (t *transport) attempts(caller context.Context, call call) (_ answer, again time.Duration, _ *Error) {
	end := time.Now().Add(t.limitOf(call))
	if earlier, ok := caller.Deadline(); ok && earlier.Before(end) {
		end = earlier
	}
	// A context without the values of the caller. A trace of net/http in them would see the token.
	ctx, stop := context.WithCancelCause(context.Background())
	ctx, cancel := context.WithDeadline(ctx, end)
	unlink := context.AfterFunc(caller, func() { stop(caller.Err()) })
	release := func() {
		unlink()
		cancel()
		stop(nil)
	}
	isOpen := false
	defer func() {
		if !isOpen {
			release()
		}
	}()
	library := t.http
	if call.isFresh {
		library = t.fresh
	}
	if !call.isRead {
		call.isLate = func() bool {
			now := t.set.now()
			return isOver(call.start, end, now) || call.isTooOld != nil && call.isTooOld(now)
		}
		if call.isLate() {
			return answer{}, -1, notSent(timeIsOver(call.op))
		}
	}
	for attempt := 1; ; attempt++ {
		// The library can take a free connection and send before it looks at the context.
		if stopped := caller.Err(); stopped != nil {
			failed := ended(call.op, stopped)
			if attempt == 1 {
				failed = notSent(failed)
			}
			return answer{}, -1, failed
		}
		got, again, failed := t.once(ctx, call, library)
		if failed == nil {
			if got.stream != nil {
				isOpen = true
				closeBody := got.stream.release
				got.stream.release = func() {
					release()
					closeBody()
				}
			}
			return got, -1, nil
		}
		if again == onNewConnection && library != t.fresh {
			library, again = t.fresh, 0
		}
		if !call.canRepeat || again < 0 || attempt == maxAttempts {
			return answer{}, again, failed
		}
		// Many clients of one busy server must not come back at the same moment.
		delay := again + rand.N(firstDelay<<attempt)
		if time.Until(end) <= delay {
			return answer{}, again, failed
		}
		select {
		case <-ctx.Done():
			return answer{}, again, failed
		case <-time.After(delay):
		}
	}
}

// once sends a call one time. again is the least time before the next try, or negative when another
// try cannot help.
func (t *transport) once(ctx context.Context, call call, library *http.Transport) (
	got answer, again time.Duration, failed *Error,
) {
	check, err := newCheck()
	if err != nil {
		return answer{}, -1, notSent(refuseConfig("the random source of this computer failed"))
	}
	use := &connUse{isLate: call.isLate}
	ctx = httptrace.WithClientTrace(ctx, use.trace())
	// fail makes clear that a write that was sent can be saved.
	fail := func(again time.Duration, err *Error) (answer, time.Duration, *Error) {
		if !use.wasSent() {
			err = notSent(err)
		} else if !call.isRead {
			err = unknown(err)
		}
		return answer{}, again, err
	}
	// A defect must not hide that a write was sent. The value of the panic can have a part of the answer.
	defer func() {
		if !call.isRead && use.wasSent() && recover() != nil {
			got, again, failed = fail(-1, protocolError(call.op, "the client failed with the answer"))
		}
	}()
	late := func() (answer, time.Duration, *Error) {
		use.close()
		// The others are perhaps wrong in the same way.
		t.http.CloseIdleConnections()
		again := time.Duration(0)
		if !call.isRead {
			again = -1 // The answer had the right check value, so no write is sent again after it.
		}
		return fail(again, &Error{Kind: ErrConnection, Op: call.op, reason: "an answer to another request came"})
	}
	address := url.URL{Scheme: t.scheme, Host: t.host, Path: call.path, RawQuery: call.query.Encode()}
	// The library sends a POST or a PUT again only when no byte of it went out.
	request, err := http.NewRequestWithContext(
		ctx, call.method, address.String(), bytes.NewReader(call.body))
	if err != nil {
		return answer{}, -1, refuse("the request is not valid")
	}
	if call.key != "" {
		// With this header and GetBody, the library would send the write again itself, without a look at the clocks.
		request.Header.Set(keyHeader, call.key)
		request.GetBody = nil
	}
	request.Header.Set("User-Agent", "lobsterdb-go")
	request.Header.Set(checkHeader, check)
	request.Header.Set("Accept", call.want)
	if call.sends != "" {
		request.Header.Set("Content-Type", call.sends)
	}
	if call.fileName != "" {
		request.Header.Set("Lobster-File-Name", call.fileName)
	}
	if call.fileHash != "" {
		// Not in the address, because a proxy can write that to its log.
		request.Header.Set("Lobster-File-Expected", call.fileHash)
	}
	if !call.isPublic {
		t.authorize(request.Header)
	}
	// Not http.Client: it follows redirects, and its errors have the address with its query.
	response, err := library.RoundTrip(request)
	if err != nil && use.wasLate() {
		return fail(-1, timeIsOver(call.op))
	}
	if err != nil {
		return fail(lost(ctx, call.op, err))
	}
	closeBody := func() { _ = response.Body.Close() }
	isOpen := false
	defer func() {
		if !isOpen {
			closeBody()
		}
	}()
	// This comes before each other look at the answer, also at its status.
	if !isFor(response.Header, check) {
		use.close()
		t.http.CloseIdleConnections()
		failed := protocolError(call.op, "the answer has no proof that it is for this request. "+
			"This needs a server that sends the header "+checkHeader+" back, as LobsterDB 0.2.0 and later versions do")
		failed.Code = codeWrongCheck
		return fail(onNewConnection, failed)
	}
	if response.StatusCode != http.StatusOK {
		return refused(call, response, use)
	}
	if !isFromAPI(response.Header) {
		return fail(-1, protocolError(call.op, notFromAPI))
	}
	kind, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || kind != call.want || response.Header.Get("Content-Encoding") != "" {
		return fail(-1, notLobster(call.op))
	}
	// Without a length, a broken connection looks like the end of the data.
	if response.ContentLength < 0 && len(response.TransferEncoding) == 0 {
		return fail(-1, protocolError(call.op, "the answer has no length"))
	}
	tooLarge := protocolError(call.op, "the answer is too large")
	if mebibytes := call.max >> 20; mebibytes > 0 {
		tooLarge.Code = codeTooLarge
		tooLarge.reason += " for this client (limit " + strconv.FormatInt(mebibytes, 10) + " MiB)"
	}
	if call.isStream {
		rest := &stream{call.op, bufio.NewReaderSize(response.Body, 64<<10), use, ctx, closeBody}
		head, failed := rest.line()
		if failed == nil {
			isOpen = true
			return answer{header: response.Header, body: head, stream: rest}, -1, nil
		}
		again := time.Duration(-1)
		if failed.Kind == ErrConnection {
			again = 0
		}
		return fail(again, failed)
	}
	if response.ContentLength > call.max {
		return fail(-1, tooLarge)
	}
	body, err := readAll(response, call.max)
	if err != nil {
		return fail(lost(ctx, call.op, err))
	}
	if int64(len(body)) > call.max {
		return fail(-1, tooLarge)
	}
	if !use.isAlone() {
		return late()
	}
	// Without a key, no answer is a repeated one, whatever it says.
	return answer{header: response.Header, body: body, isReplayed: call.key != "" && isReplayed(response.Header)}, -1, nil
}

// readAll reads at most one byte more than max.
func readAll(response *http.Response, max int64) ([]byte, error) {
	if size := response.ContentLength; size >= 0 {
		// The caller compared the size with max.
		body := make([]byte, size)
		if _, err := io.ReadFull(response.Body, body); err != nil {
			return nil, err
		}
		// The library sees the end of the body at the latest now.
		_, _ = response.Body.Read(make([]byte, 1))
		return body, nil
	}
	return io.ReadAll(io.LimitReader(response.Body, max+1))
}

// pathReady is the question if the server is busy, so this answer is not a reason for another try.
const pathReady = "/readyz"

const notFromAPI = "the answer does not come from the API of LobsterDB"

// isFromAPI is false for an answer of a proxy, and of the HTTP library of the server.
func isFromAPI(header http.Header) bool {
	version := header["Lobster-Api-Version"]
	return len(version) == 1 && version[0] == "1"
}

// isReplayed tells if an answer says that it is a repeated one.
func isReplayed(header http.Header) bool {
	value := header["Lobster-Replayed"]
	return len(value) == 1 && value[0] == "yes"
}

// refused makes the error for a status other than 200.
func refused(call call, response *http.Response, use *connUse) (answer, time.Duration, *Error) {
	status := response.StatusCode
	failed := &Error{Kind: kindOf(status), Op: call.op, Status: status, reason: notFromAPI}
	// Below 400 there is no error in the body. After 101, the body is the connection itself: it has no
	// end, and the context does not stop it.
	if status >= 400 && isFromAPI(response.Header) {
		body, err := io.ReadAll(io.LimitReader(response.Body, maxErrorBody+1))
		if err == nil && len(body) <= maxErrorBody && use.isAlone() {
			if wrong := failed.addDetails(body); wrong.Code == codeRepeatedName {
				// It is not clear what this answer means, so it is not one.
				wrong.Status, wrong.RequestID = status, requestID(response.Header)
				if !call.isRead {
					wrong = unknown(wrong)
				}
				return answer{}, -1, wrong
			}
		}
		failed.RequestID = requestID(response.Header)
	}
	if call.key != "" && status == http.StatusConflict && failed.Code == codeSaved {
		failed.Kind, failed.reason = ErrSavedAnswerUnavailable, isSaved
		return answer{}, -1, failed
	}
	if failed.Code != "" {
		failed.reason = failed.reasonOf(!call.isRead)
	}
	// Only an answer of the API with a known code tells that a write saved nothing. A proxy can send each of
	// these after it passed the request on.
	savedNothing := slices.Contains(knownCodes, failed.Code) &&
		(status < 500 || status == http.StatusServiceUnavailable || status == http.StatusInsufficientStorage)
	if !savedNothing && !call.isRead {
		return answer{}, -1, unknown(failed)
	}
	isBusy := status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
	if isBusy && call.path != pathReady {
		return answer{}, retryAfter(response.Header), failed
	}
	return answer{}, -1, failed
}

// retryAfter is negative without a valid header: then nobody asked for another try.
func retryAfter(header http.Header) time.Duration {
	values := header["Retry-After"]
	if len(values) != 1 || !isDigits(values[0]) {
		return -1
	}
	seconds, err := strconv.ParseUint(values[0], 10, 16)
	if err != nil {
		return maxRetryAfter
	}
	return min(time.Duration(seconds)*time.Second, maxRetryAfter)
}

func kindOf(status int) Kind {
	switch {
	case status == http.StatusUnauthorized, status == http.StatusForbidden:
		return ErrAuth
	case status == http.StatusRequestTimeout:
		return ErrTimeout
	case status == http.StatusTooManyRequests, status == http.StatusServiceUnavailable:
		return ErrBusy
	case status >= 500:
		return ErrServer
	case status >= 400:
		return ErrRequest
	default:
		// Also a redirect: the client follows none.
		return ErrProtocol
	}
}

const noAnswerInTime = "there is no answer in time"

// ended makes the error for a context that ended with this error.
func ended(op string, cause error) *Error {
	reason := noAnswerInTime
	if errors.Is(cause, context.Canceled) {
		reason = "the caller stopped the call"
	}
	return &Error{Kind: ErrTimeout, Op: op, reason: reason, cause: cause}
}

// lost makes the error for a missing or broken answer. The text of an error of the library can have a
// part of the answer or of the certificate, so it is not used.
func lost(ctx context.Context, op string, err error) (again time.Duration, _ *Error) {
	if ctx.Err() != nil {
		return -1, ended(op, context.Cause(ctx))
	}
	failed := &Error{Kind: ErrConnection, Op: op, reason: "the connection failed"}
	var certificate *tls.CertificateVerificationError
	var name x509.HostnameError
	var slow net.Error
	switch {
	case errors.As(err, &name):
		failed.reason = "the certificate of the server is for another name"
		return -1, failed
	case errors.As(err, &certificate):
		failed.reason = "the certificate of the server is not valid"
		return -1, failed
	case errors.Is(err, errNotLoopback):
		failed.reason = "plain http is only for this computer, and the name gives another one"
		return -1, failed
	case errors.Is(err, syscall.ECONNREFUSED):
		failed.reason = "no server listens at the address"
	case errors.As(err, &slow) && slow.Timeout():
		failed.Kind, failed.reason = ErrTimeout, noAnswerInTime
	}
	return 0, failed
}
