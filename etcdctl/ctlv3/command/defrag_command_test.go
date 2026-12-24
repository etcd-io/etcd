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

package command

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestDefragArguments(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		wantRun bool
	}{
		{name: "no arguments", args: []string{}, wantRun: true},
		{name: "positional endpoint", args: []string{"http://localhost:2379"}},
		{name: "after separator", args: []string{"--", "member"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := NewDefragCommand()
			cmd.SetArgs(tc.args)
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			ran := false
			cmd.Run = func(*cobra.Command, []string) { ran = true }
			err := cmd.Execute()
			require.Equal(t, tc.wantRun, ran)
			if tc.wantRun {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
