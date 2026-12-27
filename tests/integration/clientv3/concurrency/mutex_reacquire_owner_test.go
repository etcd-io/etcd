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

func TestMutexReacquireOnOwnerAfterLostReply(t *testing.T) {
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
			var attempts atomic.Int32
			var lostResponse atomic.Bool
			interceptor := func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
				invoke grpc.UnaryInvoker, opts ...grpc.CallOption,
			) error {
				key := target.Load()
				txn, ok := req.(*etcdserverpb.TxnRequest)
				if key == nil || method != etcdserverpb.KV_Txn_FullMethodName || !ok {
					return invoke(ctx, method, req, reply, cc, opts...)
				}
				for _, op := range txn.Success {
					put := op.GetRequestPut()
					if put == nil || string(put.Key) != *key {
						continue
					}
					if attempts.Add(1) != 1 {
						break
					}
					if err := invoke(ctx, method, req, reply, cc, opts...); err != nil {
						return err
					}
					// Only lose the reply if the transaction reused the existing key.
					resp, ok := reply.(*etcdserverpb.TxnResponse)
					if !ok || resp.Succeeded || len(resp.Responses) == 0 {
						return status.Error(codes.Internal, "expected the existing mutex key")
					}
					kvs := resp.Responses[0].GetResponseRange().GetKvs()
					if len(kvs) != 1 || string(kvs[0].Key) != *key {
						return status.Error(codes.Internal, "unexpected mutex key in transaction response")
					}
					lostResponse.Store(true)
					return status.Error(codes.DeadlineExceeded, "lost acquire response")
				}
				return invoke(ctx, method, req, reply, cc, opts...)
			}
			cli, err := integration.NewClient(t, clientv3.Config{
				Endpoints:       exampleEndpoints(),
				MaxUnaryRetries: 1,
				DialOptions:     []grpc.DialOption{grpc.WithChainUnaryInterceptor(interceptor)},
			})
			require.NoError(t, err)
			defer cli.Close()
			a, err := concurrency.NewSession(cli)
			require.NoError(t, err)
			defer a.Close()
			b, err := concurrency.NewSession(cli)
			require.NoError(t, err)
			defer b.Close()

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			owner := concurrency.NewMutex(a, prefix)
			require.NoError(t, owner.Lock(ctx))
			key := owner.Key()
			getRevision := func() int64 {
				t.Helper()
				resp, err := cli.Get(ctx, key)
				require.NoError(t, err)
				require.Len(t, resp.Kvs, 1)
				return resp.Kvs[0].CreateRevision
			}
			rev := getRevision()
			target.Store(&key)
			err = tc.acquire(owner, ctx)
			require.Equal(t, codes.DeadlineExceeded, status.Code(err))
			require.True(t, lostResponse.Load())
			require.Equal(t, int32(1), attempts.Load())
			resp, err := cli.Get(ctx, key)
			require.NoError(t, err)
			other := concurrency.NewMutex(b, prefix)
			err = other.TryLock(ctx)
			t.Logf("before owner.Unlock: original_revision=%d remaining_keys=%d other.TryLock=%v", rev, len(resp.Kvs), err)
			if err == nil {
				require.NoError(t, other.Unlock(ctx))
				require.Empty(t, resp.Kvs)
				t.Fatal("owner key removed and other session acquired before Unlock")
			}
			require.ErrorIs(t, err, concurrency.ErrLocked)
			require.Equal(t, rev, getRevision())
			require.NoError(t, owner.Unlock(ctx))
			require.NoError(t, other.TryLock(ctx))
			require.NoError(t, other.Unlock(ctx))
		})
	}
}
