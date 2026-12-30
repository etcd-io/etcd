// Copyright 2015 The etcd Authors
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
	"bytes"
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.uber.org/zap/zaptest"
	"google.golang.org/protobuf/testing/protocmp"

	"go.etcd.io/etcd/api/v3/mvccpb"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/lease"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
)

// TestWatcherWatchID tests that each watcher provides unique watchID,
// and the watched event attaches the correct watchID.
func TestWatcherWatchID(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	w := s.NewWatchStream(0)
	defer w.Close()

	idm := make(map[WatchID]struct{})

	for i := 0; i < 10; i++ {
		id, _ := w.Watch(t.Context(), 0, []byte("foo"), nil, 0)
		if _, ok := idm[id]; ok {
			t.Errorf("#%d: id %d exists", i, id)
		}
		idm[id] = struct{}{}

		s.Put([]byte("foo"), []byte("bar"), lease.NoLease)

		resp := <-w.Chan()
		if resp.WatchID != id {
			t.Errorf("#%d: watch id in event = %d, want %d", i, resp.WatchID, id)
		}

		if err := w.Cancel(id); err != nil {
			t.Error(err)
		}
	}

	s.Put([]byte("foo2"), []byte("bar"), lease.NoLease)

	// unsynced watchers
	for i := 10; i < 20; i++ {
		id, _ := w.Watch(t.Context(), 0, []byte("foo2"), nil, 1)
		if _, ok := idm[id]; ok {
			t.Errorf("#%d: id %d exists", i, id)
		}
		idm[id] = struct{}{}

		resp := <-w.Chan()
		if resp.WatchID != id {
			t.Errorf("#%d: watch id in event = %d, want %d", i, resp.WatchID, id)
		}

		if err := w.Cancel(id); err != nil {
			t.Error(err)
		}
	}
}

func TestWatcherRequestsCustomID(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	w := s.NewWatchStream(0)
	defer w.Close()

	// - Request specifically ID #1
	// - Try to duplicate it, get an error
	// - Make sure the auto-assignment skips over things we manually assigned

	tt := []struct {
		givenID     WatchID
		expectedID  WatchID
		expectedErr error
	}{
		{1, 1, nil},
		{1, 0, ErrWatcherDuplicateID},
		{0, 0, nil},
		{0, 2, nil},
	}

	for i, tcase := range tt {
		id, err := w.Watch(t.Context(), tcase.givenID, []byte("foo"), nil, 0)
		if tcase.expectedErr != nil || err != nil {
			if !errors.Is(err, tcase.expectedErr) {
				t.Errorf("expected get error %q in test case %d, got %q", tcase.expectedErr, i, err)
			}
		} else if tcase.expectedID != id {
			t.Errorf("expected to create ID %d, got %d in test case %d", tcase.expectedID, id, i)
		}
	}
}

// TestWatcherWatchPrefix tests if Watch operation correctly watches
// and returns events with matching prefixes.
func TestWatcherWatchPrefix(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	w := s.NewWatchStream(0)
	defer w.Close()

	idm := make(map[WatchID]struct{})

	val := []byte("bar")
	keyWatch, keyEnd, keyPut := []byte("foo"), []byte("fop"), []byte("foobar")

	for i := 0; i < 10; i++ {
		id, _ := w.Watch(t.Context(), 0, keyWatch, keyEnd, 0)
		if _, ok := idm[id]; ok {
			t.Errorf("#%d: unexpected duplicated id %x", i, id)
		}
		idm[id] = struct{}{}

		s.Put(keyPut, val, lease.NoLease)

		resp := <-w.Chan()
		if resp.WatchID != id {
			t.Errorf("#%d: watch id in event = %d, want %d", i, resp.WatchID, id)
		}

		if err := w.Cancel(id); err != nil {
			t.Errorf("#%d: unexpected cancel error %v", i, err)
		}

		if len(resp.Events) != 1 {
			t.Errorf("#%d: len(resp.Events) got = %d, want = 1", i, len(resp.Events))
		}
		if len(resp.Events) == 1 {
			if !bytes.Equal(resp.Events[0].Kv.Key, keyPut) {
				t.Errorf("#%d: resp.Events got = %s, want = %s", i, resp.Events[0].Kv.Key, keyPut)
			}
		}
	}

	keyWatch1, keyEnd1, keyPut1 := []byte("foo1"), []byte("foo2"), []byte("foo1bar")
	s.Put(keyPut1, val, lease.NoLease)

	// unsynced watchers
	for i := 10; i < 15; i++ {
		id, _ := w.Watch(t.Context(), 0, keyWatch1, keyEnd1, 1)
		if _, ok := idm[id]; ok {
			t.Errorf("#%d: id %d exists", i, id)
		}
		idm[id] = struct{}{}

		resp := <-w.Chan()
		if resp.WatchID != id {
			t.Errorf("#%d: watch id in event = %d, want %d", i, resp.WatchID, id)
		}

		if err := w.Cancel(id); err != nil {
			t.Error(err)
		}

		if len(resp.Events) != 1 {
			t.Errorf("#%d: len(resp.Events) got = %d, want = 1", i, len(resp.Events))
		}
		if len(resp.Events) == 1 {
			if !bytes.Equal(resp.Events[0].Kv.Key, keyPut1) {
				t.Errorf("#%d: resp.Events got = %s, want = %s", i, resp.Events[0].Kv.Key, keyPut1)
			}
		}
	}
}

