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

package auth_test

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"
	"golang.org/x/crypto/bcrypt"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/server/v3/auth"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
	"go.etcd.io/etcd/server/v3/storage/schema"
)

func dummyWaiter(index uint64) <-chan struct{} {
	ch := make(chan struct{}, 1)
	ch <- struct{}{}
	return ch
}

func setupAuthBackend(t *testing.T) (auth.AuthBackend, func()) {
	t.Helper()
	lg := zaptest.NewLogger(t)
	be, _ := betesting.NewDefaultTmpBackend(t)
	authBe := schema.NewAuthBackend(lg, be)

	tp, err := auth.NewTokenProvider(lg, "simple", dummyWaiter, time.Minute)
	require.NoError(t, err)
	as := auth.NewAuthStore(lg, authBe, tp, bcrypt.MinCost)
	_, err = as.RoleAdd(&pb.AuthRoleAddRequest{Name: "root"})
	require.NoError(t, err)
	_, err = as.UserAdd(&pb.AuthUserAddRequest{Name: "root", Password: "secret"})
	require.NoError(t, err)
	_, err = as.UserGrantRole(&pb.AuthUserGrantRoleRequest{User: "root", Role: "root"})
	require.NoError(t, err)
	require.NoError(t, as.AuthEnable())
	require.NoError(t, as.Close())

	return authBe, func() { _ = be.Close() }
}

func TestAuthStoreRecoverConcurrentReads(t *testing.T) {
	lg := zaptest.NewLogger(t)
	authBe1, close1 := setupAuthBackend(t)
	defer close1()
	authBe2, close2 := setupAuthBackend(t)
	defer close2()

	tp, err := auth.NewTokenProvider(lg, "simple", dummyWaiter, time.Minute)
	require.NoError(t, err)
	as := auth.NewAuthStore(lg, authBe1, tp, bcrypt.MinCost)
	defer as.Close()

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(3)

	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			if i%2 == 0 {
				as.Recover(authBe2)
			} else {
				as.Recover(authBe1)
			}
		}
	}()

	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			err := as.IsAdminPermitted(&auth.AuthInfo{Username: "root", Revision: as.Revision()})
			require.NoError(t, err)
		}
	}()

	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < 200; i++ {
			err := as.IsPutPermitted(&auth.AuthInfo{Username: "root", Revision: as.Revision()}, []byte("k"))
			require.NoError(t, err)
		}
	}()

	close(start)
	wg.Wait()
}

func TestAuthStoreRecoverBeforeOldBackendClose(t *testing.T) {
	lg := zaptest.NewLogger(t)
	oldBe, _ := betesting.NewDefaultTmpBackend(t)
	oldAuthBe := schema.NewAuthBackend(lg, oldBe)

	tp, err := auth.NewTokenProvider(lg, "simple", dummyWaiter, time.Minute)
	require.NoError(t, err)
	as := auth.NewAuthStore(lg, oldAuthBe, tp, bcrypt.MinCost)
	defer as.Close()

	_, err = as.RoleAdd(&pb.AuthRoleAddRequest{Name: "root"})
	require.NoError(t, err)
	_, err = as.UserAdd(&pb.AuthUserAddRequest{Name: "root", Password: "secret"})
	require.NoError(t, err)
	_, err = as.UserGrantRole(&pb.AuthUserGrantRoleRequest{User: "root", Role: "root"})
	require.NoError(t, err)
	require.NoError(t, as.AuthEnable())

	newAuthBe, closeNew := setupAuthBackend(t)
	defer closeNew()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					err := as.IsAdminPermitted(&auth.AuthInfo{Username: "root", Revision: as.Revision()})
					require.NoError(t, err)
				}
			}
		}()
	}

	// Simulate applySnapshot: Recover onto new backend before closing old backend.
	as.Recover(newAuthBe)
	require.NoError(t, oldBe.Close())

	close(stop)
	wg.Wait()
}
