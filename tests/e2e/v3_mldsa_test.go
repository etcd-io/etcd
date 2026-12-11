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

//go:build go1.27 && !cluster_proxy

package e2e

//nolint:gci // The release formatter predates the crypto/mldsa standard package.
import (
	"bytes"
	"context"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/client/pkg/v3/transport"
	"go.etcd.io/etcd/tests/v3/framework/e2e"
)

func TestMLDSAMutualTLS(t *testing.T) {
	e2e.BeforeTest(t)
	for _, params := range []mldsa.Parameters{mldsa.MLDSA44(), mldsa.MLDSA65(), mldsa.MLDSA87()} {
		t.Run(params.String(), func(t *testing.T) {
			server, peer, client := newMLDSACredentials(t, params)
			cfg := e2e.NewConfigTLS()
			cfg.ClusterSize = 2
			cfg.ServerConfig.TlsMinVersion = "TLS1.3"
			cfg.ServerConfig.ClientTLSInfo = server
			cfg.ServerConfig.PeerTLSInfo = peer
			cfg.ServerConfig.ClientTLSInfo.ClientCertAuth = true
			cfg.ServerConfig.PeerTLSInfo.ClientCertAuth = true

			startCtx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cluster, err := e2e.NewEtcdProcessCluster(startCtx, t, e2e.WithConfig(cfg))
			require.NoError(t, err)
			defer func() { require.NoError(t, cluster.Close()) }()

			etcdctl := func(endpoint string, args ...string) string {
				t.Helper()
				flags := []string{
					"--endpoints", endpoint, "--cacert", client.TrustedCAFile,
					"--cert", client.CertFile, "--key", client.KeyFile,
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				out, runErr := exec.CommandContext(ctx, e2e.BinPath.Etcdctl, append(flags, args...)...).CombinedOutput()
				require.NoErrorf(t, runErr, "%s", out)
				return string(out)
			}
			endpoints := cluster.EndpointsGRPC()
			require.Equal(t, "OK\n", etcdctl(endpoints[0], "put", "key", "replicated"))
			// A linearizable read on the other member waits for it to apply the write.
			require.Equal(t, "replicated\n", etcdctl(endpoints[1], "get", "key", "--print-value-only"))

			newHTTPClient := func(info transport.TLSInfo) *http.Client {
				t.Helper()
				tr, transportErr := transport.NewTransport(info, 5*time.Second)
				require.NoError(t, transportErr)
				t.Cleanup(tr.CloseIdleConnections)
				return &http.Client{Transport: tr, Timeout: 5 * time.Second}
			}
			// The gateway uses the server certificate on its own gRPC connection.
			gateway := cluster.EndpointsHTTP()[1]
			query, err := protojson.Marshal(&pb.RangeRequest{Key: []byte("key")})
			require.NoError(t, err)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, gateway+"/v3/kv/range", bytes.NewReader(query))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := newHTTPClient(client).Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.Equalf(t, http.StatusOK, resp.StatusCode, "%s", body)
			var result pb.RangeResponse
			require.NoError(t, protojson.Unmarshal(body, &result))
			require.Len(t, result.Kvs, 1)
			require.Equal(t, []byte("replicated"), result.Kvs[0].Value)

			// Trust the same CA but omit the client certificate on both listeners.
			anonymous := newHTTPClient(transport.TLSInfo{TrustedCAFile: client.TrustedCAFile})
			for _, endpoint := range []string{gateway, cluster.Procs[1].Config().PeerURL.String()} {
				resp, err := anonymous.Get(endpoint + "/")
				if err == nil {
					resp.Body.Close()
				}
				require.ErrorContainsf(t, err, "tls: certificate required", "endpoint %s", endpoint)
			}
		})
	}
}

func newMLDSACredentials(t *testing.T, params mldsa.Parameters) (server, peer, client transport.TLSInfo) {
	t.Helper()
	dir := t.TempDir()
	writePEM := func(name, blockType string, der []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}), 0o600))
		return path
	}

	caKey, err := mldsa.GenerateKey(params)
	require.NoError(t, err)
	now := time.Now()
	ca := &x509.Certificate{
		Subject:               pkix.Name{CommonName: "test CA"},
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	require.NoError(t, err)
	caFile := writePEM("ca.crt", "CERTIFICATE", der)
	issue := func(name string, usages ...x509.ExtKeyUsage) transport.TLSInfo {
		t.Helper()
		key, err := mldsa.GenerateKey(params)
		require.NoError(t, err)
		leaf := &x509.Certificate{
			Subject:     pkix.Name{CommonName: name},
			DNSNames:    []string{"localhost"},
			IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
			KeyUsage:    x509.KeyUsageDigitalSignature,
			ExtKeyUsage: usages,
			NotBefore:   ca.NotBefore,
			NotAfter:    ca.NotAfter,
		}
		certDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, key.Public(), caKey)
		require.NoError(t, err)
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		return transport.TLSInfo{
			CertFile:      writePEM(name+".crt", "CERTIFICATE", certDER),
			KeyFile:       writePEM(name+".key", "PRIVATE KEY", keyDER),
			TrustedCAFile: caFile,
		}
	}
	return issue("server", x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth),
		issue("peer", x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth),
		issue("client", x509.ExtKeyUsageClientAuth)
}
