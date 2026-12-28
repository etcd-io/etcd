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

package cmd

import "testing"

func TestValidateGlobalFlags(t *testing.T) {
	tests := []struct {
		name      string
		conns     uint
		clients   uint
		expectErr bool
	}{
		{"all positive", 1, 1, false},
		{"zero conns", 0, 1, true},
		{"zero clients", 1, 0, true},
		{"both zero", 0, 0, true},
	}

	// Save and restore the package-level flag variables since they are
	// shared global state read by validateGlobalFlags.
	origConns, origClients := totalConns, totalClients
	defer func() { totalConns, totalClients = origConns, origClients }()

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			totalConns, totalClients = tt.conns, tt.clients

			err := validateGlobalFlags()
			if tt.expectErr && err == nil {
				t.Errorf("validateGlobalFlags() = nil, want error")
			}
			if !tt.expectErr && err != nil {
				t.Errorf("validateGlobalFlags() = %v, want nil", err)
			}
		})
	}
}
