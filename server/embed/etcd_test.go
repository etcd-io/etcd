// Copyright 2024 The etcd Authors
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

package embed

import (
	"context"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"

	"go.etcd.io/etcd/client/pkg/v3/transport"
)

func TestGRPCGatewayDialClientCertAuth(t *testing.T) {
	for _, tt := range []struct {
		name             string
		allowedCNs       []string
		allowedHostnames []string
		wantError        bool
	}{
		{name: "allowed CN", allowedCNs: []string{"example.com"}},
		{name: "disallowed CN", allowedCNs: []string{"example2.com"}, wantError: true},
		{name: "allowed hostname", allowedHostnames: []string{"localhost"}},
		{name: "disallowed hostname", allowedHostnames: []string{"example.com"}, wantError: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tlsInfo := transport.TLSInfo{
				CertFile:         "../../tests/fixtures/server.crt",
				KeyFile:          "../../tests/fixtures/server.key.insecure",
				TrustedCAFile:    "../../tests/fixtures/ca.crt",
				ClientCertAuth:   true,
				AllowedCNs:       tt.allowedCNs,
				AllowedHostnames: tt.allowedHostnames,
			}
			serverTLS, err := tlsInfo.ServerConfig()
			require.NoError(t, err)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			require.NoError(t, err)
			server := grpc.NewServer(grpc.Creds(credentials.NewTLS(serverTLS)))
			grpc_health_v1.RegisterHealthServer(server, health.NewServer())
			serveErr := make(chan error, 1)
			go func() { serveErr <- server.Serve(listener) }()
			t.Cleanup(func() {
				server.Stop()
				require.NoError(t, <-serveErr)
			})

			e := &Etcd{
				cfg: Config{EnableGRPCGateway: true, ClientTLSInfo: tlsInfo},
				sctxs: map[string]*serveCtx{
					listener.Addr().String(): {
						lg: zaptest.NewLogger(t), addr: listener.Addr().String(), network: "tcp", secure: true,
					},
				},
			}
			gatewayConn, err := e.grpcGatewayDial(false)(t.Context())
			require.NoError(t, err)
			t.Cleanup(func() { gatewayConn.Close() })

			// A direct client verifies the server normally and presents the same certificate.
			clientTLSInfo := transport.TLSInfo{
				CertFile: tlsInfo.CertFile, KeyFile: tlsInfo.KeyFile, TrustedCAFile: tlsInfo.TrustedCAFile,
			}
			clientTLS, err := clientTLSInfo.ClientConfig()
			require.NoError(t, err)
			directConn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(credentials.NewTLS(clientTLS)))
			require.NoError(t, err)
			t.Cleanup(func() { directConn.Close() })

			for _, client := range []struct {
				name string
				conn *grpc.ClientConn
			}{
				{name: "direct", conn: directConn},
				{name: "gateway", conn: gatewayConn},
			} {
				t.Run(client.name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
					defer cancel()
					_, err := grpc_health_v1.NewHealthClient(client.conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{})
					if tt.wantError {
						require.Error(t, err)
					} else {
						require.NoError(t, err)
					}
				})
			}
		})
	}
}

func TestEmptyClientTLSInfo_createMetricsListener(t *testing.T) {
	e := &Etcd{
		cfg: Config{
			ClientTLSInfo: transport.TLSInfo{},
		},
	}

	murl := url.URL{
		Scheme: "https",
		Host:   "localhost:8080",
	}
	_, err := e.createMetricsListener(murl)
	require.ErrorIsf(t, err, ErrMissingClientTLSInfoForMetricsURL, "expected error %v, got %v", ErrMissingClientTLSInfoForMetricsURL, err)
}
