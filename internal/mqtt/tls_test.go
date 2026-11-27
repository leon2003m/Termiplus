package mqtt

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
)

const tlsTestWait = 5 * time.Second

// testPKI is a throwaway CA and a leaf certificate signed by it.
type testPKI struct {
	pool *x509.CertPool
	leaf tls.Certificate
}

func newTestPKI(t *testing.T, dnsNames []string, ips []net.IP) testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "mqtt test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "broker"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     dnsNames,
		IPAddresses:  ips,
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return testPKI{pool: pool, leaf: tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}
}

// tlsBrokerResult is what the fake broker saw for its single connection.
type tlsBrokerResult struct {
	handshakeErr error
	sni          string
	version      uint16
	gotConnect   bool
	// closeErr is the error that ended the read after the reply; a timeout
	// means the client kept the connection open.
	closeErr error
}

// startTLSBroker serves one TLS connection. After the handshake it reads one
// packet, writes reply (if not nil) and then waits for the client to close.
func startTLSBroker(t *testing.T, cfg *tls.Config, reply []byte) (port string, res <-chan tlsBrokerResult) {
	t.Helper()
	l, err := tls.Listen("tcp", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	ch := make(chan tlsBrokerResult, 1)
	go func() {
		var r tlsBrokerResult
		defer func() { ch <- r }()
		c, err := l.Accept()
		if err != nil {
			r.handshakeErr = err
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(tlsTestWait))
		tc := c.(*tls.Conn)
		if err := tc.Handshake(); err != nil {
			r.handshakeErr = err
			return
		}
		st := tc.ConnectionState()
		r.sni, r.version = st.ServerName, st.Version
		br := bufio.NewReader(c)
		if typ, _, err := readPacket(br); err != nil || typ != typeConnect {
			r.closeErr = err
			return
		}
		r.gotConnect = true
		if reply != nil {
			if _, err := c.Write(reply); err != nil {
				r.closeErr = err
				return
			}
		}
		_, r.closeErr = br.ReadByte()
	}()
	_, port, err = net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return port, ch
}

func waitResult(t *testing.T, ch <-chan tlsBrokerResult) tlsBrokerResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(2 * tlsTestWait):
		t.Fatal("broker goroutine did not finish")
		return tlsBrokerResult{}
	}
}

func tlsOpts(host, port string, cfg *tls.Config) Options {
	return Options{
		URL:         "mqtts://" + host + ":" + port,
		ClientID:    "tp-tls",
		TLS:         cfg,
		DialTimeout: 2 * time.Second,
	}
}

func connack(rc byte) []byte { return packet(typeConnack<<4, []byte{0, rc}) }

