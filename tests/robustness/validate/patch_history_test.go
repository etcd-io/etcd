// Copyright 2023 The etcd Authors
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

//nolint:unparam
package validate

import (
	"errors"
	"math"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"
	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"go.uber.org/zap/zaptest"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/tests/v3/robustness/identity"
	"go.etcd.io/etcd/tests/v3/robustness/model"
	"go.etcd.io/etcd/tests/v3/robustness/report"
)

const infinite = math.MaxInt64

func TestPatchHistory(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		historyFunc                 func(h *model.AppendableHistory)
		persistedRequest            []model.EtcdRequest
		watchOperations             []model.WatchOperation
		expectedRemainingOperations []porcupine.Operation
	}{
		{
			name: "successful range remains",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendRange("key", "", 0, 0, false, 100, 200, &clientv3.GetResponse{}, nil)
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: rangeResponse(0)},
			},
		},
		{
			name: "successful put remains",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key", "value", 100, 200, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put remains if there is a matching event, return time untouched",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key", "value", 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed put remains if there is a matching event, uniqueness allows for return time to be based on next persisted request",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key1", "value", 100, 200, nil, errors.New("failed"))
				h.AppendPut("key2", "value", 300, 400, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key1", "value"),
				putRequest("key2", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 399, Output: model.MaybeEtcdResponse{Persisted: true}},
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put remains if there is a matching persisted request, uniqueness allows for revision to be based on watch",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key", "value", 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value"),
			},
			watchOperations: watchResponse(300, putEvent("key", "value", 2)),
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true, PersistedRevision: 2}},
			},
		},
		{
			name: "failed put remains if there is a matching persisted request, lack of uniqueness causes time to be untouched regardless of persisted event and watch",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key", "value", 1, 2, nil, errors.New("failed"))
				h.AppendPut("key", "value", 3, 4, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value"),
				putRequest("key", "value"),
			},
			watchOperations: watchResponse(3, putEvent("key", "value", 2), putEvent("key", "value", 3)),
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Error: "failed"}},
				{Return: 4, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put is dropped if event has different key",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key2", "value", 100, 200, &clientv3.PutResponse{}, nil)
				h.AppendPut("key1", "value", 300, 400, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key2", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put is dropped if event has different value",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key", "value2", 100, 200, &clientv3.PutResponse{}, nil)
				h.AppendPut("key", "value1", 300, 400, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value2"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put with lease remains if there is a matching event, return time untouched",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPutWithLease("key", "value", 123, 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequestWithLease("key", "value", 123),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed put with lease remains if there is a matching event, uniqueness allows return time to be based on next persisted request",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPutWithLease("key1", "value", 123, 100, 200, nil, errors.New("failed"))
				h.AppendPutWithLease("key2", "value", 234, 300, 400, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequestWithLease("key1", "value", 123),
				putRequestWithLease("key2", "value", 234),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 399, Output: model.MaybeEtcdResponse{Persisted: true}},
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put with lease remains if there is a matching event, uniqueness allows for revision to be based on watch",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPutWithLease("key", "value", 123, 1, 2, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequestWithLease("key", "value", 123),
			},
			watchOperations: watchResponse(3, putEvent("key", "value", 2)),
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true, PersistedRevision: 2}},
			},
		},
		{
			name: "failed put with lease remains if there is a matching persisted request, lack of uniqueness causes time to be untouched regardless of persisted event and watch",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPutWithLease("key", "value", 123, 1, 2, nil, errors.New("failed"))
				h.AppendPutWithLease("key", "value", 321, 3, 4, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequestWithLease("key", "value", 123),
				putRequestWithLease("key", "value", 321),
			},
			watchOperations: watchResponse(3, putEvent("key", "value", 2), putEvent("key", "value", 3)),
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Error: "failed"}},
				{Return: 4, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key", "value", 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed put with lease is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPutWithLease("key", "value", 123, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "successful delete remains",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("key", 100, 200, &clientv3.DeleteResponse{}, nil)
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed delete with lease is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("key", 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed delete remains, if there is a persisted request",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("key", 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed delete remains, if there is a persisted request, revision is not patched based on watch due to leaseRevoke also triggering delete watch events",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("key", 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
			},
			watchOperations: watchResponse(3, deleteEvent("key", 2)),
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed delete remains, if there is a matching persisted request, uniqueness of this operation and following operation allows patching based on following operation",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("key", 100, 200, nil, errors.New("failed"))
				h.AppendPut("key", "value", 300, 400, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 399, Output: model.MaybeEtcdResponse{Persisted: true}},
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed delete remains if there is a matching persisted request, lack of uniqueness of this operation prevents patching based on following operation",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("key", 100, 200, nil, errors.New("failed"))
				h.AppendPut("key", "value", 300, 400, &clientv3.PutResponse{}, nil)
				h.AppendDelete("key", 500, 600, &clientv3.DeleteResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
				putRequest("key", "value"),
				deleteRequest("key"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Error: "failed"}},
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
				{Return: 600, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed empty txn is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{}, []clientv3.Op{}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed txn put is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("key", "value")}, []clientv3.Op{}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed txn put remains if there is a matching event",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("key", "value")}, []clientv3.Op{}, 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed txn delete remains",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpDelete("key")}, []clientv3.Op{}, 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "successful txn put/delete remains",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("key", "value")}, []clientv3.Op{clientv3.OpDelete("key")}, 100, 200, &clientv3.TxnResponse{Succeeded: true}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				// It's successful, so it remains as-is with its original response
				{Return: 200, Output: txnResponse(0)},
			},
		},
		{
			name: "failed txn empty/delete is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{}, []clientv3.Op{clientv3.OpDelete("key")}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed txn delete/put remains",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpDelete("key")}, []clientv3.Op{clientv3.OpPut("key", "value")}, 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed txn empty/put is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{}, []clientv3.Op{clientv3.OpPut("key", "value")}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed txn empty/put remains if there is a matching event",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("key", "value")}, []clientv3.Op{}, 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed put remains if there is a matching persisted request, uniqueness of this operation and following operation allows patching based on following operation",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key1", "value1", 300, 400, nil, errors.New("failed"))
				h.AppendPut("key2", "value2", 500, 600, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key1", "value1"),
				putRequest("key2", "value2"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 599, Output: model.MaybeEtcdResponse{Persisted: true}},
				{Return: 600, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put remains if there is a matching persisted request, lack of uniqueness of this operation prevents patching based on following operation",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key1", "value1", 100, 200, &clientv3.PutResponse{}, nil)
				h.AppendPut("key1", "value1", 300, 400, nil, errors.New("failed"))
				h.AppendPut("key2", "value2", 500, 600, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key1", "value1"),
				putRequest("key1", "value1"),
				putRequest("key2", "value2"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: txnResponse(0, model.EtcdOperationResult{})},
				{Return: infinite, Output: model.MaybeEtcdResponse{Error: "failed"}},
				{Return: 600, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed put remains if there is a matching persisted request, lack of uniqueness of following operation prevents patching based on following operation",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendPut("key2", "value2", 100, 200, &clientv3.PutResponse{}, nil)
				h.AppendPut("key1", "value1", 300, 400, nil, errors.New("failed"))
				h.AppendPut("key2", "value2", 500, 600, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key2", "value2"),
				putRequest("key1", "value1"),
				putRequest("key2", "value2"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: txnResponse(0, model.EtcdOperationResult{})},
				// TODO: We can infer that failed operation finished before last operation matching following.
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
				{Return: 600, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed txn empty/delete remains",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{}, []clientv3.Op{clientv3.OpDelete("key")}, 100, 200, nil, errors.New("failed"))
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Persisted: true}},
			},
		},
		{
			name: "failed txn put&delete is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("key", "value1"), clientv3.OpDelete("key")}, []clientv3.Op{}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed txn with shared delete and missing unique put is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpDelete("key1"), clientv3.OpPut("key2", "value")}, nil, 100, 200, nil, errors.New("failed"))
				h.AppendDelete("key1", 300, 400, &clientv3.DeleteResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key1"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed txn with shared put and missing unique delete is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("key1", "value"), clientv3.OpDelete("key2")}, nil, 100, 200, nil, errors.New("failed"))
				h.AppendPut("key1", "value", 300, 400, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				putRequest("key1", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed txn empty/put&delete is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{}, []clientv3.Op{clientv3.OpPut("key", "value1"), clientv3.OpDelete("key")}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed txn put&delete/put&delete is dropped",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("key", "value1"), clientv3.OpDelete("key")}, []clientv3.Op{clientv3.OpPut("key", "value2"), clientv3.OpDelete("key")}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "failed delete remains, time untouched due to non-uniqueness",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("key", 100, 200, nil, errors.New("failed"))
				h.AppendDelete("key", 300, 400, &clientv3.DeleteResponse{}, nil)
				h.AppendPut("key", "value", 500, 600, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("key"),
				deleteRequest("key"),
				putRequest("key", "value"),
			},
			watchOperations: watchResponse(250, deleteEvent("key", 2)),
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Error: "failed"}},
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
				{Return: 600, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed txn delete is dropped when not persisted",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpDelete("key")}, []clientv3.Op{}, 100, 200, nil, errors.New("failed"))
			},
			expectedRemainingOperations: []porcupine.Operation{},
		},
		{
			name: "successful compact with unique revision keeps original return time",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendCompact(5, 100, 200, &clientv3.CompactResponse{}, nil)
				h.AppendPut("key", "value", 300, 400, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				compactRequest(5),
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 200, Output: model.MaybeEtcdResponse{EtcdResponse: model.EtcdResponse{Revision: -1, Compact: &model.CompactResponse{}}}},
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed compact with unique revision is patched with return time",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendCompact(5, 100, 200, nil, errors.New("failed"))
				h.AppendPut("key", "value", 300, 400, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				compactRequest(5),
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 399, Output: model.MaybeEtcdResponse{Persisted: true}},
				{Return: 400, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed mixed-uniqueness txn with unique persisted write is patched to Persisted",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendDelete("x", 10, 15, &clientv3.DeleteResponse{}, nil)
				h.AppendTxn(nil, []clientv3.Op{clientv3.OpPut("k", "u1")}, []clientv3.Op{clientv3.OpDelete("x")}, 30, 40, nil, errors.New("failed"))
				h.AppendCompact(1, 50, 60, &clientv3.CompactResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				deleteRequest("x"),
				{
					Type: model.Txn,
					Txn: &model.TxnRequest{
						OperationsOnSuccess: []model.EtcdOperation{{Type: model.PutOperation, Put: model.PutOptions{Key: "k", Value: model.ToValueOrHash("u1")}}},
						OperationsOnFailure: []model.EtcdOperation{{Type: model.DeleteOperation, Delete: model.DeleteOptions{Key: "x"}}},
					},
				},
				compactRequest(1),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: 15, Output: txnResponse(0, model.EtcdOperationResult{})},
				{Return: 59, Output: model.MaybeEtcdResponse{Persisted: true}},
				{Return: 60, Output: model.MaybeEtcdResponse{EtcdResponse: model.EtcdResponse{Revision: -1, Compact: &model.CompactResponse{}}}},
			},
		},
		{
			name: "failed compact with non-unique revision remains unchanged",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendCompact(5, 100, 200, nil, errors.New("failed"))
				h.AppendCompact(5, 300, 400, &clientv3.CompactResponse{}, nil)
				h.AppendPut("key", "value", 500, 600, &clientv3.PutResponse{}, nil)
			},
			persistedRequest: []model.EtcdRequest{
				compactRequest(5),
				compactRequest(5),
				putRequest("key", "value"),
			},
			expectedRemainingOperations: []porcupine.Operation{
				{Return: infinite, Output: model.MaybeEtcdResponse{Error: "failed"}},
				{Return: 400, Output: model.MaybeEtcdResponse{EtcdResponse: model.EtcdResponse{Revision: -1, Compact: &model.CompactResponse{}}}},
				{Return: 600, Output: txnResponse(0, model.EtcdOperationResult{})},
			},
		},
		{
			name: "failed compact with unique revision is dropped when not persisted",
			historyFunc: func(h *model.AppendableHistory) {
				h.AppendCompact(5, 100, 200, nil, errors.New("failed"))
			},
			persistedRequest:            []model.EtcdRequest{},
			expectedRemainingOperations: []porcupine.Operation{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			history := model.NewAppendableHistory(identity.NewIDProvider())
			tc.historyFunc(history)
			reports := []report.ClientReport{
				{
					ClientID: 0,
					KeyValue: history.History.Operations(),
					Watch:    tc.watchOperations,
				},
			}
			operations, _, _ := prepareAndCategorizeOperations(reports)
			patched := patchLinearizableOperations(operations, reports, tc.persistedRequest)
			if diff := cmp.Diff(tc.expectedRemainingOperations, patched,
				cmpopts.EquateEmpty(),
				cmpopts.IgnoreFields(porcupine.Operation{}, "Input", "Call", "ClientId", "Metadata"),
			); diff != "" {
				t.Errorf("Response didn't match expected, diff:\n%s", diff)
			}
		})
	}
}

