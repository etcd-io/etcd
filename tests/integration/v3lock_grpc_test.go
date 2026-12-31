// Copyright 2017 The etcd Authors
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

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	lockpb "go.etcd.io/etcd/server/v3/etcdserver/api/v3lock/v3lockpb"
	"go.etcd.io/etcd/tests/v3/framework/integration"
)

// TestV3LockLockWaiter tests that a client will wait for a lock, then acquire it
// once it is unlocked.
func TestV3LockLockWaiter(t *testing.T) {
	integration.BeforeTest(t)
	clus := integration.NewCluster(t, &integration.ClusterConfig{Size: 1})
	defer clus.Terminate(t)

	lease1, err1 := integration.ToGRPC(clus.RandClient()).Lease.LeaseGrant(t.Context(), &pb.LeaseGrantRequest{TTL: 30})
	require.NoError(t, err1)
	lease2, err2 := integration.ToGRPC(clus.RandClient()).Lease.LeaseGrant(t.Context(), &pb.LeaseGrantRequest{TTL: 30})
	require.NoError(t, err2)

	lc := integration.ToGRPC(clus.Client(0)).Lock
	l1, lerr1 := lc.Lock(t.Context(), &lockpb.LockRequest{Name: []byte("foo"), Lease: lease1.ID})
	require.NoError(t, lerr1)

	lockc := make(chan struct{})
	go func() {
		l2, lerr2 := lc.Lock(t.Context(), &lockpb.LockRequest{Name: []byte("foo"), Lease: lease2.ID})
		if lerr2 != nil {
			t.Error(lerr2)
		}
		if l1.Header.Revision >= l2.Header.Revision {
			t.Errorf("expected l1 revision < l2 revision, got %d >= %d", l1.Header.Revision, l2.Header.Revision)
		}
		close(lockc)
	}()

	select {
	case <-time.After(200 * time.Millisecond):
	case <-lockc:
		t.Fatalf("locked before unlock")
	}

	_, uerr := lc.Unlock(t.Context(), &lockpb.UnlockRequest{Key: l1.Key})
	require.NoError(t, uerr)

	select {
	case <-time.After(200 * time.Millisecond):
		t.Fatalf("waiter did not lock after unlock")
	case <-lockc:
	}
}

// TestV3LockWaitersOfDifferentUsers tests that a client can wait for a lock
// while a client of another user waits for a different lock.
func TestV3LockWaitersOfDifferentUsers(t *testing.T) {
	integration.BeforeTest(t)
	clus := integration.NewCluster(t, &integration.ClusterConfig{Size: 1})
	defer clus.Terminate(t)

	authc := integration.ToGRPC(clus.Client(0)).Auth
	authSetupUsers(t, authc, []user{
		{name: "user1", password: "123", role: "role1", key: "lock1/", end: "lock10"},
		{name: "user2", password: "123", role: "role2", key: "lock2/", end: "lock20"},
	})
	authSetupRoot(t, authc)

	type result struct {
		name string
		err  error
	}
	resc := make(chan result, 2)
	unlocks := make([]func(), 0, 2)
	for _, l := range []struct{ user, name string }{{"user1", "lock1"}, {"user2", "lock2"}} {
		cli, err := integration.NewClient(t, clientv3.Config{Endpoints: clus.Client(0).Endpoints(), Username: l.user, Password: "123"})
		require.NoError(t, err)
		defer cli.Close()
		lease1, err := cli.Grant(t.Context(), 60)
		require.NoError(t, err)
		lease2, err := cli.Grant(t.Context(), 60)
		require.NoError(t, err)

		lc := integration.ToGRPC(cli).Lock
		owner, err := lc.Lock(t.Context(), &lockpb.LockRequest{Name: []byte(l.name), Lease: int64(lease1.ID)})
		require.NoError(t, err)
		unlocks = append(unlocks, func() {
			_, uerr := lc.Unlock(t.Context(), &lockpb.UnlockRequest{Key: owner.Key})
			require.NoError(t, uerr)
		})
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			_, lerr := lc.Lock(ctx, &lockpb.LockRequest{Name: []byte(l.name), Lease: int64(lease2.ID)})
			resc <- result{l.name, lerr}
		}()
		select {
		case r := <-resc:
			t.Fatalf("%s: waiter returned before unlock: %v", r.name, r.err)
		case <-time.After(300 * time.Millisecond):
		}
	}
	for _, unlock := range unlocks {
		unlock()
	}
	for range unlocks {
		r := <-resc
		require.NoErrorf(t, r.err, "waiter of %s", r.name)
	}
}
