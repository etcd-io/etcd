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
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
)

type leaseClientStub struct {
	pb.LeaseClient
	keepAliveErr error
}

func (s *leaseClientStub) LeaseKeepAlive(_ context.Context, _ ...grpc.CallOption) (grpc.BidiStreamingClient[pb.LeaseKeepAliveRequest, pb.LeaseKeepAliveResponse], error) {
	return nil, s.keepAliveErr
}

type keepAliveStreamStub struct {
	grpc.ClientStream
	ctx     context.Context
	sendErr error
}

func (s *keepAliveStreamStub) Send(*pb.LeaseKeepAliveRequest) error { return s.sendErr }

func (s *keepAliveStreamStub) Recv() (*pb.LeaseKeepAliveResponse, error) { return nil, io.EOF }

func (s *keepAliveStreamStub) Context() context.Context { return s.ctx }

// NewLeaseFromLeaseClient allows a nil client, which leaves the logger unset.
// Both keepalive loops must tolerate that instead of dereferencing the logger.
func TestLeaseKeepAliveLoopsWithNilClient(t *testing.T) {
	t.Run("recvKeepAliveLoop", func(t *testing.T) {
		l := NewLeaseFromLeaseClient(&leaseClientStub{keepAliveErr: context.Canceled}, nil, time.Second).(*lessor)
		l.stopCancel()

		require.NotPanics(t, func() {
			require.Error(t, l.recvKeepAliveLoop())
		})
	})

	t.Run("sendKeepAliveLoop", func(t *testing.T) {
		l := NewLeaseFromLeaseClient(&leaseClientStub{}, nil, time.Second).(*lessor)
		l.keepAlives[1] = &keepAlive{
			nextKeepAlive: time.Now().Add(-time.Second),
			donec:         make(chan struct{}),
		}
		stream := &keepAliveStreamStub{ctx: context.Background(), sendErr: errors.New("send failed")}

		require.NotPanics(t, func() {
			l.sendKeepAliveLoop(stream)
		})
	})
}
