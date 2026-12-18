// Copyright 2026 The etcd Authors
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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type testCertBundle struct {
	cert     *x509.Certificate
	key      *ecdsa.PrivateKey
	certPEM  []byte
	keyPEM   []byte
	certPath string
	keyPath  string
}

func newTestCA(t *testing.T, dir, commonName string, serial int64) *testCertBundle {
	t.Helper()
	return newTestCert(t, dir, commonName, serial, nil, true, nil)
}

func newTestCert(
	t *testing.T,
	dir string,
	commonName string,
	serial int64,
	issuer *testCertBundle,
	isCA bool,
	extUsages []x509.ExtKeyUsage,
) *testCertBundle {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		Subject: pkix.Name{
			Organization: []string{"etcd-test"},
			CommonName:   commonName,
		},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		BasicConstraintsValid: true,
		IsCA:                  isCA,
		ExtKeyUsage:           extUsages,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	if isCA {
		tmpl.KeyUsage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature
	} else {
		tmpl.KeyUsage = x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment
	}

	parentCert := tmpl
	var signingKey any = key
	if issuer != nil {
		parentCert = issuer.cert
		signingKey = issuer.key
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, parentCert, &key.PublicKey, signingKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	prefix := filepath.Join(dir, commonName+"-"+big.NewInt(serial).String())
	certPath := prefix + ".crt"
	keyPath := prefix + ".key"
	require.NoError(t, os.WriteFile(certPath, certPEM, 0o600))
	require.NoError(t, os.WriteFile(keyPath, keyPEM, 0o600))

	return &testCertBundle{
		cert:     cert,
		key:      key,
		certPEM:  certPEM,
		keyPEM:   keyPEM,
		certPath: certPath,
		keyPath:  keyPath,
	}
}

func writeTestCRL(
	t *testing.T,
	crlPath string,
	issuer *testCertBundle,
	revokedSerials []int64,
	thisUpdate time.Time,
	nextUpdate time.Time,
) []byte {
	t.Helper()

	entries := make([]x509.RevocationListEntry, 0, len(revokedSerials))
	for _, s := range revokedSerials {
		entries = append(entries, x509.RevocationListEntry{
			SerialNumber:   big.NewInt(s),
			RevocationTime: time.Now().Add(-time.Minute),
		})
	}
	tmpl := &x509.RevocationList{
		Number:                    big.NewInt(1),
		ThisUpdate:                thisUpdate,
		NextUpdate:                nextUpdate,
		RevokedCertificateEntries: entries,
	}
	crlDER, err := x509.CreateRevocationList(rand.Reader, tmpl, issuer.cert, issuer.key)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(crlPath, crlDER, 0o600))
	return crlDER
}

