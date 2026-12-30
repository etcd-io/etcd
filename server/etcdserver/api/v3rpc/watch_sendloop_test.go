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

package v3rpc

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	"go.etcd.io/etcd/client/pkg/v3/types"
	"go.etcd.io/etcd/pkg/v3/traceutil"
	"go.etcd.io/etcd/server/v3/auth"
	"go.etcd.io/etcd/server/v3/etcdserver/apply"
	"go.etcd.io/etcd/server/v3/lease"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
	"go.etcd.io/etcd/server/v3/storage/mvcc"
)

type fakeWatchStream struct {
	mvcc.WatchStream
	ch      chan mvcc.WatchResponse
	onWatch func(mvcc.WatchID)
}

func (f *fakeWatchStream) Chan() <-chan mvcc.WatchResponse { return f.ch }
func (f *fakeWatchStream) Cancel(mvcc.WatchID) error       { return nil }
func (f *fakeWatchStream) Rev() int64                      { return 0 }

func (f *fakeWatchStream) Watch(_ context.Context, id mvcc.WatchID, _, _ []byte, _ int64, _ ...mvcc.FilterFunc) (mvcc.WatchID, error) {
	if f.onWatch != nil {
		f.onWatch(id)
	}
	return id, nil
}

type fakeWatchServer struct {
	pb.Watch_WatchServer
	sent chan *pb.WatchResponse
	// gate, if set, blocks the next Send until it is closed
	gate chan struct{}
	reqs chan *pb.WatchRequest
}

func (f *fakeWatchServer) Recv() (*pb.WatchRequest, error) {
	req, ok := <-f.reqs
	if !ok {
		return nil, io.EOF
	}
	return req, nil
}

func (f *fakeWatchServer) Send(wr *pb.WatchResponse) error {
	if f.gate != nil {
		<-f.gate
		f.gate = nil
	}
	f.sent <- wr
	return nil
}

func (f *fakeWatchServer) Context() context.Context { return context.Background() }

type fakeAuthStore struct{ auth.AuthStore }

func (fakeAuthStore) IsRangePermitted(*auth.AuthInfo, []byte, []byte) error { return nil }

type fakeAuthGetter struct{}

func (fakeAuthGetter) AuthInfoFromCtx(context.Context) (*auth.AuthInfo, error) { return nil, nil }
func (fakeAuthGetter) AuthStore() auth.AuthStore                               { return fakeAuthStore{} }

type fakeRaftStatus struct{ apply.RaftStatusGetter }

func (fakeRaftStatus) Term() uint64     { return 1 }
func (fakeRaftStatus) Leader() types.ID { return 1 }

