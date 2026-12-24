package lobsterdb

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	maxToken       = 1024
	keepAliveProbe = 15 * time.Second
)

var errNotLoopback = errors.New("plain http is only for this computer")

// parseAddress returns the scheme and the host with its port. No error has the address, because it
// can have a password.
func parseAddress(text string) (scheme, host string, err error) {
	address, err := url.Parse(text)
	if err != nil {
		return "", "", refuseConfig("the address is not valid")
	}
	name, port := address.Hostname(), address.Port()
	switch {
	case address.User != nil:
		return "", "", refuseConfig("the address must not have a user or a password")
	case strings.ContainsAny(text, "?#"):
		return "", "", refuseConfig("the address must not have a query or a fragment")
	case address.Path != "" && address.Path != "/", address.Opaque != "":
		return "", "", refuseConfig("the address must not have a path")
	case !isHost(name):
		return "", "", refuseConfig("the address has no valid host")
	}
	switch address.Scheme {
	case "https":
		if port == "" {
			port = "443"
		}
	case "http":
		if !isLoopbackHost(name) {
			return "", "", refuseConfig("plain http is only for this computer. Use https")
		}
		// The header Host has the address too. With https, it keeps the name, as the certificate does.
		if strings.EqualFold(name, "localhost") {
			name = "127.0.0.1"
		}
		if port == "" {
			port = "80"
		}
	default:
		return "", "", refuseConfig("the address must start with https://")
	}
	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
		return "", "", refuseConfig("the port is not valid")
	}
	return address.Scheme, net.JoinHostPort(name, port), nil
}

func isHost(name string) bool {
	if ip, err := netip.ParseAddr(name); err == nil {
		return ip.Zone() == ""
	}
	for _, c := range []byte(name) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '.' {
			return false
		}
	}
	return name != "" && len(name) <= 253
}

// isLoopbackHost accepts only 127.0.0.0/8, ::1 and localhost, each in its usual form. A name with more, such
// as "localhost." or "a.localhost", needs a lookup, so it is not one of them.
func isLoopbackHost(name string) bool {
	if strings.EqualFold(name, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(name)
	return err == nil && ip.Zone() == "" && !ip.Is4In6() && ip.IsLoopback()
}

// newDialer returns the function that makes connections. The name localhost is always 127.0.0.1, without a
// lookup. With onlyLoopback, the function checks each address before the connection.
func newDialer(timeout time.Duration, onlyLoopback bool) dialFunc {
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: keepAliveProbe}
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		if host, port, err := net.SplitHostPort(address); err == nil && strings.EqualFold(host, "localhost") {
			address = net.JoinHostPort("127.0.0.1", port)
		}
		return dialer.DialContext(ctx, network, address)
	}
	if !onlyLoopback {
		return dial
	}
	dialer.ControlContext = func(_ context.Context, _, address string, _ syscall.RawConn) error {
		to, err := netip.ParseAddrPort(address)
		if err != nil || !to.Addr().Unmap().IsLoopback() {
			return errNotLoopback
		}
		return nil
	}
	return dial
}

func checkToken(token string) error {
	if token == "" || len(token) > maxToken {
		return refuseConfig("the token is empty or too long")
	}
	for _, c := range []byte(token) {
		if c <= ' ' || c > '~' {
			return refuseConfig("the token has a character that is not permitted")
		}
	}
	return nil
}
