// Copyright 2015 The etcd Authors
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
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"
	"go.uber.org/zap/zaptest/observer"
)

func createSelfCert(t *testing.T) (*TLSInfo, error) {
	t.Helper()
	return createSelfCertEx(t, "127.0.0.1")
}

func createSelfCertEx(t *testing.T, host string, additionalUsages ...x509.ExtKeyUsage) (*TLSInfo, error) {
	t.Helper()
	d := t.TempDir()
	info, err := SelfCert(zaptest.NewLogger(t), d, []string{host + ":0"}, 1, additionalUsages...)
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func fakeCertificateParserFunc(err error) func(certPEMBlock, keyPEMBlock []byte) (tls.Certificate, error) {
	return func(certPEMBlock, keyPEMBlock []byte) (tls.Certificate, error) {
		return tls.Certificate{}, err
	}
}

// TestNewListenerTLSInfo tests that NewListener with valid TLSInfo returns
// a TLS listener that accepts TLS connections.
func TestNewListenerTLSInfo(t *testing.T) {
	tlsInfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")
	testNewListenerTLSInfoAccept(t, *tlsInfo)
}

func TestNewListenerWithOpts(t *testing.T) {
	tlsInfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")

	tests := map[string]struct {
		opts        []ListenerOption
		scheme      string
		expectedErr bool
	}{
		"https scheme no TLSInfo": {
			opts:        []ListenerOption{},
			expectedErr: true,
			scheme:      "https",
		},
		"https scheme no TLSInfo with skip check": {
			opts:        []ListenerOption{WithSkipTLSInfoCheck(true)},
			expectedErr: false,
			scheme:      "https",
		},
		"https scheme empty TLSInfo with skip check": {
			opts: []ListenerOption{
				WithSkipTLSInfoCheck(true),
				WithTLSInfo(&TLSInfo{}),
			},
			expectedErr: false,
			scheme:      "https",
		},
		"https scheme empty TLSInfo no skip check": {
			opts: []ListenerOption{
				WithTLSInfo(&TLSInfo{}),
			},
			expectedErr: true,
			scheme:      "https",
		},
		"https scheme with TLSInfo and skip check": {
			opts: []ListenerOption{
				WithSkipTLSInfoCheck(true),
				WithTLSInfo(tlsInfo),
			},
			expectedErr: false,
			scheme:      "https",
		},
	}
	for testName, test := range tests {
		t.Run(testName, func(t *testing.T) {
			ln, err := NewListenerWithOpts("127.0.0.1:0", test.scheme, test.opts...)
			if ln != nil {
				defer ln.Close()
			}
			require.Falsef(t, test.expectedErr && err == nil, "expected error")
			if !test.expectedErr {
				require.NoErrorf(t, err, "unexpected error: %v", err)
			}
		})
	}
}

func TestNewListenerWithSocketOpts(t *testing.T) {
	tlsInfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")

	tests := map[string]struct {
		opts        []ListenerOption
		scheme      string
		expectedErr bool
	}{
		"nil socketopts": {
			opts:        []ListenerOption{WithSocketOpts(nil)},
			expectedErr: true,
			scheme:      "http",
		},
		"empty socketopts": {
			opts:        []ListenerOption{WithSocketOpts(&SocketOpts{})},
			expectedErr: true,
			scheme:      "http",
		},

		"reuse address": {
			opts:        []ListenerOption{WithSocketOpts(&SocketOpts{ReuseAddress: true})},
			scheme:      "http",
			expectedErr: true,
		},
		"reuse address with TLS": {
			opts: []ListenerOption{
				WithSocketOpts(&SocketOpts{ReuseAddress: true}),
				WithTLSInfo(tlsInfo),
			},
			scheme:      "https",
			expectedErr: true,
		},
		"reuse address and port": {
			opts:        []ListenerOption{WithSocketOpts(&SocketOpts{ReuseAddress: true, ReusePort: true})},
			scheme:      "http",
			expectedErr: false,
		},
		"reuse address and port with TLS": {
			opts: []ListenerOption{
				WithSocketOpts(&SocketOpts{ReuseAddress: true, ReusePort: true}),
				WithTLSInfo(tlsInfo),
			},
			scheme:      "https",
			expectedErr: false,
		},
		"reuse port with TLS and timeout": {
			opts: []ListenerOption{
				WithSocketOpts(&SocketOpts{ReusePort: true}),
				WithTLSInfo(tlsInfo),
				WithTimeout(5*time.Second, 5*time.Second),
			},
			scheme:      "https",
			expectedErr: false,
		},
		"reuse port with https scheme and no TLSInfo skip check": {
			opts: []ListenerOption{
				WithSocketOpts(&SocketOpts{ReusePort: true}),
				WithSkipTLSInfoCheck(true),
			},
			scheme:      "https",
			expectedErr: false,
		},
		"reuse port": {
			opts:        []ListenerOption{WithSocketOpts(&SocketOpts{ReusePort: true})},
			scheme:      "http",
			expectedErr: false,
		},
	}
	for testName, test := range tests {
		t.Run(testName, func(t *testing.T) {
			ln, err := NewListenerWithOpts("127.0.0.1:0", test.scheme, test.opts...)
			require.NoErrorf(t, err, "unexpected NewListenerWithSocketOpts error")
			defer ln.Close()
			ln2, err := NewListenerWithOpts(ln.Addr().String(), test.scheme, test.opts...)
			if ln2 != nil {
				ln2.Close()
			}
			if test.expectedErr {
				require.Errorf(t, err, "expected error")
			}
			if !test.expectedErr {
				require.NoErrorf(t, err, "unexpected error: %v", err)
			}

			if test.scheme == "http" {
				lnOpts := newListenOpts(test.opts...)
				if !lnOpts.IsSocketOpts() && !lnOpts.IsTimeout() {
					_, ok := ln.(*keepaliveListener)
					require.Truef(t, ok, "ln: unexpected listener type: %T, wanted *keepaliveListener", ln)
				}
			}
		})
	}
}

func testNewListenerTLSInfoAccept(t *testing.T, tlsInfo TLSInfo) {
	t.Helper()
	ln, err := NewListener("127.0.0.1:0", "https", &tlsInfo)
	require.NoErrorf(t, err, "unexpected NewListener error")
	defer ln.Close()

	tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	cli := &http.Client{Transport: tr}
	go cli.Get("https://" + ln.Addr().String())

	conn, err := ln.Accept()
	require.NoErrorf(t, err, "unexpected Accept error")
	defer conn.Close()
	if _, ok := conn.(*tls.Conn); !ok {
		t.Error("failed to accept *tls.Conn")
	}
}

// TestNewListenerTLSInfoSkipClientSANVerify tests that if client IP address mismatches
// with specified address in its certificate the connection is still accepted
// if the flag SkipClientSANVerify is set (i.e. checkSAN() is disabled for the client side)
func TestNewListenerTLSInfoSkipClientSANVerify(t *testing.T) {
	tests := []struct {
		skipClientSANVerify bool
		goodClientHost      bool
		acceptExpected      bool
	}{
		{false, true, true},
		{false, false, false},
		{true, true, true},
		{true, false, true},
	}
	for _, test := range tests {
		testNewListenerTLSInfoClientCheck(t, test.skipClientSANVerify, test.goodClientHost, test.acceptExpected)
	}
}

func testNewListenerTLSInfoClientCheck(t *testing.T, skipClientSANVerify, goodClientHost, acceptExpected bool) {
	t.Helper()
	tlsInfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")

	host := "127.0.0.222"
	if goodClientHost {
		host = "127.0.0.1"
	}
	clientTLSInfo, err := createSelfCertEx(t, host, x509.ExtKeyUsageClientAuth)
	require.NoErrorf(t, err, "unable to create cert")

	tlsInfo.SkipClientSANVerify = skipClientSANVerify
	tlsInfo.TrustedCAFile = clientTLSInfo.CertFile

	rootCAs := x509.NewCertPool()
	loaded, err := os.ReadFile(tlsInfo.CertFile)
	require.NoErrorf(t, err, "unexpected missing certfile")
	rootCAs.AppendCertsFromPEM(loaded)

	clientCert, err := tls.LoadX509KeyPair(clientTLSInfo.CertFile, clientTLSInfo.KeyFile)
	require.NoErrorf(t, err, "unable to create peer cert")

	tlsConfig := &tls.Config{}
	tlsConfig.InsecureSkipVerify = false
	tlsConfig.Certificates = []tls.Certificate{clientCert}
	tlsConfig.RootCAs = rootCAs

	ln, err := NewListener("127.0.0.1:0", "https", tlsInfo)
	require.NoErrorf(t, err, "unexpected NewListener error")
	defer ln.Close()

	tr := &http.Transport{TLSClientConfig: tlsConfig}
	cli := &http.Client{Transport: tr}
	chClientErr := make(chan error, 1)
	go func() {
		_, err := cli.Get("https://" + ln.Addr().String())
		chClientErr <- err
	}()

	chAcceptErr := make(chan error, 1)
	chAcceptConn := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			chAcceptErr <- err
		} else {
			chAcceptConn <- conn
		}
	}()

	select {
	case <-chClientErr:
		if acceptExpected {
			t.Errorf("accepted for good client address: skipClientSANVerify=%t, goodClientHost=%t", skipClientSANVerify, goodClientHost)
		}
	case acceptErr := <-chAcceptErr:
		t.Fatalf("unexpected Accept error: %v", acceptErr)
	case conn := <-chAcceptConn:
		defer conn.Close()
		if _, ok := conn.(*tls.Conn); !ok {
			t.Errorf("failed to accept *tls.Conn")
		}
		if !acceptExpected {
			t.Errorf("accepted for bad client address: skipClientSANVerify=%t, goodClientHost=%t", skipClientSANVerify, goodClientHost)
		}
	}
}