// TestSendLoopPrevKVCompactedReuseID checks that after a watch is canceled
// because its prevKV was compacted, responses still queued for it are dropped
// while a new watch reusing its id gets all of its events after Created.
func TestSendLoopPrevKVCompactedReuseID(t *testing.T) {
	be, _ := betesting.NewDefaultTmpBackend(t)
	defer betesting.Close(t, be)
	s := mvcc.New(zaptest.NewLogger(t), be, &lease.FakeLessor{}, mvcc.StoreConfig{})
	defer s.Close()
	for _, v := range []string{"v1", "v2", "v3"} { // revs 2, 3, 4
		s.Put([]byte("foo"), []byte(v), lease.NoLease)
	}
	done, err := s.Compact(traceutil.TODO(), 3)
	require.NoError(t, err)
	<-done

	fws := &fakeWatchStream{ch: make(chan mvcc.WatchResponse, 10)}
	srv := &fakeWatchServer{sent: make(chan *pb.WatchResponse, 10), gate: make(chan struct{})}
	sws := &serverWatchStream{
		lg:          zaptest.NewLogger(t),
		sg:          fakeRaftStatus{},
		watchable:   s,
		gRPCStream:  srv,
		watchStream: fws,
		ctrlStream:  make(chan *pb.WatchResponse, 10),
		progress:    map[mvcc.WatchID]bool{},
		prevKV:      map[mvcc.WatchID]bool{1: true},
		fragment:    map[mvcc.WatchID]bool{},
		closec:      make(chan struct{}),
	}
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		sws.sendLoop()
	}()
	defer func() {
		close(fws.ch)
		close(sws.closec)
		<-loopDone
	}()

	recv := func() *pb.WatchResponse {
		select {
		case wr := <-srv.sent:
			return wr
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a watch response")
			return nil
		}
	}
	put := func(rev int64, v string) mvcc.WatchResponse {
		return mvcc.WatchResponse{WatchID: 1, Revision: rev, Events: []*mvccpb.Event{{
			Type: mvccpb.Event_PUT,
			Kv:   &mvccpb.KeyValue{Key: []byte("foo"), Value: []byte(v), CreateRevision: 2, ModRevision: rev},
		}}}
	}
	waitReceived := func() {
		require.Eventually(t, func() bool { return len(fws.ch) == 0 }, 5*time.Second, time.Millisecond)
	}

	// hold sendLoop in Send(Created) so both responses are queued when the
	// first one cancels the watch
	sws.ctrlStream <- &pb.WatchResponse{WatchId: 1, Created: true}
	fws.ch <- put(3, "v2")
	fws.ch <- put(4, "v3")
	close(srv.gate)
	require.True(t, recv().Created)

	wr := recv()
	require.True(t, wr.Canceled)
	require.Equal(t, int64(4), wr.CompactRevision)
	require.Empty(t, wr.Events)
	waitReceived()

	// a new watch reuses the id; its first response arrives before Created
	sws.mu.Lock()
	sws.prevKV[1] = true
	sws.mu.Unlock()
	fws.ch <- put(5, "v4")
	waitReceived()
	sws.ctrlStream <- &pb.WatchResponse{WatchId: 1, Created: true}

	require.True(t, recv().Created)
	wr = recv()
	require.False(t, wr.Canceled)
	require.Len(t, wr.Events, 1)
	require.Equal(t, int64(5), wr.Events[0].Kv.ModRevision)
	require.Equal(t, "v3", string(wr.Events[0].PrevKv.Value))

	select {
	case wr = <-srv.sent:
		t.Fatalf("unexpected watch response %v", wr)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestWatchPrevKVFirstEvent checks that an event queued by mvcc while the
// watch is still being created is sent with its prevKV.
func TestWatchPrevKVFirstEvent(t *testing.T) {
	be, _ := betesting.NewDefaultTmpBackend(t)
	defer betesting.Close(t, be)
	s := mvcc.New(zaptest.NewLogger(t), be, &lease.FakeLessor{}, mvcc.StoreConfig{})
	defer s.Close()
	for _, v := range []string{"v1", "v2"} { // revs 2, 3
		s.Put([]byte("foo"), []byte(v), lease.NoLease)
	}

	fws := &fakeWatchStream{ch: make(chan mvcc.WatchResponse, 10)}
	// mvcc can deliver an event before Watch returns; give sendLoop time to
	// pick it up before recvLoop records the watch options
	fws.onWatch = func(id mvcc.WatchID) {
		fws.ch <- mvcc.WatchResponse{WatchID: id, Revision: 3, Events: []*mvccpb.Event{{
			Type: mvccpb.Event_PUT,
			Kv:   &mvccpb.KeyValue{Key: []byte("foo"), Value: []byte("v2"), CreateRevision: 2, ModRevision: 3},
		}}}
		time.Sleep(100 * time.Millisecond)
	}
	srv := &fakeWatchServer{sent: make(chan *pb.WatchResponse, 10), reqs: make(chan *pb.WatchRequest, 1)}
	sws := &serverWatchStream{
		lg:          zaptest.NewLogger(t),
		sg:          fakeRaftStatus{},
		ag:          fakeAuthGetter{},
		watchable:   s,
		gRPCStream:  srv,
		watchStream: fws,
		ctrlStream:  make(chan *pb.WatchResponse, 10),
		progress:    map[mvcc.WatchID]bool{},
		prevKV:      map[mvcc.WatchID]bool{},
		fragment:    map[mvcc.WatchID]bool{},
		closec:      make(chan struct{}),
	}
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		sws.sendLoop()
	}()
	recvDone := make(chan error, 1)
	go func() { recvDone <- sws.recvLoop() }()
	defer func() {
		close(srv.reqs)
		require.NoError(t, <-recvDone)
		close(fws.ch)
		close(sws.closec)
		<-loopDone
	}()

	srv.reqs <- &pb.WatchRequest{RequestUnion: &pb.WatchRequest_CreateRequest{CreateRequest: &pb.WatchCreateRequest{
		Key: []byte("foo"), WatchId: 1, PrevKv: true,
	}}}

	recv := func() *pb.WatchResponse {
		select {
		case wr := <-srv.sent:
			return wr
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for a watch response")
			return nil
		}
	}
	require.True(t, recv().Created)
	wr := recv()
	require.Len(t, wr.Events, 1)
	require.NotNil(t, wr.Events[0].PrevKv)
	require.Equal(t, "v1", string(wr.Events[0].PrevKv.Value))
}
