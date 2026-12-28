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

package etcdmain

import (
	errorspkg "errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"go.etcd.io/etcd/server/v3/etcdserver/api/v3discovery"
	"go.etcd.io/etcd/server/v3/etcdserver/errors"
)

func TestLogDiscoveryError(t *testing.T) {
	tests := []struct {
		name         string
		underlying   error
		wantMessages []string
	}{
		{
			name:       "full cluster reports token already used",
			underlying: v3discovery.ErrFullCluster,
			wantMessages: []string{
				"failed to bootstrap; discovery token was already used",
				"do not reuse discovery token; generate a new one to bootstrap a cluster",
			},
		},
		{
			name:       "wrapped full cluster reports token already used",
			underlying: fmt.Errorf("join failed: %w", v3discovery.ErrFullCluster),
			wantMessages: []string{
				"failed to bootstrap; discovery token was already used",
				"do not reuse discovery token; generate a new one to bootstrap a cluster",
			},
		},
		{
			name:       "non-full-cluster error does not blame discovery token",
			underlying: errorspkg.New("connection refused"),
			wantMessages: []string{
				"failed to bootstrap",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			core, recorded := observer.New(zapcore.WarnLevel)
			lg := zap.New(core)

			derr := &errors.DiscoveryError{Op: "join", Err: tc.underlying}
			logDiscoveryError(lg, "test-token", []string{"https://discovery.example:2379"}, derr, derr)

			entries := recorded.All()
			require.Len(t, entries, len(tc.wantMessages))
			for i, wantMsg := range tc.wantMessages {
				assert.Equal(t, wantMsg, entries[i].Message)
			}
			assert.Equal(t, "test-token", entries[0].ContextMap()["discovery-token"])
		})
	}
}