func TestNewListenerTLSEmptyInfo(t *testing.T) {
	_, err := NewListener("127.0.0.1:0", "https", nil)
	if err == nil {
		t.Errorf("err = nil, want not presented error")
	}
}

func TestNewTransportTLSInfo(t *testing.T) {
	tlsinfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")

	tests := []TLSInfo{
		{},
		{
			CertFile: tlsinfo.CertFile,
			KeyFile:  tlsinfo.KeyFile,
		},
		{
			CertFile:      tlsinfo.CertFile,
			KeyFile:       tlsinfo.KeyFile,
			TrustedCAFile: tlsinfo.TrustedCAFile,
		},
		{
			TrustedCAFile: tlsinfo.TrustedCAFile,
		},
	}

	for i, tt := range tests {
		tt.parseFunc = fakeCertificateParserFunc(nil)
		trans, err := NewTransport(tt, time.Second)
		require.NoErrorf(t, err, "Received unexpected error from NewTransport")
		require.NotNilf(t, trans.TLSClientConfig, "#%d: want non-nil TLSClientConfig", i)
	}
}

func TestTLSInfoNonexist(t *testing.T) {
	tlsInfo := TLSInfo{CertFile: "@badname", KeyFile: "@badname"}
	_, err := tlsInfo.ServerConfig()
	werr := &os.PathError{
		Op:   "open",
		Path: "@badname",
		Err:  errors.New("no such file or directory"),
	}
	if err.Error() != werr.Error() {
		t.Errorf("err = %v, want %v", err, werr)
	}
}

