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

package concurrency_test

import (
	"context"
	"fmt"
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

func TestMutexRetryAfterLostAcquire(t *testing.T) {
	for _, tc := range []struct {
		name    string
		acquire func(*concurrency.Mutex, context.Context) error
	}{
		{"Lock", (*concurrency.Mutex).Lock},
		{"TryLock", (*concurrency.Mutex).TryLock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := "/" + t.Name()
			var target atomic.Pointer[string]
			var acquires, cleanups atomic.Int32
			var created, reused, noMatch atomic.Bool
			intercept := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
				invoke grpc.UnaryInvoker, opts ...grpc.CallOption,
			) error {
				key := target.Load()
				txn, ok := req.(*etcdserverpb.TxnRequest)
				if key == nil || !ok || method != etcdserverpb.KV_Txn_FullMethodName {
					return invoke(ctx, method, req, reply, cc, opts...)
				}
				for _, op := range txn.Success {
					if put := op.GetRequestPut(); put != nil && string(put.Key) == *key {
						n := acquires.Add(1)
						if err := invoke(ctx, method, req, reply, cc, opts...); err != nil {
							return err
						}
						resp := reply.(*etcdserverpb.TxnResponse)
						if n == 1 {
							created.Store(resp.Succeeded)
							return status.Error(codes.DeadlineExceeded, "lost acquire response")
						}
						reused.Store(!resp.Succeeded)
						return nil
					}
					if del := op.GetRequestDeleteRange(); del != nil && string(del.Key) == *key {
						if cleanups.Add(1) == 1 {
							return status.Error(codes.Unavailable, "connection unavailable for cleanup")
						}
						if err := invoke(ctx, method, req, reply, cc, opts...); err != nil {
							return err
						}
						noMatch.Store(!reply.(*etcdserverpb.TxnResponse).Succeeded)
						return nil
					}
				}
				return invoke(ctx, method, req, reply, cc, opts...)
			}

			cli, err := integration.NewClient(t, clientv3.Config{
				Endpoints:       exampleEndpoints(),
				MaxUnaryRetries: 1,
				DialOptions:     []grpc.DialOption{grpc.WithChainUnaryInterceptor(intercept)},
			})
			require.NoError(t, err)
			defer cli.Close()
			newSession := func() *concurrency.Session {
				s, err := concurrency.NewSession(cli)
				require.NoError(t, err)
				return s
			}
			ownerSession := newSession()
			defer ownerSession.Close()
			waiterSession := newSession()
			defer func() {
				if waiterSession != nil {
					waiterSession.Close()
				}
			}()
			otherSession := newSession()
			defer otherSession.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			owner := concurrency.NewMutex(ownerSession, prefix)
			waiter := concurrency.NewMutex(waiterSession, prefix)
			other := concurrency.NewMutex(otherSession, prefix)
			require.NoError(t, owner.Lock(ctx))
			key := fmt.Sprintf("%s/%x", prefix, waiterSession.Lease())
			target.Store(&key)
			first := tc.acquire(waiter, ctx)
			require.Equal(t, codes.DeadlineExceeded, status.Code(first))
			require.True(t, created.Load())
			require.Equal(t, int32(1), acquires.Load())
			before, err := cli.Get(ctx, key)
			require.NoError(t, err)
			require.Len(t, before.Kvs, 1)
			require.Equal(t, int64(waiterSession.Lease()), before.Kvs[0].Lease)
			t.Logf("first=%s created=%t acquires=%d failed_cleanup_txns=%d", status.Code(first), created.Load(), acquires.Load(), cleanups.Load())

			retry := waiter.TryLock(ctx)
			require.ErrorIs(t, retry, concurrency.ErrLocked)
			require.Equal(t, int32(2), acquires.Load())
			require.True(t, reused.Load())
			after, err := cli.Get(ctx, key)
			require.NoError(t, err)
			if len(after.Kvs) != 0 {
				require.Equal(t, before.Kvs[0].CreateRevision, after.Kvs[0].CreateRevision)
				require.Equal(t, before.Kvs[0].Value, after.Kvs[0].Value)
			}
			t.Logf("retry=ErrLocked acquires=%d reused=%t guarded_deletes=%d compare_failed=%t remaining_keys=%d", acquires.Load(), reused.Load(), cleanups.Load(), noMatch.Load(), len(after.Kvs))
			require.NoError(t, owner.Unlock(ctx))
			third := other.TryLock(ctx)
			if third == nil {
				require.NoError(t, other.Unlock(ctx))
				require.Empty(t, after.Kvs)
				t.Log("third session acquired after owner unlock")
				return
			}
			require.ErrorIs(t, third, concurrency.ErrLocked)
			require.Len(t, after.Kvs, 1)
			require.True(t, noMatch.Load())
			require.Equal(t, int32(2), cleanups.Load())
			require.NoError(t, waiterSession.Close())
			waiterSession = nil
			require.NoError(t, other.TryLock(ctx))
			require.NoError(t, other.Unlock(ctx))
			t.Log("third session got ErrLocked after owner unlock, then acquired after waiter lease revocation")
			t.Fatal("the retry left the first attempt's key behind")
		})
	}
}
