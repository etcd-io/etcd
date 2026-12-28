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

//go:build linux

package wal

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap/zaptest"

	"go.etcd.io/etcd/server/v3/storage/wal/walpb"
	"go.etcd.io/raft/v3/raftpb"
)

const tmpfsMagic = 0x01021994

// TestOpenReadsFromDisk ensures that Open leaves no page of the WAL in the page
// cache, so that ReadAll returns what is on the disk. After a failed write the
// two differ.
func TestOpenReadsFromDisk(t *testing.T) {
	p := t.TempDir()
	var fs syscall.Statfs_t
	require.NoError(t, syscall.Statfs(p, &fs))
	if fs.Type == tmpfsMagic {
		t.Skip("tmpfs files live in the page cache")
	}

	w, err := Create(zaptest.NewLogger(t), p, nil)
	require.NoError(t, err)
	require.NoError(t, w.Save(&raftpb.HardState{}, []*raftpb.Entry{{Index: new(uint64(1)), Data: make([]byte, 5*walPageBytes)}}))
	require.NoError(t, w.Close())
	name := filepath.Join(p, walName(0, 0))
	require.NotZero(t, residentPages(t, name))

	w, err = Open(zaptest.NewLogger(t), p, &walpb.Snapshot{})
	require.NoError(t, err)
	defer w.Close()
	require.Zero(t, residentPages(t, name))

	_, _, ents, err := w.ReadAll()
	require.NoError(t, err)
	require.Len(t, ents, 1)
}

func residentPages(t *testing.T, name string) (n int) {
	f, err := os.Open(name)
	require.NoError(t, err)
	defer f.Close()
	fi, err := f.Stat()
	require.NoError(t, err)
	data, err := syscall.Mmap(int(f.Fd()), 0, int(fi.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	require.NoError(t, err)
	defer syscall.Munmap(data)
	pageSize := os.Getpagesize()
	vec := make([]byte, (len(data)+pageSize-1)/pageSize)
	_, _, errno := syscall.Syscall(syscall.SYS_MINCORE, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)), uintptr(unsafe.Pointer(&vec[0])))
	require.Zero(t, errno)
	for _, v := range vec {
		n += int(v & 1)
	}
	return n
}