func TestTLSInfoEmpty(t *testing.T) {
	tests := []struct {
		info TLSInfo
		want bool
	}{
		{TLSInfo{}, true},
		{TLSInfo{TrustedCAFile: "baz"}, true},
		{TLSInfo{CertFile: "foo"}, false},
		{TLSInfo{KeyFile: "bar"}, false},
		{TLSInfo{CertFile: "foo", KeyFile: "bar"}, false},
		{TLSInfo{CertFile: "foo", TrustedCAFile: "baz"}, false},
		{TLSInfo{KeyFile: "bar", TrustedCAFile: "baz"}, false},
		{TLSInfo{CertFile: "foo", KeyFile: "bar", TrustedCAFile: "baz"}, false},
	}

	for i, tt := range tests {
		got := tt.info.Empty()
		if tt.want != got {
			t.Errorf("#%d: result of Empty() incorrect: want=%t got=%t", i, tt.want, got)
		}
	}
}

func TestTLSInfoMissingFields(t *testing.T) {
	tlsinfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")

	tests := []TLSInfo{
		{CertFile: tlsinfo.CertFile},
		{KeyFile: tlsinfo.KeyFile},
		{CertFile: tlsinfo.CertFile, TrustedCAFile: tlsinfo.TrustedCAFile},
		{KeyFile: tlsinfo.KeyFile, TrustedCAFile: tlsinfo.TrustedCAFile},
	}

	for i, info := range tests {
		if _, err = info.ServerConfig(); err == nil {
			t.Errorf("#%d: expected non-nil error from ServerConfig()", i)
		}

		if _, err = info.ClientConfig(); err == nil {
			t.Errorf("#%d: expected non-nil error from ClientConfig()", i)
		}
	}
}

func TestTLSInfoParseFuncError(t *testing.T) {
	tlsinfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")

	tests := []struct {
		info TLSInfo
	}{
		{
			info: *tlsinfo,
		},

		{
			info: TLSInfo{CertFile: "", KeyFile: "", TrustedCAFile: tlsinfo.CertFile, EmptyCN: true},
		},
	}

	for i, tt := range tests {
		tt.info.parseFunc = fakeCertificateParserFunc(errors.New("fake"))

		if _, err = tt.info.ServerConfig(); err == nil {
			t.Errorf("#%d: expected non-nil error from ServerConfig()", i)
		}

		if _, err = tt.info.ClientConfig(); err == nil {
			t.Errorf("#%d: expected non-nil error from ClientConfig()", i)
		}
	}
}

func TestTLSInfoConfigFuncs(t *testing.T) {
	ln := zaptest.NewLogger(t)
	tlsinfo, err := createSelfCert(t)
	require.NoErrorf(t, err, "unable to create cert")

	tests := []struct {
		info       TLSInfo
		clientAuth tls.ClientAuthType
		wantCAs    bool
	}{
		{
			info:       TLSInfo{CertFile: tlsinfo.CertFile, KeyFile: tlsinfo.KeyFile, Logger: ln},
			clientAuth: tls.NoClientCert,
			wantCAs:    false,
		},

		{
			info:       TLSInfo{CertFile: tlsinfo.CertFile, KeyFile: tlsinfo.KeyFile, TrustedCAFile: tlsinfo.CertFile, Logger: ln},
			clientAuth: tls.RequireAndVerifyClientCert,
			wantCAs:    true,
		},
	}

	for i, tt := range tests {
		tt.info.parseFunc = fakeCertificateParserFunc(nil)

		sCfg, err := tt.info.ServerConfig()
		if err != nil {
			t.Errorf("#%d: expected nil error from ServerConfig(), got non-nil: %v", i, err)
		}

		if tt.wantCAs != (sCfg.ClientCAs != nil) {
			t.Errorf("#%d: wantCAs=%t but ClientCAs=%v", i, tt.wantCAs, sCfg.ClientCAs)
		}

		cCfg, err := tt.info.ClientConfig()
		if err != nil {
			t.Errorf("#%d: expected nil error from ClientConfig(), got non-nil: %v", i, err)
		}

		if tt.wantCAs != (cCfg.RootCAs != nil) {
			t.Errorf("#%d: wantCAs=%t but RootCAs=%v", i, tt.wantCAs, sCfg.RootCAs)
		}
	}
}

func TestNewListenerUnixSocket(t *testing.T) {
	l, err := NewListener("testsocket", "unix", nil)
	if err != nil {
		t.Errorf("error listening on unix socket (%v)", err)
	}
	l.Close()
}

// TestNewListenerTLSInfoSelfCert tests that a new certificate accepts connections.
func TestNewListenerTLSInfoSelfCert(t *testing.T) {
	tmpdir := t.TempDir()

	tlsinfo, err := SelfCert(zaptest.NewLogger(t), tmpdir, []string{"127.0.0.1"}, 1)
	require.NoError(t, err)
	require.Falsef(t, tlsinfo.Empty(), "tlsinfo should have certs (%+v)", tlsinfo)
	testNewListenerTLSInfoAccept(t, tlsinfo)

	assert.Panicsf(t, func() {
		SelfCert(nil, tmpdir, []string{"127.0.0.1"}, 1)
	}, "expected panic with nil log")
}

