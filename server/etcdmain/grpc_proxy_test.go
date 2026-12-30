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

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestNewClientCfgAuth(t *testing.T) {
	origUser, origPass := grpcProxyUser, grpcProxyPassword
	t.Cleanup(func() {
		grpcProxyUser = origUser
		grpcProxyPassword = origPass
	})

	grpcProxyUser = "proxy-user"
	grpcProxyPassword = "proxy-password"

	cfg, err := newClientCfg(zap.NewNop(), []string{"http://127.0.0.1:2379"})
	require.NoError(t, err)
	require.Equal(t, "proxy-user", cfg.Username)
	require.Equal(t, "proxy-password", cfg.Password)
}
