package system

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"debian-nas/internal/config"
)

const (
	DefaultTLSCertPath = "/etc/nas/tls/cert.pem"
	DefaultTLSKeyPath  = "/etc/nas/tls/key.pem"
)

type TLSStatus struct {
	Enabled      bool     `json:"enabled"`
	HTTPSPort    int      `json:"https_port"`
	RedirectHTTP bool     `json:"redirect_http"`
	CertExists   bool     `json:"cert_exists"`
	CertPath     string   `json:"cert_path"`
	KeyPath      string   `json:"key_path"`
	Subject      string   `json:"subject,omitempty"`
	Issuer       string   `json:"issuer,omitempty"`
	ExpiresAt    string   `json:"expires_at,omitempty"`
	SANs         []string `json:"sans,omitempty"`
	SelfSigned   bool     `json:"self_signed"`
}

// GenerateSelfSignedCert creates an ECDSA P-256 certificate valid for 10 years including the NAS hostname and local LAN IPs.
func GenerateSelfSignedCert(certPath, keyPath string, extraHosts []string) error {
	if certPath == "" {
		certPath = DefaultTLSCertPath
	}
	if keyPath == "" {
		keyPath = DefaultTLSKeyPath
	}

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("failed generating ECDSA key: %w", err)
	}

	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return err
	}

	host, _ := os.Hostname()
	if host == "" {
		host = "debian-nas"
	}

	dnsNames := []string{"localhost", host}
	if !strings.Contains(host, ".") {
		dnsNames = append(dnsNames, host+".local")
	}
	ips := []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP != nil && !ipNet.IP.IsLoopback() {
				ips = append(ips, ipNet.IP)
			}
		}
	}
	for _, h := range extraHosts {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if ip := net.ParseIP(h); ip != nil {
			ips = append(ips, ip)
		} else {
			dnsNames = append(dnsNames, h)
		}
	}

	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   host,
			Organization: []string{"Debian NAS Appliance"},
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return fmt.Errorf("failed creating X.509 certificate: %w", err)
	}

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derBytes})
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})

	return SaveCustomTLSCert(certPEM, keyPEM, certPath, keyPath)
}

// SaveCustomTLSCert validates the PEM certificate/key pair before atomically committing both to disk.
func SaveCustomTLSCert(certPEM, keyPEM []byte, certPath, keyPath string) error {
	if certPath == "" {
		certPath = DefaultTLSCertPath
	}
	if keyPath == "" {
		keyPath = DefaultTLSKeyPath
	}
	if len(certPEM) == 0 || len(keyPEM) == 0 {
		return fmt.Errorf("certificate and private key PEM contents are required")
	}
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		return fmt.Errorf("invalid TLS certificate/key pair: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(certPath), 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0700); err != nil {
		return err
	}

	tmpCert := certPath + ".tmp"
	if err := os.WriteFile(tmpCert, certPEM, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpCert, certPath); err != nil {
		_ = os.Remove(tmpCert)
		return err
	}

	tmpKey := keyPath + ".tmp"
	if err := os.WriteFile(tmpKey, keyPEM, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpKey, keyPath); err != nil {
		_ = os.Remove(tmpKey)
		return err
	}
	return nil
}

func InspectTLSCert(certPath string) (subject, issuer, expiresAt string, sans []string, selfSigned, exists bool) {
	if certPath == "" {
		certPath = DefaultTLSCertPath
	}
	data, err := os.ReadFile(certPath)
	if err != nil {
		return "", "", "", nil, false, false
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return "", "", "", nil, false, false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return "", "", "", nil, false, false
	}
	for _, d := range cert.DNSNames {
		sans = append(sans, d)
	}
	for _, ip := range cert.IPAddresses {
		sans = append(sans, ip.String())
	}
	ss := cert.Issuer.String() == cert.Subject.String()
	return cert.Subject.CommonName, cert.Issuer.CommonName, cert.NotAfter.Format("2006-01-02"), sans, ss, true
}

func BuildTLSStatus(cfg *config.Config) TLSStatus {
	st := TLSStatus{
		HTTPSPort: 8443,
		CertPath:  DefaultTLSCertPath,
		KeyPath:   DefaultTLSKeyPath,
	}
	if cfg != nil {
		st.Enabled = cfg.TLSEnabled
		if cfg.HTTPSPort > 0 {
			st.HTTPSPort = cfg.HTTPSPort
		}
		st.RedirectHTTP = cfg.RedirectHTTP
		if cfg.TLSCertPath != "" {
			st.CertPath = cfg.TLSCertPath
		}
		if cfg.TLSKeyPath != "" {
			st.KeyPath = cfg.TLSKeyPath
		}
	}
	st.Subject, st.Issuer, st.ExpiresAt, st.SANs, st.SelfSigned, st.CertExists = InspectTLSCert(st.CertPath)
	return st
}
