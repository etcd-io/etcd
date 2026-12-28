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

package embed

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestLoggingNonBlockFileSink checks that the opt-in nonblock sink writes to a
// regular file and keeps the configured log output usable.
func TestLoggingNonBlockFileSink(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "etcd.log")
	cfg := NewConfig()
	cfg.Logger = "zap"
	cfg.LogOutputs = []string{"nonblock:" + logPath + "?timeout=100ms"}
	require.NoError(t, cfg.setupLogging())
	lg := cfg.GetLogger()
	require.NotNil(t, lg)
	lg.Info("nonblock-file", zap.String("field", "value"))
	require.NoError(t, lg.Sync())
	data, err := os.ReadFile(logPath)
	require.NoError(t, err)
	require.Contains(t, string(data), "nonblock-file")
}

// TestLoggingNonBlockPipeDoesNotBlock reproduces #22326 in miniature: the
// reader of the log pipe stops draining and the pipe fills up. Logging must
// not block the caller once the nonblock sink is configured.
func TestLoggingNonBlockPipeDoesNotBlock(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "etcd.fifo")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	reader, err := os.OpenFile(fifo, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	defer reader.Close()
	filler, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	require.NoError(t, err)
	defer filler.Close()

	// Use raw syscall I/O on the nonblocking fifo so Go's os.File poller does
	// not wait for the reader (which intentionally never drains).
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

	cfg := NewConfig()
	cfg.Logger = "zap"
	cfg.LogOutputs = []string{"nonblock:" + fifo + "?timeout=25ms"}
	require.NoError(t, cfg.setupLogging())
	lg := cfg.GetLogger()
	require.NotNil(t, lg)

	start := time.Now()
	lg.Info("blocked", zap.String("payload", strings.Repeat("y", 4096)))
	require.Lessf(t, time.Since(start), 2*time.Second, "logging blocked on a full pipe")

	// Once the pipe is drained, logging works again.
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
	lg.Info("after-drain", zap.String("field", "value"))
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		n, rerr := syscall.Read(readerFD, buf)
		if n > 0 && strings.Contains(string(buf[:n]), "after-drain") {
			return
		}
		if rerr != nil {
			require.ErrorIs(t, rerr, syscall.EAGAIN)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("log entry was not written after draining the fifo")
}
