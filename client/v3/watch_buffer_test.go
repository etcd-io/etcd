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

package clientv3

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	v3rpc "go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	"go.etcd.io/etcd/client/pkg/v3/testutil"
)

func newTestWatchResponse(rev int64) *WatchResponse {
	return &WatchResponse{
		Header: &pb.ResponseHeader{Revision: rev},
		Events: []*Event{
			{
				Type: EventTypePut,
				Kv:   &mvccpb.KeyValue{Key: []byte("foo"), Value: []byte("bar"), ModRevision: rev},
			},
		},
	}
}

func TestNewClientRejectsNegativeMaxWatcherBufferSize(t *testing.T) {
	c, err := New(Config{
		Endpoints:            []string{"127.0.0.1:2379"},
		MaxWatcherBufferSize: -1,
	})
	require.Error(t, err)
	assert.Nil(t, c)
	assert.Contains(t, err.Error(), "MaxWatcherBufferSize")
}

func TestServeSubstreamBufferLimitBackpressureAndDrain(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	core, logs := observer.New(zap.WarnLevel)
	ws := &watcherStream{
		initReq:       watchRequest{ctx: ctx, key: "foo"},
		id:            7,
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 2,
	}
	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       zap.New(core),
	}

	w.wg.Add(1)
	go w.serveSubstream(ws, make(chan struct{}))

	// First two responses fit into ws.buf without blocking.
	ws.recvc <- newTestWatchResponse(1)
	ws.recvc <- newTestWatchResponse(2)

	// Wait until serveSubstream enters the paused state and emits the warning log.
	require.Eventually(t, func() bool {
		return logs.Len() == 1
	}, time.Second, 5*time.Millisecond, "expected backpressure warning log once buffer is full")

	entry := logs.All()[0]
	assert.Equal(t, int64(2), entry.ContextMap()["buffer-size"])
	assert.Equal(t, int64(2), entry.ContextMap()["max-buffer-size"])
	assert.Equal(t, int64(7), entry.ContextMap()["watch-id"])

	// Third response must block while the buffer is at capacity.
	thirdSent := make(chan struct{})
	go func() {
		defer close(thirdSent)
		ws.recvc <- newTestWatchResponse(3)
	}()

	select {
	case <-thirdSent:
		t.Fatal("expected third response to block while buffer is full")
	case <-time.After(50 * time.Millisecond):
	}

	// Consuming one response frees buffer space and unblocks the third response.
	select {
	case resp := <-ws.outc:
		assert.Equal(t, int64(1), resp.Header.Revision)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for first response")
	}

	select {
	case <-thirdSent:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for third response to unblock after drain")
	}

	// Remaining responses are delivered in strict FIFO order without loss.
	for _, wantRev := range []int64{2, 3} {
		select {
		case resp := <-ws.outc:
			assert.Equal(t, wantRev, resp.Header.Revision)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for response rev %d", wantRev)
		}
	}

	cancel()
	select {
	case <-ws.donec:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for serveSubstream shutdown")
	}
	w.wg.Wait()
	assert.Empty(t, ws.buf)
}

func TestServeSubstreamBufferLimitUnlimitedWhenZero(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ws := &watcherStream{
		initReq:       watchRequest{ctx: ctx},
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 0,
	}
	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       zap.NewNop(),
	}

	w.wg.Add(1)
	go w.serveSubstream(ws, make(chan struct{}))

	const total = 50
	for i := 1; i <= total; i++ {
		select {
		case ws.recvc <- newTestWatchResponse(int64(i)):
		case <-time.After(time.Second):
			t.Fatalf("response %d unexpectedly blocked with unlimited buffer", i)
		}
	}

	for i := 1; i <= total; i++ {
		select {
		case resp := <-ws.outc:
			assert.Equal(t, int64(i), resp.Header.Revision)
		case <-time.After(time.Second):
			t.Fatalf("timed out reading response %d", i)
		}
	}

	cancel()
	<-ws.donec
	w.wg.Wait()
}

func TestServeSubstreamBufferLimitClosecWhilePaused(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	ws := &watcherStream{
		initReq:       watchRequest{ctx: t.Context()},
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 2,
	}
	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       zap.New(core),
	}

	w.wg.Add(1)
	go w.serveSubstream(ws, make(chan struct{}))

	ws.recvc <- newTestWatchResponse(1)
	ws.recvc <- newTestWatchResponse(2)

	require.Eventually(t, func() bool {
		return logs.Len() == 1
	}, time.Second, 5*time.Millisecond)

	// Shutting down via closeRecv must wake serveSubstream even while recvc is paused.
	ws.closeRecv()

	select {
	case <-ws.donec:
	case <-time.After(time.Second):
		t.Fatal("serveSubstream deadlocked on closeRecv while recvc was paused")
	}
	select {
	case closed := <-w.closingc:
		assert.Same(t, ws, closed)
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for closingc notification")
	}
	w.wg.Wait()
	assert.True(t, ws.closing)
}

