// Copyright 2019 The etcd Authors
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

package concurrency_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.etcd.io/etcd/api/v3/etcdserverpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
	"go.etcd.io/etcd/tests/v3/framework/integration"
)

func TestMutexLockSessionExpired(t *testing.T) {
	cli, err := integration.NewClient(t, clientv3.Config{Endpoints: exampleEndpoints()})
	require.NoError(t, err)
	defer cli.Close()

	// create two separate sessions for lock competition
	s1, err := concurrency.NewSession(cli)
	require.NoError(t, err)
	defer s1.Close()
	m1 := concurrency.NewMutex(s1, "/my-lock/")

	s2, err := concurrency.NewSession(cli)
	require.NoError(t, err)
	m2 := concurrency.NewMutex(s2, "/my-lock/")

	// acquire lock for s1
	require.NoError(t, m1.Lock(t.Context()))

	m2Locked := make(chan struct{})
	var err2 error
	go func() {
		defer close(m2Locked)
		// m2 blocks since m1 already acquired lock /my-lock/
		if err2 = m2.Lock(t.Context()); err2 == nil {
			t.Error("expect session expired error")
		}
	}()

	// revoke the session of m2 before unlock m1
	require.NoError(t, s2.Close())
	require.NoError(t, m1.Unlock(t.Context()))

	<-m2Locked
}

func TestMutexUnlock(t *testing.T) {
	cli, err := integration.NewClient(t, clientv3.Config{Endpoints: exampleEndpoints()})
	require.NoError(t, err)
	defer cli.Close()

	s1, err := concurrency.NewSession(cli)
	require.NoError(t, err)
	defer s1.Close()

	m1 := concurrency.NewMutex(s1, "/my-lock/")
	err = m1.Unlock(t.Context())
	require.Errorf(t, err, "expect lock released error")
	if !errors.Is(err, concurrency.ErrLockReleased) {
		t.Fatal(err)
	}

	require.NoError(t, m1.Lock(t.Context()))

	require.NoError(t, m1.Unlock(t.Context()))

	err = m1.Unlock(t.Context())
	if err == nil {
		t.Fatal("expect lock released error")
	}
	if !errors.Is(err, concurrency.ErrLockReleased) {
		t.Fatal(err)
	}
}

type delayedReadConn struct {
	net.Conn
	delay *atomic.Int64
}

func (c delayedReadConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if d := c.delay.Load(); d > 0 {
		time.Sleep(time.Duration(d))
	}
	return n, err
}

func TestMutexTimeoutCleansUpLockKey(t *testing.T) {
	integration.BeforeTest(t, integration.WithoutGoLeakDetection())
	tests := []struct {
		name    string
		acquire func(context.Context, *concurrency.Mutex) error
	}{
		{
			name: "Lock",
			acquire: func(ctx context.Context, m *concurrency.Mutex) error {
				return m.Lock(ctx)
			},
		},
		{
			name: "TryLock",
			acquire: func(ctx context.Context, m *concurrency.Mutex) error {
				return m.TryLock(ctx)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clus := integration.NewCluster(t, &integration.ClusterConfig{Size: 1, UseTCP: true})
			defer clus.Terminate(t)
			endpoints := clus.Client(0).Endpoints()

			var delay atomic.Int64
			slowClient, err := integration.NewClient(t, clientv3.Config{
				Endpoints: endpoints,
				DialOptions: []grpc.DialOption{
					grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
						conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
						if err != nil {
							return nil, err
						}
						return delayedReadConn{Conn: conn, delay: &delay}, nil
					}),
				},
			})
			require.NoError(t, err)
			defer slowClient.Close()

			slowSession, err := concurrency.NewSession(slowClient, concurrency.WithTTL(30))
			require.NoError(t, err)
			defer slowSession.Close()

			fastClient, err := integration.NewClient(t, clientv3.Config{Endpoints: endpoints})
			require.NoError(t, err)
			defer fastClient.Close()

			fastSession, err := concurrency.NewSession(fastClient, concurrency.WithTTL(30))
			require.NoError(t, err)
			defer fastSession.Close()

			prefix := "/timeout-lock-" + tt.name
			slowMutex := concurrency.NewMutex(slowSession, prefix)

			// Delay responses from etcd so the transaction is carried out but the
			// response arrives after the context deadline.
			delay.Store(int64(time.Second))
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			err = tt.acquire(ctx, slowMutex)
			cancel()
			delay.Store(0)
			require.Error(t, err)
			require.ErrorIs(t, slowMutex.Unlock(t.Context()), concurrency.ErrLockReleased)

			// The stale lock key must be gone, so another session can take the lock
			// without waiting for slowSession's TTL.
			ctx, cancel = context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			fastMutex := concurrency.NewMutex(fastSession, prefix)
			require.NoError(t, fastMutex.Lock(ctx))
			require.NoError(t, fastMutex.Unlock(t.Context()))
		})
	}
}

