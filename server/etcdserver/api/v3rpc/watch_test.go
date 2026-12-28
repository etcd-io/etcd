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
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	"go.etcd.io/etcd/server/v3/etcdserver"
	"go.etcd.io/etcd/server/v3/lease"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
	"go.etcd.io/etcd/server/v3/storage/mvcc"
)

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

// Hold MVCC responses so the test can let either queue run ahead.
type progressStream struct {
	pb.Watch_WatchServer
	mvcc.WatchStream
	events   chan mvcc.WatchResponse
	requests []*pb.WatchRequest
	sent     []*pb.WatchResponse
}

func (s *progressStream) Chan() <-chan mvcc.WatchResponse { return s.events }

func (s *progressStream) Recv() (*pb.WatchRequest, error) {
	if len(s.requests) == 0 {
		return nil, io.EOF
	}
	req := s.requests[0]
	s.requests = s.requests[1:]
	return req, nil
}

func (s *progressStream) Send(resp *pb.WatchResponse) error {
	s.sent = append(s.sent, resp)
	return nil
}

func (s *progressStream) sentKinds() []string {
	kinds := make([]string, 0, len(s.sent))
	for _, resp := range s.sent {
		switch {
		case resp.Created:
			kinds = append(kinds, fmt.Sprintf("created %d", resp.WatchId))
		case resp.Canceled:
			kinds = append(kinds, fmt.Sprintf("canceled %d", resp.WatchId))
		case len(resp.Events) > 0:
			kinds = append(kinds, fmt.Sprintf("events %d", resp.WatchId))
		default:
			kinds = append(kinds, fmt.Sprintf("progress %d at %d", resp.WatchId, resp.Header.Revision))
		}
	}
	return kinds
}

