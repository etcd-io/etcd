// Copyright 2022 The etcd Authors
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
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/anishathalye/porcupine"
)

// NonDeterministicModel extends DeterministicModel to allow for clients with imperfect knowledge of the request's destiny.
// An unknown/error response doesn't inform whether the request was persisted or not, nor when it may take effect.
// Failed mutating requests are recorded in pending without eagerly forking states; non-error responses lazily
// close states under pending writes up to the response's revision bound before stepping.
var NonDeterministicModel = func(keys []string) porcupine.Model {
	return porcupine.Model{
		Init: func() any {
			return []nonDeterministicState{{state: freshEtcdState(keys)}}
		},
		StepContext: func(ctx context.Context, st any, in any, out any) (bool, any) {
			return apply(ctx, st.([]nonDeterministicState), in.(EtcdRequest), out.(MaybeEtcdResponse))
		},
		Equal: func(st1, st2 any) bool {
			return equalNonDeterministicStates(st1.([]nonDeterministicState), st2.([]nonDeterministicState))
		},
		DescribeOperation: func(in, out any) string {
			return fmt.Sprintf("%s -> %s", describeEtcdRequest(in.(EtcdRequest)), describeEtcdResponse(in.(EtcdRequest), out.(MaybeEtcdResponse)))
		},
		DescribeOperationMetadata: func(info any) string {
			if info == nil {
				return ""
			}
			return DescribeOperationMetadata(info.(MaybeEtcdResponse))
		},
		DescribeState: func(st any) string {
			return describeNonDeterministicStates(st.([]nonDeterministicState))
		},
	}
}

// nonDeterministicState pairs a deterministic EtcdState with pending failed mutating requests
// that may take effect later (or never). pending is kept sorted by EtcdRequest.compare so that
// states differing only in the order failed requests were recorded compare equal.
type nonDeterministicState struct {
	state   EtcdState
	pending []EtcdRequest
}

func equalNonDeterministicStates(states, other []nonDeterministicState) bool {
	if len(states) != len(other) {
		return false
	}
	slices.SortFunc(states, compareNonDeterministicStates)
	slices.SortFunc(other, compareNonDeterministicStates)

	for i := range states {
		if compareNonDeterministicStates(states[i], other[i]) != 0 {
			return false
		}
	}
	return true
}

func compareNonDeterministicStates(first, second nonDeterministicState) int {
	if c := compareStates(first.state, second.state); c != 0 {
		return c
	}
	return slices.CompareFunc(first.pending, second.pending, EtcdRequest.compare)
}