func TestSelfCertHosts(t *testing.T) {
	hosts := []string{
		"127.0.0.1",
		"127.0.0.2:2379",
		"::1",
		"[::2]:2379",
		"localhost",
		"example.com:2379",
		"https://127.0.0.3:2379",
		"https://[::3]:2379",
		"https://etcd.example.com:2379",
		"unix:///tmp/etcd.sock",
		"https://:2379",
		":2379",
		"",
		"https://%zz:2379",
		"[::1",
		"example.com:80:90",
	}
	tlsinfo, err := SelfCert(zaptest.NewLogger(t), t.TempDir(), hosts, 1)
	require.NoError(t, err)

	certPEM, err := os.ReadFile(tlsinfo.CertFile)
	require.NoError(t, err)
	block, _ := pem.Decode(certPEM)
	require.NotNil(t, block)
	cert, err := x509.ParseCertificate(block.Bytes)
	require.NoError(t, err)

	wantDNS := []string{"localhost", "example.com", "etcd.example.com"}
	assert.Equal(t, wantDNS, cert.DNSNames)

	var gotIPs []string
	for _, ip := range cert.IPAddresses {
		gotIPs = append(gotIPs, ip.String())
	}
	wantIPs := []string{"127.0.0.1", "127.0.0.2", "::1", "::2", "127.0.0.3", "::3"}
	assert.Equal(t, wantIPs, gotIPs)
}

func TestIsClosedConnError(t *testing.T) {
	l, err := NewListener("testsocket", "unix", nil)
	if err != nil {
		t.Errorf("error listening on unix socket (%v)", err)
	}
	l.Close()
	_, err = l.Accept()
	require.Truef(t, IsClosedConnError(err), "expect true, got false (%v)", err)
}

func TestSocktOptsEmpty(t *testing.T) {
	tests := []struct {
		sopts SocketOpts
		want  bool
	}{
		{SocketOpts{}, true},
		{SocketOpts{ReuseAddress: true, ReusePort: false}, false},
		{SocketOpts{ReusePort: true}, false},
	}

	for i, tt := range tests {
		got := tt.sopts.Empty()
		if tt.want != got {
			t.Errorf("#%d: result of Empty() incorrect: want=%t got=%t", i, tt.want, got)
		}
	}
}

func writePEMFile(t *testing.T, path, blockType string, der []byte) {
	t.Helper()
	err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0o600)
	require.NoError(t, err)
}

func newTestCA(t *testing.T, cn string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return cert, key
}

func issueTestCert(t *testing.T, parentCert *x509.Certificate, parentKey *ecdsa.PrivateKey, cn string, serial int64, isCA bool) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               pkix.Name{CommonName: cn},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  isCA,
	}
	if isCA {
		tmpl.KeyUsage |= x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, parentCert, &key.PublicKey, parentKey)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return cert, key
}

func createTestCRL(t *testing.T, issuer *x509.Certificate, key *ecdsa.PrivateKey, thisUpdate, nextUpdate time.Time, serials ...*big.Int) []byte {
	t.Helper()
	if nextUpdate.IsZero() {
		return createTestCRLWithoutNextUpdate(t, issuer, key, thisUpdate, serials...)
	}
	entries := make([]x509.RevocationListEntry, 0, len(serials))
	for _, s := range serials {
		entries = append(entries, x509.RevocationListEntry{
			SerialNumber:   s,
			RevocationTime: time.Now().Add(-time.Minute),
		})
	}
	tmpl := &x509.RevocationList{
		RevokedCertificateEntries: entries,
		ThisUpdate:                thisUpdate,
		NextUpdate:                nextUpdate,
		Number:                    big.NewInt(1),
	}
	der, err := x509.CreateRevocationList(rand.Reader, tmpl, issuer, key)
	require.NoError(t, err)
	return der
}

func createTestCRLWithoutNextUpdate(t *testing.T, issuer *x509.Certificate, key *ecdsa.PrivateKey, thisUpdate time.Time, serials ...*big.Int) []byte {
	t.Helper()
	type revokedCert struct {
		SerialNumber   *big.Int
		RevocationTime time.Time
	}
	type tbsCertList struct {
		Version             int `asn1:"optional,default:0"`
		Signature           pkix.AlgorithmIdentifier
		Issuer              asn1.RawValue
		ThisUpdate          time.Time
		RevokedCertificates []revokedCert `asn1:"optional"`
	}
	type certList struct {
		TBSCertList        asn1.RawValue
		SignatureAlgorithm pkix.AlgorithmIdentifier
		SignatureValue     asn1.BitString
	}
	alg := pkix.AlgorithmIdentifier{Algorithm: asn1.ObjectIdentifier{1, 2, 840, 10045, 4, 3, 2}} // ecdsa-with-SHA256
	revoked := make([]revokedCert, 0, len(serials))
	for _, s := range serials {
		revoked = append(revoked, revokedCert{SerialNumber: s, RevocationTime: thisUpdate.UTC()})
	}
	tbsDER, err := asn1.Marshal(tbsCertList{
		Version:             1,
		Signature:           alg,
		Issuer:              asn1.RawValue{FullBytes: issuer.RawSubject},
		ThisUpdate:          thisUpdate.UTC(),
		RevokedCertificates: revoked,
	})
	require.NoError(t, err)
	digest := sha256.Sum256(tbsDER)
	sig, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	require.NoError(t, err)
	der, err := asn1.Marshal(certList{
		TBSCertList:        asn1.RawValue{FullBytes: tbsDER},
		SignatureAlgorithm: alg,
		SignatureValue:     asn1.BitString{Bytes: sig, BitLength: len(sig) * 8},
	})
	require.NoError(t, err)
	return der
}