func runTLSHandshake(
	t *testing.T,
	serverTLSInfo *TLSInfo,
	useVerifyConnection bool,
	clientRootCA *testCertBundle,
	clientChain ...*testCertBundle,
) error {
	t.Helper()

	var (
		ln          net.Listener
		err         error
		handshakeCh = make(chan error, 1)
	)

	if useVerifyConnection {
		cfg, cfgErr := serverTLSInfo.ServerConfig()
		require.NoError(t, cfgErr)
		serverTLSInfo.ConfigureCRLVerification(cfg)

		rawLn, listenErr := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, listenErr)
		ln = tls.NewListener(rawLn, cfg)
	} else {
		infoCopy := *serverTLSInfo
		infoCopy.HandshakeFailure = func(_ *tls.Conn, herr error) {
			select {
			case handshakeCh <- herr:
			default:
			}
		}
		rawLn, listenErr := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, listenErr)
		ln, err = NewTLSListener(rawLn, &infoCopy)
		require.NoError(t, err)
	}
	defer ln.Close()

	serverDone := make(chan error, 1)
	go func() {
		conn, acceptErr := ln.Accept()
		if acceptErr != nil {
			serverDone <- acceptErr
			return
		}
		defer conn.Close()
		if useVerifyConnection {
			tlsConn := conn.(*tls.Conn)
			if herr := tlsConn.Handshake(); herr != nil {
				serverDone <- herr
				return
			}
		}
		_, _ = conn.Write([]byte("ok"))
		serverDone <- nil
	}()

	rootPool := x509.NewCertPool()
	rootPool.AddCert(clientRootCA.cert)

	certs := make([][]byte, 0, len(clientChain))
	for _, b := range clientChain {
		certs = append(certs, b.cert.Raw)
	}
	clientTLSCert := tls.Certificate{
		Certificate: certs,
		PrivateKey:  clientChain[0].key,
		Leaf:        clientChain[0].cert,
	}

	clientCfg := &tls.Config{
		RootCAs:      rootPool,
		Certificates: []tls.Certificate{clientTLSCert},
		ServerName:   "127.0.0.1",
	}

	conn, dialErr := tls.Dial("tcp", ln.Addr().String(), clientCfg)
	if dialErr != nil {
		if useVerifyConnection {
			select {
			case srvErr := <-serverDone:
				if srvErr != nil {
					return srvErr
				}
			case <-time.After(3 * time.Second):
			}
			return dialErr
		}
		select {
		case herr := <-handshakeCh:
			return herr
		case <-time.After(3 * time.Second):
			return dialErr
		}
	}
	defer conn.Close()

	buf := make([]byte, 2)
	_, readErr := conn.Read(buf)
	if readErr != nil {
		if useVerifyConnection {
			select {
			case srvErr := <-serverDone:
				if srvErr != nil {
					return srvErr
				}
			case <-time.After(3 * time.Second):
			}
			return readErr
		}
		select {
		case herr := <-handshakeCh:
			return herr
		case <-time.After(3 * time.Second):
			return readErr
		}
	}

	select {
	case srvErr := <-serverDone:
		return srvErr
	case <-time.After(3 * time.Second):
		return errors.New("timed out waiting for server")
	}
}

func TestCRLStartupValidation(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t, dir, "ca-startup", 1)
	server := newTestCert(t, dir, "server", 2, ca, false, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})

	validCRL := filepath.Join(dir, "valid.crl")
	writeTestCRL(t, validCRL, ca, nil, time.Now().Add(-time.Minute), time.Now().Add(time.Hour))

	emptyCRL := filepath.Join(dir, "empty.crl")
	require.NoError(t, os.WriteFile(emptyCRL, nil, 0o600))

	corruptCRL := filepath.Join(dir, "corrupt.crl")
	require.NoError(t, os.WriteFile(corruptCRL, []byte("not-a-valid-crl"), 0o600))

	missingCRL := filepath.Join(dir, "missing.crl")

	tests := []struct {
		name      string
		crlPath   string
		expectErr bool
	}{
		{name: "missing CRL file", crlPath: missingCRL, expectErr: true},
		{name: "empty CRL file", crlPath: emptyCRL, expectErr: true},
		{name: "corrupt CRL file", crlPath: corruptCRL, expectErr: true},
		{name: "valid CRL file", crlPath: validCRL, expectErr: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := &TLSInfo{
				CertFile:       server.certPath,
				KeyFile:        server.keyPath,
				TrustedCAFile:  ca.certPath,
				ClientCertAuth: true,
				CRLFile:        tc.crlPath,
			}

			_, cfgErr := info.ServerConfig()
			if tc.expectErr {
				require.Error(t, cfgErr)
				require.Contains(t, cfgErr.Error(), "failed to load CRL file")
			} else {
				require.NoError(t, cfgErr)
			}

			ln, lnErr := NewListener("127.0.0.1:0", "https", info)
			if tc.expectErr {
				require.Error(t, lnErr)
				require.Nil(t, ln)
			} else {
				require.NoError(t, lnErr)
				require.NoError(t, ln.Close())
			}
		})
	}
}

