package lobsterdb

import (
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const proxyTargets = "LOBSTER_TEST_PROXY_TARGETS"

// TestSDK05_NoProxyFromEnvironment runs itself again for each variable, because net/http reads the
// environment one time for each process. net/http makes its own exception for loopback, so a host
// that is not loopback and the setting itself show that the protection is ours.
func TestSDK05_NoProxyFromEnvironment(t *testing.T) {
	if targets := os.Getenv(proxyTargets); targets != "" {
		callWithProxy(t, strings.Fields(targets))
		return
	}
	t.Parallel()
	var used, answered atomic.Int32
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close() }()
	go func() {
		for {
			connection, err := proxy.Accept()
			if err != nil {
				return
			}
			used.Add(1)
			_ = connection.Close()
		}
	}()
	var targets []string
	for _, host := range []string{"127.0.0.1", "[::1]"} {
		listener, err := net.Listen("tcp", host+":0")
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(
			echo(func(w http.ResponseWriter, _ *http.Request) {
				answered.Add(1)
				answerText(w, "ok")
			}))}
		go func() { _ = server.Serve(listener) }()
		defer func() { _ = server.Close() }()
		targets = append(targets, "http://"+listener.Addr().String())
	}
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(targets[0], "http://"))
	targets = append(targets, "http://localhost:"+port, "https://db.invalid")

	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		for _, mode := range []string{"client", "control"} {
			if mode == "control" && strings.EqualFold(name, "ALL_PROXY") {
				continue // net/http does not know it.
			}
			used.Store(0)
			answered.Store(0)
			command := exec.Command(os.Args[0], "-test.run=^TestSDK05_NoProxyFromEnvironment$")
			command.Env = []string{name + "=http://" + proxy.Addr().String(),
				proxyTargets + "=" + mode + " " + strings.Join(targets, " ")}
			if out, err := command.CombinedOutput(); err != nil {
				t.Errorf("%s, %s: %v\n%s", name, mode, err, out)
			}
			if mode == "client" && (used.Load() != 0 || answered.Load() != 3) {
				t.Errorf("%s: %d connections to the proxy, %d answers", name, used.Load(), answered.Load())
			}
			if mode == "control" && used.Load() == 0 {
				t.Errorf("%s: a client with a proxy did not reach it, so this test shows nothing", name)
			}
		}
	}
}

func callWithProxy(t *testing.T, targets []string) {
	if targets[0] == "control" {
		control := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, Timeout: 5 * time.Second}
		for _, address := range []string{"http://db.invalid", "https://db.invalid"} {
			if response, err := control.Get(address); err == nil {
				_ = response.Body.Close()
			}
		}
		return
	}
	for _, address := range targets[1:] {
		client := newClient(t, address, WithTimeout(5*time.Second))
		if client.calls.http.Proxy != nil {
			t.Error("the transport has a proxy")
		}
		_, err := client.Describe(t.Context())
		if isLocal := strings.HasPrefix(address, "http:"); isLocal != (err == nil) {
			t.Errorf("%s: %v", address, err)
		}
	}
}
