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

package naming_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/naming/endpoints"
	"go.etcd.io/etcd/client/v3/naming/resolver"
	"go.etcd.io/etcd/tests/v3/framework/integration"
)

// interruptibleNetwork is the connection between the resolver's etcd client and
// etcd. It can be taken down and brought back up.
type interruptibleNetwork struct {
	mu    sync.Mutex
	down  bool
	conns []net.Conn
}

func (n *interruptibleNetwork) dial(ctx context.Context, addr string) (net.Conn, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.down {
		return nil, errors.New("network is down")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err == nil {
		n.conns = append(n.conns, conn)
	}
	return conn, err
}

func (n *interruptibleNetwork) set(down bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.down = down
	if down {
		for _, conn := range n.conns {
			conn.Close()
		}
		n.conns = nil
	}
}

// startEmptyServer runs a gRPC server without services and returns its address
// and a function that stops it.
func startEmptyServer(t *testing.T) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer()
	go server.Serve(ln)
	return ln.Addr().String(), server.Stop
}

// waitReady waits until gRPC has an endpoint of the target that it can connect
// to.
func waitReady(conn *grpc.ClientConn, what string) error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		conn.Connect()
		time.Sleep(100 * time.Millisecond)
		if conn.GetState() == connectivity.Ready {
			return nil
		}
	}
	return fmt.Errorf("the connection for %s is %v, want %v", what, conn.GetState(), connectivity.Ready)
}

// TestResolverRecoversFromCompactedWatch covers a resolver that stops updating
// after its connection to etcd broke and the revision its watch resumes from
// has been compacted in the meantime. The resolver has to list the endpoints
// again and keep following them, so gRPC gets the new address of the service.
func TestResolverRecoversFromCompactedWatch(t *testing.T) {
	integration.BeforeTest(t, integration.WithoutGoLeakDetection())

	clus := integration.NewCluster(t, &integration.ClusterConfig{Size: 1, UseTCP: true})
	defer clus.Terminate(t)

	ctx := t.Context()
	em, err := endpoints.NewManager(clus.Client(0), "foo")
	require.NoError(t, err)

	// The service is on the first address and later moves to the second one.
	oldAddr, stopOld := startEmptyServer(t)
	newAddr, stopNew := startEmptyServer(t)
	defer stopNew()

	require.NoError(t, em.AddEndpoint(ctx, "foo/e1", endpoints.Endpoint{Addr: oldAddr}))

	var link interruptibleNetwork
	resolverClient, err := integration.NewClient(t, clientv3.Config{
		Endpoints:   clus.Client(0).Endpoints(),
		DialOptions: []grpc.DialOption{grpc.WithContextDialer(link.dial)},
	})
	require.NoError(t, err)
	defer resolverClient.Close()

	b, err := resolver.NewBuilder(resolverClient)
	require.NoError(t, err)
	conn, err := grpc.NewClient("etcd:///foo", grpc.WithResolvers(b), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	defer conn.Close()

	require.NoError(t, waitReady(conn, "the service on the first address"))

	// Writes to other keys move the revision past the endpoint, and etcd
	// compacts it.
	var putResp *clientv3.PutResponse
	for i := 0; i < 10; i++ {
		putResp, err = clus.Client(0).Put(ctx, "unrelated", "")
		require.NoError(t, err)
	}
	_, err = clus.Client(0).Compact(ctx, putResp.Header.Revision)
	require.NoError(t, err)

	// The resolver's connection to etcd breaks for a second, so its watch
	// resumes from a revision that has been compacted.
	link.set(true)
	time.Sleep(time.Second)
	link.set(false)
	require.Eventually(t, func() bool {
		_, err := resolverClient.Get(ctx, "unrelated")
		return err == nil
	}, 10*time.Second, 100*time.Millisecond, "the resolver's etcd client did not reconnect")

	// The service moves to the second address.
	require.NoError(t, em.DeleteEndpoint(ctx, "foo/e1"))
	require.NoError(t, em.AddEndpoint(ctx, "foo/e2", endpoints.Endpoint{Addr: newAddr}))
	stopOld()

	require.NoError(t, waitReady(conn, "the service on the second address"))
}