func TestCRLValidationRFC5280(t *testing.T) {
	for _, useVerifyConnection := range []bool{false, true} {
		mode := "NewTLSListener"
		if useVerifyConnection {
			mode = "ConfigureCRLVerification"
		}
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()

			serverCA := newTestCA(t, dir, "server-ca", 100)
			serverCert := newTestCert(t, dir, "server", 101, serverCA, false, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})

			caA := newTestCA(t, dir, "ca-a", 1)
			caB := newTestCA(t, dir, "ca-b", 2)
			// Rogue CA has the exact same Subject DN as caA, but a different key pair.
			rogueCAWithADir := t.TempDir()
			rogueCAWithA := newTestCA(t, rogueCAWithADir, "ca-a", 3)

			clientARevoked := newTestCert(t, dir, "client-a-revoked", 42, caA, false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
			clientAValid := newTestCert(t, dir, "client-a-valid", 43, caA, false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
			// Same serial number 42 as clientARevoked, but issued by caB.
			clientBCollidingSerial := newTestCert(t, dir, "client-b-serial-42", 42, caB, false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})

			// Intermediate CA chain: caA -> interA -> leafInterA.
			interA := newTestCert(t, dir, "inter-a", 500, caA, true, nil)
			leafInterA := newTestCert(t, dir, "leaf-inter-a", 501, interA, false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})

			// Combined trusted CA bundle containing both caA and caB.
			trustedCABundlePath := filepath.Join(dir, "trusted-cas.pem")
			combinedCAs := append(append([]byte(nil), caA.certPEM...), caB.certPEM...)
			require.NoError(t, os.WriteFile(trustedCABundlePath, combinedCAs, 0o600))

			now := time.Now()
			crlValidARevokes42 := filepath.Join(dir, "ca-a-revokes-42.crl")
			writeTestCRL(t, crlValidARevokes42, caA, []int64{42}, now.Add(-time.Minute), now.Add(time.Hour))

			crlForgedMatchingDN := filepath.Join(dir, "rogue-ca-a.crl")
			writeTestCRL(t, crlForgedMatchingDN, rogueCAWithA, nil, now.Add(-time.Minute), now.Add(time.Hour))

			crlTampered := filepath.Join(dir, "tampered.crl")
			goodDER := writeTestCRL(t, crlTampered, caA, nil, now.Add(-time.Minute), now.Add(time.Hour))
			tamperedDER := append([]byte(nil), goodDER...)
			tamperedDER[len(tamperedDER)-1] ^= 0xff
			require.NoError(t, os.WriteFile(crlTampered, tamperedDER, 0o600))

			crlExpired := filepath.Join(dir, "expired.crl")
			writeTestCRL(t, crlExpired, caA, nil, now.Add(-2*time.Hour), now.Add(-time.Minute))

			crlNotYetValid := filepath.Join(dir, "not-yet-valid.crl")
			writeTestCRL(t, crlNotYetValid, caA, nil, now.Add(time.Hour), now.Add(2*time.Hour))

			crlInterARevokesLeaf := filepath.Join(dir, "inter-a-revokes-501.crl")
			writeTestCRL(t, crlInterARevokesLeaf, interA, []int64{501}, now.Add(-time.Minute), now.Add(time.Hour))

			crlRootARevokesInter := filepath.Join(dir, "ca-a-revokes-500.crl")
			writeTestCRL(t, crlRootARevokesInter, caA, []int64{500}, now.Add(-time.Minute), now.Add(time.Hour))

			crlRootARevokesLeafSerial := filepath.Join(dir, "ca-a-revokes-501.crl")
			writeTestCRL(t, crlRootARevokesLeafSerial, caA, []int64{501}, now.Add(-time.Minute), now.Add(time.Hour))

			tests := []struct {
				name            string
				crlPath         string
				clientChain     []*testCertBundle
				expectErrSubstr string
			}{
				{
					name:            "valid CRL revokes matching client cert",
					crlPath:         crlValidARevokes42,
					clientChain:     []*testCertBundle{clientARevoked},
					expectErrSubstr: "revoked",
				},
				{
					name:        "valid CRL accepts non-revoked client cert",
					crlPath:     crlValidARevokes42,
					clientChain: []*testCertBundle{clientAValid},
				},
				{
					name:        "cross-CA serial collision does not falsely revoke",
					crlPath:     crlValidARevokes42,
					clientChain: []*testCertBundle{clientBCollidingSerial},
				},
				{
					name:            "forged CRL with matching issuer DN is rejected",
					crlPath:         crlForgedMatchingDN,
					clientChain:     []*testCertBundle{clientAValid},
					expectErrSubstr: "CRL signature verification failed",
				},
				{
					name:            "tampered CRL signature is rejected",
					crlPath:         crlTampered,
					clientChain:     []*testCertBundle{clientAValid},
					expectErrSubstr: "CRL signature verification failed",
				},
				{
					name:            "expired CRL is rejected",
					crlPath:         crlExpired,
					clientChain:     []*testCertBundle{clientAValid},
					expectErrSubstr: "CRL has expired",
				},
				{
					name:            "not yet valid CRL is rejected",
					crlPath:         crlNotYetValid,
					clientChain:     []*testCertBundle{clientAValid},
					expectErrSubstr: "CRL is not yet valid",
				},
				{
					name:            "intermediate CRL revokes leaf cert",
					crlPath:         crlInterARevokesLeaf,
					clientChain:     []*testCertBundle{leafInterA, interA},
					expectErrSubstr: "revoked",
				},
				{
					name:            "root CRL revokes intermediate cert",
					crlPath:         crlRootARevokesInter,
					clientChain:     []*testCertBundle{leafInterA, interA},
					expectErrSubstr: "revoked",
				},
				{
					name:        "root CRL with leaf serial does not revoke leaf issued by intermediate",
					crlPath:     crlRootARevokesLeafSerial,
					clientChain: []*testCertBundle{leafInterA, interA},
				},
			}

			for _, tc := range tests {
				t.Run(tc.name, func(t *testing.T) {
					info := &TLSInfo{
						CertFile:       serverCert.certPath,
						KeyFile:        serverCert.keyPath,
						TrustedCAFile:  trustedCABundlePath,
						ClientCertAuth: true,
						CRLFile:        tc.crlPath,
					}
					err := runTLSHandshake(t, info, useVerifyConnection, serverCA, tc.clientChain...)
					if tc.expectErrSubstr != "" {
						require.Error(t, err)
						require.Contains(t, err.Error(), tc.expectErrSubstr)
					} else {
						require.NoError(t, err)
					}
				})
			}
		})
	}
}

