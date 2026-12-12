// Copyright 2018 The etcd Authors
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
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	"go.etcd.io/etcd/server/v3/auth"
	"go.etcd.io/etcd/server/v3/etcdserver"
	"go.etcd.io/etcd/server/v3/lease"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
	"go.etcd.io/etcd/server/v3/storage/mvcc"
	"go.etcd.io/etcd/server/v3/storage/schema"
)

func TestWatchCreatedUsesRegistrationRevision(t *testing.T) {
	const watchID mvcc.WatchID = 1
	lg := zaptest.NewLogger(t)
	b, _ := betesting.NewDefaultTmpBackend(t)
	defer betesting.Close(t, b)
	kv := mvcc.New(lg, b, &lease.FakeLessor{}, mvcc.StoreConfig{})
	defer kv.Close()
	as := auth.NewAuthStore(lg, schema.NewAuthBackend(lg, b), nil, 0)
	defer as.Close()

	key := []byte("watched")
	registeredAt := kv.Put(key, []byte("initial"), lease.NoLease)
	w := kv.NewWatchStream()
	defer w.Close()
	s := serverWatchStream{
		sg: &etcdserver.EtcdServer{},
		ag: watchRevisionAuth{store: as},
		gRPCStream: &singleWatchRequest{ctx: t.Context(), request: &pb.WatchRequest{
			RequestUnion: &pb.WatchRequest_CreateRequest{CreateRequest: &pb.WatchCreateRequest{
				Key: key, WatchId: int64(watchID), ProgressNotify: true,
			}},
		}},
		watchStream: w,
		ctrlStream:  make(chan *pb.WatchResponse, 1),
		progress:    make(map[mvcc.WatchID]bool),
	}

	// recvLoop records watch options under mu after registration and before
	// building the Created response. Hold it until both writes have committed.
	s.mu.Lock()
	done := make(chan error, 1)
	go func() { done <- s.recvLoop() }()
	// Only a registered, synced watcher can acknowledge a progress request.
	assert.Eventually(t, func() bool {
		w.RequestProgress(watchID)
		select {
		case progress := <-w.Chan():
			return progress.WatchID == watchID && len(progress.Events) == 0
		default:
			return false
		}
	}, 5*time.Second, time.Millisecond)
	writtenAt := kv.Put(key, []byte("updated"), lease.NoLease)
	kv.Put([]byte("other"), []byte("unrelated"), lease.NoLease)
	s.mu.Unlock()
	require.NoError(t, <-done)

	require.Len(t, s.ctrlStream, 1)
	created := <-s.ctrlStream
	require.True(t, created.Created)
	require.False(t, created.Canceled)
	require.Equal(t, int64(watchID), created.WatchId)
	require.NotNil(t, created.Header)

	select {
	case event := <-w.Chan():
		require.Equal(t, watchID, event.WatchID)
		require.Len(t, event.Events, 1)
		require.Equal(t, writtenAt, event.Events[0].Kv.ModRevision)
		require.Equalf(t, registeredAt, created.Header.Revision,
			"first watch event at %d, current store revision %d", writtenAt, kv.Rev())
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the matching write")
	}
}

type singleWatchRequest struct {
	pb.Watch_WatchServer
	ctx     context.Context
	request *pb.WatchRequest
}

func (s *singleWatchRequest) Context() context.Context { return s.ctx }

func (s *singleWatchRequest) Recv() (*pb.WatchRequest, error) {
	if s.request == nil {
		return nil, io.EOF
	}
	req := s.request
	s.request = nil
	return req, nil
}

type watchRevisionAuth struct{ store auth.AuthStore }

func (a watchRevisionAuth) AuthStore() auth.AuthStore { return a.store }
func (a watchRevisionAuth) AuthInfoFromCtx(ctx context.Context) (*auth.AuthInfo, error) {
	return a.store.AuthInfoFromCtx(ctx)
}

func TestSendFragment(t *testing.T) {
	tt := []struct {
		wr              *pb.WatchResponse
		maxRequestBytes uint
		fragments       int
		werr            error
	}{
		{ // large limit should not fragment
			wr:              createResponse(100, 1),
			maxRequestBytes: math.MaxInt32,
			fragments:       1,
		},
		{ // large limit for two messages, expect no fragment
			wr:              createResponse(10, 2),
			maxRequestBytes: 50,
			fragments:       1,
		},
		{ // limit is small but only one message, expect no fragment
			wr:              createResponse(1024, 1),
			maxRequestBytes: 1,
			fragments:       1,
		},
		{ // exceed limit only when combined, expect fragments
			wr:              createResponse(11, 5),
			maxRequestBytes: 20,
			fragments:       5,
		},
		{ // 5 events with each event exceeding limits, expect fragments
			wr:              createResponse(15, 5),
			maxRequestBytes: 10,
			fragments:       5,
		},
		{ // 4 events with some combined events exceeding limits
			wr:              createResponse(10, 4),
			maxRequestBytes: 35,
			fragments:       2,
		},
	}

	for i := range tt {
		fragmentedResp := make([]*pb.WatchResponse, 0)
		testSend := func(wr *pb.WatchResponse) error {
			fragmentedResp = append(fragmentedResp, wr)
			return nil
		}
		err := sendFragments(tt[i].wr, tt[i].maxRequestBytes, testSend)
		if !errors.Is(err, tt[i].werr) {
			t.Errorf("#%d: expected error %v, got %v", i, tt[i].werr, err)
		}
		got := len(fragmentedResp)
		if got != tt[i].fragments {
			t.Errorf("#%d: expected response number %d, got %d", i, tt[i].fragments, got)
		}
		if got > 0 && fragmentedResp[got-1].Fragment {
			t.Errorf("#%d: expected fragment=false in last response, got %+v", i, fragmentedResp[got-1])
		}
	}
}

func TestWatchResponseProtoFieldCount(t *testing.T) {
	const expectedWatchResponseProtoFields = 8

	fields := 0
	typ := reflect.TypeOf(pb.WatchResponse{})
	for i := 0; i < typ.NumField(); i++ {
		if typ.Field(i).Tag.Get("protobuf") != "" {
			fields++
		}
	}

	// NOTE:
	//
	// We do manually value-copy in sendFragments. If there is new
	// protobuf field added to WatchResponse, we need to update sendFragments.
	if fields != expectedWatchResponseProtoFields {
		t.Fatalf("unexpected pb.WatchResponse protobuf field count, got=%d expected=%d", fields, expectedWatchResponseProtoFields)
	}
}

func createResponse(dataSize, events int) (resp *pb.WatchResponse) {
	resp = &pb.WatchResponse{Events: make([]*mvccpb.Event, events)}
	for i := range resp.Events {
		resp.Events[i] = &mvccpb.Event{
			Kv: &mvccpb.KeyValue{
				Key: bytes.Repeat([]byte("a"), dataSize),
			},
		}
	}
	return resp
}
