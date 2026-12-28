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

package model

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"reflect"
	"slices"

	"go.etcd.io/etcd/client/pkg/v3/types"
)

// RevisionForNonLinearizableResponse is a fake revision value used to
// separate responses for requests that are not linearizable,
// thus we need to ignore it in model when checking linearization.
const RevisionForNonLinearizableResponse = -1

type RequestType string

const (
	Range       RequestType = "range"
	Txn         RequestType = "txn"
	LeaseGrant  RequestType = "leaseGrant"
	LeaseRevoke RequestType = "leaseRevoke"
	Defragment  RequestType = "defragment"
	Compact     RequestType = "compact"
)

type EtcdRequest struct {
	Type        RequestType
	LeaseGrant  *LeaseGrantRequest
	LeaseRevoke *LeaseRevokeRequest
	Range       *RangeRequest
	Txn         *TxnRequest
	Defragment  *DefragmentRequest
	Compact     *CompactRequest
}

func (r *EtcdRequest) IsRead() bool {
	if r.Type == Range {
		return true
	}
	if r.Type != Txn {
		return false
	}
	for _, op := range append(r.Txn.OperationsOnSuccess, r.Txn.OperationsOnFailure...) {
		if op.Type != RangeOperation {
			return false
		}
	}
	return true
}

func (r EtcdRequest) compare(other EtcdRequest) int {
	if c := cmp.Compare(r.Type, other.Type); c != 0 {
		return c
	}
	switch r.Type {
	case Range:
		if c := comparePtrNil(r.Range, other.Range); c != 0 || r.Range == nil {
			return c
		}
		if c := cmp.Compare(r.Range.Revision, other.Range.Revision); c != 0 {
			return c
		}
		return r.Range.RangeOptions.compare(other.Range.RangeOptions)
	case Txn:
		if c := comparePtrNil(r.Txn, other.Txn); c != 0 || r.Txn == nil {
			return c
		}
		if c := slices.CompareFunc(r.Txn.Conditions, other.Txn.Conditions, EtcdCondition.compare); c != 0 {
			return c
		}
		if c := slices.CompareFunc(r.Txn.OperationsOnSuccess, other.Txn.OperationsOnSuccess, EtcdOperation.compare); c != 0 {
			return c
		}
		return slices.CompareFunc(r.Txn.OperationsOnFailure, other.Txn.OperationsOnFailure, EtcdOperation.compare)
	case LeaseGrant:
		if c := comparePtrNil(r.LeaseGrant, other.LeaseGrant); c != 0 || r.LeaseGrant == nil {
			return c
		}
		return cmp.Compare(r.LeaseGrant.LeaseID, other.LeaseGrant.LeaseID)
	case LeaseRevoke:
		if c := comparePtrNil(r.LeaseRevoke, other.LeaseRevoke); c != 0 || r.LeaseRevoke == nil {
			return c
		}
		return cmp.Compare(r.LeaseRevoke.LeaseID, other.LeaseRevoke.LeaseID)
	case Defragment:
		return comparePtrNil(r.Defragment, other.Defragment)
	case Compact:
		if c := comparePtrNil(r.Compact, other.Compact); c != 0 || r.Compact == nil {
			return c
		}
		return cmp.Compare(r.Compact.Revision, other.Compact.Revision)
	default:
		panic(fmt.Sprintf("Unknown request type: %v", r.Type))
	}
}

type RangeRequest struct {
	RangeOptions
	Revision int64
}

type RangeOptions struct {
	Start    string
	End      string
	Limit    int64
	KeysOnly bool
}

func (o RangeOptions) compare(other RangeOptions) int {
	if c := cmp.Compare(o.Start, other.Start); c != 0 {
		return c
	}
	if c := cmp.Compare(o.End, other.End); c != 0 {
		return c
	}
	if c := cmp.Compare(o.Limit, other.Limit); c != 0 {
		return c
	}
	if o.KeysOnly == other.KeysOnly {
		return 0
	}
	if !o.KeysOnly {
		return -1
	}
	return 1
}

type PutOptions struct {
	Key     string
	Value   ValueOrHash
	LeaseID int64
}

type DeleteOptions struct {
	Key string
}

type TxnRequest struct {
	Conditions          []EtcdCondition
	OperationsOnSuccess []EtcdOperation
	OperationsOnFailure []EtcdOperation
}

func (txn *TxnRequest) AllOperations() []EtcdOperation {
	return slices.Concat(txn.OperationsOnSuccess, txn.OperationsOnFailure)
}

type EtcdCondition struct {
	Key              string
	ExpectedRevision int64
	ExpectedVersion  int64
}

func (c EtcdCondition) compare(other EtcdCondition) int {
	if d := cmp.Compare(c.Key, other.Key); d != 0 {
		return d
	}
	if d := cmp.Compare(c.ExpectedRevision, other.ExpectedRevision); d != 0 {
		return d
	}
	return cmp.Compare(c.ExpectedVersion, other.ExpectedVersion)
}