func TestWatchResponseEventsNotSharedAcrossWatchers(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	w := s.NewWatchStream(0)
	defer w.Close()

	key := []byte("foo")
	value := []byte("bar")
	id1, err := w.Watch(t.Context(), 0, key, nil, 0)
	if err != nil {
		t.Fatalf("failed to create first watcher: %v", err)
	}
	id2, err := w.Watch(t.Context(), 0, key, nil, 0)
	if err != nil {
		t.Fatalf("failed to create second watcher: %v", err)
	}

	s.Put(key, value, lease.NoLease)
	respByID := collectWatchResponsesForWatchers(t, w.Chan(), id1, id2)
	resp1 := respByID[id1]
	resp2 := respByID[id2]

	if len(resp1.Events) != 1 || len(resp2.Events) != 1 {
		t.Fatalf("unexpected event count: first response has %d events, second response has %d events", len(resp1.Events), len(resp2.Events))
	}
	if resp1.Events[0] == resp2.Events[0] {
		t.Fatalf("watch responses share the same event pointer")
	}
}

func collectWatchResponsesForWatchers(t *testing.T, ch <-chan WatchResponse, watcherIDs ...WatchID) map[WatchID]WatchResponse {
	t.Helper()
	target := make(map[WatchID]struct{}, len(watcherIDs))
	for _, id := range watcherIDs {
		target[id] = struct{}{}
	}

	respByID := make(map[WatchID]WatchResponse, len(watcherIDs))
	for len(respByID) < len(watcherIDs) {
		select {
		case resp := <-ch:
			if _, ok := target[resp.WatchID]; ok {
				respByID[resp.WatchID] = resp
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for watch responses; got %d, want %d", len(respByID), len(watcherIDs))
		}
	}
	return respByID
}

// TestWatcherWatchWrongRange ensures that watcher with wrong 'end' range
// does not create watcher, which panics when canceling in range tree.
func TestWatcherWatchWrongRange(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	w := s.NewWatchStream(0)
	defer w.Close()

	if _, err := w.Watch(t.Context(), 0, []byte("foa"), []byte("foa"), 1); !errors.Is(err, ErrEmptyWatcherRange) {
		t.Fatalf("key == end range given; expected ErrEmptyWatcherRange, got %+v", err)
	}
	if _, err := w.Watch(t.Context(), 0, []byte("fob"), []byte("foa"), 1); !errors.Is(err, ErrEmptyWatcherRange) {
		t.Fatalf("key > end range given; expected ErrEmptyWatcherRange, got %+v", err)
	}
	// watch request with 'WithFromKey' has empty-byte range end
	if id, _ := w.Watch(t.Context(), 0, []byte("foo"), []byte{}, 1); id != 0 {
		t.Fatalf("\x00 is range given; id expected 0, got %d", id)
	}
}

func TestWatchDeleteRange(t *testing.T) {
	b, tmpPath := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})

	defer func() {
		b.Close()
		s.Close()
		os.Remove(tmpPath)
	}()

	testKeyPrefix := []byte("foo")

	for i := 0; i < 3; i++ {
		s.Put([]byte(fmt.Sprintf("%s_%d", testKeyPrefix, i)), []byte("bar"), lease.NoLease)
	}

	w := s.NewWatchStream(0)
	from, to := testKeyPrefix, []byte(fmt.Sprintf("%s_%d", testKeyPrefix, 99))
	w.Watch(t.Context(), 0, from, to, 0)

	s.DeleteRange(from, to)

	we := []*mvccpb.Event{
		{Type: mvccpb.Event_DELETE, Kv: &mvccpb.KeyValue{Key: []byte("foo_0"), ModRevision: 5}},
		{Type: mvccpb.Event_DELETE, Kv: &mvccpb.KeyValue{Key: []byte("foo_1"), ModRevision: 5}},
		{Type: mvccpb.Event_DELETE, Kv: &mvccpb.KeyValue{Key: []byte("foo_2"), ModRevision: 5}},
	}

	select {
	case r := <-w.Chan():
		if diff := cmp.Diff(we, r.Events, protocmp.Transform()); diff != "" {
			t.Errorf("unexpected events (-want +got):\n%s", diff)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("failed to receive event after 10 seconds!")
	}
}