func TestServeSubstreamBufferLimitContextCancelWhilePaused(t *testing.T) {
	tests := []struct {
		name         string
		cancelStream bool
	}{
		{name: "watcher context canceled", cancelStream: false},
		{name: "stream context canceled", cancelStream: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			streamCtx, cancelStream := context.WithCancel(t.Context())
			defer cancelStream()
			watchCtx, cancelWatch := context.WithCancel(t.Context())
			defer cancelWatch()

			core, logs := observer.New(zap.WarnLevel)
			ws := &watcherStream{
				initReq:       watchRequest{ctx: watchCtx},
				outc:          make(chan WatchResponse),
				recvc:         make(chan *WatchResponse),
				closec:        make(chan struct{}),
				donec:         make(chan struct{}),
				maxBufferSize: 1,
			}
			w := &watchGRPCStream{
				ctx:      streamCtx,
				closingc: make(chan *watcherStream, 1),
				lg:       zap.New(core),
			}

			w.wg.Add(1)
			go w.serveSubstream(ws, make(chan struct{}))

			ws.recvc <- newTestWatchResponse(1)
			require.Eventually(t, func() bool {
				return logs.Len() == 1
			}, time.Second, 5*time.Millisecond)

			if tt.cancelStream {
				cancelStream()
			} else {
				cancelWatch()
			}

			select {
			case <-ws.donec:
			case <-time.After(time.Second):
				t.Fatal("serveSubstream did not exit on context cancellation while paused")
			}
			w.wg.Wait()
		})
	}
}

func TestServeSubstreamBufferLimitResumeWhilePaused(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	resumec := make(chan struct{})
	ws := &watcherStream{
		initReq:       watchRequest{ctx: t.Context()},
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 2,
	}
	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       zap.New(core),
	}

	w.wg.Add(1)
	go w.serveSubstream(ws, resumec)

	ws.recvc <- newTestWatchResponse(1)
	ws.recvc <- newTestWatchResponse(2)
	require.Eventually(t, func() bool {
		return logs.Len() == 1
	}, time.Second, 5*time.Millisecond)

	close(resumec)

	select {
	case <-ws.donec:
	case <-time.After(time.Second):
		t.Fatal("serveSubstream did not exit on resumec while paused")
	}
	w.wg.Wait()

	assert.False(t, ws.closing)
	assert.Empty(t, w.closingc)
	assert.Len(t, ws.buf, 2)
	assert.Equal(t, int64(3), ws.initReq.rev)
}

func TestServeSubstreamBufferLimitErrorResponseExitsCleanly(t *testing.T) {
	core, logs := observer.New(zap.WarnLevel)
	ws := &watcherStream{
		initReq:       watchRequest{ctx: t.Context()},
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 1,
	}
	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       zap.New(core),
	}

	w.wg.Add(1)
	go w.serveSubstream(ws, make(chan struct{}))

	// Fill the 1-slot buffer with a compacted error response so recvc pauses.
	ws.recvc <- &WatchResponse{
		Header:          &pb.ResponseHeader{Revision: 10},
		CompactRevision: 10,
		Canceled:        true,
	}
	require.Eventually(t, func() bool {
		return logs.Len() == 1
	}, time.Second, 5*time.Millisecond)

	select {
	case resp := <-ws.outc:
		require.ErrorIs(t, resp.Err(), v3rpc.ErrCompacted)
	case <-time.After(time.Second):
		t.Fatal("timed out receiving error response")
	}

	// Delivering an error response must terminate serveSubstream immediately.
	select {
	case <-ws.donec:
	case <-time.After(time.Second):
		t.Fatal("serveSubstream did not exit after delivering error response")
	}
	w.wg.Wait()
}

func TestServeSubstreamBufferLimitNilLoggerDoesNotPanic(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	ws := &watcherStream{
		initReq:       watchRequest{ctx: ctx},
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 1,
	}
	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       nil,
	}

	w.wg.Add(1)
	go w.serveSubstream(ws, make(chan struct{}))

	ws.recvc <- newTestWatchResponse(1)

	select {
	case resp := <-ws.outc:
		assert.Equal(t, int64(1), resp.Header.Revision)
	case <-time.After(time.Second):
		t.Fatal("timed out receiving response")
	}

	cancel()
	<-ws.donec
	w.wg.Wait()
}

