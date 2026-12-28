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

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/server/v3/proxy/grpcproxy/cache"
)

type fakeKV struct {
	clientv3.KV
	doCalls int
	doResp  clientv3.OpResponse
	doErr   error
}

func (f *fakeKV) Do(ctx context.Context, op clientv3.Op) (clientv3.OpResponse, error) {
	f.doCalls++
	return f.doResp, f.doErr
}

func newTestKvProxy(kv clientv3.KV) *kvProxy {
	return &kvProxy{
		kv:    kv,
		cache: cache.NewCache(cache.DefaultMaxEntries),
	}
}

func TestKvProxyTxnInvalidRequestOpReturnsError(t *testing.T) {
	tests := []struct {
		name string
		req  *pb.TxnRequest
	}{
		{
			name: "empty RequestOp in Success",
			req: &pb.TxnRequest{
				Success: []*pb.RequestOp{{}},
			},
		},
		{
			name: "nil txn request",
			req:  nil,
		},
		{
			name: "empty RequestOp in Failure",
			req: &pb.TxnRequest{
				Failure: []*pb.RequestOp{{}},
			},
		},
		{
			name: "nil RequestOp entry in Success",
			req: &pb.TxnRequest{
				Success: []*pb.RequestOp{nil},
			},
		},
		{
			name: "nil RequestPut inner message",
			req: &pb.TxnRequest{
				Success: []*pb.RequestOp{
					{Request: &pb.RequestOp_RequestPut{RequestPut: nil}},
				},
			},
		},
		{
			name: "nil RequestRange inner message",
			req: &pb.TxnRequest{
				Success: []*pb.RequestOp{
					{Request: &pb.RequestOp_RequestRange{RequestRange: nil}},
				},
			},
		},
		{
			name: "nil RequestDeleteRange inner message",
			req: &pb.TxnRequest{
				Success: []*pb.RequestOp{
					{Request: &pb.RequestOp_RequestDeleteRange{RequestDeleteRange: nil}},
				},
			},
		},
		{
			name: "nil RequestTxn inner message",
			req: &pb.TxnRequest{
				Success: []*pb.RequestOp{
					{Request: &pb.RequestOp_RequestTxn{RequestTxn: nil}},
				},
			},
		},
		{
			name: "nested RequestTxn with empty RequestOp",
			req: &pb.TxnRequest{
				Success: []*pb.RequestOp{
					{
						Request: &pb.RequestOp_RequestTxn{
							RequestTxn: &pb.TxnRequest{
								Failure: []*pb.RequestOp{{}},
							},
						},
					},
				},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fk := &fakeKV{}
			p := newTestKvProxy(fk)

			resp, err := p.Txn(context.Background(), tc.req)
			if !errors.Is(err, rpctypes.ErrGRPCKeyNotFound) {
				t.Fatalf("expected ErrGRPCKeyNotFound, got resp=%v err=%v", resp, err)
			}
			if resp != nil {
				t.Fatalf("expected nil response, got %v", resp)
			}
			if fk.doCalls != 0 {
				t.Fatalf("expected upstream KV not to be called, got %d calls", fk.doCalls)
			}
		})
	}
}

func TestKvProxyTxnValidRequestForwards(t *testing.T) {
	txnResp := &pb.TxnResponse{
		Succeeded: true,
		Responses: []*pb.ResponseOp{
			{Response: &pb.ResponseOp_ResponsePut{ResponsePut: &pb.PutResponse{}}},
		},
	}
	fk := &fakeKV{
		doResp: (*clientv3.TxnResponse)(txnResp).OpResponse(),
	}
	p := newTestKvProxy(fk)

	req := &pb.TxnRequest{
		Compare: []*pb.Compare{
			{Key: []byte("k1")},
		},
		Success: []*pb.RequestOp{
			{Request: &pb.RequestOp_RequestPut{RequestPut: &pb.PutRequest{Key: []byte("k1"), Value: []byte("v1")}}},
		},
		Failure: []*pb.RequestOp{
			{Request: &pb.RequestOp_RequestRange{RequestRange: &pb.RangeRequest{Key: []byte("k1")}}},
		},
	}

	resp, err := p.Txn(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp == nil || !resp.Succeeded {
		t.Fatalf("expected Succeeded=true response, got %v", resp)
	}
	if fk.doCalls != 1 {
		t.Fatalf("expected 1 upstream Do call, got %d", fk.doCalls)
	}
}