// TestWatchStreamCancelWatcherByID ensures cancel calls the cancel func of the watcher
// with given id inside watchStream.
func TestWatchStreamCancelWatcherByID(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	w := s.NewWatchStream(0)
	defer w.Close()

	id, _ := w.Watch(t.Context(), 0, []byte("foo"), nil, 0)

	tests := []struct {
		cancelID WatchID
		werr     error
	}{
		// no error should be returned when cancel the created watcher.
		{id, nil},
		// not exist error should be returned when cancel again.
		{id, ErrWatcherNotExist},
		// not exist error should be returned when cancel a bad id.
		{id + 1, ErrWatcherNotExist},
	}

	for i, tt := range tests {
		gerr := w.Cancel(tt.cancelID)

		if !errors.Is(gerr, tt.werr) {
			t.Errorf("#%d: err = %v, want %v", i, gerr, tt.werr)
		}
	}

	if l := len(w.(*watchStream).cancels); l != 0 {
		t.Errorf("cancels = %d, want 0", l)
	}
}

func TestWatchStreamMaxWatchers(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	t.Run("at limit", func(t *testing.T) {
		w := s.NewWatchStream(2)
		defer w.Close()

		for i := 0; i < 2; i++ {
			if _, err := w.Watch(t.Context(), 0, []byte(fmt.Sprintf("key-%d", i)), nil, 0); err != nil {
				t.Fatalf("watch %d failed: %v", i, err)
			}
		}
	})

	t.Run("over limit preserves existing watchers", func(t *testing.T) {
		w := s.NewWatchStream(2)
		defer w.Close()

		ids := make([]WatchID, 2)
		for i := range ids {
			id, err := w.Watch(t.Context(), 0, []byte(fmt.Sprintf("key-%d", i)), nil, 0)
			if err != nil {
				t.Fatalf("watch %d failed: %v", i, err)
			}
			ids[i] = id
		}
		if _, err := w.Watch(t.Context(), 0, []byte("key-2"), nil, 0); !errors.Is(err, ErrTooManyWatchers) {
			t.Fatalf("third watch error = %v, want %v", err, ErrTooManyWatchers)
		}

		for i := range ids {
			w.RequestProgress(ids[i])
		}
		responses := collectWatchResponsesForWatchers(t, w.Chan(), ids...)
		for _, id := range ids {
			if got := responses[id].WatchID; got != id {
				t.Errorf("response WatchID = %d, want %d", got, id)
			}
		}
	})

	t.Run("cancel releases quota", func(t *testing.T) {
		w := s.NewWatchStream(2)
		defer w.Close()

		id, err := w.Watch(t.Context(), 0, []byte("key-0"), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Watch(t.Context(), 0, []byte("key-1"), nil, 0); err != nil {
			t.Fatal(err)
		}
		if err := w.Cancel(id); err != nil {
			t.Fatalf("cancel failed: %v", err)
		}
		if _, err := w.Watch(t.Context(), 0, []byte("key-2"), nil, 0); err != nil {
			t.Fatalf("watch after cancellation failed: %v", err)
		}
	})

	t.Run("zero is unlimited", func(t *testing.T) {
		w := s.NewWatchStream(0)
		defer w.Close()

		for i := 0; i < 3; i++ {
			if _, err := w.Watch(t.Context(), 0, []byte(fmt.Sprintf("key-%d", i)), nil, 0); err != nil {
				t.Fatalf("watch %d failed: %v", i, err)
			}
		}
	})

	t.Run("limits are independent per stream", func(t *testing.T) {
		w1 := s.NewWatchStream(2)
		defer w1.Close()
		w2 := s.NewWatchStream(2)
		defer w2.Close()

		for i := 0; i < 2; i++ {
			if _, err := w1.Watch(t.Context(), 0, []byte(fmt.Sprintf("stream-1-key-%d", i)), nil, 0); err != nil {
				t.Fatalf("stream 1 watch %d failed: %v", i, err)
			}
			if _, err := w2.Watch(t.Context(), 0, []byte(fmt.Sprintf("stream-2-key-%d", i)), nil, 0); err != nil {
				t.Fatalf("stream 2 watch %d failed: %v", i, err)
			}
		}
		for i, w := range []WatchStream{w1, w2} {
			if _, err := w.Watch(t.Context(), 0, []byte("extra"), nil, 0); !errors.Is(err, ErrTooManyWatchers) {
				t.Errorf("stream %d third watch error = %v, want %v", i+1, err, ErrTooManyWatchers)
			}
		}
	})
}

func TestWatcherRequestProgressBadId(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := newWatchableStore(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})

	defer cleanup(s, b)
	w := s.NewWatchStream(0)
	badID := WatchID(1000)
	w.RequestProgress(badID)
	select {
	case resp := <-w.Chan():
		t.Fatalf("unexpected %+v", resp)
	default:
	}
}