func txnPutsKey(txn *etcdserverpb.TxnRequest, key string) bool {
	for _, op := range txn.Success {
		if put := op.GetRequestPut(); put != nil && string(put.Key) == key {
			return true
		}
	}
	return false
}

// TestMutexLostAcquireKeepsSameSessionKey checks that a failed acquire of a
// second Mutex on the same session and prefix does not delete the lock key of
// the Mutex that already holds the lock: both Mutex values use the same key.
func TestMutexLostAcquireKeepsSameSessionKey(t *testing.T) {
	tests := []struct {
		name    string
		acquire func(*concurrency.Mutex, context.Context) error
	}{
		{name: "Lock", acquire: func(m *concurrency.Mutex, ctx context.Context) error { return m.Lock(ctx) }},
		{name: "TryLock", acquire: func(m *concurrency.Mutex, ctx context.Context) error { return m.TryLock(ctx) }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prefix := "/lost-acquire-" + tt.name
			var targetKey atomic.Pointer[string]
			var attempts atomic.Int32
			var lostResponse atomic.Bool
			interceptor := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
				invoke grpc.UnaryInvoker, opts ...grpc.CallOption,
			) error {
				key := targetKey.Load()
				txn, ok := req.(*etcdserverpb.TxnRequest)
				if key == nil || method != etcdserverpb.KV_Txn_FullMethodName || !ok || !txnPutsKey(txn, *key) {
					return invoke(ctx, method, req, reply, cc, opts...)
				}
				if attempts.Add(1) != 1 {
					return invoke(ctx, method, req, reply, cc, opts...)
				}
				if err := invoke(ctx, method, req, reply, cc, opts...); err != nil {
					return err
				}
				// The lock key already exists (it belongs to the first Mutex on
				// this session), so the transaction only read it back. Drop the
				// reply to simulate a response lost after the server ran it.
				resp, ok := reply.(*etcdserverpb.TxnResponse)
				if !ok || resp.Succeeded {
					return status.Error(codes.Internal, "expected the transaction to reuse the existing lock key")
				}
				kvs := resp.Responses[0].GetResponseRange().GetKvs()
				if len(kvs) != 1 || string(kvs[0].Key) != *key {
					return status.Error(codes.Internal, "unexpected lock key in transaction response")
				}
				lostResponse.Store(true)
				return status.Error(codes.DeadlineExceeded, "lost acquire response")
			}

			cli, err := integration.NewClient(t, clientv3.Config{
				Endpoints:       exampleEndpoints(),
				MaxUnaryRetries: 1,
				DialOptions:     []grpc.DialOption{grpc.WithChainUnaryInterceptor(interceptor)},
			})
			require.NoError(t, err)
			defer cli.Close()

			ownerSession, err := concurrency.NewSession(cli)
			require.NoError(t, err)
			defer ownerSession.Close()
			otherSession, err := concurrency.NewSession(cli)
			require.NoError(t, err)
			defer otherSession.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			owner := concurrency.NewMutex(ownerSession, prefix)
			require.NoError(t, owner.Lock(ctx))
			key := owner.Key()
			before, err := cli.Get(ctx, key)
			require.NoError(t, err)
			require.Len(t, before.Kvs, 1)
			createdRev := before.Kvs[0].CreateRevision

			// A second Mutex on the same session and prefix uses the same key
			// as owner. Its acquire reuses that key and the reply is lost.
			targetKey.Store(&key)
			err = tt.acquire(concurrency.NewMutex(ownerSession, prefix), ctx)
			require.Equal(t, codes.DeadlineExceeded, status.Code(err))
			require.True(t, lostResponse.Load())
			require.Equal(t, int32(1), attempts.Load())

			// The failed acquire must not have deleted the owner's key.
			after, err := cli.Get(ctx, key)
			require.NoError(t, err)
			require.Len(t, after.Kvs, 1)
			require.Equal(t, createdRev, after.Kvs[0].CreateRevision)

			// Another session must still see the lock as held.
			other := concurrency.NewMutex(otherSession, prefix)
			require.ErrorIs(t, other.TryLock(ctx), concurrency.ErrLocked)

			// The owner still holds and can release the lock.
			require.NoError(t, owner.Unlock(ctx))
			require.NoError(t, other.TryLock(ctx))
			require.NoError(t, other.Unlock(ctx))
		})
	}
}