func tlsCertFrom(t *testing.T, key *ecdsa.PrivateKey, certs ...*x509.Certificate) tls.Certificate {
	t.Helper()
	raw := make([][]byte, len(certs))
	for i, c := range certs {
		raw[i] = c.Raw
	}
	return tls.Certificate{
		Certificate: raw,
		PrivateKey:  key,
		Leaf:        certs[0],
	}
}

// TestNewListenerWithACRLFile tests when a revocation list is present.
func TestNewListenerWithACRLFile(t *testing.T) {
	clientTLSInfo, err := createSelfCertEx(t, "127.0.0.1", x509.ExtKeyUsageClientAuth)
	require.NoErrorf(t, err, "unable to create client cert")

	loadFileAsDER := func(fileName string) []byte {
		loaded, readErr := os.ReadFile(fileName)
		require.NoErrorf(t, readErr, "unable to read file %q", fileName)
		block, _ := pem.Decode(loaded)
		require.NotNilf(t, block, "unable to decode PEM file %q", fileName)
		return block.Bytes
	}

	clientCert, err := x509.ParseCertificate(loadFileAsDER(clientTLSInfo.CertFile))
	require.NoErrorf(t, err, "unable to parse client cert")
	clientKey, err := x509.ParseECPrivateKey(loadFileAsDER(clientTLSInfo.KeyFile))
	require.NoErrorf(t, err, "unable to parse client key")

	now := time.Now()
	otherCA, otherCAKey := newTestCA(t, "unrelated-ca")
	sameDNCA, sameDNKey := func() (*x509.Certificate, *ecdsa.PrivateKey) {
		key, gerr := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, gerr)
		tmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(99),
			Subject:               clientCert.Subject,
			NotBefore:             now.Add(-time.Hour),
			NotAfter:              now.Add(24 * time.Hour),
			KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
			BasicConstraintsValid: true,
			IsCA:                  true,
		}
		der, cerr := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		require.NoError(t, cerr)
		cert, perr := x509.ParseCertificate(der)
		require.NoError(t, perr)
		return cert, key
	}()

	tests := map[string]struct {
		expectStartupError     bool
		expectHandshakeError   bool
		expectWarnCount        int
		expectWarnContains     string
		revocationListContents []byte
	}{
		"empty revocation list": {
			revocationListContents: createTestCRL(t, clientCert, clientKey, now.Add(-time.Minute), now.Add(time.Hour)),
		},
		"client cert is revoked": {
			expectHandshakeError:   true,
			revocationListContents: createTestCRL(t, clientCert, clientKey, now.Add(-time.Minute), now.Add(time.Hour), clientCert.SerialNumber),
		},
		"CRL with omitted NextUpdate": {
			expectHandshakeError:   true,
			revocationListContents: createTestCRL(t, clientCert, clientKey, now.Add(-time.Minute), time.Time{}, clientCert.SerialNumber),
		},
		"invalid CRL file content": {
			expectStartupError:     true,
			revocationListContents: []byte("@invalidcontent"),
		},
		"CRL signed by unrelated CA with different DN": {
			expectWarnCount:        1,
			expectWarnContains:     "issuer does not match",
			revocationListContents: createTestCRL(t, otherCA, otherCAKey, now.Add(-time.Minute), now.Add(time.Hour), clientCert.SerialNumber),
		},
		"CRL signed by unrelated CA with same DN": {
			expectWarnCount:        1,
			expectWarnContains:     "invalid signature",
			revocationListContents: createTestCRL(t, sameDNCA, sameDNKey, now.Add(-time.Minute), now.Add(time.Hour), clientCert.SerialNumber),
		},
		"expired CRL": {
			expectWarnCount:        1,
			expectWarnContains:     "expired CRL",
			revocationListContents: createTestCRL(t, clientCert, clientKey, now.Add(-2*time.Hour), now.Add(-time.Hour), clientCert.SerialNumber),
		},
		"not-yet-valid CRL": {
			expectWarnCount:        1,
			expectWarnContains:     "not yet valid",
			revocationListContents: createTestCRL(t, clientCert, clientKey, now.Add(time.Hour), now.Add(2*time.Hour), clientCert.SerialNumber),
		},
	}

	for testName, test := range tests {
		t.Run(testName, func(t *testing.T) {
			tmpdir := t.TempDir()
			core, observedLogs := observer.New(zap.WarnLevel)
			tlsInfo, err := createSelfCert(t)
			require.NoErrorf(t, err, "unable to create server cert")
			tlsInfo.TrustedCAFile = clientTLSInfo.CertFile
			tlsInfo.CRLFile = filepath.Join(tmpdir, "revoked.r0")
			tlsInfo.Logger = zap.New(core)

			serverCert, err := x509.ParseCertificate(loadFileAsDER(tlsInfo.CertFile))
			require.NoErrorf(t, err, "unable to decode server cert")

			err = os.WriteFile(tlsInfo.CRLFile, test.revocationListContents, 0o600)
			require.NoErrorf(t, err, "unable to write revocation list")

			chHandshakeFailure := make(chan error, 1)
			tlsInfo.HandshakeFailure = func(_ *tls.Conn, err error) {
				if err != nil {
					chHandshakeFailure <- err
				}
			}

			ln, err := NewListener("127.0.0.1:0", "https", tlsInfo)
			if test.expectStartupError {
				require.Error(t, err, "expected startup error for invalid CRL file")
				return
			}
			require.NoErrorf(t, err, "unable to start listener")

			rootCAs := x509.NewCertPool()
			rootCAs.AddCert(serverCert)

			clientTLSCert, err := tls.LoadX509KeyPair(clientTLSInfo.CertFile, clientTLSInfo.KeyFile)
			require.NoErrorf(t, err, "unable to create peer cert")

			tr := &http.Transport{TLSClientConfig: &tls.Config{
				Certificates: []tls.Certificate{clientTLSCert},
				RootCAs:      rootCAs,
			}}
			cli := &http.Client{Transport: tr, Timeout: 5 * time.Second}
			var wg sync.WaitGroup
			wg.Add(2)
			go func() {
				defer wg.Done()
				if _, gerr := cli.Get("https://" + ln.Addr().String()); gerr != nil {
					t.Logf("http GET failed: %v", gerr)
				}
			}()

			chAcceptConn := make(chan net.Conn, 1)
			go func() {
				defer wg.Done()
				conn, aerr := ln.Accept()
				if aerr == nil {
					chAcceptConn <- conn
				}
			}()

			timer := time.NewTimer(5 * time.Second)
			defer func() {
				if !timer.Stop() {
					<-timer.C
				}
			}()

			select {
			case err := <-chHandshakeFailure:
				require.Truef(t, test.expectHandshakeError, "expecting no handshake error, got: %v", err)
				require.ErrorContains(t, err, "revoked")
			case conn := <-chAcceptConn:
				require.False(t, test.expectHandshakeError, "expecting handshake error, got nothing")
				conn.Close()
			case <-timer.C:
				t.Fatal("timed out waiting for closed connection or handshake error")
			}

			require.NoError(t, ln.Close())
			wg.Wait()

			warns := observedLogs.FilterLevelExact(zap.WarnLevel).All()
			require.Len(t, warns, test.expectWarnCount)
			if test.expectWarnContains != "" {
				require.Contains(t, warns[0].Message, test.expectWarnContains)
			}
		})
	}
}

