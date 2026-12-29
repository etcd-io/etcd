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

package grpcproxy

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/proxy/grpcproxy"
	"go.etcd.io/etcd/tests/v3/framework/integration"
)

// TestProxyRequireLeader checks that Watch and LeaseKeepAlive streams opened
// with clientv3.WithRequireLeader through a gRPC proxy served by a real
// grpc.Server fail with ErrNoLeader when the cluster has no leader.
func TestProxyRequireLeader(t *testing.T) {
	integration.BeforeTest(t)

	clus := integration.NewCluster(t, &integration.ClusterConfig{Size: 3})
	defer clus.Terminate(t)

	pcli, err := integration.NewClient(t, clientv3.Config{
		Endpoints:   []string{clus.Members[0].GRPCURL},
		DialTimeout: 5 * time.Second,
	})
	require.NoError(t, err)
	defer pcli.Close()

	watchp, _ := grpcproxy.NewWatchProxy(pcli.Ctx(), zaptest.NewLogger(t), pcli)
	leasep, _ := grpcproxy.NewLeaseProxy(pcli.Ctx(), pcli)
	kvp, _ := grpcproxy.NewKvProxy(pcli)
	srv := grpc.NewServer()
	pb.RegisterWatchServer(srv, watchp)
	pb.RegisterLeaseServer(srv, leasep)
	pb.RegisterKVServer(srv, kvp)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go srv.Serve(l)
	defer srv.Stop()

	cli, err := integration.NewClient(t, clientv3.Config{
		Endpoints:   []string{l.Addr().String()},
		DialTimeout: 5 * time.Second,
	})
	require.NoError(t, err)
	defer cli.Close()

	_, err = cli.Put(t.Context(), "foo", "bar")
	require.NoError(t, err)
	lresp, err := cli.Grant(t.Context(), 60)
	require.NoError(t, err)

	// Lose quorum; member 0 (behind the proxy) has no leader.
	clus.Members[1].Stop(t)
	clus.Members[2].Stop(t)
	// Wait for several election cycles so the proxy notices the leader loss.
	time.Sleep(time.Duration(5*clus.Members[0].ElectionTicks) * 10 * time.Millisecond)

	t.Run("Watch", func(t *testing.T) {
		wch := cli.Watch(clientv3.WithRequireLeader(t.Context()), "foo", clientv3.WithRev(1))
		select {
		case resp, ok := <-wch:
			require.Truef(t, ok, "expected %v, got closed channel", rpctypes.ErrNoLeader)
			require.ErrorIsf(t, resp.Err(), rpctypes.ErrNoLeader,
				"require-leader watch through the proxy was not cancelled; got %d events, err=%v", len(resp.Events), resp.Err())
		case <-time.After(integration.RequestWaitTimeout):
			t.Fatal("require-leader watch through the proxy was not cancelled")
		}
	})

	t.Run("LeaseKeepAlive", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(clientv3.WithRequireLeader(t.Context()), integration.RequestWaitTimeout)
		defer cancel()
		stream, err := pb.NewLeaseClient(cli.ActiveConnection()).LeaseKeepAlive(ctx)
		require.NoError(t, err)
		require.NoError(t, stream.Send(&pb.LeaseKeepAliveRequest{ID: int64(lresp.ID)}))
		resp, err := stream.Recv()
		require.ErrorIsf(t, rpctypes.Error(err), rpctypes.ErrNoLeader,
			"require-leader keepalive through the proxy did not fail with ErrNoLeader; resp=%v", resp)
	})
}

// TestProxyRequireLeaderWithAuth checks that a proxy whose backend client has
// no credentials still serves require-leader watches when auth is enabled. The
// proxy leader monitor cannot authenticate its own watch, which must not be
// mistaken for a lost leader.
func TestProxyRequireLeaderWithAuth(t *testing.T) {
	integration.BeforeTest(t)

	clus := integration.NewCluster(t, &integration.ClusterConfig{Size: 1})
	defer clus.Terminate(t)

	setupCli, err := integration.NewClient(t, clientv3.Config{
		Endpoints:   []string{clus.Members[0].GRPCURL},
		DialTimeout: 5 * time.Second,
	})
	require.NoError(t, err)
	_, err = setupCli.UserAdd(t.Context(), "root", "123")
	require.NoError(t, err)
	_, err = setupCli.RoleAdd(t.Context(), "root")
	require.NoError(t, err)
	_, err = setupCli.UserGrantRole(t.Context(), "root", "root")
	require.NoError(t, err)
	_, err = setupCli.AuthEnable(t.Context())
	require.NoError(t, err)
	require.NoError(t, setupCli.Close())

	pcli, err := integration.NewClient(t, clientv3.Config{
		Endpoints:   []string{clus.Members[0].GRPCURL},
		DialTimeout: 5 * time.Second,
		DialOptions: []grpc.DialOption{
			grpc.WithUnaryInterceptor(grpcproxy.AuthUnaryClientInterceptor),
			grpc.WithStreamInterceptor(grpcproxy.AuthStreamClientInterceptor),
		},
	})
	require.NoError(t, err)
	defer pcli.Close()

	watchp, _ := grpcproxy.NewWatchProxy(pcli.Ctx(), zaptest.NewLogger(t), pcli)
	leasep, _ := grpcproxy.NewLeaseProxy(pcli.Ctx(), pcli)
	kvp, _ := grpcproxy.NewKvProxy(pcli)
	authp := grpcproxy.NewAuthProxy(pcli)
	srv := grpc.NewServer()
	pb.RegisterWatchServer(srv, watchp)
	pb.RegisterLeaseServer(srv, leasep)
	pb.RegisterKVServer(srv, kvp)
	pb.RegisterAuthServer(srv, authp)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go srv.Serve(l)
	defer srv.Stop()

	cli, err := integration.NewClient(t, clientv3.Config{
		Endpoints:   []string{l.Addr().String()},
		DialTimeout: 5 * time.Second,
		Username:    "root",
		Password:    "123",
	})
	require.NoError(t, err)
	defer cli.Close()

	_, err = cli.Put(t.Context(), "foo", "bar")
	require.NoError(t, err)

	// The leader monitor discovers the refused watch asynchronously, so retry
	// until it stops reporting that the leader is lost.
	require.Eventuallyf(t, func() bool {
		ctx, cancel := context.WithTimeout(clientv3.WithRequireLeader(t.Context()), integration.RequestWaitTimeout)
		defer cancel()
		wch := cli.Watch(ctx, "foo", clientv3.WithCreatedNotify())
		select {
		case resp, ok := <-wch:
			return ok && resp.Created && resp.Err() == nil
		case <-time.After(100 * time.Millisecond):
			return false
		}
	}, integration.RequestWaitTimeout, 100*time.Millisecond,
		"require-leader watch through auth-enabled proxy was not created")
}