func TestCRLRuntimeCorruptionAndRecovery(t *testing.T) {
	dir := t.TempDir()
	serverCA := newTestCA(t, dir, "server-ca", 100)
	serverCert := newTestCert(t, dir, "server", 101, serverCA, false, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth})
	clientCA := newTestCA(t, dir, "client-ca", 1)
	clientCert := newTestCert(t, dir, "client", 10, clientCA, false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})

	crlPath := filepath.Join(dir, "runtime.crl")
	validDER := writeTestCRL(t, crlPath, clientCA, nil, time.Now().Add(-time.Minute), time.Now().Add(time.Hour))

	info := &TLSInfo{
		CertFile:       serverCert.certPath,
		KeyFile:        serverCert.keyPath,
		TrustedCAFile:  clientCA.certPath,
		ClientCertAuth: true,
		CRLFile:        crlPath,
	}

	cfg, err := info.ServerConfig()
	require.NoError(t, err)
	info.ConfigureCRLVerification(cfg)

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ln := tls.NewListener(rawLn, cfg)
	defer ln.Close()

	acceptOnce := func() <-chan error {
		ch := make(chan error, 1)
		go func() {
			conn, aerr := ln.Accept()
			if aerr != nil {
				ch <- aerr
				return
			}
			defer conn.Close()
			if herr := conn.(*tls.Conn).Handshake(); herr != nil {
				ch <- herr
				return
			}
			_, _ = conn.Write([]byte("ok"))
			ch <- nil
		}()
		return ch
	}

	rootPool := x509.NewCertPool()
	rootPool.AddCert(serverCA.cert)
	clientTLSCert := tls.Certificate{
		Certificate: [][]byte{clientCert.cert.Raw},
		PrivateKey:  clientCert.key,
		Leaf:        clientCert.cert,
	}
	dialOnce := func() error {
		conn, derr := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
			RootCAs:      rootPool,
			Certificates: []tls.Certificate{clientTLSCert},
			ServerName:   "127.0.0.1",
		})
		if derr != nil {
			return derr
		}
		defer conn.Close()
		buf := make([]byte, 2)
		_, rerr := conn.Read(buf)
		return rerr
	}

	// 1. Valid CRL -> handshake succeeds.
	srvErr := acceptOnce()
	require.NoError(t, dialOnce())
	require.NoError(t, <-srvErr)

	// 2. Overwrite CRL with corrupt content -> fails closed.
	require.NoError(t, os.WriteFile(crlPath, []byte("corrupt"), 0o600))
	srvErr = acceptOnce()
	require.Error(t, dialOnce())
	require.Error(t, <-srvErr)

	// 3. Restore valid CRL -> heals without restart.
	require.NoError(t, os.WriteFile(crlPath, validDER, 0o600))
	srvErr = acceptOnce()
	require.NoError(t, dialOnce())
	require.NoError(t, <-srvErr)
}