func TestTLSTrustedCertificate(t *testing.T) {
	pki := newTestPKI(t, []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")})
	port, res := startTLSBroker(t, &tls.Config{Certificates: []tls.Certificate{pki.leaf}}, connack(0))
	cfg := &tls.Config{RootCAs: pki.pool}
	c, err := Dial(tlsOpts("localhost", port, cfg))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	<-c.Done()
	r := waitResult(t, res)
	if !r.gotConnect {
		t.Fatalf("broker did not get CONNECT: %+v", r)
	}
	if r.sni != "localhost" {
		t.Errorf("server saw SNI %q, want the URL host", r.sni)
	}
	if r.version < tls.VersionTLS12 {
		t.Errorf("negotiated TLS version %#x", r.version)
	}
	// Dial must clone the caller's config instead of filling it in.
	if cfg.ServerName != "" {
		t.Errorf("caller tls.Config was mutated: ServerName %q", cfg.ServerName)
	}
}

func TestTLSExplicitServerNameKept(t *testing.T) {
	pki := newTestPKI(t, []string{"broker.example"}, nil)
	port, res := startTLSBroker(t, &tls.Config{Certificates: []tls.Certificate{pki.leaf}}, connack(0))
	// The URL host is an IP that the certificate does not cover; the explicit
	// ServerName must be used for verification and SNI.
	c, err := Dial(tlsOpts("127.0.0.1", port, &tls.Config{RootCAs: pki.pool, ServerName: "broker.example"}))
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	<-c.Done()
	if r := waitResult(t, res); r.sni != "broker.example" {
		t.Errorf("server saw SNI %q", r.sni)
	}
}

func TestTLSUntrustedCertificateRefused(t *testing.T) {
	pki := newTestPKI(t, []string{"localhost"}, []net.IP{net.ParseIP("127.0.0.1")})
	for name, cfg := range map[string]*tls.Config{
		"nil config":   nil,
		"empty config": {},
		"other CA":     {RootCAs: newTestPKI(t, nil, nil).pool},
	} {
		t.Run(name, func(t *testing.T) {
			port, res := startTLSBroker(t, &tls.Config{Certificates: []tls.Certificate{pki.leaf}}, connack(0))
			c, err := Dial(tlsOpts("localhost", port, cfg))
			if err == nil {
				c.Close()
				t.Fatal("untrusted certificate accepted")
			}
			if r := waitResult(t, res); r.gotConnect {
				t.Error("client sent CONNECT over an untrusted connection")
			}
		})
	}
}

func TestTLSWrongHostRefused(t *testing.T) {
	pki := newTestPKI(t, []string{"other.example"}, nil)
	port, res := startTLSBroker(t, &tls.Config{Certificates: []tls.Certificate{pki.leaf}}, connack(0))
	c, err := Dial(tlsOpts("localhost", port, &tls.Config{RootCAs: pki.pool}))
	if err == nil {
		c.Close()
		t.Fatal("certificate for another host accepted")
	}
	var hostErr x509.HostnameError
	if !errors.As(err, &hostErr) {
		t.Errorf("want a hostname error, got %v", err)
	}
	if r := waitResult(t, res); r.gotConnect {
		t.Error("client sent CONNECT to a host with the wrong certificate")
	}
}

func TestTLSDefaultMinVersion(t *testing.T) {
	pki := newTestPKI(t, []string{"localhost"}, nil)
	port, res := startTLSBroker(t, &tls.Config{
		Certificates: []tls.Certificate{pki.leaf},
		MinVersion:   tls.VersionTLS10,
		MaxVersion:   tls.VersionTLS11,
	}, connack(0))
	// A nil config must still refuse TLS below 1.2. The version check comes
	// before certificate checks, so the error names the protocol version.
	c, err := Dial(tlsOpts("localhost", port, nil))
	if err == nil {
		c.Close()
		t.Fatal("TLS 1.1 accepted")
	}
	if !strings.Contains(err.Error(), "protocol version") {
		t.Errorf("want a protocol version error, got %v", err)
	}
	if r := waitResult(t, res); r.gotConnect {
		t.Error("client sent CONNECT over TLS 1.1")
	}
}

func TestTLSConnackErrors(t *testing.T) {
	pki := newTestPKI(t, []string{"localhost"}, nil)
	cases := []struct {
		name  string
		reply []byte
		want  string
	}{
		{"not a connack", packet(typePingresp<<4, nil), "expected CONNACK"},
		{"connack too short", packet(typeConnack<<4, []byte{0}), "expected CONNACK"},
		{"connack too long", packet(typeConnack<<4, []byte{0, 0, 0}), "expected CONNACK"},
		{"truncated packet (client deadline)", []byte{typeConnack << 4, 2, 0}, "connack"},
		{"rc 1", connack(1), "unacceptable protocol version"},
		{"rc 2", connack(2), "client id rejected"},
		{"rc 3", connack(3), "server unavailable"},
		{"rc 4", connack(4), "bad user name or password"},
		{"rc 5", connack(5), "not authorized"},
		{"rc 6 fallback", connack(6), "code 6"},
		{"rc 255 fallback", connack(255), "code 255"},
		{"broker silent after connect (client deadline)", nil, "connack"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			port, res := startTLSBroker(t, &tls.Config{Certificates: []tls.Certificate{pki.leaf}}, tc.reply)
			c, err := Dial(tlsOpts("localhost", port, &tls.Config{RootCAs: pki.pool}))
			if err == nil {
				c.Close()
				t.Fatal("bad CONNACK accepted")
			}
			if c != nil {
				t.Error("client returned together with an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not contain %q", err, tc.want)
			}
			r := waitResult(t, res)
			if !r.gotConnect {
				t.Fatalf("broker did not get CONNECT: %+v", r)
			}
			var ne net.Error
			if r.closeErr == nil || (errors.As(r.closeErr, &ne) && ne.Timeout()) {
				t.Errorf("client did not close the connection: %v", r.closeErr)
			}
		})
	}
}

func TestConnackReasonNames(t *testing.T) {
	for rc, want := range map[byte]string{
		1: "unacceptable protocol version", 2: "client id rejected", 3: "server unavailable",
		4: "bad user name or password", 5: "not authorized", 0: "code 0", 6: "code 6", 200: "code 200",
	} {
		if got := connackReason(rc); got != want {
			t.Errorf("connackReason(%d) = %q, want %q", rc, got, want)
		}
	}
}

func TestPortOr(t *testing.T) {
	for raw, want := range map[string]string{
		"mqtts://h":          "8883",
		"mqtts://h:1234":     "1234",
		"mqtts://[::1]":      "8883",
		"mqtts://[::1]:4321": "4321",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got := portOr(u, "8883"); got != want {
			t.Errorf("portOr(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestDialMalformedURL(t *testing.T) {
	for _, raw := range []string{
		"mqtts://host:port with space",
		"mqtts://[::1",
		"://nohost",
		"mqtts://%zz",
		"\x7f",
		"",
		"mqtts:///only-path",
	} {
		c, err := Dial(Options{URL: raw, ClientID: "tp-tls", DialTimeout: time.Second})
		if err == nil {
			c.Close()
			t.Errorf("URL %q accepted", raw)
		}
	}
}