func txnResponse(rev int64, result ...model.EtcdOperationResult) model.MaybeEtcdResponse {
	return model.MaybeEtcdResponse{EtcdResponse: model.EtcdResponse{Revision: rev, Txn: &model.TxnResponse{Results: result}}}
}

func watchResponse(responseTime int64, events ...model.WatchEvent) []model.WatchOperation {
	return []model.WatchOperation{
		{
			Responses: []model.WatchResponse{
				{
					Time:   time.Duration(responseTime),
					Events: events,
				},
			},
		},
	}
}

func putEvent(key, value string, revision int64) model.WatchEvent {
	return model.WatchEvent{
		PersistedEvent: model.PersistedEvent{
			Event: model.Event{
				Type:  model.PutOperation,
				Key:   key,
				Value: model.ToValueOrHash(value),
			},
			Revision: revision,
		},
	}
}

func deleteEvent(key string, revision int64) model.WatchEvent {
	return model.WatchEvent{
		PersistedEvent: model.PersistedEvent{
			Event: model.Event{
				Type: model.DeleteOperation,
				Key:  key,
			},
			Revision: revision,
		},
	}
}

func compactRequest(revision int64) model.EtcdRequest {
	return model.EtcdRequest{
		Type: model.Compact,
		Compact: &model.CompactRequest{
			Revision: revision,
		},
	}
}

