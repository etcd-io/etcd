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

package clientv3

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
)

type canceledLeaseClient struct {
	pb.LeaseClient
}

func (canceledLeaseClient) LeaseKeepAlive(ctx context.Context, _ ...grpc.CallOption) (pb.Lease_LeaseKeepAliveClient, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// secondDoneContext pauses KeepAlive after it registers its channel. Its first
// Done call occurs under the lessor mutex and its second just after unlock.
type secondDoneContext struct {
	context.Context
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (c *secondDoneContext) Done() <-chan struct{} {
	if c.calls.Add(1) == 2 {
		close(c.entered)
		<-c.release
	}
	return c.Context.Done()
}

func TestKeepAliveCloseClosesRegisteredChannel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := NewCtxClient(t.Context())
		defer client.Close()
		l := NewLeaseFromLeaseClient(canceledLeaseClient{}, client, time.Second)
		baseCtx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ctx := &secondDoneContext{
			Context: baseCtx,
			entered: make(chan struct{}),
			release: make(chan struct{}),
		}

		var ch <-chan *LeaseKeepAliveResponse
		var err error
		go func() {
			ch, err = l.KeepAlive(ctx, 1)
		}()
		<-ctx.entered
		require.NoError(t, l.Close())
		close(ctx.release)

		// Let the context closer observe shutdown before cancellation can
		// race with it and mask a missing close.
		synctest.Wait()
		require.NoError(t, err)
		cancel()
		synctest.Wait()
		requireKeepAliveClosed(t, ch)
	})
}

func TestKeepAliveCloseBeforeFirstStart(t *testing.T) {
	l := NewLeaseFromLeaseClient(nil, nil, time.Second)
	require.NoError(t, l.Close())
	ch, err := l.KeepAlive(t.Context(), 1)
	require.ErrorAs(t, err, new(ErrKeepAliveHalted))
	requireKeepAliveClosed(t, ch)
}

func TestKeepAliveCloseAfterFirstStart(t *testing.T) {
	client := NewCtxClient(t.Context())
	defer client.Close()
	l := NewLeaseFromLeaseClient(canceledLeaseClient{}, client, time.Second)
	ch, err := l.KeepAlive(t.Context(), 1)
	require.NoError(t, err)
	other, err := l.KeepAlive(context.Background(), 1)
	require.NoError(t, err)
	require.NoError(t, l.Close())
	requireKeepAliveClosed(t, ch)
	requireKeepAliveClosed(t, other)
}

func requireKeepAliveClosed(t *testing.T, ch <-chan *LeaseKeepAliveResponse) {
	t.Helper()
	select {
	case _, ok := <-ch:
		require.Falsef(t, ok, "unexpected keepalive response")
	default:
		t.Fatal("KeepAlive response channel still open after Close")
	}
}
