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

package mvcc

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"go.etcd.io/etcd/server/v3/lease"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
)

func TestWatchNotifyAfterTxnWriteEnd(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	key := []byte("k")
	const numWatchers = 256
	streams := make([]WatchStream, numWatchers)
	for i := range streams {
		ws := s.NewWatchStream()
		defer ws.Close()
		_, err := ws.Watch(t.Context(), 0, key, nil, 0)
		require.NoError(t, err)
		streams[i] = ws
	}

	var futureRevHits atomic.Int64
	var staleRevHits atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{}, numWatchers)

	for _, ws := range streams {
		go func(w WatchStream) {
			defer func() { done <- struct{}{} }()
			for {
				select {
				case <-stop:
					return
				case resp, ok := <-w.Chan():
					if !ok {
						return
					}
					if s.Rev() < resp.Revision {
						staleRevHits.Add(1)
					}
					_, err := s.Range(context.Background(), key, nil, RangeOptions{Rev: resp.Revision})
					if errors.Is(err, ErrFutureRev) {
						futureRevHits.Add(1)
					}
				}
			}
		}(ws)
	}

	for range 50 {
		s.Put(key, []byte("val"), lease.NoLease)
	}

	close(stop)
	for range streams {
		<-done
	}

	require.Zero(t, futureRevHits.Load(), "watcher observed ErrFutureRev for delivered event revision")
	require.Zero(t, staleRevHits.Load(), "watcher observed stale store revision for delivered event revision")
}
