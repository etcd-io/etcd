// Copyright 2015 The etcd Authors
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

package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/version"
	"go.etcd.io/etcd/server/v3/storage/backend"
	"go.etcd.io/etcd/server/v3/storage/schema"
)

const (
	minLeaseTTL         = int64(5)
	minLeaseTTLDuration = time.Duration(minLeaseTTL) * time.Second
)

// TestLessorGrant ensures Lessor can grant wanted lease.
// The granted lease should have a unique ID with a term
// that is greater than minLeaseTTL.
func TestLessorGrant(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()
	le.Promote(0)

	l, err := le.Grant(1, 1)
	if err != nil {
		t.Fatalf("could not grant lease 1 (%v)", err)
	}
	if l.ttl != minLeaseTTL {
		t.Fatalf("ttl = %v, expect minLeaseTTL %v", l.ttl, minLeaseTTL)
	}

	gl := le.Lookup(l.ID)

	if !reflect.DeepEqual(gl, l) {
		t.Errorf("lease = %v, want %v", gl, l)
	}
	if l.Remaining() < minLeaseTTLDuration-time.Second {
		t.Errorf("term = %v, want at least %v", l.Remaining(), minLeaseTTLDuration-time.Second)
	}

	_, err = le.Grant(1, 1)
	if err == nil {
		t.Errorf("allocated the same lease")
	}

	var nl *Lease
	nl, err = le.Grant(2, 1)
	if err != nil {
		t.Errorf("could not grant lease 2 (%v)", err)
	}
	if nl.ID == l.ID {
		t.Errorf("new lease.id = %x, want != %x", nl.ID, l.ID)
	}

	lss := []*Lease{gl, nl}
	leases := le.Leases()
	for i := range lss {
		if lss[i].ID != leases[i].ID {
			t.Fatalf("lease ID expected %d, got %d", lss[i].ID, leases[i].ID)
		}
		if lss[i].ttl != leases[i].ttl {
			t.Fatalf("ttl expected %d, got %d", lss[i].ttl, leases[i].ttl)
		}
	}

	tx := be.BatchTx()
	tx.Lock()
	defer tx.Unlock()
	lpb := schema.MustUnsafeGetLease(tx, int64(l.ID))
	if lpb == nil {
		t.Errorf("lpb = nil, want not nil")
	}
}

// TestLeaseConcurrentKeys ensures Lease.Keys method calls are guarded
// from concurrent map writes on 'itemSet'.
func TestLeaseConcurrentKeys(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()
	le.SetRangeDeleter(func() TxnDelete { return newFakeDeleter(be) })

	// grant a lease with long term (100 seconds) to
	// avoid early termination during the test.
	l, err := le.Grant(1, 100)
	if err != nil {
		t.Fatalf("could not grant lease for 100s ttl (%v)", err)
	}

	itemn := 10
	items := make([]LeaseItem, itemn)
	for i := 0; i < itemn; i++ {
		items[i] = LeaseItem{Key: fmt.Sprintf("foo%d", i)}
	}
	if err = le.Attach(l.ID, items); err != nil {
		t.Fatalf("failed to attach items to the lease: %v", err)
	}

	donec := make(chan struct{})
	go func() {
		le.Detach(l.ID, items)
		close(donec)
	}()

	var wg sync.WaitGroup
	wg.Add(itemn)
	for i := 0; i < itemn; i++ {
		go func() {
			defer wg.Done()
			l.Keys()
		}()
	}

	<-donec
	wg.Wait()
}

