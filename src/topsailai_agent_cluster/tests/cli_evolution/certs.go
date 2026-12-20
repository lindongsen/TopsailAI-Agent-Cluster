package clievolution

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"time"
)

// CertFiles holds the paths of the certificates generated for one run.
type CertFiles struct {
	CA         string
	ServerCert string
	ServerKey  string
	ClientCert string
	ClientKey  string
}

// GenerateCertificates creates a private CA, a server certificate and one
// client certificate whose SAN matches endpointID. Both SAN and CN carry the
// identity the channel validation checks, so the generated certificate and the
// configured Endpoint ID cannot disagree.
func GenerateCertificates(dir, endpointID string) (CertFiles, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CertFiles{}, fmt.Errorf("generate CA key: %w", err)
	}
	caTemplate := certificateTemplate("ca", true, nil)
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return CertFiles{}, fmt.Errorf("create CA certificate: %w", err)
	}
	caCert, caKeyPath, err := writeCertificate(dir, "ca", caDER, caKey)
	if err != nil {
		return CertFiles{}, err
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CertFiles{}, fmt.Errorf("generate server key: %w", err)
	}
	serverTemplate := certificateTemplate("agent-cluster-server", false, []string{"localhost", "agent-cluster-server"})
	serverTemplate.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTemplate, caTemplate, &serverKey.PublicKey, caKey)
	if err != nil {
		return CertFiles{}, fmt.Errorf("create server certificate: %w", err)
	}
	serverCert, serverKeyPath, err := writeCertificate(dir, "server", serverDER, serverKey)
	if err != nil {
		return CertFiles{}, err
	}
	clientKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return CertFiles{}, fmt.Errorf("generate client key: %w", err)
	}
	clientTemplate := certificateTemplate(endpointID, false, []string{endpointID})
	clientTemplate.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	clientDER, err := x509.CreateCertificate(rand.Reader, clientTemplate, caTemplate, &clientKey.PublicKey, caKey)
	if err != nil {
		return CertFiles{}, fmt.Errorf("create client certificate: %w", err)
	}
	clientCert, clientKeyPath, err := writeCertificate(dir, "client", clientDER, clientKey)
	if err != nil {
		return CertFiles{}, err
	}
	if _, err := os.Stat(caKeyPath); err != nil {
		return CertFiles{}, fmt.Errorf("CA key path %s: %w", caKeyPath, err)
	}
	return CertFiles{CA: caCert, ServerCert: serverCert, ServerKey: serverKeyPath, ClientCert: clientCert, ClientKey: clientKeyPath}, nil
}

// certificateTemplate builds one P-256 certificate template.
func certificateTemplate(name string, ca bool, dnsNames []string) *x509.Certificate {
	return &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  ca,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign | x509.KeyUsageKeyEncipherment,
		DNSNames:              dnsNames,
	}
}

// writeCertificate writes a certificate and its key as PEM files.
func writeCertificate(dir, name string, der []byte, key *ecdsa.PrivateKey) (string, string, error) {
	certPath := filepath.Join(dir, name+".pem")
	keyPath := filepath.Join(dir, name+"-key.pem")
	if err := writePEM(certPath, "CERTIFICATE", der); err != nil {
		return "", "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", fmt.Errorf("marshal key %s: %w", keyPath, err)
	}
	if err := writePEM(keyPath, "EC PRIVATE KEY", keyDER); err != nil {
		return "", "", err
	}
	return certPath, keyPath, nil
}

// writePEM encodes one PEM block into a file created with owner-only mode.
func writePEM(path, blockType string, der []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create certificate %s: %w", path, err)
	}
	if err := pem.Encode(file, &pem.Block{Type: blockType, Bytes: der}); err != nil {
		_ = file.Close()
		return fmt.Errorf("write certificate %s: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close certificate %s: %w", path, err)
	}
	return nil
}