type EtcdOperation struct {
	Type   OperationType
	Range  RangeOptions
	Put    PutOptions
	Delete DeleteOptions
}

func (op EtcdOperation) compare(other EtcdOperation) int {
	if c := cmp.Compare(op.Type, other.Type); c != 0 {
		return c
	}
	switch op.Type {
	case RangeOperation:
		return op.Range.compare(other.Range)
	case PutOperation:
		if c := cmp.Compare(op.Put.Key, other.Put.Key); c != 0 {
			return c
		}
		if c := op.Put.Value.compare(other.Put.Value); c != 0 {
			return c
		}
		return cmp.Compare(op.Put.LeaseID, other.Put.LeaseID)
	case DeleteOperation:
		return cmp.Compare(op.Delete.Key, other.Delete.Key)
	default:
		panic(fmt.Sprintf("unknown operation type: %v", op.Type))
	}
}

type OperationType string

const (
	RangeOperation  OperationType = "range-operation"
	PutOperation    OperationType = "put-operation"
	DeleteOperation OperationType = "delete-operation"
)

type LeaseGrantRequest struct {
	LeaseID int64
}
type LeaseRevokeRequest struct {
	LeaseID int64
}
type DefragmentRequest struct{}

// MaybeEtcdResponse extends EtcdResponse to include partial information about responses to a request.
// Possible response state information:
// * Normal response. Client observed response. Only EtcdResponse is set.
// * Persisted. Client didn't observe response, but we know it was persisted by etcd. Only Persisted is set
// * Persisted with Revision. Client didn't observe a response, but we know that it was persisted, and its revision. Both Persisted and PersistedRevision is set.
// * Error response. Client observed error, but we don't know if it was persisted. Only Error is set.
type MaybeEtcdResponse struct {
	EtcdResponse
	Persisted         bool
	PersistedRevision int64
	Error             string
}

var ErrEtcdFutureRev = errors.New("future rev")

type MemberID uint64

// MarshalJSON implements the json.Marshaler interface for MemberID.
// It marshals the MemberID as a hexadecimal string.
func (m MemberID) MarshalJSON() ([]byte, error) {
	return json.Marshal(types.ID(m).String())
}

// UnmarshalJSON implements the json.Unmarshaler interface for MemberID.
// It unmarshals the MemberID from a hexadecimal string.
func (m *MemberID) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err != nil {
		return err
	}

	id, err := types.IDFromString(s)
	if err != nil {
		return err
	}
	*m = MemberID(id)
	return nil
}

type EtcdResponse struct {
	Txn         *TxnResponse
	Range       *RangeResponse
	LeaseGrant  *LeaseGrantResponse
	LeaseRevoke *LeaseRevokeResponse
	Defragment  *DefragmentResponse
	Compact     *CompactResponse
	ClientError string
	Revision    int64
	MemberID    MemberID `json:"member-id,omitempty"`
}

func Match(r1, r2 MaybeEtcdResponse) bool {
	r1Revision := r1.Revision
	if r1.Persisted {
		r1Revision = r1.PersistedRevision
	}
	r2Revision := r2.Revision
	if r2.Persisted {
		r2Revision = r2.PersistedRevision
	}

	r1.EtcdResponse.MemberID = 0
	r2.EtcdResponse.MemberID = 0

	return (r1.Persisted && r1.PersistedRevision == 0) || (r2.Persisted && r2.PersistedRevision == 0) || ((r1.Persisted || r2.Persisted) && (r1.Error != "" || r2.Error != "" || r1Revision == r2Revision)) || reflect.DeepEqual(r1, r2)
}

type TxnResponse struct {
	Failure bool
	Results []EtcdOperationResult
}

type RangeResponse struct {
	KVs   []KeyValue
	Count int64
}

type LeaseGrantResponse struct {
	LeaseID int64
}
type (
	LeaseRevokeResponse struct{}
	DefragmentResponse  struct{}
)

type EtcdOperationResult struct {
	RangeResponse
	Deleted int64
}

type KeyValue struct {
	Key string
	ValueRevision
}

type ValueRevision struct {
	Value       ValueOrHash `json:",omitempty"`
	ModRevision int64       `json:",omitempty"`
	Version     int64       `json:",omitempty"`
}

type ValueOrHash struct {
	Value string `json:",omitempty"`
	Hash  uint32 `json:",omitempty"`
}

func (v ValueOrHash) compare(other ValueOrHash) int {
	if c := cmp.Compare(v.Value, other.Value); c != 0 {
		return c
	}
	return cmp.Compare(v.Hash, other.Hash)
}

func comparePtrNil[T any](a, b *T) int {
	if (a == nil) == (b == nil) {
		return 0
	}
	if a == nil {
		return -1
	}
	return 1
}

func ToValueOrHash(value string) ValueOrHash {
	v := ValueOrHash{}
	if len(value) < 20 {
		v.Value = value
	} else {
		h := fnv.New32a()
		h.Write([]byte(value))
		v.Hash = h.Sum32()
	}
	return v
}

type CompactResponse struct{}

type CompactRequest struct {
	Revision int64
}
