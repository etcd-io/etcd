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

package v3client

import (
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
)

func TestWithCallerCredentials(t *testing.T) {
	outgoing := func(cn string, kv ...string) metadata.MD {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(kv...))
		if cn != "" {
			cert := &x509.Certificate{Subject: pkix.Name{CommonName: cn}}
			state := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{cert}}}
			ctx = peer.NewContext(ctx, &peer.Peer{AuthInfo: credentials.TLSInfo{State: state}})
		}
		md, _ := metadata.FromOutgoingContext(withCallerCredentials(ctx))
		return md
	}

	require.Empty(t, outgoing("", "user-agent", "test"))
	require.Equal(t, outgoing("", rpctypes.TokenFieldNameGRPC, "a", "user-agent", "1"), outgoing("", rpctypes.TokenFieldNameGRPC, "a", "user-agent", "2"))
	require.NotEqual(t, outgoing("", rpctypes.TokenFieldNameGRPC, "a"), outgoing("", rpctypes.TokenFieldNameGRPC, "b"))
	require.NotEqual(t, outgoing("", rpctypes.TokenFieldNameSwagger, "a"), outgoing("", rpctypes.TokenFieldNameSwagger, "b"))
	require.Equal(t, outgoing("user1"), outgoing("user1"))
	require.NotEqual(t, outgoing("user1"), outgoing("user2"))
	require.NotEqual(t, outgoing("user1"), outgoing("user1", "grpcgateway-accept", "true"))
}