// TestLessorRevoke ensures Lessor can revoke a lease.
// The items in the revoked lease should be removed from
// the backend.
// The revoked lease cannot be got from Lessor again.
func TestLessorRevoke(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()
	var fd *fakeDeleter
	le.SetRangeDeleter(func() TxnDelete {
		fd = newFakeDeleter(be)
		return fd
	})

	// grant a lease with long term (100 seconds) to
	// avoid early termination during the test.
	l, err := le.Grant(1, 100)
	if err != nil {
		t.Fatalf("could not grant lease for 100s ttl (%v)", err)
	}

	items := []LeaseItem{
		{"foo"},
		{"bar"},
	}

	if err = le.Attach(l.ID, items); err != nil {
		t.Fatalf("failed to attach items to the lease: %v", err)
	}

	if err = le.Revoke(l.ID); err != nil {
		t.Fatal("failed to revoke lease:", err)
	}

	if le.Lookup(l.ID) != nil {
		t.Errorf("got revoked lease %x", l.ID)
	}

	wdeleted := []string{"bar_", "foo_"}
	sort.Strings(fd.deleted)
	if !reflect.DeepEqual(fd.deleted, wdeleted) {
		t.Errorf("deleted= %v, want %v", fd.deleted, wdeleted)
	}

	tx := be.BatchTx()
	tx.Lock()
	defer tx.Unlock()
	lpb := schema.MustUnsafeGetLease(tx, int64(l.ID))
	if lpb != nil {
		t.Errorf("lpb = %s, want nil", lpb.String())
	}
}

func renew(t *testing.T, le *lessor, id LeaseID) int64 {
	ch := make(chan int64, 1)
	errch := make(chan error, 1)
	go func() {
		ttl, err := le.Renew(id)
		if err != nil {
			errch <- err
		} else {
			ch <- ttl
		}
	}()

	select {
	case ttl := <-ch:
		return ttl
	case err := <-errch:
		t.Fatalf("failed to renew lease (%v)", err)
	case <-time.After(10 * time.Second):
		t.Fatal("timed out while renewing lease")
	}
	panic("unreachable")
}

// TestLessorRenew ensures Lessor can renew an existing lease.
func TestLessorRenew(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer be.Close()
	defer os.RemoveAll(dir)

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()
	le.Promote(0)

	l, err := le.Grant(1, minLeaseTTL)
	if err != nil {
		t.Fatalf("failed to grant lease (%v)", err)
	}

	// manually change the ttl field
	le.mu.Lock()
	l.ttl = 10
	le.mu.Unlock()
	ttl := renew(t, le, l.ID)
	if ttl != l.ttl {
		t.Errorf("ttl = %d, want %d", ttl, l.ttl)
	}

	l = le.Lookup(l.ID)
	if l.Remaining() < 9*time.Second {
		t.Errorf("failed to renew the lease")
	}
}

func TestLessorRenewWithCheckpointer(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer be.Close()
	defer os.RemoveAll(dir)

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	fakerCheckerpointer := func(ctx context.Context, cp *pb.LeaseCheckpointRequest) error {
		for _, cp := range cp.GetCheckpoints() {
			le.Checkpoint(LeaseID(cp.GetID()), cp.GetRemaining_TTL())
		}
		return nil
	}
	defer le.Stop()
	// Set checkpointer
	le.SetCheckpointer(fakerCheckerpointer)
	le.Promote(0)

	l, err := le.Grant(1, minLeaseTTL)
	if err != nil {
		t.Fatalf("failed to grant lease (%v)", err)
	}

	// manually change the ttl field
	le.mu.Lock()
	l.ttl = 10
	l.remainingTTL = 10
	le.mu.Unlock()
	ttl := renew(t, le, l.ID)
	if ttl != l.ttl {
		t.Errorf("ttl = %d, want %d", ttl, l.ttl)
	}
	if l.remainingTTL != 0 {
		t.Fatalf("remianingTTL = %d, want %d", l.remainingTTL, 0)
	}

	l = le.Lookup(l.ID)
	if l.Remaining() < 9*time.Second {
		t.Errorf("failed to renew the lease")
	}
}