func TestCRLVerificationWithCAChain(t *testing.T) {
	now := time.Now()
	caA, caAKey := newTestCA(t, "ca-a")
	caB, caBKey := newTestCA(t, "ca-b")
	sameDNAsA, sameDNAsAKey := newTestCA(t, "ca-a")

	serverCert, serverKey := issueTestCert(t, caA, caAKey, "server", 10, false)
	leafA, leafAKey := issueTestCert(t, caA, caAKey, "leaf-a", 1, false)
	leafB, leafBKey := issueTestCert(t, caB, caBKey, "leaf-b", 1, false)
	interA, interAKey := issueTestCert(t, caA, caAKey, "intermediate-a", 20, true)
	leafViaInter, leafViaInterKey := issueTestCert(t, interA, interAKey, "leaf-via-inter", 21, false)

	modes := []string{"NewTLSListener", "ConfigureCRLVerification"}
	tests := []struct {
		name               string
		trustedCAs         []*x509.Certificate
		clientChain        []*x509.Certificate
		clientKey          *ecdsa.PrivateKey
		crl                []byte
		expectErr          bool
		expectWarnCount    int
		expectWarnContains string
	}{
		{
			name:        "CA-issued leaf revoked by its CA CRL",
			trustedCAs:  []*x509.Certificate{caA},
			clientChain: []*x509.Certificate{leafA},
			clientKey:   leafAKey,
			crl:         createTestCRL(t, caA, caAKey, now.Add(-time.Minute), now.Add(time.Hour), leafA.SerialNumber),
			expectErr:   true,
		},
		{
			name:               "CA-issued leaf ignored when CRL is from unrelated CA",
			trustedCAs:         []*x509.Certificate{caA},
			clientChain:        []*x509.Certificate{leafA},
			clientKey:          leafAKey,
			crl:                createTestCRL(t, caB, caBKey, now.Add(-time.Minute), now.Add(time.Hour), leafA.SerialNumber),
			expectWarnCount:    1,
			expectWarnContains: "issuer does not match",
		},
		{
			name:               "CA-issued leaf ignored when CRL has same DN but wrong key",
			trustedCAs:         []*x509.Certificate{caA},
			clientChain:        []*x509.Certificate{leafA},
			clientKey:          leafAKey,
			crl:                createTestCRL(t, sameDNAsA, sameDNAsAKey, now.Add(-time.Minute), now.Add(time.Hour), leafA.SerialNumber),
			expectWarnCount:    1,
			expectWarnContains: "invalid signature",
		},
		{
			name:               "multi-CA trust bundle does not revoke CA-B cert with colliding serial",
			trustedCAs:         []*x509.Certificate{caA, caB},
			clientChain:        []*x509.Certificate{leafB},
			clientKey:          leafBKey,
			crl:                createTestCRL(t, caA, caAKey, now.Add(-time.Minute), now.Add(time.Hour), leafA.SerialNumber),
			expectWarnCount:    1,
			expectWarnContains: "issuer does not match",
		},
		{
			name:        "intermediate CA revoked by root CA CRL",
			trustedCAs:  []*x509.Certificate{caA},
			clientChain: []*x509.Certificate{leafViaInter, interA},
			clientKey:   leafViaInterKey,
			crl:         createTestCRL(t, caA, caAKey, now.Add(-time.Minute), now.Add(time.Hour), interA.SerialNumber),
			expectErr:   true,
		},
		{
			name:        "leaf revoked by intermediate CA CRL",
			trustedCAs:  []*x509.Certificate{caA},
			clientChain: []*x509.Certificate{leafViaInter, interA},
			clientKey:   leafViaInterKey,
			crl:         createTestCRL(t, interA, interAKey, now.Add(-time.Minute), now.Add(time.Hour), leafViaInter.SerialNumber),
			expectErr:   true,
		},
		{
			name:        "non-revoking root CA CRL on intermediate chain logs no warning",
			trustedCAs:  []*x509.Certificate{caA},
			clientChain: []*x509.Certificate{leafViaInter, interA},
			clientKey:   leafViaInterKey,
			crl:         createTestCRL(t, caA, caAKey, now.Add(-time.Minute), now.Add(time.Hour), big.NewInt(999)),
		},
	}

	for _, mode := range modes {
		for _, tc := range tests {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				dir := t.TempDir()
				certPath := filepath.Join(dir, "server.crt")
				keyPath := filepath.Join(dir, "server.key")
				caPath := filepath.Join(dir, "ca.crt")
				crlPath := filepath.Join(dir, "test.crl")

				writePEMFile(t, certPath, "CERTIFICATE", serverCert.Raw)
				serverKeyDER, err := x509.MarshalECPrivateKey(serverKey)
				require.NoError(t, err)
				writePEMFile(t, keyPath, "EC PRIVATE KEY", serverKeyDER)

				var caPEM []byte
				for _, ca := range tc.trustedCAs {
					caPEM = append(caPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})...)
				}
				require.NoError(t, os.WriteFile(caPath, caPEM, 0o600))
				require.NoError(t, os.WriteFile(crlPath, tc.crl, 0o600))

				core, observedLogs := observer.New(zap.WarnLevel)
				chFail := make(chan error, 1)
				info := &TLSInfo{
					CertFile:       certPath,
					KeyFile:        keyPath,
					TrustedCAFile:  caPath,
					ClientCertAuth: true,
					CRLFile:        crlPath,
					Logger:         zap.New(core),
					HandshakeFailure: func(_ *tls.Conn, herr error) {
						if herr != nil {
							chFail <- herr
						}
					},
				}

				rawLn, err := net.Listen("tcp", "127.0.0.1:0")
				require.NoError(t, err)

				var ln net.Listener
				if mode == "NewTLSListener" {
					ln, err = NewTLSListener(rawLn, info)
					require.NoError(t, err)
				} else {
					cfg, serr := info.ServerConfig()
					require.NoError(t, serr)
					info.ConfigureCRLVerification(cfg)
					ln = tls.NewListener(rawLn, cfg)
				}
				defer ln.Close()

				chDone := make(chan error, 1)
				go func() {
					conn, aerr := ln.Accept()
					if aerr != nil {
						chDone <- aerr
						return
					}
					defer conn.Close()
					if tlsConn, ok := conn.(*tls.Conn); ok {
						chDone <- tlsConn.Handshake()
						return
					}
					chDone <- nil
				}()

				rootCAs := x509.NewCertPool()
				rootCAs.AddCert(caA)
				conn, dialErr := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
					Certificates: []tls.Certificate{tlsCertFrom(t, tc.clientKey, tc.clientChain...)},
					RootCAs:      rootCAs,
				})
				if dialErr == nil {
					// Under TLS 1.3 the server sends post-handshake alerts on a subsequent read.
					_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
					_, _ = conn.Read(make([]byte, 1))
					_ = conn.Close()
				}

				if mode == "NewTLSListener" {
					if tc.expectErr {
						select {
						case herr := <-chFail:
							require.ErrorContains(t, herr, "revoked")
						case aerr := <-chDone:
							t.Fatalf("expected revocation failure, got accepted connection (err=%v)", aerr)
						case <-time.After(5 * time.Second):
							t.Fatal("timed out waiting for revocation failure")
						}
					} else {
						select {
						case aerr := <-chDone:
							require.NoError(t, aerr)
						case herr := <-chFail:
							t.Fatalf("unexpected handshake failure: %v", herr)
						case <-time.After(5 * time.Second):
							t.Fatal("timed out waiting for accepted connection")
						}
					}
				} else {
					select {
					case aerr := <-chDone:
						if tc.expectErr {
							require.ErrorContains(t, aerr, "revoked")
						} else {
							require.NoError(t, aerr)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("timed out waiting for ConfigureCRLVerification handshake")
					}
				}

				warns := observedLogs.FilterLevelExact(zap.WarnLevel).All()
				require.Len(t, warns, tc.expectWarnCount)
				if tc.expectWarnContains != "" {
					require.Contains(t, warns[0].Message, tc.expectWarnContains)
				}
			})
		}
	}
}

