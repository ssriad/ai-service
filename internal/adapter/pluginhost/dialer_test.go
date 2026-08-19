package pluginhost

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	airuntimepluginv1 "github.com/airuntime/platform/gen/go/airuntime/plugin/v1"
	perr "github.com/airuntime/platform/internal/platform/errors"
)

// testPKI is a minimal self-signed CA + one leaf certificate pair, written
// to temp files, so Dialer's construction and dial paths are exercised
// against REAL certificate material rather than mocked out.
type testPKI struct {
	caFile, serverCertFile, serverKeyFile string
	clientCertFile, clientKeyFile         string
	serverTLSConfig                       *tls.Config
}

func newTestPKI(t *testing.T) testPKI {
	t.Helper()
	dir := t.TempDir()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	issueLeaf := func(cn string, ips []net.IP) (certPEM, keyPEM []byte) {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template := &x509.Certificate{
			SerialNumber: big.NewInt(2),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
			DNSNames:     []string{"localhost"},
			IPAddresses:  ips,
		}
		der, err := x509.CreateCertificate(rand.Reader, template, caCert, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
		return
	}

	serverCertPEM, serverKeyPEM := issueLeaf("plugin-instance", []net.IP{net.ParseIP("127.0.0.1")})
	clientCertPEM, clientKeyPEM := issueLeaf("airuntime-host", nil)

	pki := testPKI{
		caFile:         filepath.Join(dir, "ca.pem"),
		serverCertFile: filepath.Join(dir, "server-cert.pem"),
		serverKeyFile:  filepath.Join(dir, "server-key.pem"),
		clientCertFile: filepath.Join(dir, "client-cert.pem"),
		clientKeyFile:  filepath.Join(dir, "client-key.pem"),
	}
	for path, data := range map[string][]byte{
		pki.caFile: caPEM, pki.serverCertFile: serverCertPEM, pki.serverKeyFile: serverKeyPEM,
		pki.clientCertFile: clientCertPEM, pki.clientKeyFile: clientKeyPEM,
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	serverCert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	pki.serverTLSConfig = &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		ClientCAs:    pool,
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	return pki
}

// startTestPluginServer runs a real gRPC PluginService server over mTLS on
// an ephemeral local port, returning the address and a stop function.
func startTestPluginServer(t *testing.T, tlsCfg *tls.Config) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(grpc.Creds(credentials.NewTLS(tlsCfg)))
	airuntimepluginv1.RegisterPluginServiceServer(srv, &stubPluginServer{})
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// stubPluginServer answers Handshake/Health with fixed, valid responses —
// enough to prove an mTLS-dialed connection can complete a real RPC
// round-trip, not to exercise Lifecycle Manager logic (already covered in
// manager_test.go against fakes).
type stubPluginServer struct {
	airuntimepluginv1.UnimplementedPluginServiceServer
}

func (s *stubPluginServer) Handshake(ctx context.Context, req *airuntimepluginv1.HandshakeRequest) (*airuntimepluginv1.HandshakeResponse, error) {
	return &airuntimepluginv1.HandshakeResponse{Name: "com.example.crm", Version: "1.0.0", AbiVersion: 1, MinHostAbi: 1, MaxHostAbi: 1}, nil
}
func (s *stubPluginServer) Health(ctx context.Context, req *airuntimepluginv1.HealthRequest) (*airuntimepluginv1.HealthResponse, error) {
	return &airuntimepluginv1.HealthResponse{Status: airuntimepluginv1.HealthStatus_HEALTH_STATUS_HEALTHY}, nil
}

// --- construction ---

func TestNewDialer_RequiresEveryField(t *testing.T) {
	pki := newTestPKI(t)

	if _, err := NewDialer(TLSConfig{CertFile: pki.clientCertFile, KeyFile: pki.clientKeyFile}, time.Second); err == nil || perr.AsError(err).Code() != "PLUGINDIALER_CA_FILE_REQUIRED" {
		t.Fatalf("expected ca-file-required, got %v", err)
	}
	if _, err := NewDialer(TLSConfig{CAFile: pki.caFile, KeyFile: pki.clientKeyFile}, time.Second); err == nil || perr.AsError(err).Code() != "PLUGINDIALER_CERT_FILE_REQUIRED" {
		t.Fatalf("expected cert-file-required, got %v", err)
	}
	if _, err := NewDialer(TLSConfig{CAFile: pki.caFile, CertFile: pki.clientCertFile}, time.Second); err == nil || perr.AsError(err).Code() != "PLUGINDIALER_KEY_FILE_REQUIRED" {
		t.Fatalf("expected key-file-required, got %v", err)
	}
	full := TLSConfig{CAFile: pki.caFile, CertFile: pki.clientCertFile, KeyFile: pki.clientKeyFile}
	if _, err := NewDialer(full, 0); err == nil || perr.AsError(err).Code() != "PLUGINDIALER_REQUEST_TIMEOUT_REQUIRED" {
		t.Fatalf("expected timeout-required, got %v", err)
	}
}

func TestNewDialer_UnreadableCAFileIsATypedFailure(t *testing.T) {
	pki := newTestPKI(t)
	cfg := TLSConfig{CAFile: filepath.Join(t.TempDir(), "missing.pem"), CertFile: pki.clientCertFile, KeyFile: pki.clientKeyFile}
	if _, err := NewDialer(cfg, time.Second); err == nil || perr.AsError(err).Code() != "PLUGINDIALER_CA_FILE_UNREADABLE" {
		t.Fatalf("expected ca-file-unreadable, got %v", err)
	}
}

func TestNewDialer_InvalidCAFileIsATypedFailure(t *testing.T) {
	pki := newTestPKI(t)
	bad := filepath.Join(t.TempDir(), "bad-ca.pem")
	if err := os.WriteFile(bad, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := TLSConfig{CAFile: bad, CertFile: pki.clientCertFile, KeyFile: pki.clientKeyFile}
	if _, err := NewDialer(cfg, time.Second); err == nil || perr.AsError(err).Code() != "PLUGINDIALER_CA_FILE_INVALID" {
		t.Fatalf("expected ca-file-invalid, got %v", err)
	}
}

func TestNewDialer_InvalidClientCertIsATypedFailure(t *testing.T) {
	pki := newTestPKI(t)
	cfg := TLSConfig{CAFile: pki.caFile, CertFile: pki.caFile, KeyFile: pki.caFile} // CA file is not a valid keypair
	if _, err := NewDialer(cfg, time.Second); err == nil || perr.AsError(err).Code() != "PLUGINDIALER_CLIENT_CERT_INVALID" {
		t.Fatalf("expected client-cert-invalid, got %v", err)
	}
}

// --- real mTLS round-trip ---

func TestDial_CompletesARealMTLSHandshakeAndRPC(t *testing.T) {
	pki := newTestPKI(t)
	addr := startTestPluginServer(t, pki.serverTLSConfig)

	dialer, err := NewDialer(TLSConfig{CAFile: pki.caFile, CertFile: pki.clientCertFile, KeyFile: pki.clientKeyFile}, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	conn, err := dialer.Dial(context.Background(), addr)
	if err != nil {
		t.Fatalf("Dial failed: %v", err)
	}
	manifest, err := conn.Handshake(context.Background(), testEC(), 1)
	if err != nil {
		t.Fatalf("Handshake over mTLS failed: %v", err)
	}
	if manifest.Name != "com.example.crm" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}
}

func TestDial_UntrustedServerCertificateIsRejected(t *testing.T) {
	pki := newTestPKI(t)   // client trusts THIS ca
	other := newTestPKI(t) // server presents a cert signed by a DIFFERENT ca
	addr := startTestPluginServer(t, other.serverTLSConfig)

	dialer, err := NewDialer(TLSConfig{CAFile: pki.caFile, CertFile: pki.clientCertFile, KeyFile: pki.clientKeyFile}, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}

	conn, err := dialer.Dial(context.Background(), addr)
	if err != nil {
		t.Fatal(err) // grpc.NewClient itself never fails; the rejection happens on the first RPC
	}
	if _, err := conn.Handshake(context.Background(), testEC(), 1); err == nil {
		t.Fatal("expected a certificate presented by an untrusted CA to be rejected")
	}
}