// TestLessorRenewExtendPileup ensures Lessor extends leases on promotion if too many
// expire at the same time.
func TestLessorRenewExtendPileup(t *testing.T) {
	leaseRevokeRate := 10
	lg := zap.NewNop()

	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL, leaseRevokeRate: leaseRevokeRate})
	ttl := int64(10)
	for i := 1; i <= le.leaseRevokeRate*10; i++ {
		if _, err := le.Grant(LeaseID(2*i), ttl); err != nil {
			t.Fatal(err)
		}
		// ttls that overlap spillover for ttl=10
		if _, err := le.Grant(LeaseID(2*i+1), ttl+1); err != nil {
			t.Fatal(err)
		}
	}

	// simulate stop and recovery
	le.Stop()
	be.Close()
	bcfg := backend.DefaultBackendConfig(lg)
	bcfg.Path = filepath.Join(dir, "be")
	be = backend.New(bcfg)
	defer be.Close()
	le = newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL, leaseRevokeRate: leaseRevokeRate})
	defer le.Stop()

	// extend after recovery should extend expiration on lease pile-up
	le.Promote(0)

	windowCounts := make(map[int64]int)
	for _, l := range le.leaseMap {
		// round up slightly for baseline ttl
		s := int64(l.Remaining().Seconds() + 0.1)
		windowCounts[s]++
	}

	for i := ttl; i < ttl+20; i++ {
		c := windowCounts[i]
		if c > le.leaseRevokeRate {
			t.Errorf("expected at most %d expiring at %ds, got %d", le.leaseRevokeRate, i, c)
		}
		if c < le.leaseRevokeRate/2 {
			t.Errorf("expected at least %d expiring at %ds, got %d", le.leaseRevokeRate/2, i, c)
		}
	}
}

func TestLessorDetach(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()
	le.SetRangeDeleter(func() TxnDelete { return newFakeDeleter(be) })

	// grant a lease with long term (100 seconds) to
	// avoid early termination during the test.
	l, err := le.Grant(1, 100)
	if err != nil {
		t.Fatalf("could not grant lease for 100s ttl (%v)", err)
	}

	items := []LeaseItem{
		{"foo"},
		{"bar"},
	}

	if err := le.Attach(l.ID, items); err != nil {
		t.Fatalf("failed to attach items to the lease: %v", err)
	}

	if err := le.Detach(l.ID, items[0:1]); err != nil {
		t.Fatalf("failed to de-attach items to the lease: %v", err)
	}

	l = le.Lookup(l.ID)
	if len(l.itemSet) != 1 {
		t.Fatalf("len(l.itemSet) = %d, failed to de-attach items", len(l.itemSet))
	}
	if _, ok := l.itemSet[LeaseItem{"bar"}]; !ok {
		t.Fatalf("de-attached wrong item, want %q exists", "bar")
	}
}

// TestLessorRecover ensures Lessor recovers leases from
// persist backend.
func TestLessorRecover(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()
	l1, err1 := le.Grant(1, 10)
	l2, err2 := le.Grant(2, 20)
	if err1 != nil || err2 != nil {
		t.Fatalf("could not grant initial leases (%v, %v)", err1, err2)
	}

	// Create a new lessor with the same backend
	nle := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer nle.Stop()
	nl1 := nle.Lookup(l1.ID)
	if nl1 == nil || nl1.ttl != l1.ttl {
		t.Errorf("nl1 = %v, want nl1.ttl= %d", nl1.ttl, l1.ttl)
	}

	nl2 := nle.Lookup(l2.ID)
	if nl2 == nil || nl2.ttl != l2.ttl {
		t.Errorf("nl2 = %v, want nl2.ttl= %d", nl2.ttl, l2.ttl)
	}
}