func TestServerConfigValidatesCRLFile(t *testing.T) {
	now := time.Now()
	ca, caKey := newTestCA(t, "test-ca")
	serverCert, serverKey := issueTestCert(t, ca, caKey, "server", 2, false)

	dir := t.TempDir()
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")
	writePEMFile(t, certPath, "CERTIFICATE", serverCert.Raw)
	serverKeyDER, err := x509.MarshalECPrivateKey(serverKey)
	require.NoError(t, err)
	writePEMFile(t, keyPath, "EC PRIVATE KEY", serverKeyDER)

	emptyCRL := filepath.Join(dir, "empty.crl")
	require.NoError(t, os.WriteFile(emptyCRL, nil, 0o600))
	invalidCRL := filepath.Join(dir, "invalid.crl")
	require.NoError(t, os.WriteFile(invalidCRL, []byte("not a crl"), 0o600))
	validCRL := filepath.Join(dir, "valid.crl")
	require.NoError(t, os.WriteFile(validCRL, createTestCRL(t, ca, caKey, now.Add(-time.Minute), now.Add(time.Hour)), 0o600))

	tests := []struct {
		name      string
		crlFile   string
		expectErr bool
	}{
		{name: "missing file", crlFile: filepath.Join(dir, "missing.crl"), expectErr: true},
		{name: "zero-byte file", crlFile: emptyCRL, expectErr: true},
		{name: "malformed content", crlFile: invalidCRL, expectErr: true},
		{name: "valid DER CRL", crlFile: validCRL, expectErr: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			info := TLSInfo{
				CertFile: certPath,
				KeyFile:  keyPath,
				CRLFile:  tc.crlFile,
			}
			_, serr := info.ServerConfig()
			if tc.expectErr {
				require.ErrorContains(t, serr, "invalid CRL file")
			} else {
				require.NoError(t, serr)
			}
		})
	}
}

