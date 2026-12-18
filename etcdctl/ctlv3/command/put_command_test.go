// Copyright 2026 The etcd Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package command

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"

	"go.etcd.io/etcd/pkg/v3/cobrautl"
)

func TestPutArgumentCount(t *testing.T) {
	// Run each case in a subprocess because argument validation exits on error.
	const child = "ETCD_TEST_PUT_ARGUMENT_COUNT"
	tests := []struct {
		name        string
		args        []string
		ignoreValue bool
		wantError   string
	}{
		{
			name:      "too many arguments",
			args:      []string{"key", "value", "extra"},
			wantError: "put command needs 1 argument and input from stdin or 2 arguments",
		},
		{
			name:        "ignore-value with no arguments",
			ignoreValue: true,
			wantError:   "put command needs exactly 1 positional argument when --ignore-value is set",
		},
		{
			name:        "ignore-value with one argument",
			args:        []string{"key"},
			ignoreValue: true,
		},
		{
			name:        "ignore-value with two arguments",
			args:        []string{"key", "value"},
			ignoreValue: true,
			wantError:   "put command needs exactly 1 positional argument when --ignore-value is set",
		},
		{
			name:        "ignore-value with three arguments",
			args:        []string{"key", "value", "extra"},
			ignoreValue: true,
			wantError:   "put command needs exactly 1 positional argument when --ignore-value is set",
		},
	}
	for _, tt := range tests {
		if os.Getenv(child) == tt.name {
			cmd := NewPutCommand()
			if tt.ignoreValue {
				require.NoError(t, cmd.Flags().Set("ignore-value", "true"))
			}
			key, value, opts := getPutOp(tt.args)
			require.Empty(t, tt.wantError, "getPutOp returned instead of exiting")
			require.Equal(t, "key", key)
			require.Empty(t, value)
			require.Len(t, opts, 1)
			return
		}
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPutArgumentCount$")
			cmd.Env = append(os.Environ(), child+"="+tt.name)
			output, err := cmd.CombinedOutput()
			if tt.wantError == "" {
				require.NoError(t, err, "%s", output)
				return
			}
			var exitErr *exec.ExitError
			require.ErrorAs(t, err, &exitErr, "%s", output)
			require.Equal(t, cobrautl.ExitBadArgs, exitErr.ExitCode(), "%s", output)
			require.Contains(t, string(output), "Error: "+tt.wantError+"\n")
		})
	}
}
