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

package apply

import (
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/version"
	"go.etcd.io/etcd/client/pkg/v3/types"
	"go.etcd.io/etcd/server/v3/etcdserver/api/membership"
	"go.etcd.io/etcd/server/v3/etcdserver/cindex"
	"go.etcd.io/etcd/server/v3/lease"
	serverstorage "go.etcd.io/etcd/server/v3/storage"
	"go.etcd.io/etcd/server/v3/storage/backend"
	"go.etcd.io/etcd/server/v3/storage/mvcc"
	"go.etcd.io/etcd/server/v3/storage/schema"
)

type fakeClusterVer struct{ v semver.Version }

func (f fakeClusterVer) Version() *semver.Version { return &f.v }

type fakeRaftStatus struct{}

func (fakeRaftStatus) MemberID() types.ID     { return 1 }
func (fakeRaftStatus) Leader() types.ID       { return 1 }
func (fakeRaftStatus) CommittedIndex() uint64 { return 6 }
func (fakeRaftStatus) AppliedIndex() uint64   { return 6 }
func (fakeRaftStatus) Term() uint64           { return 1 }

type assertAtomicCommitHooks struct {
	inner    backend.Hooks
	onCommit func(tx backend.UnsafeReadWriter)
}

func (h *assertAtomicCommitHooks) OnPreCommitUnsafe(tx backend.UnsafeReadWriter) {
	h.inner.OnPreCommitUnsafe(tx)
	if h.onCommit != nil {
		h.onCommit(tx)
	}
}

//go:noinline
func applyEntries(f func()) {
	f()
}

func TestMultiLeaseCheckpointAtomicWithConsistentIndex(t *testing.T) {
	lg := zaptest.NewLogger(t)
	dbPath := filepath.Join(t.TempDir(), "be.db")

	ci := cindex.NewConsistentIndex(nil)
	var sawIndex6Commit atomic.Bool
	var partialCommitErr atomic.Bool

	hooks := &assertAtomicCommitHooks{
		inner: serverstorage.NewBackendHooks(lg, ci),
		onCommit: func(tx backend.UnsafeReadWriter) {
			committedCI, _ := schema.UnsafeReadConsistentIndex(tx)
			if committedCI != 6 {
				return
			}
			sawIndex6Commit.Store(true)
			remByID := map[int64]int64{}
			for _, lpb := range schema.MustUnsafeGetAllLeases(tx) {
				remByID[lpb.ID] = lpb.RemainingTTL
			}
			if remByID[101] != 42 || remByID[102] != 42 {
				partialCommitErr.Store(true)
			}
		},
	}

	be := backend.New(backend.BackendConfig{
		Path:          dbPath,
		BatchInterval: 10 * time.Second,
		BatchLimit:    1,
		Logger:        lg,
		Hooks:         hooks,
	})
	ci.SetBackend(be)

	tx := be.BatchTx()
	tx.LockOutsideApply()
	tx.UnsafeCreateBucket(schema.Meta)
	tx.UnsafeCreateBucket(schema.Lease)
	tx.Unlock()
	be.ForceCommit()

	var postLockCalls atomic.Int32
	var countingHook atomic.Bool
	be.SetTxPostLockInsideApplyHook(func() {
		if countingHook.Load() {
			postLockCalls.Add(1)
		}
		applyingIdx, applyingTerm := ci.ConsistentApplyingIndex()
		if applyingIdx > ci.UnsafeConsistentIndex() {
			ci.SetConsistentIndex(applyingIdx, applyingTerm)
		}
	})

	le := lease.NewLessor(lg, be, fakeClusterVer{v: version.V3_6}, lease.LessorConfig{
		MinLeaseTTL:       5,
		CheckpointPersist: true,
	})

	ci.SetConsistentApplyingIndex(5, 1)
	applyEntries(func() {
		_, err := le.Grant(101, 100)
		require.NoError(t, err)
		_, err = le.Grant(102, 100)
		require.NoError(t, err)
	})
	be.ForceCommit()

	kv := mvcc.New(lg, be, le, mvcc.StoreConfig{})

	ci.SetConsistentApplyingIndex(6, 1)
	ap := newApplierV3Backend(ApplierOptions{
		Logger:     lg,
		KV:         kv,
		Cluster:    membership.NewCluster(lg),
		RaftStatus: fakeRaftStatus{},
		Lessor:     le,
	})

	countingHook.Store(true)
	var err error
	applyEntries(func() {
		_, err = ap.LeaseCheckpoint(&pb.LeaseCheckpointRequest{
			Checkpoints: []*pb.LeaseCheckpoint{
				{ID: 101, Remaining_TTL: 42},
				{ID: 102, Remaining_TTL: 42},
			},
		})
	})
	countingHook.Store(false)
	require.NoError(t, err)

	// Shut down cleanly before verifying assertions and reopening the DB.
	be.ForceCommit()
	le.Stop()
	kv.Close()
	be.Close()

	require.Equal(t, int32(1), postLockCalls.Load(), "expected all checkpoints in one entry to share a single BatchTx lock")
	require.True(t, sawIndex6Commit.Load(), "expected consistent_index 6 to be committed")
	require.False(t, partialCommitErr.Load(), "consistent_index 6 was committed before all lease checkpoints were written")

	recoveredBe := backend.New(backend.BackendConfig{
		Path:          dbPath,
		BatchInterval: 10 * time.Second,
		BatchLimit:    1000,
		Logger:        lg,
	})
	defer recoveredBe.Close()

	rtx := recoveredBe.ReadTx()
	rtx.RLock()
	recoveredCI, _ := schema.UnsafeReadConsistentIndex(rtx)
	rtx.RUnlock()

	btx := recoveredBe.BatchTx()
	btx.LockOutsideApply()
	leases := schema.MustUnsafeGetAllLeases(btx)
	btx.Unlock()

	remByID := map[int64]int64{}
	for _, lpb := range leases {
		remByID[lpb.ID] = lpb.RemainingTTL
	}

	require.Equal(t, uint64(6), recoveredCI)
	require.Equal(t, int64(42), remByID[101])
	require.Equal(t, int64(42), remByID[102])
}