func TestLessorExpire(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	testMinTTL := int64(1)

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: testMinTTL})
	defer le.Stop()

	le.Promote(1 * time.Second)
	l, err := le.Grant(1, testMinTTL)
	if err != nil {
		t.Fatalf("failed to create lease: %v", err)
	}

	select {
	case el := <-le.ExpiredLeasesC():
		if el[0].ID != l.ID {
			t.Fatalf("expired id = %x, want %x", el[0].ID, l.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("failed to receive expired lease")
	}

	donec := make(chan struct{}, 1)
	go func() {
		// expired lease cannot be renewed
		if _, err := le.Renew(l.ID); !errors.Is(err, ErrLeaseNotFound) {
			t.Errorf("unexpected renew")
		}
		donec <- struct{}{}
	}()

	select {
	case <-donec:
		t.Fatalf("renew finished before lease revocation")
	case <-time.After(50 * time.Millisecond):
	}

	// expired lease can be revoked
	if err := le.Revoke(l.ID); err != nil {
		t.Fatalf("failed to revoke expired lease: %v", err)
	}

	select {
	case <-donec:
	case <-time.After(10 * time.Second):
		t.Fatalf("renew has not returned after lease revocation")
	}
}

func TestLessorExpireAndDemote(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	testMinTTL := int64(1)

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: testMinTTL})
	defer le.Stop()

	le.Promote(1 * time.Second)
	l, err := le.Grant(1, testMinTTL)
	if err != nil {
		t.Fatalf("failed to create lease: %v", err)
	}

	select {
	case el := <-le.ExpiredLeasesC():
		if el[0].ID != l.ID {
			t.Fatalf("expired id = %x, want %x", el[0].ID, l.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("failed to receive expired lease")
	}

	donec := make(chan struct{}, 1)
	go func() {
		// expired lease cannot be renewed
		if _, err := le.Renew(l.ID); !errors.Is(err, ErrNotPrimary) {
			t.Errorf("unexpected renew: %v", err)
		}
		donec <- struct{}{}
	}()

	select {
	case <-donec:
		t.Fatalf("renew finished before demotion")
	case <-time.After(50 * time.Millisecond):
	}

	// demote will cause the renew request to fail with ErrNotPrimary
	le.Demote()

	select {
	case <-donec:
	case <-time.After(10 * time.Second):
		t.Fatalf("renew has not returned after lessor demotion")
	}
}

func TestLessorMaxTTL(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()

	_, err := le.Grant(1, MaxLeaseTTL+1)
	if !errors.Is(err, ErrLeaseTTLTooLarge) {
		t.Fatalf("grant unexpectedly succeeded")
	}
}

func TestLessorCheckpointScheduling(t *testing.T) {
	lg := zap.NewNop()

	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL, CheckpointInterval: 1 * time.Second})
	defer le.Stop()
	le.minLeaseTTL = 1
	checkpointedC := make(chan struct{})
	le.SetCheckpointer(func(ctx context.Context, lc *pb.LeaseCheckpointRequest) error {
		close(checkpointedC)
		if len(lc.Checkpoints) != 1 {
			t.Errorf("expected 1 checkpoint but got %d", len(lc.Checkpoints))
		}
		c := lc.Checkpoints[0]
		if c.Remaining_TTL != 1 {
			t.Errorf("expected checkpoint to be called with Remaining_TTL=%d but got %d", 1, c.Remaining_TTL)
		}
		return nil
	})
	_, err := le.Grant(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	le.Promote(0)

	// TODO: Is there any way to avoid doing this wait? Lease TTL granularity is in seconds.
	select {
	case <-checkpointedC:
	case <-time.After(2 * time.Second):
		t.Fatal("expected checkpointer to be called, but it was not")
	}
}

func TestLessorCheckpointsRestoredOnPromote(t *testing.T) {
	lg := zap.NewNop()
	dir, be := NewTestBackend(t)
	defer os.RemoveAll(dir)
	defer be.Close()

	le := newLessor(lg, be, clusterLatest(), LessorConfig{MinLeaseTTL: minLeaseTTL})
	defer le.Stop()
	l, err := le.Grant(1, 10)
	if err != nil {
		t.Fatal(err)
	}
	le.Checkpoint(l.ID, 5)
	le.Promote(0)
	remaining := l.Remaining().Seconds()
	if !(remaining > 4 && remaining < 5) {
		t.Fatalf("expected expiry to be less than 1s in the future, but got %f seconds", remaining)
	}
}