func TestWatchProgressOrder(t *testing.T) {
	progress := &pb.WatchRequest{
		RequestUnion: &pb.WatchRequest_ProgressRequest{ProgressRequest: &pb.WatchProgressRequest{}},
	}
	for _, scenario := range []string{
		"events", "control", "repeated events", "repeated control", "rejected", "watch ID -1", "close while full",
	} {
		t.Run(scenario, func(t *testing.T) {
			b, _ := betesting.NewDefaultTmpBackend(t)
			defer betesting.Close(t, b)
			kv := mvcc.New(zaptest.NewLogger(t), b, &lease.FakeLessor{}, mvcc.StoreConfig{})
			defer kv.Close()
			ws := kv.NewWatchStream()
			defer ws.Close()
			id := mvcc.WatchID(1)
			if scenario == "watch ID -1" {
				id = -1
			}
			if scenario != "rejected" {
				_, err := ws.Watch(t.Context(), id, []byte("k"), nil, 0)
				require.NoError(t, err)
				kv.Put([]byte("k"), []byte("v"), lease.NoLease)
			}
			repeated := strings.HasPrefix(scenario, "repeated")
			if repeated {
				// The store accepts the second request only if a watch is left after the cancel.
				_, err := ws.Watch(t.Context(), 3, []byte("k"), nil, 0)
				require.NoError(t, err)
			}

			synctest.Test(t, func(t *testing.T) {
				stream := &progressStream{
					WatchStream: ws,
					events:      make(chan mvcc.WatchResponse, 3),
					requests:    []*pb.WatchRequest{progress},
				}
				defer close(stream.events)
				sws := &serverWatchStream{
					sg:          &etcdserver.EtcdServer{},
					gRPCStream:  stream,
					watchStream: stream,
					ctrlStream:  make(chan *pb.WatchResponse, ctrlStreamBufLen),
					closec:      make(chan struct{}),
				}
				if scenario == "close while full" {
					for range cap(sws.ctrlStream) {
						sws.ctrlStream <- &pb.WatchResponse{Created: true}
					}
					done := make(chan error, 1)
					go func() { done <- sws.recvLoop() }()
					synctest.Wait()
					require.Len(t, ws.Chan(), 2)
					require.Empty(t, done)
					close(sws.closec)
					synctest.Wait()
					// Release a stuck sender if the assertion fails.
					defer func() { <-sws.ctrlStream }()
					require.Len(t, done, 1)
					require.NoError(t, <-done)
					return
				}
				defer close(sws.closec)

				switch scenario {
				case "rejected":
					// A request with no watchers must not hold back the next create.
					require.NoError(t, sws.recvLoop())
					require.Empty(t, ws.Chan())
					sws.ctrlStream <- &pb.WatchResponse{Created: true, WatchId: 1}
					go sws.sendLoop()
					synctest.Wait()
					require.Equal(t, []string{"created 1"}, stream.sentKinds())

					// The next accepted request is in order again.
					_, err := ws.Watch(t.Context(), 1, []byte("k"), nil, 0)
					require.NoError(t, err)
					stream.requests = []*pb.WatchRequest{progress}
					require.NoError(t, sws.recvLoop())
					require.Len(t, ws.Chan(), 1)
					sws.ctrlStream <- &pb.WatchResponse{Created: true, WatchId: 2}
					synctest.Wait()
					stream.events <- <-ws.Chan()
					synctest.Wait()
					require.Equal(t, []string{
						"created 1",
						fmt.Sprintf("progress -1 at %d", kv.Rev()),
						"created 2",
					}, stream.sentKinds())
					return
				case "watch ID -1":
					// Neither the event nor individual progress has a marker.
					sws.ctrlStream <- &pb.WatchResponse{Created: true, WatchId: int64(id)}
					go sws.sendLoop()
					synctest.Wait()
					ws.RequestProgress(id)
					require.Len(t, ws.Chan(), 2)
					stream.events <- <-ws.Chan()
					stream.events <- <-ws.Chan()
					synctest.Wait()
					require.Len(t, stream.sent, 3)
					require.True(t, stream.sent[0].Created)
					require.Equal(t, int64(-1), stream.sent[1].WatchId)
					require.Len(t, stream.sent[1].Events, 1)
					require.Equal(t, int64(-1), stream.sent[2].WatchId)
					require.Empty(t, stream.sent[2].Events)
					require.Equal(t, kv.Rev(), stream.sent[2].Header.Revision)

					require.NoError(t, sws.recvLoop())
					require.Len(t, ws.Chan(), 1)
					stream.events <- <-ws.Chan()
					synctest.Wait()
					require.Len(t, stream.sent, 4)
					require.Equal(t, int64(-1), stream.sent[3].WatchId)
					require.Empty(t, stream.sent[3].Events)
					require.Equal(t, kv.Rev(), stream.sent[3].Header.Revision)
					return
				}

				// The progress request covers watch 1 and its event, but not watch 2.
				progressReply := fmt.Sprintf("progress -1 at %d", kv.Rev())
				want := []string{"created 1", "events 1", progressReply, "created 2"}
				queued := 2
				sws.ctrlStream <- &pb.WatchResponse{WatchId: 1, Created: true}
				if repeated {
					// Each reply pairs with its own marker, so the cancel stays between
					// them. A write that no watch gets gives the second reply its own revision.
					stream.requests = append(stream.requests, &pb.WatchRequest{
						RequestUnion: &pb.WatchRequest_CancelRequest{CancelRequest: &pb.WatchCancelRequest{WatchId: 3}},
					})
					require.NoError(t, sws.recvLoop())
					kv.Put([]byte("other"), []byte("v"), lease.NoLease)
					stream.requests = []*pb.WatchRequest{progress}
					want = []string{
						"created 1", "events 1", progressReply, "canceled 3",
						fmt.Sprintf("progress -1 at %d", kv.Rev()), "created 2",
					}
					queued = 3
				}
				require.NoError(t, sws.recvLoop())
				sws.ctrlStream <- &pb.WatchResponse{WatchId: 2, Created: true}
				require.Len(t, ws.Chan(), queued)

				// Hold one queue until the sender is blocked waiting for it.
				release := func() {
					for len(ws.Chan()) > 0 {
						stream.events <- <-ws.Chan()
					}
				}
				if strings.HasSuffix(scenario, "events") {
					release()
					ctrl := sws.ctrlStream
					sws.ctrlStream = make(chan *pb.WatchResponse, ctrlStreamBufLen)
					release = func() {
						for len(ctrl) > 0 {
							sws.ctrlStream <- <-ctrl
						}
					}
				}
				go sws.sendLoop()
				synctest.Wait()
				release()
				synctest.Wait()

				require.Equal(t, want, stream.sentKinds())
			})
		})
	}
}
