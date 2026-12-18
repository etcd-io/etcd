// Copyright 2017 The etcd Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package transport

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// tlsHandshakeTimeout bounds how long a single TLS handshake may block.
	tlsHandshakeTimeout = 10 * time.Second
)

// tlsListener overrides a TLS listener so it will reject client
// certificates with insufficient SAN credentials or CRL revoked
// certificates.
type tlsListener struct {
	net.Listener
	connc            chan net.Conn
	donec            chan struct{}
	err              error
	handshakeFailure func(*tls.Conn, error)
	check            tlsCheckFunc
}

type tlsCheckFunc func(context.Context, *tls.Conn) error

// NewTLSListener handshakes TLS connections and performs optional CRL checking.
func NewTLSListener(l net.Listener, tlsinfo *TLSInfo) (net.Listener, error) {
	check := func(context.Context, *tls.Conn) error { return nil }
	return newTLSListener(l, tlsinfo, check)
}

func newTLSListener(l net.Listener, tlsinfo *TLSInfo, check tlsCheckFunc) (net.Listener, error) {
	if tlsinfo == nil || tlsinfo.Empty() {
		l.Close()
		return nil, fmt.Errorf("cannot listen on TLS for %s: KeyFile and CertFile are not presented", l.Addr().String())
	}
	tlscfg, err := tlsinfo.ServerConfig()
	if err != nil {
		l.Close()
		return nil, err
	}

	hf := tlsinfo.HandshakeFailure
	if hf == nil {
		hf = func(*tls.Conn, error) {}
	}

	if len(tlsinfo.CRLFile) > 0 {
		crlFile := tlsinfo.CRLFile
		prevCheck := check
		check = func(ctx context.Context, tlsConn *tls.Conn) error {
			if err := prevCheck(ctx, tlsConn); err != nil {
				return err
			}
			st := tlsConn.ConnectionState()
			if len(st.VerifiedChains) > 0 || len(st.PeerCertificates) > 0 {
				return checkCRL(crlFile, st.VerifiedChains, st.PeerCertificates)
			}
			return nil
		}
	}

	tlsl := &tlsListener{
		Listener:         tls.NewListener(l, tlscfg),
		connc:            make(chan net.Conn),
		donec:            make(chan struct{}),
		handshakeFailure: hf,
		check:            check,
	}
	go tlsl.acceptLoop()
	return tlsl, nil
}

func (l *tlsListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.connc:
		return conn, nil
	case <-l.donec:
		return nil, l.err
	}
}

func checkSAN(ctx context.Context, tlsConn *tls.Conn) error {
	st := tlsConn.ConnectionState()
	if certs := st.PeerCertificates; len(certs) > 0 {
		addr := tlsConn.RemoteAddr().String()
		return checkCertSAN(ctx, certs[0], addr)
	}
	return nil
}

// acceptLoop launches each TLS handshake in a separate goroutine
// to prevent a hanging TLS connection from blocking other connections.
func (l *tlsListener) acceptLoop() {
	var wg sync.WaitGroup
	var pendingMu sync.Mutex

	pending := make(map[net.Conn]struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer func() {
		cancel()
		pendingMu.Lock()
		for c := range pending {
			c.Close()
		}
		pendingMu.Unlock()
		wg.Wait()
		close(l.donec)
	}()

	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			l.err = err
			return
		}

		pendingMu.Lock()
		pending[conn] = struct{}{}
		pendingMu.Unlock()

		wg.Add(1)
		go func() {
			defer func() {
				if conn != nil {
					conn.Close()
				}
				wg.Done()
			}()

			tlsConn := conn.(*tls.Conn)
			_ = tlsConn.SetDeadline(time.Now().Add(tlsHandshakeTimeout))
			herr := tlsConn.Handshake()
			pendingMu.Lock()
			delete(pending, conn)
			pendingMu.Unlock()

			if herr != nil {
				l.handshakeFailure(tlsConn, herr)
				return
			}
			_ = tlsConn.SetDeadline(time.Time{})
			if err := l.check(ctx, tlsConn); err != nil {
				l.handshakeFailure(tlsConn, err)
				return
			}

			select {
			case l.connc <- tlsConn:
				conn = nil
			case <-ctx.Done():
			}
		}()
	}
}