func TestCRLReplacedWithMalformedContentAfterStartupFailsClosed(t *testing.T) {
	now := time.Now()
	ca, caKey := newTestCA(t, "test-ca")
	serverCert, serverKey := issueTestCert(t, ca, caKey, "server", 2, false)
	leaf, leafKey := issueTestCert(t, ca, caKey, "leaf", 3, false)

	dir := t.TempDir()
	certPath := filepath.Join(dir, "server.crt")
	keyPath := filepath.Join(dir, "server.key")
	caPath := filepath.Join(dir, "ca.crt")
	crlPath := filepath.Join(dir, "test.crl")

	writePEMFile(t, certPath, "CERTIFICATE", serverCert.Raw)
	serverKeyDER, err := x509.MarshalECPrivateKey(serverKey)
	require.NoError(t, err)
	writePEMFile(t, keyPath, "EC PRIVATE KEY", serverKeyDER)
	writePEMFile(t, caPath, "CERTIFICATE", ca.Raw)
	require.NoError(t, os.WriteFile(crlPath, createTestCRL(t, ca, caKey, now.Add(-time.Minute), now.Add(time.Hour)), 0o600))

	chFail := make(chan error, 1)
	info := &TLSInfo{
		CertFile:       certPath,
		KeyFile:        keyPath,
		TrustedCAFile:  caPath,
		ClientCertAuth: true,
		CRLFile:        crlPath,
		HandshakeFailure: func(_ *tls.Conn, herr error) {
			if herr != nil {
				chFail <- herr
			}
		},
	}

	ln, err := NewListener("127.0.0.1:0", "https", info)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(crlPath, []byte("corrupted after startup"), 0o600))

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		conn, aerr := ln.Accept()
		if aerr == nil {
			conn.Close()
		}
	}()
	defer func() {
		_ = ln.Close()
		wg.Wait()
	}()

	rootCAs := x509.NewCertPool()
	rootCAs.AddCert(ca)
	conn, dialErr := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		Certificates: []tls.Certificate{tlsCertFrom(t, leafKey, leaf)},
		RootCAs:      rootCAs,
	})
	if dialErr == nil {
		conn.Close()
	}

	select {
	case herr := <-chFail:
		require.ErrorContains(t, herr, "malformed crl")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for handshake failure after CRL corruption")
	}
}

func TestCheckCRLValidityBoundariesAndMultiChain(t *testing.T) {
	thisUpdate := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	nextUpdate := thisUpdate.Add(time.Hour)
	caA, caAKey := newTestCA(t, "ca-a")
	sameDNWrongKeyCA, sameDNWrongKey := newTestCA(t, "ca-a")
	leaf, _ := issueTestCert(t, caA, caAKey, "leaf", 7, false)

	crlPath := filepath.Join(t.TempDir(), "boundary.crl")
	require.NoError(t, os.WriteFile(crlPath, createTestCRL(t, caA, caAKey, thisUpdate, nextUpdate, leaf.SerialNumber), 0o600))

	t.Run("now equal to ThisUpdate is valid", func(t *testing.T) {
		core, logs := observer.New(zap.WarnLevel)
		err := checkCRL(crlPath, [][]*x509.Certificate{{leaf, caA}}, zap.New(core), thisUpdate)
		require.ErrorContains(t, err, "revoked")
		require.Empty(t, logs.All())
	})

	t.Run("now equal to NextUpdate is expired per RFC 5280", func(t *testing.T) {
		core, logs := observer.New(zap.WarnLevel)
		err := checkCRL(crlPath, [][]*x509.Certificate{{leaf, caA}}, zap.New(core), nextUpdate)
		require.NoError(t, err)
		warns := logs.FilterLevelExact(zap.WarnLevel).All()
		require.Len(t, warns, 1)
		require.Contains(t, warns[0].Message, "expired CRL")
	})

	t.Run("multi-chain with wrong key first and valid issuer second logs no warning", func(t *testing.T) {
		core, logs := observer.New(zap.WarnLevel)
		chains := [][]*x509.Certificate{
			{leaf, sameDNWrongKeyCA},
			{leaf, caA},
		}
		err := checkCRL(crlPath, chains, zap.New(core), thisUpdate.Add(time.Minute))
		require.ErrorContains(t, err, "revoked")
		require.Empty(t, logs.All())
	})

	t.Run("multi-chain with only wrong-key same-DN issuers logs one warning", func(t *testing.T) {
		wrongCRLPath := filepath.Join(t.TempDir(), "wrong.crl")
		require.NoError(t, os.WriteFile(wrongCRLPath, createTestCRL(t, sameDNWrongKeyCA, sameDNWrongKey, thisUpdate, nextUpdate, leaf.SerialNumber), 0o600))
		core, logs := observer.New(zap.WarnLevel)
		chains := [][]*x509.Certificate{
			{leaf, caA},
			{leaf, caA},
		}
		err := checkCRL(wrongCRLPath, chains, zap.New(core), thisUpdate.Add(time.Minute))
		require.NoError(t, err)
		warns := logs.FilterLevelExact(zap.WarnLevel).All()
		require.Len(t, warns, 1)
		require.Contains(t, warns[0].Message, "invalid signature")
	})
}