func TestPatchHistoryWALProvenPersistedRejected(t *testing.T) {
	t.Run("failed unique Compact proven persisted in WAL rejects subsequent read of compacted rev", func(t *testing.T) {
		putE := putRequest("e", "1")
		reports := []report.ClientReport{
			{
				ClientID: 0,
				KeyValue: []porcupine.Operation{
					{ClientId: 0, Input: getRequest("a"), Call: 1, Return: 2, Output: getResponse(1)},
					{ClientId: 0, Input: putRequest("a", "1"), Call: 10, Return: 20, Output: txnResponse(2, model.EtcdOperationResult{})},
					{ClientId: 0, Input: putRequest("b", "1"), Call: 30, Return: 40, Output: txnResponse(3, model.EtcdOperationResult{})},
					{ClientId: 0, Input: putRequest("c", "1"), Call: 50, Return: 60, Output: txnResponse(4, model.EtcdOperationResult{})},
					{ClientId: 0, Input: putRequest("d", "1"), Call: 70, Return: 80, Output: txnResponse(5, model.EtcdOperationResult{})},
					{ClientId: 0, Input: compactRequest(5), Call: 90, Return: 100, Output: errorResponse(errors.New("timeout"))},
					{ClientId: 0, Input: putE, Call: 110, Return: 120, Output: txnResponse(6, model.EtcdOperationResult{})},
					{ClientId: 0, Input: rangeRequest("b", "", 3, 0), Call: 125, Return: 130, Output: model.MaybeEtcdResponse{
						EtcdResponse: model.EtcdResponse{
							Revision: 6,
							Range: &model.RangeResponse{
								KVs:   []model.KeyValue{{Key: "b", ValueRevision: model.ValueRevision{Value: model.ToValueOrHash("1"), ModRevision: 3, Version: 1}}},
								Count: 1,
							},
						},
					}},
				},
			},
		}
		persisted := []model.EtcdRequest{
			putRequest("a", "1"),
			putRequest("b", "1"),
			putRequest("c", "1"),
			putRequest("d", "1"),
			compactRequest(5),
			putE,
		}
		res := ValidateAndReturnVisualize(zaptest.NewLogger(t), Config{}, reports, persisted, 5*time.Second)
		if res.Linearization.Status != Failure || res.Linearization.Message != "illegal" {
			t.Fatalf("expected linearization illegal, got status=%v message=%q err=%v", res.Linearization.Status, res.Linearization.Message, res.Error())
		}
	})

	t.Run("failed mixed-uniqueness Txn proven persisted in WAL rejects empty read after WAL bound", func(t *testing.T) {
		mixedTxn := model.EtcdRequest{
			Type: model.Txn,
			Txn: &model.TxnRequest{
				OperationsOnSuccess: []model.EtcdOperation{{Type: model.PutOperation, Put: model.PutOptions{Key: "k", Value: model.ToValueOrHash("u1")}}},
				OperationsOnFailure: []model.EtcdOperation{{Type: model.DeleteOperation, Delete: model.DeleteOptions{Key: "x"}}},
			},
		}
		reports := []report.ClientReport{
			{
				ClientID: 0,
				KeyValue: []porcupine.Operation{
					{ClientId: 0, Input: getRequest("k"), Call: 1, Return: 2, Output: getResponse(1)},
					{ClientId: 0, Input: deleteRequest("x"), Call: 10, Return: 15, Output: txnResponse(1, model.EtcdOperationResult{})},
					{ClientId: 0, Input: deleteRequest("x"), Call: 20, Return: 25, Output: txnResponse(1, model.EtcdOperationResult{})},
					{ClientId: 0, Input: mixedTxn, Call: 30, Return: 40, Output: errorResponse(errors.New("timeout"))},
					{ClientId: 0, Input: compactRequest(1), Call: 50, Return: 60, Output: model.MaybeEtcdResponse{
						EtcdResponse: model.EtcdResponse{Revision: -1, Compact: &model.CompactResponse{}},
					}},
					{ClientId: 0, Input: getRequest("k"), Call: 65, Return: 70, Output: getResponse(1)},
				},
			},
		}
		persisted := []model.EtcdRequest{
			deleteRequest("x"),
			deleteRequest("x"),
			mixedTxn,
			compactRequest(1),
		}
		res := ValidateAndReturnVisualize(zaptest.NewLogger(t), Config{}, reports, persisted, 5*time.Second)
		if res.Linearization.Status != Failure || res.Linearization.Message != "illegal" {
			t.Fatalf("expected linearization illegal, got status=%v message=%q err=%v", res.Linearization.Status, res.Linearization.Message, res.Error())
		}
	})
}