func TestCheckCRLMultiChainAndFallback(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()

	caA := newTestCA(t, dir, "ca-a", 1)
	caB := newTestCA(t, dir, "ca-b", 2)
	leafA := newTestCert(t, dir, "leaf-a", 42, caA, false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	leafB := newTestCert(t, dir, "leaf-b", 42, caB, false, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth})
	selfSigned := newTestCA(t, dir, "self-signed", 99)

	crlARevokes42 := filepath.Join(dir, "ca-a.crl")
	writeTestCRL(t, crlARevokes42, caA, []int64{42}, now.Add(-time.Minute), now.Add(time.Hour))

	crlSelfRevokes99 := filepath.Join(dir, "self.crl")
	writeTestCRL(t, crlSelfRevokes99, selfSigned, []int64{99}, now.Add(-time.Minute), now.Add(time.Hour))

	t.Run("peerCerts fallback self-signed revoked", func(t *testing.T) {
		err := checkCRLAt(crlSelfRevokes99, nil, []*x509.Certificate{selfSigned.cert}, now)
		require.ErrorContains(t, err, "revoked")
	})

	t.Run("peerCerts fallback leaf with issuer included", func(t *testing.T) {
		err := checkCRLAt(crlARevokes42, nil, []*x509.Certificate{leafA.cert, caA.cert}, now)
		require.ErrorContains(t, err, "revoked")
	})

	t.Run("peerCerts fallback missing issuer fails closed", func(t *testing.T) {
		err := checkCRLAt(crlARevokes42, nil, []*x509.Certificate{leafA.cert}, now)
		require.ErrorContains(t, err, "issuer certificate not found")
	})

	t.Run("peerCerts fallback unrelated issuer allowed", func(t *testing.T) {
		err := checkCRLAt(crlARevokes42, nil, []*x509.Certificate{leafB.cert}, now)
		require.NoError(t, err)
	})

	t.Run("multi-chain succeeds when at least one verified chain is valid", func(t *testing.T) {
		chains := [][]*x509.Certificate{
			{leafA.cert, caA.cert}, // revoked
			{leafB.cert, caB.cert}, // valid
		}
		err := checkCRLAt(crlARevokes42, chains, nil, now)
		require.NoError(t, err)
	})

	t.Run("multi-chain fails when all verified chains are revoked", func(t *testing.T) {
		chains := [][]*x509.Certificate{
			{leafA.cert, caA.cert},
			{leafA.cert, caA.cert},
		}
		err := checkCRLAt(crlARevokes42, chains, nil, now)
		require.ErrorContains(t, err, "revoked")
	})
}
