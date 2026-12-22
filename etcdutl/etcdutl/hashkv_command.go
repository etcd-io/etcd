// Copyright 2024 The etcd Authors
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

package etcdutl

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"go.uber.org/zap"

	bolt "go.etcd.io/bbolt"
	"go.etcd.io/etcd/pkg/v3/cobrautl"
	"go.etcd.io/etcd/server/v3/storage/backend"
	"go.etcd.io/etcd/server/v3/storage/mvcc"
)

var hashKVRevision int64

// NewHashKVCommand returns the cobra command for "hashkv".
func NewHashKVCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hashkv <filename>",
		Short: "Prints the KV history hash of a given file",
		Args:  cobra.ExactArgs(1),
		Run:   hashKVCommandFunc,
	}
	cmd.Flags().Int64Var(&hashKVRevision, "rev", 0, "maximum revision to hash (default: latest revision)")
	return cmd
}

func hashKVCommandFunc(cmd *cobra.Command, args []string) {
	printer := initPrinterFromCmd(cmd)

	ds, err := calculateHashKV(args[0], hashKVRevision)
	if err != nil {
		cobrautl.ExitWithError(cobrautl.ExitError, err)
	}
	printer.DBHashKV(ds)
}

type HashKV struct {
	Hash            uint32 `json:"hash"`
	HashRevision    int64  `json:"hashRevision"`
	CompactRevision int64  `json:"compactRevision"`
}

func calculateHashKV(dbPath string, rev int64) (HashKV, error) {
	if err := validateFilePath(dbPath); err != nil {
		return HashKV{}, err
	}
	// Copy the database via a read-only bbolt transaction so the original file
	// (including any appended snapshot checksum) is never modified while still
	// respecting bbolt file locks.
	tempDBPath, err := copyDatabaseToTemp(dbPath)
	if err != nil {
		return HashKV{}, err
	}
	defer os.Remove(tempDBPath)

	b := backend.NewDefaultBackend(zap.NewNop(), tempDBPath, backend.WithTimeout(FlockTimeout))
	defer b.Close()
	// Since `etcdutl hashkv` only hashes the keyspace and ignores leases, we use a simple lessor to simplify the implementation.
	st := mvcc.NewStore(zap.NewNop(), b, &SimpleLessor{}, mvcc.StoreConfig{})
	defer st.Close()
	hst := mvcc.NewHashStorage(zap.NewNop(), st)

	h, _, err := hst.HashByRev(rev)
	if err != nil {
		return HashKV{}, err
	}
	return HashKV{
		Hash:            h.Hash,
		HashRevision:    h.Revision,
		CompactRevision: h.CompactRevision,
	}, nil
}

func copyDatabaseToTemp(dbPath string) (string, error) {
	src, err := bolt.Open(dbPath, 0o400, &bolt.Options{ReadOnly: true, Timeout: FlockTimeout})
	if err != nil {
		return "", fmt.Errorf("failed to open database %q: %w", dbPath, err)
	}
	defer src.Close()

	tempDB, err := os.CreateTemp("", "etcdutl-hashkv-*")
	if err != nil {
		return "", fmt.Errorf("failed to create temporary database copy: %w", err)
	}
	tempDBPath := tempDB.Name()

	err = src.View(func(tx *bolt.Tx) error {
		_, werr := tx.WriteTo(tempDB)
		return werr
	})
	if cerr := tempDB.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tempDBPath)
		return "", fmt.Errorf("failed to copy database to temporary file: %w", err)
	}
	return tempDBPath, nil
}
