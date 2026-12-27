// Copyright 2016 The etcd Authors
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

package clientv3

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
)

func TestEvent(t *testing.T) {
	tests := []struct {
		ev       *Event
		isCreate bool
		isModify bool
	}{{
		ev: &Event{
			Type: EventTypePut,
			Kv: &mvccpb.KeyValue{
				CreateRevision: 3,
				ModRevision:    3,
			},
		},
		isCreate: true,
	}, {
		ev: &Event{
			Type: EventTypePut,
			Kv: &mvccpb.KeyValue{
				CreateRevision: 3,
				ModRevision:    4,
			},
		},
		isModify: true,
	}}
	for i, tt := range tests {
		if tt.isCreate && !tt.ev.IsCreate() {
			t.Errorf("#%d: event should be Create event", i)
		}
		if tt.isModify && !tt.ev.IsModify() {
			t.Errorf("#%d: event should be Modify event", i)
		}
	}
}

// TestStreamKeyFromCtx tests the streamKeyFromCtx function to ensure it correctly
// formats metadata as a map[string][]string when extracting metadata from the context.
//
// The fmt package in Go guarantees that maps are printed in a consistent order,
// sorted by the keys. This test verifies that the streamKeyFromCtx function
// produces the expected formatted string representation of metadata maps when called with
// various context scenarios.
func TestStreamKeyFromCtx(t *testing.T) {
	tests := []struct {
		name     string
		ctx      context.Context
		expected string
	}{
		{
			name: "multiple keys",
			ctx: metadata.NewOutgoingContext(t.Context(), metadata.MD{
				"key1": []string{"value1"},
				"key2": []string{"value2a", "value2b"},
			}),
			expected: "map[key1:[value1] key2:[value2a value2b]]",
		},
		{
			name:     "no keys",
			ctx:      metadata.NewOutgoingContext(t.Context(), metadata.MD{}),
			expected: "map[]",
		},
		{
			name: "only one key",
			ctx: metadata.NewOutgoingContext(t.Context(), metadata.MD{
				"key1": []string{"value1", "value1a"},
			}),
			expected: "map[key1:[value1 value1a]]",
		},
		{
			name:     "no metadata",
			ctx:      t.Context(),
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := streamKeyFromCtx(tt.ctx)
			if actual != tt.expected {
				t.Errorf("streamKeyFromCtx() = %v, expected %v", actual, tt.expected)
			}
		})
	}
}

func TestServeSubstreamLogsSlowConsumer(t *testing.T) {
	const (
		interval  = 5 * time.Second
		threshold = 100 * time.Millisecond
	)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var nowMu sync.Mutex
	now := time.Unix(0, 0)
	startedWaiting := make(chan struct{})
	waitStarted := false

	var logMu sync.Mutex
	logCalls := 0
	logged := make(chan struct{}, 1)

	ws := &watcherStream{
		initReq: watchRequest{ctx: ctx},
		outc:    make(chan WatchResponse),
		recvc:   make(chan *WatchResponse, 1),
		donec:   make(chan struct{}),
	}
	ws.bufLogger = newBlockLogger(interval, threshold, func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		if waitStarted {
			close(startedWaiting)
			waitStarted = false
		}
		return now
	}, func(eventCount int, timeWaiting time.Duration, window time.Duration) {
		logMu.Lock()
		defer logMu.Unlock()
		logCalls++
		select {
		case logged <- struct{}{}:
		default:
		}
	})

	nowMu.Lock()
	waitStarted = true
	nowMu.Unlock()

	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       zap.NewNop(),
	}
	w.wg.Add(1)
	go w.serveSubstream(ws, make(chan struct{}))

	ws.recvc <- &WatchResponse{Header: &pb.ResponseHeader{Revision: 1}}

	select {
	case <-startedWaiting:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for serveSubstream to start buffering")
	}

	nowMu.Lock()
	now = now.Add(threshold + interval)
	nowMu.Unlock()

	select {
	case <-ws.outc:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for buffered response delivery")
	}

	select {
	case <-logged:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for backlog warning callback")
	}

	logMu.Lock()
	if logCalls != 1 {
		logMu.Unlock()
		t.Fatalf("expected one backlog warning, got %d", logCalls)
	}
	logMu.Unlock()

	cancel()
	select {
	case <-ws.donec:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for serveSubstream shutdown")
	}
	w.wg.Wait()
}

type fakeWatchStream struct {
	grpc.ClientStream

	ctx     context.Context
	sent    chan *pb.WatchRequest
	recv    chan *pb.WatchResponse
	recvErr chan error
	closed  chan struct{}
	once    sync.Once
}

func newFakeWatchStream(ctx context.Context) *fakeWatchStream {
	return &fakeWatchStream{
		ctx:     ctx,
		sent:    make(chan *pb.WatchRequest, 16),
		recv:    make(chan *pb.WatchResponse, 16),
		recvErr: make(chan error, 1),
		closed:  make(chan struct{}),
	}
}

func (s *fakeWatchStream) Send(req *pb.WatchRequest) error {
	select {
	case s.sent <- req:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-s.closed:
		return context.Canceled
	}
}

func (s *fakeWatchStream) Recv() (*pb.WatchResponse, error) {
	select {
	case resp := <-s.recv:
		return resp, nil
	case err := <-s.recvErr:
		return nil, err
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	case <-s.closed:
		return nil, context.Canceled
	}
}

