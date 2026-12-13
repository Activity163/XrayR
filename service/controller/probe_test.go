package controller

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/XrayR-project/XrayR/api"
	"github.com/XrayR-project/XrayR/common/mylego"
)

// testTLSCertificate builds an in-memory certificate the probe can hand-shake
// with, valid for node.example.com.
func testTLSCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "node.example.com"},
		DNSNames:     []string{"node.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// tlsListeningPort starts a TLS listener and reports the SNI of every handshake
// it completes, so a test can tell a TLS probe from a bare TCP one.
func tlsListeningPort(t *testing.T, certificate tls.Certificate) (uint32, <-chan string) {
	t.Helper()
	base, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	listener := tls.NewListener(base, &tls.Config{Certificates: []tls.Certificate{certificate}})
	seen := make(chan string, 8)
	go func() {
		for {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			if tlsConnection, ok := connection.(*tls.Conn); ok {
				if handshakeErr := tlsConnection.Handshake(); handshakeErr == nil {
					seen <- tlsConnection.ConnectionState().ServerName
				}
				_ = tlsConnection.Close()
				continue
			}
			_ = connection.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	return uint32(base.Addr().(*net.TCPAddr).Port), seen
}

func TestProbeInboundCompletesATLSHandshakeForTLSNodes(t *testing.T) {
	silenceLogs(t)
	port, serverNames := tlsListeningPort(t, testTLSCertificate(t))

	c := heartbeatController(t, port)
	node := &api.NodeInfo{NodeType: "Vless", NodeID: 1, Port: port, EnableTLS: true, Host: "node.example.com"}
	c.publishState(node, c.currentUsers(), "Vless_0.0.0.0_443")

	require.NoError(t, c.coreHeartbeatMonitor())
	assert.EqualValues(t, 0, c.coreFailures.Load())

	select {
	case name := <-serverNames:
		assert.Equal(t, "node.example.com", name, "the probe must present a usable SNI")
	case <-time.After(3 * time.Second):
		t.Fatal("the TLS listener never completed a handshake")
	}
}

// TestProbeInboundKeepsTCPForRealityNodes pins the boundary: a REALITY inbound
// cannot be hand-shaken by a plain TLS client, so it stays on the TCP probe.
func TestProbeInboundKeepsTCPForRealityNodes(t *testing.T) {
	silenceLogs(t)
	port, serverNames := tlsListeningPort(t, testTLSCertificate(t))

	c := heartbeatController(t, port)
	node := &api.NodeInfo{NodeType: "Vless", NodeID: 1, Port: port, EnableTLS: true, EnableREALITY: true}
	c.publishState(node, c.currentUsers(), "Vless_0.0.0.0_443")

	require.NoError(t, c.coreHeartbeatMonitor())

	select {
	case name := <-serverNames:
		t.Fatalf("a REALITY node must not be probed with a TLS handshake, saw SNI %q", name)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestProbeServerNamePrefersCertDomain(t *testing.T) {
	node := &api.NodeInfo{Host: "node.example.com"}

	assert.Equal(t, "cert.example.com", probeServerName(&mylego.CertConfig{CertDomain: "cert.example.com"}, node))
	assert.Equal(t, "node.example.com", probeServerName(nil, node))
	assert.Equal(t, "node.example.com", probeServerName(&mylego.CertConfig{}, node))
	assert.Equal(t, "localhost", probeServerName(nil, &api.NodeInfo{}))
	assert.Equal(t, "localhost", probeServerName(nil, nil))
}
