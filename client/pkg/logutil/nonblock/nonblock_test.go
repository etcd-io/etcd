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

//go:build !windows && !plan9

package nonblock

import (
	"bytes"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNewSinkInvalid(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{name: "wrong scheme", raw: "file:///tmp/etcd.log"},
		{name: "missing path", raw: "nonblock:"},
		{name: "bad timeout", raw: "nonblock:/tmp/etcd.log?timeout=abc"},
		{name: "zero timeout", raw: "nonblock:/tmp/etcd.log?timeout=0s"},
		{name: "negative timeout", raw: "nonblock:/tmp/etcd.log?timeout=-1s"},
		{name: "bad warn", raw: "nonblock:/tmp/etcd.log?warn=maybe"},
		{name: "bad must", raw: "nonblock:/tmp/etcd.log?must=maybe"},
		{name: "bad mode", raw: "nonblock:/tmp/etcd.log?mode=nope"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := url.Parse(tt.raw)
			require.NoError(t, err)
			_, err = NewSink(u)
			require.Error(t, err)
		})
	}
	_, err := NewSink(nil)
	require.Error(t, err)
}

func TestNewSinkFileWriteSyncClose(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "etcd.log")
	u, err := url.Parse("nonblock:" + logPath + "?timeout=100ms&mode=0600")
	require.NoError(t, err)
	sink, err := NewSink(u)
	require.NoError(t, err)

	n, err := sink.Write([]byte("hello\n"))
	require.NoError(t, err)
	require.Equal(t, len("hello\n"), n)
	require.NoError(t, sink.Sync())
	require.NoError(t, sink.Close())

	info, err := os.Stat(logPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Equal(t, "hello\n", string(data))
}

func TestWriteDropsOnFullFifoAndRecovers(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "etcd.fifo")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	reader, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	defer reader.Close()
	filler, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	defer filler.Close()

	fillerFD := int(filler.Fd())
	readerFD := int(reader.Fd())
	chunk := bytes.Repeat([]byte("x"), 4096)
	for i := 0; i < 10000; i++ {
		_, werr := syscall.Write(fillerFD, chunk)
		if werr == nil {
			continue
		}
		require.ErrorIsf(t, werr, syscall.EAGAIN, "fill fifo")
		break
	}

	u, err := url.Parse("nonblock:" + fifo + "?timeout=25ms&warn=true")
	require.NoError(t, err)
	sink, err := NewSink(u)
	require.NoError(t, err)
	defer sink.Close()

	start := time.Now()
	n, err := sink.Write([]byte("dropped\n"))
	require.NoError(t, err)
	require.Equal(t, len("dropped\n"), n)
	require.Lessf(t, time.Since(start), 2*time.Second, "Write blocked on a full fifo")

	buf := make([]byte, len(chunk))
	for {
		rn, rerr := syscall.Read(readerFD, buf)
		if rerr == nil && rn > 0 {
			continue
		}
		if errors.Is(rerr, syscall.EAGAIN) {
			break
		}
		require.ErrorIs(t, rerr, syscall.EINTR)
	}

	n, err = sink.Write([]byte("recovered\n"))
	require.NoError(t, err)
	require.Equal(t, len("recovered\n"), n)
	var out strings.Builder
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rn, rerr := syscall.Read(readerFD, buf)
		if rn > 0 {
			out.Write(buf[:rn])
			if strings.Contains(out.String(), "recovered") &&
				strings.Contains(out.String(), "Sink dropped 1 writes") {
				return
			}
		}
		if rerr != nil {
			require.ErrorIs(t, rerr, syscall.EAGAIN)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected recovered write and drop warning, got %q", out.String())
}
