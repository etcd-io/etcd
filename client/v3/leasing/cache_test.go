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

package leasing

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	v3pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/api/v3/mvccpb"
	v3 "go.etcd.io/etcd/client/v3"
)

func TestEvictRange(t *testing.T) {
	tests := []struct {
		name        string
		key         string
		end         string
		wantEntries []string
		wantRevokes []string
	}{
		{
			name:        "bounded range",
			key:         "a",
			end:         "c",
			wantEntries: []string{"c"},
			wantRevokes: []string{"a", "b"},
		},
		{
			name:        "open-ended range",
			key:         "b",
			end:         "\x00",
			wantEntries: []string{"a"},
			wantRevokes: []string{"b", "c"},
		},
		{
			name:        "no matching keys",
			key:         "x",
			end:         "z",
			wantEntries: []string{"a", "b", "c"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lc := &leaseCache{
				entries: map[string]*leaseKey{},
				revokes: map[string]time.Time{},
			}
			for i, k := range []string{"a", "b", "c"} {
				rev := int64(i + 1)
				lc.entries[k] = &leaseKey{
					response: &v3.GetResponse{
						Header: &v3pb.ResponseHeader{Revision: rev},
						Kvs:    []*mvccpb.KeyValue{{Key: []byte(k), ModRevision: rev}},
					},
					rev:   rev,
					waitc: closedCh,
				}
			}

			lc.EvictRange(tc.key, tc.end)

			require.Len(t, lc.entries, len(tc.wantEntries))
			for _, k := range tc.wantEntries {
				require.Contains(t, lc.entries, k)
			}
			require.Len(t, lc.revokes, len(tc.wantRevokes))
			for _, k := range tc.wantRevokes {
				require.Contains(t, lc.revokes, k)
			}
		})
	}
}
