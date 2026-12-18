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

package grpcproxy

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.uber.org/zap/zaptest"
	"google.golang.org/grpc"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
)

// floodStream answers every Recv with a create request that the proxy
// rejects locally (StartRevision < 0) and blocks Send until released.
type floodStream struct {
	grpc.ServerStream
	ctx     context.Context
	release chan struct{}
}

func (s *floodStream) Context() context.Context { return s.ctx }

func (s *floodStream) Recv() (*pb.WatchRequest, error) {
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	return &pb.WatchRequest{RequestUnion: &pb.WatchRequest_CreateRequest{
		CreateRequest: &pb.WatchCreateRequest{StartRevision: -1},
	}}, nil
}

func (s *floodStream) Send(*pb.WatchResponse) error {
	<-s.release
	return errors.New("stream reset")
}

// TestRecvLoopExitsAfterSendLoopFails checks that recvLoop does not block
// forever on a full watchCh once sendLoop has exited and the stream is done.
func TestRecvLoopExitsAfterSendLoopFails(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := &floodStream{ctx: ctx, release: make(chan struct{})}
	wps := &watchProxyStream{
		watchers: make(map[int64]*watcher),
		stream:   stream,
		watchCh:  make(chan *pb.WatchResponse, 1024),
		ctx:      ctx,
		cancel:   cancel,
		lg:       zaptest.NewLogger(t),
	}

	recvDone := make(chan struct{})
	sendDone := make(chan struct{})
	go func() { defer close(recvDone); wps.recvLoop() }()
	go func() { defer close(sendDone); wps.sendLoop() }()

	// Let recvLoop fill watchCh while sendLoop is stuck in Send.
	deadline := time.After(10 * time.Second)
	for len(wps.watchCh) < cap(wps.watchCh) {
		select {
		case <-deadline:
			t.Fatal("watchCh did not fill")
		case <-time.After(time.Millisecond):
		}
	}

	// The client resets the stream: Send fails, sendLoop returns, ctx is done.
	close(stream.release)
	<-sendDone
	cancel()

	select {
	case <-recvDone:
	case <-time.After(5 * time.Second):
		t.Fatal("recvLoop is stuck sending on a full watchCh after the stream ended")
	}
}
