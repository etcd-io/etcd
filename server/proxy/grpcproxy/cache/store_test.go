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

package cache

import (
	"testing"

	"github.com/stretchr/testify/require"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
)

func TestCacheInvalidateRanges(t *testing.T) {
	tests := []struct {
		name            string
		cachedKey       []byte
		cachedEnd       []byte
		invalidKey      []byte
		invalidEnd      []byte
		wantInvalidated bool
	}{
		{
			name:            "point is invalidated by the same point",
			cachedKey:       []byte("a"),
			invalidKey:      []byte("a"),
			wantInvalidated: true,
		},
		{
			name:       "point is not invalidated by another point",
			cachedKey:  []byte("a"),
			invalidKey: []byte("b"),
		},
		{
			name:            "range is invalidated by a point inside it",
			cachedKey:       []byte("a"),
			cachedEnd:       []byte("c"),
			invalidKey:      []byte("b"),
			wantInvalidated: true,
		},
		{
			name:       "range is not invalidated by a point at its end",
			cachedKey:  []byte("a"),
			cachedEnd:  []byte("c"),
			invalidKey: []byte("c"),
		},
		{
			name:            "range is invalidated by an open-ended range starting inside it",
			cachedKey:       []byte("a"),
			cachedEnd:       []byte("c"),
			invalidKey:      []byte("b"),
			invalidEnd:      []byte{0},
			wantInvalidated: true,
		},
		{
			name:            "open-ended range is invalidated by a point after its start",
			cachedKey:       []byte("a"),
			cachedEnd:       []byte{0},
			invalidKey:      []byte("b"),
			wantInvalidated: true,
		},
		{
			name:       "open-ended range is not invalidated by a point before its start",
			cachedKey:  []byte("a"),
			cachedEnd:  []byte{0},
			invalidKey: []byte("A"),
		},
		{
			name:            "open-ended range is invalidated by a finite range above its start",
			cachedKey:       []byte("a"),
			cachedEnd:       []byte{0},
			invalidKey:      []byte("z"),
			invalidEnd:      []byte("zz"),
			wantInvalidated: true,
		},
		{
			name:       "open-ended range is not invalidated by a finite range below its start",
			cachedKey:  []byte("z"),
			cachedEnd:  []byte{0},
			invalidKey: []byte("a"),
			invalidEnd: []byte("c"),
		},
		{
			name:            "whole keyspace is invalidated by any point",
			cachedKey:       []byte{0},
			cachedEnd:       []byte{0},
			invalidKey:      []byte("z"),
			wantInvalidated: true,
		},
		{
			name:            "open-ended range is invalidated by a later open-ended range",
			cachedKey:       []byte("a"),
			cachedEnd:       []byte{0},
			invalidKey:      []byte("z"),
			invalidEnd:      []byte{0},
			wantInvalidated: true,
		},
		{
			name:            "range is invalidated by the whole keyspace",
			cachedKey:       []byte("a"),
			cachedEnd:       []byte("c"),
			invalidKey:      []byte{0},
			invalidEnd:      []byte{0},
			wantInvalidated: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewCache(DefaultMaxEntries)
			defer c.Close()

			req := &pb.RangeRequest{Key: tt.cachedKey, RangeEnd: tt.cachedEnd}
			c.Add(req, &pb.RangeResponse{})

			c.Invalidate(tt.invalidKey, tt.invalidEnd)

			_, err := c.Get(req)
			if tt.wantInvalidated {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
