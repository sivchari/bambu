// Package testca makes the certificates of fake printers.
package testca

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"math/big"
	"time"
)

// CA is a throwaway certificate authority. Its methods panic when a certificate
// cannot be made.
type CA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// New returns a self-signed authority.
func New() *CA {
	tmpl := template("fake printer CA")
	tmpl.IsCA = true
	tmpl.BasicConstraintsValid = true
	tmpl.KeyUsage = x509.KeyUsageCertSign

	key := newKey()

	return &CA{cert: sign(tmpl, tmpl, key, key), key: key}
}

// Intermediate returns an authority signed by ca.
func (ca *CA) Intermediate(name string) *CA {
	tmpl := template(name)
	tmpl.IsCA = true
	tmpl.BasicConstraintsValid = true
	tmpl.KeyUsage = x509.KeyUsageCertSign

	key := newKey()

	return &CA{cert: sign(tmpl, ca.cert, key, ca.key), key: key}
}

// Certificate returns the authority's own certificate.
func (ca *CA) Certificate() *x509.Certificate { return ca.cert }

// Pool returns a pool holding only this authority.
func (ca *CA) Pool() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)

	return pool
}

// Issue returns a server certificate whose common name is cn, without any
// subject alternative name, as printers have it.
func (ca *CA) Issue(cn string) tls.Certificate {
	tmpl := template(cn)
	tmpl.KeyUsage = x509.KeyUsageDigitalSignature
	tmpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}

	key := newKey()
	leaf := sign(tmpl, ca.cert, key, ca.key)

	return tls.Certificate{Certificate: [][]byte{leaf.Raw}, PrivateKey: key, Leaf: leaf}
}

func template(cn string) *x509.Certificate {
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		panic(fmt.Sprintf("testca: serial number: %v", err))
	}

	return &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
}

func newKey() *ecdsa.PrivateKey {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(fmt.Sprintf("testca: key: %v", err))
	}

	return key
}

func sign(tmpl, parent *x509.Certificate, key, signer *ecdsa.PrivateKey) *x509.Certificate {
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parent, &key.PublicKey, signer)
	if err != nil {
		panic(fmt.Sprintf("testca: create certificate: %v", err))
	}

	cert, err := x509.ParseCertificate(der)
	if err != nil {
		panic(fmt.Sprintf("testca: parse certificate: %v", err))
	}

	return cert
}
