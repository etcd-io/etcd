// Copyright 2026 The etcd Authors.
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

package v3rpc

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	"go.etcd.io/etcd/client/pkg/v3/types"
	"go.etcd.io/etcd/server/v3/auth"
	"go.etcd.io/etcd/server/v3/etcdserver/apply"
	"go.etcd.io/etcd/server/v3/storage/mvcc"
)

type fakeRaftStatusGetter struct {
	apply.RaftStatusGetter
}

func (fakeRaftStatusGetter) Term() uint64     { return 1 }
func (fakeRaftStatusGetter) Leader() types.ID { return 1 }

type fakeWatchAuthStore struct {
	auth.AuthStore
	rev       atomic.Uint64
	permitted atomic.Bool
}

func (f *fakeWatchAuthStore) Revision() uint64 {
	return f.rev.Load()
}

func (f *fakeWatchAuthStore) IsRangePermitted(authInfo *auth.AuthInfo, key, rangeEnd []byte) error {
	if authInfo == nil || authInfo.Revision < f.rev.Load() {
		return auth.ErrAuthOldRevision
	}
	if !f.permitted.Load() {
		return auth.ErrPermissionDenied
	}
	return nil
}

type fakeWatchAuthGetter struct {
	store    *fakeWatchAuthStore
	username string
	tokenRev uint64
}

func (f *fakeWatchAuthGetter) AuthInfoFromCtx(ctx context.Context) (*auth.AuthInfo, error) {
	return &auth.AuthInfo{
		Username: f.username,
		Revision: f.tokenRev,
	}, nil
}

func (f *fakeWatchAuthGetter) AuthStore() auth.AuthStore {
	return f.store
}

type fakeWatchStream struct {
	mvcc.WatchStream
	ch        chan mvcc.WatchResponse
	mu        sync.Mutex
	cancelled []mvcc.WatchID
}

func (f *fakeWatchStream) Chan() <-chan mvcc.WatchResponse {
	return f.ch
}

func (f *fakeWatchStream) Cancel(id mvcc.WatchID) error {
	f.mu.Lock()
	f.cancelled = append(f.cancelled, id)
	f.mu.Unlock()
	return nil
}

func (f *fakeWatchStream) Rev() int64 {
	return 10
}

type fakeWatchGRPCServer struct {
	pb.Watch_WatchServer
	ctx  context.Context
	mu   sync.Mutex
	sent []*pb.WatchResponse
}

func (f *fakeWatchGRPCServer) Context() context.Context {
	return f.ctx
}

func (f *fakeWatchGRPCServer) Send(resp *pb.WatchResponse) error {
	f.mu.Lock()
	f.sent = append(f.sent, resp)
	f.mu.Unlock()
	return nil
}

func TestWatchSendLoopStopsOnPermissionRevoke(t *testing.T) {
	store := &fakeWatchAuthStore{}
	store.rev.Store(1)
	store.permitted.Store(true)

	ag := &fakeWatchAuthGetter{
		store:    store,
		username: "bob",
		tokenRev: 1,
	}
	ws := &fakeWatchStream{
		ch: make(chan mvcc.WatchResponse, 4),
	}
	grpcStream := &fakeWatchGRPCServer{
		ctx: t.Context(),
	}

	const watchID = mvcc.WatchID(1)
	sws := &serverWatchStream{
		lg:          zap.NewNop(),
		sg:          fakeRaftStatusGetter{},
		ag:          ag,
		gRPCStream:  grpcStream,
		watchStream: ws,
		ctrlStream:  make(chan *pb.WatchResponse, 4),
		progress:    make(map[mvcc.WatchID]bool),
		prevKV:      make(map[mvcc.WatchID]bool),
		fragment:    make(map[mvcc.WatchID]bool),
		watchAuth: map[mvcc.WatchID]*watchAuthState{
			watchID: {
				key:      []byte("/secret/"),
				rangeEnd: []byte("/secret0"),
				authRev:  1,
			},
		},
		closec: make(chan struct{}),
	}

	done := make(chan struct{})
	go func() {
		sws.sendLoop()
		close(done)
	}()

	// Announce watch creation so ids[watchID] is active.
	sws.ctrlStream <- &pb.WatchResponse{
		WatchId: int64(watchID),
		Created: true,
	}

	// Event 1 while permitted: should be delivered.
	ws.ch <- mvcc.WatchResponse{
		WatchID:  watchID,
		Revision: 2,
		Events:   []*mvccpb.Event{{Kv: &mvccpb.KeyValue{Key: []byte("/secret/k1"), Value: []byte("v1")}}},
	}

	require.Eventually(t, func() bool {
		grpcStream.mu.Lock()
		defer grpcStream.mu.Unlock()
		return len(grpcStream.sent) >= 2
	}, 2e9, 1e7)

	// Unrelated auth revision bump while bob is still permitted: should still deliver.
	store.rev.Store(2)
	ws.ch <- mvcc.WatchResponse{
		WatchID:  watchID,
		Revision: 3,
		Events:   []*mvccpb.Event{{Kv: &mvccpb.KeyValue{Key: []byte("/secret/k2"), Value: []byte("v2")}}},
	}

	require.Eventually(t, func() bool {
		grpcStream.mu.Lock()
		defer grpcStream.mu.Unlock()
		return len(grpcStream.sent) >= 3
	}, 2e9, 1e7)

	// Revoke bob's read permission and bump auth revision.
	store.permitted.Store(false)
	store.rev.Store(3)

	ws.ch <- mvcc.WatchResponse{
		WatchID:  watchID,
		Revision: 4,
		Events:   []*mvccpb.Event{{Kv: &mvccpb.KeyValue{Key: []byte("/secret/k3"), Value: []byte("TOPSECRET")}}},
	}

	require.Eventually(t, func() bool {
		grpcStream.mu.Lock()
		defer grpcStream.mu.Unlock()
		return len(grpcStream.sent) >= 4
	}, 2e9, 1e7)

	close(sws.closec)
	close(ws.ch)
	<-done

	grpcStream.mu.Lock()
	sent := append([]*pb.WatchResponse(nil), grpcStream.sent...)
	grpcStream.mu.Unlock()

	require.Len(t, sent, 4)
	assert.True(t, sent[0].Created)
	assert.Equal(t, []byte("/secret/k1"), sent[1].Events[0].Kv.Key)
	assert.Equal(t, []byte("/secret/k2"), sent[2].Events[0].Kv.Key)

	// Fourth message must be a cancellation without delivering the post-revoke event.
	assert.True(t, sent[3].Canceled)
	assert.Empty(t, sent[3].Events)
	assert.Equal(t, rpctypes.ErrGRPCPermissionDenied.Error(), sent[3].CancelReason)

	ws.mu.Lock()
	assert.Equal(t, []mvcc.WatchID{watchID}, ws.cancelled)
	ws.mu.Unlock()
}
