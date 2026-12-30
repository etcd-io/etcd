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
	"io"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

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

type mockWatchClient struct {
	mu      sync.Mutex
	streams []*mockWatchStream
	onSend  func(key string)
	nextID  int64
}

func (m *mockWatchClient) Watch(ctx context.Context, _ ...grpc.CallOption) (pb.Watch_WatchClient, error) {
	s := &mockWatchStream{
		ctx:    ctx,
		reqCh:  make(chan *pb.WatchRequest, 16),
		resCh:  make(chan *pb.WatchResponse, 16),
		onSend: m.onSend,
		owner:  m,
	}
	m.mu.Lock()
	m.streams = append(m.streams, s)
	m.mu.Unlock()
	go s.serve()
	return s, nil
}

type mockWatchStream struct {
	ctx    context.Context
	reqCh  chan *pb.WatchRequest
	resCh  chan *pb.WatchResponse
	onSend func(key string)
	owner  *mockWatchClient
}

func (s *mockWatchStream) serve() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case req := <-s.reqCh:
			cr := req.GetCreateRequest()
			if cr == nil {
				continue
			}
			switch string(cr.Key) {
			case "denied":
				s.resCh <- &pb.WatchResponse{
					Header:       &pb.ResponseHeader{Revision: 1},
					WatchId:      InvalidWatchID,
					Created:      true,
					Canceled:     true,
					CancelReason: "etcdserver: permission denied",
				}
			default:
				s.owner.mu.Lock()
				id := s.owner.nextID
				s.owner.nextID++
				s.owner.mu.Unlock()
				s.resCh <- &pb.WatchResponse{
					Header:  &pb.ResponseHeader{Revision: 1},
					WatchId: id,
					Created: true,
				}
			}
		}
	}
}

func (s *mockWatchStream) Send(req *pb.WatchRequest) error {
	if cr := req.GetCreateRequest(); cr != nil && s.onSend != nil {
		s.onSend(string(cr.Key))
	}
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case s.reqCh <- req:
		return nil
	}
}

func (s *mockWatchStream) Recv() (*pb.WatchResponse, error) {
	select {
	case <-s.ctx.Done():
		return nil, io.EOF
	case resp := <-s.resCh:
		return resp, nil
	}
}

func (s *mockWatchStream) Header() (metadata.MD, error) { return nil, nil }
func (s *mockWatchStream) Trailer() metadata.MD         { return nil }
func (s *mockWatchStream) CloseSend() error             { return nil }
func (s *mockWatchStream) Context() context.Context     { return s.ctx }
func (s *mockWatchStream) SendMsg(any) error            { return nil }
func (s *mockWatchStream) RecvMsg(any) error            { return nil }

func TestWatchAddSubstreamRejectedDoesNotDeadlockClose(t *testing.T) {
	c := &Client{}
	c.lg.Store(zap.NewNop())

	for attempt := 0; attempt < 64; attempt++ {
		var wA *watcher
		closeDone := make(chan error, 1)
		closeStarted := make(chan struct{})
		var closeOnce sync.Once

		mcA := &mockWatchClient{
			onSend: func(key string) {
				if key == "trigger-close" {
					closeOnce.Do(func() {
						go func() {
							close(closeStarted)
							closeDone <- wA.Close()
						}()
						<-closeStarted
						time.Sleep(2 * time.Millisecond)
					})
				}
			},
		}
		wA = NewWatchFromWatchClient(mcA, c).(*watcher)

		ctx1, cancel1 := context.WithCancel(t.Context())
		_ = wA.Watch(ctx1, "ok")

		var streamA *watchGRPCStream
		require.Eventually(t, func() bool {
			wA.mu.Lock()
			defer wA.mu.Unlock()
			for _, s := range wA.streams {
				streamA = s
				return true
			}
			return false
		}, time.Second, time.Millisecond)

		ctx2, cancel2 := context.WithCancel(t.Context())
		ctx3, cancel3 := context.WithCancel(t.Context())
		go func() { _ = wA.Watch(ctx2, "denied") }()
		go func() { _ = wA.Watch(ctx3, "trigger-close") }()

		select {
		case <-closeStarted:
		case <-time.After(50 * time.Millisecond):
			closeOnce.Do(func() { go func() { closeDone <- wA.Close() }() })
		}

		select {
		case <-closeDone:
		case <-time.After(150 * time.Millisecond):
			// Drain leaked closingc send so the test exits instead of hanging.
			if streamA != nil {
				select {
				case <-streamA.closingc:
				case <-time.After(200 * time.Millisecond):
				}
			}
			select {
			case <-closeDone:
			case <-time.After(500 * time.Millisecond):
			}
			cancel1()
			cancel2()
			cancel3()
			t.Fatalf("Watcher.Close deadlocked on attempt %d after rejected watch", attempt)
		}
		cancel1()
		cancel2()
		cancel3()
	}
}

func TestWatchAddSubstreamRejectedDoesNotPoisonSibling(t *testing.T) {
	c := &Client{}
	c.lg.Store(zap.NewNop())
	mc := &mockWatchClient{}
	w := NewWatchFromWatchClient(mc, c).(*watcher)
	defer w.Close()

	siblingCtx, siblingCancel := context.WithCancel(t.Context())
	defer siblingCancel()
	siblingCh := w.Watch(siblingCtx, "ok")
	require.Eventually(t, func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, s := range w.streams {
			return len(s.substreams) == 1
		}
		return false
	}, time.Second, time.Millisecond)

	deniedCh := w.Watch(t.Context(), "denied")
	deniedResp := <-deniedCh
	require.True(t, deniedResp.Canceled)
	require.ErrorContains(t, deniedResp.Err(), "permission denied")

	w.mu.Lock()
	for _, s := range w.streams {
		require.NoError(t, s.closeErr)
	}
	w.mu.Unlock()

	// Closing the healthy sibling must not inherit the rejected watcher's error.
	siblingCancel()
	select {
	case resp, ok := <-siblingCh:
		if ok {
			require.NoError(t, resp.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for sibling watch channel to close")
	}
}
