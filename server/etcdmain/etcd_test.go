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
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"go.etcd.io/etcd/server/v3/etcdserver/api/v3discovery"
	"go.etcd.io/etcd/server/v3/etcdserver/errors"
)

func TestWarnDiscoveryFailure(t *testing.T) {
	tcs := []struct {
		name       string
		cause      error
		wantAdvice bool
	}{
		{name: "cluster is full", cause: v3discovery.ErrFullCluster, wantAdvice: true},
		{name: "other failure", cause: v3discovery.ErrSizeNotFound, wantAdvice: false},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			derr := &errors.DiscoveryError{Op: "join", Err: tc.cause}

			warnDiscoveryFailure(zap.New(core), "token", nil, derr, derr)

			full := logs.FilterMessage("failed to bootstrap; discovery token was already used").Len()
			advice := logs.FilterMessage("do not reuse discovery token; generate a new one to bootstrap a cluster").Len()
			generic := logs.FilterMessage("failed to bootstrap").Len()
			if tc.wantAdvice {
				assert.Equal(t, []int{1, 1, 0}, []int{full, advice, generic})
			} else {
				assert.Equal(t, []int{0, 0, 1}, []int{full, advice, generic})
			}
		})
	}
}
