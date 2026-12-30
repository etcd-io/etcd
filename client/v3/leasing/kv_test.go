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

package leasing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"go.etcd.io/etcd/api/v3/mvccpb"
	v3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/concurrency"
)

type leaseStub struct{ v3.Lease }

func (leaseStub) KeepAlive(ctx context.Context, _ v3.LeaseID) (<-chan *v3.LeaseKeepAliveResponse, error) {
	ch := make(chan *v3.LeaseKeepAliveResponse)
	context.AfterFunc(ctx, func() { close(ch) })
	return ch, nil
}

type revokeKV struct {
	v3.KV
	attempts int
}

type revokeTxn struct{ kv *revokeKV }

func (kv *revokeKV) Txn(context.Context) v3.Txn { return revokeTxn{kv} }
func (tx revokeTxn) If(...v3.Cmp) v3.Txn        { return tx }
func (tx revokeTxn) Then(...v3.Op) v3.Txn       { return tx }
func (tx revokeTxn) Else(...v3.Op) v3.Txn       { return tx }
func (tx revokeTxn) Commit() (*v3.TxnResponse, error) {
	tx.kv.attempts++
	return nil, context.DeadlineExceeded
}

func TestRevokeOwnLeaseAfterEviction(t *testing.T) {
	cl := v3.NewCtxClient(t.Context())
	cl.Lease = leaseStub{}
	session, err := concurrency.NewSession(cl, concurrency.WithLease(7))
	require.NoError(t, err)
	defer session.Orphan()

	kv := &revokeKV{}
	lkv := &leasingKV{
		session: session,
		kv:      kv,
		pfx:     "leases/",
		leases: leaseCache{
			entries: map[string]*leaseKey{"key": {rev: 4}},
			revokes: make(map[string]time.Time),
		},
	}
	kvs := []*mvccpb.KeyValue{{Key: []byte("leases/key"), Lease: 7, CreateRevision: 4}}
	rev, err := lkv.revokeLeaseKvs(t.Context(), kvs)
	require.NoError(t, err)
	require.Equal(t, int64(4), rev)
	require.Zero(t, kv.attempts)

	// A failed write evicts only the cached entry. The next fallback must
	// try revoking the remaining lease rather than retrying the same guard.
	lkv.leases.Evict("key")
	_, err = lkv.revokeLeaseKvs(t.Context(), kvs)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, 1, kv.attempts)

	// A stale cache entry also fails the transaction's CreateRevision guard.
	lkv.leases.entries["key"] = &leaseKey{rev: 3}
	_, err = lkv.revokeLeaseKvs(t.Context(), kvs)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, 2, kv.attempts)
}