func TestServeSubstreamBufferLimitLogRateLimited(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	core, logs := observer.New(zap.WarnLevel)
	ws := &watcherStream{
		initReq:       watchRequest{ctx: ctx},
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 2,
	}
	w := &watchGRPCStream{
		ctx:      t.Context(),
		closingc: make(chan *watcherStream, 1),
		lg:       zap.New(core),
	}

	w.wg.Add(1)
	go w.serveSubstream(ws, make(chan struct{}))

	ws.recvc <- newTestWatchResponse(1)
	ws.recvc <- newTestWatchResponse(2)
	require.Eventually(t, func() bool {
		return logs.Len() == 1
	}, time.Second, 5*time.Millisecond)

	// Repeatedly oscillating between full and non-full within the rate-limit window
	// should not spam backpressure warning logs.
	for rev := int64(3); rev <= 6; rev++ {
		<-ws.outc
		ws.recvc <- newTestWatchResponse(rev)
	}
	<-ws.outc
	<-ws.outc

	assert.Equal(t, 1, logs.Len())

	cancel()
	<-ws.donec
	w.wg.Wait()
}

func TestServeSubstreamBufferLimitWithBufLogger(t *testing.T) {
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

	logged := make(chan struct{}, 1)

	ws := &watcherStream{
		initReq:       watchRequest{ctx: ctx},
		outc:          make(chan WatchResponse),
		recvc:         make(chan *WatchResponse),
		closec:        make(chan struct{}),
		donec:         make(chan struct{}),
		maxBufferSize: 1,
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

	ws.recvc <- newTestWatchResponse(1)

	select {
	case <-startedWaiting:
	case <-time.After(time.Second):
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
		t.Fatal("timed out waiting for bufLogger callback")
	}

	cancel()
	<-ws.donec
	w.wg.Wait()
}

type fakeRecvItem struct {
	resp *pb.WatchResponse
	err  error
}

type fakeWatchStream struct {
	pb.Watch_WatchClient
	ctx   context.Context
	sendC chan *pb.WatchRequest
	recvC chan fakeRecvItem
}

func (f *fakeWatchStream) Send(req *pb.WatchRequest) error {
	select {
	case f.sendC <- req:
		return nil
	case <-f.ctx.Done():
		return f.ctx.Err()
	}
}

func (f *fakeWatchStream) Recv() (*pb.WatchResponse, error) {
	select {
	case item := <-f.recvC:
		return item.resp, item.err
	case <-f.ctx.Done():
		return nil, f.ctx.Err()
	}
}

type fakeWatchClient struct {
	pb.WatchClient
	mu     sync.Mutex
	stream *fakeWatchStream
	sendC  chan *pb.WatchRequest
	recvC  chan fakeRecvItem
}

func newFakeWatchClient() *fakeWatchClient {
	return &fakeWatchClient{
		sendC: make(chan *pb.WatchRequest, 8),
		recvC: make(chan fakeRecvItem),
	}
}

func (f *fakeWatchClient) Watch(ctx context.Context, _ ...grpc.CallOption) (pb.Watch_WatchClient, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stream = &fakeWatchStream{
		ctx:   ctx,
		sendC: f.sendC,
		recvC: f.recvC,
	}
	return f.stream, nil
}

func makePBWatchResp(watchID, rev int64) *pb.WatchResponse {
	return &pb.WatchResponse{
		Header:  &pb.ResponseHeader{Revision: rev},
		WatchId: watchID,
		Events: []*mvccpb.Event{
			{
				Type: mvccpb.Event_PUT,
				Kv:   &mvccpb.KeyValue{Key: []byte("k"), Value: []byte("v"), ModRevision: rev},
			},
		},
	}
}

func TestWatchGRPCStreamBackpressureAndTeardown(t *testing.T) {
	t.Run("backpressure propagates to stream recv and resumes on drain", func(t *testing.T) {
		testutil.RegisterLeakDetection(t)

		core, logs := observer.New(zap.WarnLevel)
		fc := newFakeWatchClient()
		c := NewCtxClient(t.Context())
		c.lg.Store(zap.New(core))
		c.cfg.MaxWatcherBufferSize = 2

		w := NewWatchFromWatchClient(fc, c)
		defer func() {
			require.NoError(t, w.Close())
		}()

		watchCtx, cancelWatch := context.WithCancel(t.Context())
		defer cancelWatch()

		wchDone := make(chan WatchChan, 1)
		go func() {
			wchDone <- w.Watch(watchCtx, "k")
		}()

		select {
		case req := <-fc.sendC:
			require.NotNil(t, req.GetCreateRequest())
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for WatchCreateRequest")
		}

		fc.recvC <- fakeRecvItem{
			resp: &pb.WatchResponse{
				Header:  &pb.ResponseHeader{Revision: 1},
				WatchId: 1,
				Created: true,
			},
		}

		var wch WatchChan
		select {
		case wch = <-wchDone:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for WatchChan")
		}

		// Rev 2 fills outc (capacity 1); revs 3 and 4 fill ws.buf (maxBufferSize = 2).
		for _, rev := range []int64{2, 3, 4} {
			fc.recvC <- fakeRecvItem{resp: makePBWatchResp(1, rev)}
		}

		require.Eventually(t, func() bool {
			return logs.Len() == 1
		}, time.Second, 5*time.Millisecond, "expected backpressure warning log")

		// Rev 5 is received by run() and blocks on ws.recvc; rev 6 is received by serveWatchClient
		// and blocks on w.respc; therefore rev 7 must block on fc.recvC until subscriber consumes.
		fc.recvC <- fakeRecvItem{resp: makePBWatchResp(1, 5)}
		fc.recvC <- fakeRecvItem{resp: makePBWatchResp(1, 6)}

		rev7Sent := make(chan struct{})
		go func() {
			defer close(rev7Sent)
			fc.recvC <- fakeRecvItem{resp: makePBWatchResp(1, 7)}
		}()

		select {
		case <-rev7Sent:
			t.Fatal("expected stream Recv to be backpressured while watcher buffer is full")
		case <-time.After(50 * time.Millisecond):
		}

		// Consuming rev 2 frees space and allows rev 7 to proceed.
		select {
		case resp := <-wch:
			assert.Equal(t, int64(2), resp.Header.Revision)
		case <-time.After(time.Second):
			t.Fatal("timed out consuming rev 2")
		}

		select {
		case <-rev7Sent:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for stream Recv to resume after drain")
		}

		for _, wantRev := range []int64{3, 4, 5, 6, 7} {
			select {
			case resp := <-wch:
				assert.Equal(t, wantRev, resp.Header.Revision)
			case <-time.After(time.Second):
				t.Fatalf("timed out consuming rev %d", wantRev)
			}
		}
	})

	t.Run("halt error tears down cleanly while buffer is full", func(t *testing.T) {
		testutil.RegisterLeakDetection(t)

		core, logs := observer.New(zap.WarnLevel)
		fc := newFakeWatchClient()
		c := NewCtxClient(t.Context())
		c.lg.Store(zap.New(core))
		c.cfg.MaxWatcherBufferSize = 2

		w := NewWatchFromWatchClient(fc, c)
		defer func() {
			require.NoError(t, w.Close())
		}()

		watchCtx, cancelWatch := context.WithCancel(t.Context())
		defer cancelWatch()

		wchDone := make(chan WatchChan, 1)
		go func() {
			wchDone <- w.Watch(watchCtx, "k")
		}()

		select {
		case <-fc.sendC:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for WatchCreateRequest")
		}

		fc.recvC <- fakeRecvItem{
			resp: &pb.WatchResponse{
				Header:  &pb.ResponseHeader{Revision: 1},
				WatchId: 1,
				Created: true,
			},
		}

		var wch WatchChan
		select {
		case wch = <-wchDone:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for WatchChan")
		}

		// Fill outc (1) and ws.buf (2) so recvc is paused.
		for _, rev := range []int64{2, 3, 4} {
			fc.recvC <- fakeRecvItem{resp: makePBWatchResp(1, rev)}
		}
		require.Eventually(t, func() bool {
			return logs.Len() == 1
		}, time.Second, 5*time.Millisecond)

		// Capture the underlying watchGRPCStream donec so we can prove run() and
		// joinSubstreams() finish even before the subscriber drains wch.
		watcherImpl := w.(*watcher)
		watcherImpl.mu.Lock()
		streamDone := watcherImpl.streams[""].donec
		watcherImpl.mu.Unlock()

		// Trigger a halt error (ErrNoLeader) while serveSubstream has recvc paused.
		fc.recvC <- fakeRecvItem{err: v3rpc.ErrNoLeader}

		select {
		case <-streamDone:
		case <-time.After(time.Second):
			t.Fatal("watchGRPCStream deadlocked on halt error while recvc was paused")
		}

		// Drain rev 2 from outc; the stream should then deliver ErrNoLeader and close wch.
		select {
		case resp := <-wch:
			assert.Equal(t, int64(2), resp.Header.Revision)
		case <-time.After(time.Second):
			t.Fatal("timed out reading buffered rev 2")
		}

		select {
		case resp, ok := <-wch:
			require.True(t, ok, "expected error WatchResponse before channel close")
			require.ErrorIs(t, resp.Err(), v3rpc.ErrNoLeader)
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for ErrNoLeader watch response")
		}

		select {
		case _, ok := <-wch:
			assert.False(t, ok, "expected WatchChan to be closed after halt error")
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for WatchChan close")
		}
	})
}