func TestLessorCheckpointPersistenceAfterRestart(t *testing.T) {
	const ttl int64 = 10
	const checkpointTTL int64 = 5

	tcs := []struct {
		name               string
		cluster            cluster
		checkpointPersist  bool
		expectRemainingTTL int64
	}{
		{
			name:               "Etcd v3.6 and newer persist remainingTTL on checkpoint",
			cluster:            clusterLatest(),
			expectRemainingTTL: checkpointTTL,
		},
		{
			name:               "Etcd v3.5 and older persist remainingTTL if CheckpointPersist is set",
			cluster:            clusterV3_5(),
			checkpointPersist:  true,
			expectRemainingTTL: checkpointTTL,
		},
		{
			name:               "Etcd with version unknown persists remainingTTL if CheckpointPersist is set",
			cluster:            clusterNil(),
			checkpointPersist:  true,
			expectRemainingTTL: checkpointTTL,
		},
		{
			name:               "Etcd v3.5 and older reset remainingTTL on checkpoint",
			cluster:            clusterV3_5(),
			expectRemainingTTL: ttl,
		},
		{
			name:               "Etcd with version unknown fallbacks to v3.5 behavior",
			cluster:            clusterNil(),
			expectRemainingTTL: ttl,
		},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			lg := zap.NewNop()
			dir, be := NewTestBackend(t)
			defer os.RemoveAll(dir)
			defer be.Close()

			cfg := LessorConfig{MinLeaseTTL: minLeaseTTL}
			cfg.CheckpointPersist = tc.checkpointPersist
			le := newLessor(lg, be, tc.cluster, cfg)
			l, err := le.Grant(2, ttl)
			if err != nil {
				t.Fatal(err)
			}
			if l.getRemainingTTL() != ttl {
				t.Errorf("getRemainingTTL() = %d, expected: %d", l.getRemainingTTL(), ttl)
			}
			le.Checkpoint(2, checkpointTTL)
			if l.getRemainingTTL() != checkpointTTL {
				t.Errorf("getRemainingTTL() = %d, expected: %d", l.getRemainingTTL(), checkpointTTL)
			}
			le.Stop()
			le2 := newLessor(lg, be, clusterLatest(), cfg)
			l = le2.Lookup(2)
			if l.getRemainingTTL() != tc.expectRemainingTTL {
				t.Errorf("getRemainingTTL() = %d, expected: %d", l.getRemainingTTL(), tc.expectRemainingTTL)
			}
		})
	}
}

type fakeDeleter struct {
	deleted []string
	tx      backend.BatchTx
}

func newFakeDeleter(be backend.Backend) *fakeDeleter {
	fd := &fakeDeleter{nil, be.BatchTx()}
	fd.tx.Lock()
	return fd
}

func (fd *fakeDeleter) End() { fd.tx.Unlock() }

func (fd *fakeDeleter) DeleteRange(key, end []byte) (int64, int64) {
	fd.deleted = append(fd.deleted, string(key)+"_"+string(end))
	return 0, 0
}

func NewTestBackend(t *testing.T) (string, backend.Backend) {
	lg := zaptest.NewLogger(t)
	tmpPath := t.TempDir()
	bcfg := backend.DefaultBackendConfig(lg)
	bcfg.Path = filepath.Join(tmpPath, "be")
	return tmpPath, backend.New(bcfg)
}

func clusterLatest() cluster {
	return fakeCluster{semver.MustParse(version.Cluster(version.Version) + ".0")}
}

func clusterV3_5() cluster {
	return fakeCluster{semver.MustParse("3.5.0")}
}

func clusterNil() cluster {
	return fakeCluster{}
}

type fakeCluster struct {
	version *semver.Version
}

func (c fakeCluster) Version() *semver.Version {
	return c.version
}

