package lobsterdb

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type authority struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	pem         []byte
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	template := &x509.Certificate{
		Subject: pkix.Name{CommonName: "Test authority"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign,
	}
	der, key := sign(t, template, nil)
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return authority{certificate, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

// sign makes a certificate. Without a parent, it signs itself.
func sign(t *testing.T, template *x509.Certificate, parent *authority) ([]byte, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template.SerialNumber = big.NewInt(time.Now().UnixNano())
	if template.NotAfter.IsZero() {
		template.NotAfter = time.Now().Add(time.Hour)
	}
	template.NotBefore = template.NotAfter.Add(-2 * time.Hour)
	from, signer := template, key
	if parent != nil {
		from, signer = parent.certificate, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, from, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	return der, key
}

func TestSDK03_Certificates(t *testing.T) {
	trusted, other := newAuthority(t), newAuthority(t)
	here := []net.IP{net.IPv4(127, 0, 0, 1)}
	for name, test := range map[string]struct {
		template x509.Certificate
		parent   *authority
		maxTLS   uint16
		reason   string
	}{
		"good":            {template: x509.Certificate{IPAddresses: here}, parent: &trusted},
		"TLS 1.2":         {template: x509.Certificate{IPAddresses: here}, parent: &trusted, maxTLS: tls.VersionTLS12},
		"TLS 1.1":         {x509.Certificate{IPAddresses: here}, &trusted, tls.VersionTLS11, "the connection failed"},
		"other authority": {x509.Certificate{IPAddresses: here}, &other, 0, "is not valid"},
		"signs itself":    {x509.Certificate{IPAddresses: here}, nil, 0, "is not valid"},
		"old":             {x509.Certificate{IPAddresses: here, NotAfter: time.Now().Add(-time.Minute)}, &trusted, 0, "is not valid"},
		"other name":      {x509.Certificate{DNSNames: []string{strings.ToLower(markValue) + ".example"}}, &trusted, 0, "for another name"},
		"only a common name": {
			x509.Certificate{Subject: pkix.Name{CommonName: "127.0.0.1"}}, &trusted, 0, "for another name",
		},
		"a common name and a list of other names": {x509.Certificate{
			Subject: pkix.Name{CommonName: "127.0.0.1"}, DNSNames: []string{"db.example"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 2)},
		}, &trusted, 0, "for another name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requests := 0
			server := httptest.NewUnstartedServer(echo(func(w http.ResponseWriter, _ *http.Request) {
				requests++
				answerText(w, "ok")
			}))
			der, key := sign(t, &test.template, test.parent)
			server.TLS = &tls.Config{
				Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
				MinVersion:   tls.VersionTLS10, MaxVersion: test.maxTLS,
			}
			server.Config.ErrorLog = log.New(io.Discard, "", 0)
			server.StartTLS()
			client := newClient(t, server.URL, WithRootCAs(trusted.pem))
			_, err := client.Describe(t.Context())
			if test.reason == "" && err != nil {
				t.Errorf("got %v", err)
			}
			if test.reason != "" {
				checkError(t, name, err, ErrConnection)
				if err == nil || !strings.Contains(err.Error(), test.reason) ||
					strings.Contains(err.Error(), strings.ToLower(markValue)) {
					t.Errorf("got %v", err)
				}
			}
			// Without the option, nobody trusts the authority of the test.
			_, err = newClient(t, server.URL).Describe(t.Context())
			checkError(t, "roots of the system", err, ErrConnection)
			server.Close()
			if want := map[bool]int{true: 1, false: 0}[test.reason == ""]; requests != want {
				t.Errorf("the server got %d requests", requests)
			}
		})
	}
	for _, text := range []string{"", "x", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"} {
		_, err := New("https://db.example.com", "x", WithRootCAs([]byte(text)))
		checkError(t, "PEM", err, ErrConfig)
	}
}

func TestSDK01_NoPlainTextOnATLSClient(t *testing.T) {
	server := serve(t, func(http.ResponseWriter, *http.Request) { t.Error("the server got a request") })
	_, err := newClient(t, strings.Replace(server.URL, "http:", "https:", 1)).Describe(t.Context())
	checkError(t, "plain server", err, ErrConnection)
}

// TestSDK03_NameLocalhost has https, where the name must stay for the check of the certificate.
func TestSDK03_NameLocalhost(t *testing.T) {
	trusted := newAuthority(t)
	for name, isGood := range map[string]bool{"localhost": true, "a.localhost": false} {
		server := httptest.NewUnstartedServer(echo(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Host, "localhost:") {
				t.Errorf("the header Host is %q", r.Host)
			}
			answerText(w, "ok")
		}))
		der, key := sign(t, &x509.Certificate{DNSNames: []string{name}}, &trusted)
		server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
		server.Config.ErrorLog = log.New(io.Discard, "", 0)
		server.StartTLS()
		_, port, _ := net.SplitHostPort(server.Listener.Addr().String())
		_, err := newClient(t, "https://localhost:"+port, WithRootCAs(trusted.pem)).Describe(t.Context())
		if isGood != (err == nil) {
			t.Errorf("a certificate for %s gave %v", name, err)
		}
		server.Close()
	}
}

// TestSDK12_SlowHandshake has a server that takes the connection and never starts TLS.
func TestSDK12_SlowHandshake(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client := newClient(t, "https://"+listener.Addr().String(), WithConnectTimeout(100*time.Millisecond), WithTimeout(20*time.Second))
	start := time.Now()
	_, err = client.Describe(t.Context())
	checkError(t, "no handshake", err, ErrTimeout)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it took %v", took)
	}
}