// ConfigureCRLVerification appends a VerifyConnection hook to cfg that
// validates the peer certificate chain against the CRL file configured on
// info. It is a no-op when CRLFile is empty. Any existing VerifyConnection
// hook is called first and its error short-circuits.
func (info TLSInfo) ConfigureCRLVerification(cfg *tls.Config) {
	if len(info.CRLFile) == 0 {
		return
	}
	crlFile := info.CRLFile
	prev := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		if prev != nil {
			if err := prev(cs); err != nil {
				return err
			}
		}
		if len(cs.VerifiedChains) == 0 && len(cs.PeerCertificates) == 0 {
			return nil
		}
		return checkCRL(crlFile, cs.VerifiedChains, cs.PeerCertificates)
	}
}

func loadCRL(crlPath string) (*x509.RevocationList, error) {
	crlBytes, err := os.ReadFile(crlPath)
	if err != nil {
		return nil, err
	}
	return x509.ParseRevocationList(crlBytes)
}

func checkCRL(crlPath string, verifiedChains [][]*x509.Certificate, peerCerts []*x509.Certificate) error {
	return checkCRLAt(crlPath, verifiedChains, peerCerts, time.Now())
}

func checkCRLAt(crlPath string, verifiedChains [][]*x509.Certificate, peerCerts []*x509.Certificate, now time.Time) error {
	// TODO: cache
	crl, err := loadCRL(crlPath)
	if err != nil {
		return err
	}
	if !crl.ThisUpdate.IsZero() && now.Before(crl.ThisUpdate) {
		return fmt.Errorf("transport: CRL is not yet valid (thisUpdate %s)", crl.ThisUpdate.UTC().Format(time.RFC3339))
	}
	if !crl.NextUpdate.IsZero() && now.After(crl.NextUpdate) {
		return fmt.Errorf("transport: CRL has expired (nextUpdate %s)", crl.NextUpdate.UTC().Format(time.RFC3339))
	}

	revokedSerials := make(map[string]struct{}, len(crl.RevokedCertificateEntries))
	for _, rc := range crl.RevokedCertificateEntries {
		if rc.SerialNumber != nil {
			revokedSerials[rc.SerialNumber.String()] = struct{}{}
		}
	}

	var firstErr error
	checkedChain := false
	for _, chain := range verifiedChains {
		if len(chain) == 0 {
			continue
		}
		checkedChain = true
		err := checkChainCRL(crl, revokedSerials, chain)
		if err == nil {
			return nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	if checkedChain {
		return firstErr
	}

	return checkPeerCertsCRL(crl, revokedSerials, peerCerts)
}

func checkChainCRL(crl *x509.RevocationList, revokedSerials map[string]struct{}, chain []*x509.Certificate) error {
	verifiedIssuers := make(map[*x509.Certificate]struct{})
	for i, cert := range chain {
		if cert == nil || !bytes.Equal(crl.RawIssuer, cert.RawIssuer) {
			continue
		}

		var issuerCert *x509.Certificate
		if i+1 < len(chain) {
			issuerCert = chain[i+1]
		} else if bytes.Equal(cert.RawIssuer, cert.RawSubject) {
			issuerCert = cert
		}
		if err := verifyCertAgainstCRL(crl, revokedSerials, verifiedIssuers, cert, issuerCert); err != nil {
			return err
		}
	}
	return nil
}

func checkPeerCertsCRL(crl *x509.RevocationList, revokedSerials map[string]struct{}, peerCerts []*x509.Certificate) error {
	verifiedIssuers := make(map[*x509.Certificate]struct{})
	for _, cert := range peerCerts {
		if cert == nil || !bytes.Equal(crl.RawIssuer, cert.RawIssuer) {
			continue
		}

		issuerCert := findIssuerCert(cert, peerCerts)
		if err := verifyCertAgainstCRL(crl, revokedSerials, verifiedIssuers, cert, issuerCert); err != nil {
			return err
		}
	}
	return nil
}

func verifyCertAgainstCRL(
	crl *x509.RevocationList,
	revokedSerials map[string]struct{},
	verifiedIssuers map[*x509.Certificate]struct{},
	cert *x509.Certificate,
	issuerCert *x509.Certificate,
) error {
	if issuerCert == nil || !bytes.Equal(crl.RawIssuer, issuerCert.RawSubject) {
		return fmt.Errorf("transport: cannot verify CRL signature for issuer %q: issuer certificate not found", crl.Issuer)
	}
	if _, ok := verifiedIssuers[issuerCert]; !ok {
		if err := crl.CheckSignatureFrom(issuerCert); err != nil {
			return fmt.Errorf("transport: CRL signature verification failed: %w", err)
		}
		verifiedIssuers[issuerCert] = struct{}{}
	}
	if cert.SerialNumber != nil {
		if _, ok := revokedSerials[cert.SerialNumber.String()]; ok {
			serial := cert.SerialNumber.Bytes()
			if len(serial) == 0 {
				serial = []byte{0}
			}
			return fmt.Errorf("transport: certificate serial %x revoked", serial)
		}
	}
	return nil
}

func findIssuerCert(cert *x509.Certificate, candidates []*x509.Certificate) *x509.Certificate {
	for _, cand := range candidates {
		if cand == nil {
			continue
		}
		if bytes.Equal(cand.RawSubject, cert.RawIssuer) && cert.CheckSignatureFrom(cand) == nil {
			return cand
		}
	}
	return nil
}

func checkCertSAN(ctx context.Context, cert *x509.Certificate, remoteAddr string) error {
	if len(cert.IPAddresses) == 0 && len(cert.DNSNames) == 0 {
		return nil
	}
	h, _, herr := net.SplitHostPort(remoteAddr)
	if herr != nil {
		return herr
	}
	if len(cert.IPAddresses) > 0 {
		cerr := cert.VerifyHostname(h)
		if cerr == nil {
			return nil
		}
		if len(cert.DNSNames) == 0 {
			return cerr
		}
	}
	if len(cert.DNSNames) > 0 {
		ok, err := isHostInDNS(ctx, h, cert.DNSNames)
		if ok {
			return nil
		}
		errStr := ""
		if err != nil {
			errStr = " (" + err.Error() + ")"
		}
		return fmt.Errorf("tls: %q does not match any of DNSNames %q"+errStr, h, cert.DNSNames)
	}
	return nil
}

func isHostInDNS(ctx context.Context, host string, dnsNames []string) (ok bool, err error) {
	// reverse lookup
	var names []string
	var wildcards []string
	for _, dns := range dnsNames {
		if strings.HasPrefix(dns, "*.") {
			wildcards = append(wildcards, dns[1:])
		} else {
			names = append(names, dns)
		}
	}
	lnames, lerr := net.DefaultResolver.LookupAddr(ctx, host)
	for _, name := range lnames {
		// strip trailing '.' from PTR record
		if name[len(name)-1] == '.' {
			name = name[:len(name)-1]
		}
		for _, wc := range wildcards {
			if strings.HasSuffix(name, wc) {
				return true, nil
			}
		}
		for _, n := range names {
			if n == name {
				return true, nil
			}
		}
	}
	err = lerr

	// forward lookup
	for _, dns := range names {
		addrs, lerr := net.DefaultResolver.LookupHost(ctx, dns)
		if lerr != nil {
			err = lerr
			continue
		}
		for _, addr := range addrs {
			if addr == host {
				return true, nil
			}
		}
	}
	return false, err
}

func (l *tlsListener) Close() error {
	err := l.Listener.Close()
	<-l.donec
	return err
}
