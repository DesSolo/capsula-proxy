package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"sync"
	"time"
)

// CA выпускает leaf-серты под SNI и кэширует их.
type CA struct {
	cert        *x509.Certificate
	key         *ecdsa.PrivateKey
	defaultName string

	mu    sync.Mutex
	leafs map[string]*tls.Certificate
}

// LoadOrCreate читает CA из файлов, а если их нет или они битые — генерирует новый.
func LoadOrCreate(certPath, keyPath, defaultName string) (*CA, error) {
	ca := &CA{defaultName: defaultName, leafs: map[string]*tls.Certificate{}}
	if err := ca.load(certPath, keyPath); err == nil {
		return ca, nil
	}
	if err := ca.generate(certPath, keyPath); err != nil {
		return nil, err
	}
	log.Printf("СОЗДАН CA -> %s . Добавь его в бандл колонки:", certPath)
	log.Printf("  cat %s >> /etc/ssl/certs/ca-certificates.crt  (на устройстве) и перезапусти voice-agent/ребут", certPath)
	return ca, nil
}

func (ca *CA) load(certPath, keyPath string) error {
	cb, err := os.ReadFile(certPath)
	if err != nil {
		return err
	}
	kb, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	cblock, _ := pem.Decode(cb)
	kblock, _ := pem.Decode(kb)
	if cblock == nil || kblock == nil {
		return errors.New("bad pem")
	}
	if ca.cert, err = x509.ParseCertificate(cblock.Bytes); err != nil {
		return err
	}
	ca.key, err = x509.ParseECPrivateKey(kblock.Bytes)
	return err
}

func (ca *CA) generate(certPath, keyPath string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "capsula-proxy CA", Organization: []string{"capsula-proxy"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	if ca.cert, err = x509.ParseCertificate(der); err != nil {
		return err
	}
	ca.key = key
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644); err != nil {
		return fmt.Errorf("write ca cert: %w", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0600); err != nil {
		return fmt.Errorf("write ca key: %w", err)
	}
	return nil
}

// GetCertificate подходит для tls.Config.GetCertificate.
func (ca *CA) GetCertificate(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
	return ca.Leaf(h.ServerName)
}

func (ca *CA) Leaf(name string) (*tls.Certificate, error) {
	if name == "" {
		name = ca.defaultName
	}
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if c, ok := ca.leafs[name]; ok {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(2, 0, 0),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{name},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, ca.cert.Raw}, PrivateKey: key}
	ca.leafs[name] = c
	return c, nil
}