func TestWatcherRequestProgress(t *testing.T) {
	testKey := []byte("foo")
	notTestKey := []byte("bad")
	testValue := []byte("bar")
	tcs := []struct {
		name                     string
		startRev                 int64
		expectProgressBeforeSync bool
		expectProgressAfterSync  bool
	}{
		{
			name:                     "Zero revision",
			startRev:                 0,
			expectProgressBeforeSync: true,
			expectProgressAfterSync:  true,
		},
		{
			name:                    "Old revision",
			startRev:                1,
			expectProgressAfterSync: true,
		},
		{
			name:                    "Current revision",
			startRev:                2,
			expectProgressAfterSync: true,
		},
		{
			name:     "Current revision plus one",
			startRev: 3,
		},
		{
			name:     "Current revision plus two",
			startRev: 4,
		},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := betesting.NewDefaultTmpBackend(t)
			s := newWatchableStore(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})

			defer cleanup(s, b)

			s.Put(testKey, testValue, lease.NoLease)

			w := s.NewWatchStream(0)

			id, _ := w.Watch(t.Context(), 0, notTestKey, nil, tc.startRev)
			w.RequestProgress(id)
			asssertProgressSent(t, w, id, tc.expectProgressBeforeSync)
			s.syncWatchers()
			w.RequestProgress(id)
			asssertProgressSent(t, w, id, tc.expectProgressAfterSync)
		})
	}
}

func asssertProgressSent(t *testing.T, stream WatchStream, id WatchID, expectProgress bool) {
	select {
	case resp := <-stream.Chan():
		if expectProgress {
			wrs := WatchResponse{WatchID: id, Revision: 2}
			if !reflect.DeepEqual(resp, wrs) {
				t.Fatalf("got %+v, expect %+v", resp, wrs)
			}
		} else {
			t.Fatalf("unexpected response %+v", resp)
		}
	default:
		if expectProgress {
			t.Fatalf("failed to receive progress")
		}
	}
}

func TestWatcherRequestProgressAll(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := newWatchableStore(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})

	defer cleanup(s, b)

	testKey := []byte("foo")
	notTestKey := []byte("bad")
	testValue := []byte("bar")
	s.Put(testKey, testValue, lease.NoLease)

	// Create watch stream with watcher. We will not actually get
	// any notifications on it specifically, but there needs to be
	// at least one Watch for progress notifications to get
	// generated.
	w := s.NewWatchStream(0)
	w.Watch(t.Context(), 0, notTestKey, nil, 1)

	w.RequestProgressAll()
	select {
	case resp := <-w.Chan():
		t.Fatalf("unexpected %+v", resp)
	default:
	}

	s.syncWatchers()

	w.RequestProgressAll()
	wrs := WatchResponse{WatchID: clientv3.InvalidWatchID, Revision: 2}
	select {
	case resp := <-w.Chan():
		if !reflect.DeepEqual(resp, wrs) {
			t.Fatalf("got %+v, expect %+v", resp, wrs)
		}
	case <-time.After(time.Second):
		t.Fatal("failed to receive progress")
	}
}

func TestWatcherWatchWithFilter(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	s := New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, StoreConfig{})
	defer cleanup(s, b)

	w := s.NewWatchStream(0)
	defer w.Close()

	filterPut := func(e *mvccpb.Event) bool {
		return e.Type == mvccpb.Event_PUT
	}

	w.Watch(t.Context(), 0, []byte("foo"), nil, 0, filterPut)
	done := make(chan struct{}, 1)

	go func() {
		<-w.Chan()
		done <- struct{}{}
	}()

	s.Put([]byte("foo"), []byte("bar"), 0)

	select {
	case <-done:
		t.Fatal("failed to filter put request")
	case <-time.After(100 * time.Millisecond):
	}

	s.DeleteRange([]byte("foo"), nil)

	select {
	case <-done:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("failed to receive delete request")
	}
}