func (s *fakeWatchStream) fail(err error) {
	s.once.Do(func() {
		s.recvErr <- err
	})
}

type fakeWatchClient struct {
	streams chan *fakeWatchStream
}

func newFakeWatchClient() *fakeWatchClient {
	return &fakeWatchClient{streams: make(chan *fakeWatchStream, 8)}
}

func (c *fakeWatchClient) Watch(ctx context.Context, opts ...grpc.CallOption) (pb.Watch_WatchClient, error) {
	s := newFakeWatchStream(ctx)
	select {
	case c.streams <- s:
		return s, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func nextFakeStream(t *testing.T, c *fakeWatchClient) *fakeWatchStream {
	t.Helper()
	select {
	case s := <-c.streams:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch stream")
		return nil
	}
}

func nextWatchRequest(t *testing.T, s *fakeWatchStream) *pb.WatchRequest {
	t.Helper()
	select {
	case req := <-s.sent:
		return req
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch request")
		return nil
	}
}

func startWatching(t *testing.T, fc *fakeWatchClient, ctx context.Context, opts ...OpOption) (*waitingWatch, *fakeWatchStream) {
	t.Helper()
	w := NewWatchFromWatchClient(fc, nil)
	t.Cleanup(func() { _ = w.Close() })
	waiting := &waitingWatch{done: make(chan WatchChan, 1)}
	go func() { waiting.done <- w.Watch(ctx, "key", opts...) }()
	s := nextFakeStream(t, fc)
	if got := nextWatchRequest(t, s).GetCreateRequest().GetStartRevision(); got != 0 {
		t.Fatalf("initial watch StartRevision = %d, want 0", got)
	}
	return waiting, s
}

type waitingWatch struct {
	done chan WatchChan
}

func (w *waitingWatch) channel(t *testing.T) WatchChan {
	t.Helper()
	select {
	case ch := <-w.done:
		return ch
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch channel")
		return nil
	}
}

func TestWatchReconnectDoesNotReplayEventBeforeCreate(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	fc := newFakeWatchClient()
	watch, s1 := startWatching(t, fc, ctx, WithCreatedNotify())
	s1.recv <- &pb.WatchResponse{
		Header:  &pb.ResponseHeader{Revision: 2, MemberId: 1, ClusterId: 1, RaftTerm: 1},
		Created: true,
		WatchId: 1,
	}

	wch := watch.channel(t)
	select {
	case created := <-wch:
		if !created.Created || created.Header.GetRevision() != 2 {
			t.Fatalf("created response = %+v, want Created with revision 2", created)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for created notification")
	}

	// Let serveSubstream record the revision to resume from.
	time.Sleep(100 * time.Millisecond)
	s1.fail(status.Error(codes.Unavailable, "connection lost"))

	s2 := nextFakeStream(t, fc)
	got := nextWatchRequest(t, s2).GetCreateRequest().GetStartRevision()
	if got != 3 {
		t.Fatalf("resumed watch StartRevision = %d, want 3 (created revision + 1)", got)
	}
}

func TestWatchReconnectAfterEventResumesAtNextRevision(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	fc := newFakeWatchClient()
	watch, s1 := startWatching(t, fc, ctx)
	s1.recv <- &pb.WatchResponse{
		Header:  &pb.ResponseHeader{Revision: 2},
		Created: true,
		WatchId: 1,
	}
	wch := watch.channel(t)
	s1.recv <- &pb.WatchResponse{
		Header:  &pb.ResponseHeader{Revision: 4},
		WatchId: 1,
		Events: []*mvccpb.Event{{
			Type: mvccpb.PUT,
			Kv:   &mvccpb.KeyValue{Key: []byte("key"), ModRevision: 4},
		}},
	}

	select {
	case resp := <-wch:
		if len(resp.Events) != 1 {
			t.Fatalf("got %d events, want 1", len(resp.Events))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for event")
	}

	s1.fail(status.Error(codes.Unavailable, "connection lost"))
	s2 := nextFakeStream(t, fc)
	got := nextWatchRequest(t, s2).GetCreateRequest().GetStartRevision()
	if got != 5 {
		t.Fatalf("resumed watch StartRevision = %d, want 5 (last event revision + 1)", got)
	}
}

func TestWatchReconnectAfterProgressResumesAtNextRevision(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	fc := newFakeWatchClient()
	watch, s1 := startWatching(t, fc, ctx)
	s1.recv <- &pb.WatchResponse{
		Header:  &pb.ResponseHeader{Revision: 2},
		Created: true,
		WatchId: 1,
	}
	wch := watch.channel(t)
	s1.recv <- &pb.WatchResponse{
		Header:  &pb.ResponseHeader{Revision: 7},
		WatchId: 1,
	}

	select {
	case resp := <-wch:
		if resp.Header.GetRevision() != 7 {
			t.Fatalf("progress response revision = %d, want 7", resp.Header.GetRevision())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for progress notification")
	}

	s1.fail(status.Error(codes.Unavailable, "connection lost"))
	s2 := nextFakeStream(t, fc)
	got := nextWatchRequest(t, s2).GetCreateRequest().GetStartRevision()
	if got != 8 {
		t.Fatalf("resumed watch StartRevision = %d, want 8 (progress revision + 1)", got)
	}
}