func compareStates(first, second EtcdState) int {
	if c := cmp.Compare(first.Revision, second.Revision); c != 0 {
		return c
	}
	if c := cmp.Compare(first.CompactRevision, second.CompactRevision); c != 0 {
		return c
	}
	if c := cmp.Compare(len(first.KeyValues), len(second.KeyValues)); c != 0 {
		return c
	}
	for i := range first.KeyValues {
		if (first.KeyValues[i] == nil) != (second.KeyValues[i] == nil) {
			if first.KeyValues[i] == nil {
				return -1
			}
			return 1
		}
		if first.KeyValues[i] == nil {
			continue
		}
		if c := cmp.Compare(first.KeyValues[i].ModRevision, second.KeyValues[i].ModRevision); c != 0 {
			return c
		}
		if c := cmp.Compare(first.KeyValues[i].Version, second.KeyValues[i].Version); c != 0 {
			return c
		}
		if c := cmp.Compare(first.KeyValues[i].Value.Value, second.KeyValues[i].Value.Value); c != 0 {
			return c
		}
		if c := cmp.Compare(first.KeyValues[i].Value.Hash, second.KeyValues[i].Value.Hash); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(len(first.KeyLeases), len(second.KeyLeases)); c != 0 {
		return c
	}
	for i := range first.KeyLeases {
		if (first.KeyLeases[i] == nil) != (second.KeyLeases[i] == nil) {
			if first.KeyLeases[i] == nil {
				return -1
			}
			return 1
		}
		if first.KeyLeases[i] == nil {
			continue
		}
		if c := cmp.Compare(*first.KeyLeases[i], *second.KeyLeases[i]); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(len(first.Leases), len(second.Leases)); c != 0 {
		return c
	}
	for i := range first.Leases {
		if c := cmp.Compare(first.Leases[i], second.Leases[i]); c != 0 {
			return c
		}
	}
	return 0
}

func apply(ctx context.Context, states []nonDeterministicState, request EtcdRequest, response MaybeEtcdResponse) (bool, []nonDeterministicState) {
	if ctx.Err() != nil {
		return false, nil
	}
	var newStates []nonDeterministicState
	if response.Error != "" {
		newStates = applyFailedRequest(ctx, states, request)
		if ctx.Err() != nil {
			return false, nil
		}
		return len(newStates) > 0, newStates
	}
	states = closure(ctx, states, maxRev(response))
	if ctx.Err() != nil {
		return false, nil
	}
	switch {
	case response.Persisted && response.PersistedRevision == 0:
		newStates = applyPersistedRequest(ctx, states, request)
	case response.Persisted && response.PersistedRevision != 0:
		newStates = applyPersistedRequestWithRevision(ctx, states, request, response.PersistedRevision)
	default:
		newStates = applyRequestWithResponse(ctx, states, request, response.EtcdResponse)
	}
	if ctx.Err() != nil {
		return false, nil
	}
	return len(newStates) > 0, newStates
}

// applyFailedRequest records a potentially mutating failed request as pending without eagerly forking states.
func applyFailedRequest(ctx context.Context, states []nonDeterministicState, request EtcdRequest) []nonDeterministicState {
	if ctx.Err() != nil {
		return nil
	}
	if !mayMutate(request) {
		return states
	}
	newStates := make([]nonDeterministicState, 0, len(states))
	for _, s := range states {
		if ctx.Err() != nil {
			return nil
		}
		newStates = addState(newStates, nonDeterministicState{state: s.state, pending: insertPending(s.pending, request)})
	}
	return newStates
}

// applyPersistedRequest applies request to all possible states.
func applyPersistedRequest(ctx context.Context, states []nonDeterministicState, request EtcdRequest) []nonDeterministicState {
	if ctx.Err() != nil {
		return nil
	}
	newStates := make([]nonDeterministicState, 0, len(states))
	for _, s := range states {
		if ctx.Err() != nil {
			return nil
		}
		newState, _ := s.state.Step(request)
		newStates = addState(newStates, nonDeterministicState{state: newState, pending: s.pending})
	}
	return newStates
}

// applyPersistedRequestWithRevision applies request to all possible states, but leaves only states that would return proper revision.
func applyPersistedRequestWithRevision(ctx context.Context, states []nonDeterministicState, request EtcdRequest, responseRevision int64) []nonDeterministicState {
	if ctx.Err() != nil {
		return nil
	}
	newStates := make([]nonDeterministicState, 0, len(states))
	for _, s := range states {
		if ctx.Err() != nil {
			return nil
		}
		newState, modelResponse := s.state.Step(request)
		if modelResponse.Revision == responseRevision {
			newStates = addState(newStates, nonDeterministicState{state: newState, pending: s.pending})
		}
	}
	return newStates
}

// applyRequestWithResponse applies request to all possible states, but leaves only state that would return proper response.
func applyRequestWithResponse(ctx context.Context, states []nonDeterministicState, request EtcdRequest, response EtcdResponse) []nonDeterministicState {
	if ctx.Err() != nil {
		return nil
	}
	newStates := make([]nonDeterministicState, 0, len(states))
	for _, s := range states {
		if ctx.Err() != nil {
			return nil
		}
		newState, modelResponse := s.state.Step(request)
		if Match(modelResponse, MaybeEtcdResponse{EtcdResponse: response}) {
			newStates = addState(newStates, nonDeterministicState{state: newState, pending: s.pending})
		}
	}
	return newStates
}

// closure computes every state reachable from states by applying any subset/order of
// pending writes whose resulting revision does not exceed max.
func closure(ctx context.Context, states []nonDeterministicState, max int64) []nonDeterministicState {
	hasPending := false
	for _, s := range states {
		if len(s.pending) > 0 {
			hasPending = true
			break
		}
	}
	if !hasPending {
		return states
	}
	out := make([]nonDeterministicState, 0, len(states))
	work := slices.Clone(states)
	for len(work) > 0 {
		if ctx.Err() != nil {
			return nil
		}
		s := work[len(work)-1]
		work = work[:len(work)-1]
		n := len(out)
		out = addState(out, s)
		if len(out) == n {
			continue
		}
		for i, w := range s.pending {
			if ctx.Err() != nil {
				return nil
			}
			// Avoid Step/copy when w is guaranteed to exceed max.
			if s.state.Revision >= max && alwaysIncreasesRevision(w) {
				continue
			}
			nextState, _ := s.state.Step(w)
			// Skip no-op applications: {s.state, pending\{w}} is subsumed by {s.state, pending}.
			if nextState.Revision <= max && !nextState.Equal(s.state) {
				work = append(work, nonDeterministicState{
					state:   nextState,
					pending: removePendingAt(s.pending, i),
				})
			}
		}
	}
	return out
}

// maxRev returns the highest store revision a state may be at before stepping response.
func maxRev(response MaybeEtcdResponse) int64 {
	if response.Persisted {
		if response.PersistedRevision > 0 {
			return response.PersistedRevision
		}
		return math.MaxInt64
	}
	if response.ClientError != "" || response.Revision <= 0 {
		return math.MaxInt64
	}
	return response.Revision
}

func mayMutate(req EtcdRequest) bool {
	switch req.Type {
	case Range, Defragment:
		return false
	case Txn:
		if req.Txn == nil {
			return false
		}
		for _, op := range req.Txn.OperationsOnSuccess {
			if op.Type != RangeOperation {
				return true
			}
		}
		for _, op := range req.Txn.OperationsOnFailure {
			if op.Type != RangeOperation {
				return true
			}
		}
		return false
	case LeaseGrant:
		return req.LeaseGrant != nil && req.LeaseGrant.LeaseID != 0
	case LeaseRevoke, Compact:
		return true
	default:
		panic(fmt.Sprintf("Unknown request type: %v", req.Type))
	}
}

// alwaysIncreasesRevision reports whether req is guaranteed to increment EtcdState.Revision
// regardless of the pre-state (unconditional Txn containing a non-leased Put).
func alwaysIncreasesRevision(req EtcdRequest) bool {
	if req.Type != Txn || req.Txn == nil || len(req.Txn.Conditions) > 0 {
		return false
	}
	for _, op := range req.Txn.OperationsOnSuccess {
		if op.Type == PutOperation && op.Put.LeaseID == 0 {
			return true
		}
	}
	return false
}

func addState(states []nonDeterministicState, s nonDeterministicState) []nonDeterministicState {
	idx, found := slices.BinarySearchFunc(states, s, compareNonDeterministicStates)
	if found {
		return states
	}
	return slices.Insert(states, idx, s)
}

func insertPending(pending []EtcdRequest, req EtcdRequest) []EtcdRequest {
	idx, _ := slices.BinarySearchFunc(pending, req, EtcdRequest.compare)
	out := make([]EtcdRequest, 0, len(pending)+1)
	out = append(out, pending[:idx]...)
	out = append(out, req)
	return append(out, pending[idx:]...)
}

func removePendingAt(pending []EtcdRequest, i int) []EtcdRequest {
	out := make([]EtcdRequest, 0, len(pending)-1)
	out = append(out, pending[:i]...)
	return append(out, pending[i+1:]...)
}