func TestLessorRenewDoesNotRestoreOlderScheduledCheckpoint(t *testing.T) {
	lg := zaptest.NewLogger(t)
	_, be := NewTestBackend(t)
	defer be.Close()

	cfg := LessorConfig{MinLeaseTTL: 1, CheckpointInterval: 100 * time.Millisecond, CheckpointPersist: true}
	le := newLessor(lg, be, clusterLatest(), cfg)
	stopped := false
	defer func() {
		if !stopped {
			le.Stop()
		}
	}()
	if _, err := le.Grant(7, 30); err != nil {
		t.Fatal(err)
	}
	if err := le.Checkpoint(7, 20); err != nil {
		t.Fatal(err)
	}

	checkpointStarted := make(chan struct{})
	checkpointRelease := make(chan struct{})
	checkpointApplied := make(chan struct{})
	clearStarted := make(chan struct{})
	clearApplied := make(chan struct{})
	le.SetCheckpointer(func(_ context.Context, req *pb.LeaseCheckpointRequest) error {
		for _, cp := range req.Checkpoints {
			if cp.Remaining_TTL == 0 {
				close(clearStarted)
				if err := le.Checkpoint(LeaseID(cp.ID), cp.Remaining_TTL); err != nil {
					return err
				}
				close(clearApplied)
				continue
			}
			close(checkpointStarted)
			<-checkpointRelease
			if err := le.Checkpoint(LeaseID(cp.ID), cp.Remaining_TTL); err != nil {
				return err
			}
			close(checkpointApplied)
		}
		return nil
	})
	le.Promote(0)

	select {
	case <-checkpointStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled checkpoint did not start")
	}

	renewed := make(chan error, 1)
	go func() {
		_, err := le.Renew(7)
		renewed <- err
	}()
	renewFinished := false
	select {
	case <-clearStarted:
		select {
		case <-clearApplied:
		case <-time.After(3 * time.Second):
			t.Fatal("renewal did not clear the saved lifetime")
		}
		select {
		case err := <-renewed:
			if err != nil {
				t.Fatal(err)
			}
			renewFinished = true
		case <-time.After(3 * time.Second):
			t.Fatal("renewal did not finish")
		}
	case <-time.After(time.Second):
	}
	close(checkpointRelease)
	select {
	case <-checkpointApplied:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled checkpoint did not finish")
	}
	if !renewFinished {
		select {
		case err := <-renewed:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("renewal did not finish")
		}
	}
	select {
	case <-clearApplied:
	default:
		t.Fatal("renewal did not clear the saved lifetime")
	}

	le.Stop()
	stopped = true
	recovered := newLessor(lg, be, clusterLatest(), cfg)
	defer recovered.Stop()
	recovered.Promote(0)
	if remaining := recovered.Lookup(7).Remaining(); remaining < 25*time.Second {
		t.Fatalf("renewed lease restored with only %s remaining, want at least 25s", remaining)
	}
}

func TestLessorRenewClearsInFlightInitialScheduledCheckpoint(t *testing.T) {
	lg := zaptest.NewLogger(t)
	_, be := NewTestBackend(t)
	defer be.Close()

	cfg := LessorConfig{MinLeaseTTL: 1, CheckpointInterval: 1100 * time.Millisecond, CheckpointPersist: true}
	le := newLessor(lg, be, clusterLatest(), cfg)
	stopped := false
	defer func() {
		if !stopped {
			le.Stop()
		}
	}()
	if _, err := le.Grant(8, 30); err != nil {
		t.Fatal(err)
	}

	checkpointStarted := make(chan struct{})
	checkpointRelease := make(chan struct{})
	checkpointApplied := make(chan struct{})
	clearApplied := make(chan struct{})
	le.SetCheckpointer(func(_ context.Context, req *pb.LeaseCheckpointRequest) error {
		for _, cp := range req.Checkpoints {
			if cp.Remaining_TTL == 0 {
				if err := le.Checkpoint(LeaseID(cp.ID), cp.Remaining_TTL); err != nil {
					return err
				}
				close(clearApplied)
				continue
			}
			close(checkpointStarted)
			<-checkpointRelease
			if err := le.Checkpoint(LeaseID(cp.ID), cp.Remaining_TTL); err != nil {
				return err
			}
			close(checkpointApplied)
		}
		return nil
	})
	le.Promote(0)

	// Wait until a scheduled checkpoint (with remainingTTL < 30) is in-flight.
	select {
	case <-checkpointStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled checkpoint did not start")
	}

	renewed := make(chan error, 1)
	go func() {
		_, err := le.Renew(8)
		renewed <- err
	}()

	// Allow the in-flight scheduled checkpoint to finish; Renew must wait and then clear it.
	time.Sleep(50 * time.Millisecond)
	close(checkpointRelease)

	select {
	case <-checkpointApplied:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduled checkpoint did not finish")
	}
	select {
	case err := <-renewed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("renewal did not finish")
	}
	select {
	case <-clearApplied:
	default:
		t.Fatal("renewal did not clear the in-flight scheduled checkpoint")
	}

	le.Stop()
	stopped = true
	recovered := newLessor(lg, be, clusterLatest(), cfg)
	defer recovered.Stop()
	recovered.Promote(0)
	if remaining := recovered.Lookup(8).Remaining(); remaining < 25*time.Second {
		t.Fatalf("renewed lease restored with only %s remaining, want at least 25s", remaining)
	}
}
