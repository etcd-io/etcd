// Copyright 2027 The etcd Authors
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

package txn

import (
	"fmt"
	"testing"

	"go.uber.org/zap"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/server/v3/lease"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
	"go.etcd.io/etcd/server/v3/storage/mvcc"
)

func batchedPutTxn(prefix string, puts int) *pb.TxnRequest {
	ops := make([]*pb.RequestOp, 0, puts)
	for i := range puts {
		ops = append(ops, &pb.RequestOp{
			Request: &pb.RequestOp_RequestPut{
				RequestPut: &pb.PutRequest{
					Key:   []byte(fmt.Sprintf("%s-%03d", prefix, i)),
					Value: []byte("value"),
				},
			},
		})
	}
	return &pb.TxnRequest{Success: ops}
}

func BenchmarkTxnBatchedPuts(b *testing.B) {
	lg := zap.NewNop()
	be, _ := betesting.NewDefaultTmpBackend(b)
	defer betesting.Close(b, be)
	lessor := &lease.FakeLessor{LeaseSet: map[lease.LeaseID]struct{}{}}
	s := mvcc.NewStore(lg, be, lessor, mvcc.StoreConfig{})
	defer s.Close()

	req := batchedPutTxn("bench-key", 128)
	for _, op := range req.Success {
		s.Put(op.GetRequestPut().Key, []byte("old"), lease.NoLease)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, _, err := Txn(b.Context(), lg, req, false, s, lessor, false); err != nil {
			b.Fatal(err)
		}
	}
}
