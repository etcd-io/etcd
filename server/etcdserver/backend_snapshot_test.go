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

package etcdserver

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
	"go.etcd.io/etcd/server/v3/storage/schema"
)

func TestBackendSnapshotConcurrentSwapAndClose(t *testing.T) {
	lg := zaptest.NewLogger(t)
	oldBe, _ := betesting.NewDefaultTmpBackend(t)
	schema.CreateMetaBucket(oldBe.BatchTx())
	oldBe.ForceCommit()

	newBe, _ := betesting.NewDefaultTmpBackend(t)
	schema.CreateMetaBucket(newBe.BatchTx())
	newBe.ForceCommit()
	defer func() { _ = newBe.Close() }()

	s := &EtcdServer{
		lg: lg,
		be: oldBe,
	}

	start := make(chan struct{})
	stop := make(chan struct{})
	var wg sync.WaitGroup

	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for {
				select {
				case <-stop:
					return
				default:
					snap, _ := s.BackendSnapshot()
					require.NotNil(t, snap)
					require.NoError(t, snap.Close())
				}
			}
		}()
	}

	close(start)

	// Simulate applySnapshot swapping s.be under bemu.Lock() and then closing oldBe.
	s.bemu.Lock()
	swappedOut := s.be
	s.be = newBe
	s.bemu.Unlock()

	require.NoError(t, swappedOut.Close())

	close(stop)
	wg.Wait()
}
