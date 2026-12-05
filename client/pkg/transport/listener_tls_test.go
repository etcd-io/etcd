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

package transport

import (
	"crypto/tls"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingListener returns err from the first failures calls to Accept and
// then hands over to the wrapped listener.
type failingListener struct {
	net.Listener

	mu       sync.Mutex
	failures int
	err      error
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if l.failures > 0 {
		l.failures--
		l.mu.Unlock()
		return nil, l.err
	}
	l.mu.Unlock()
	return l.Listener.Accept()
}

// TestTLSListenerAcceptAfterAcceptError checks that a failed Accept on the
// underlying listener, such as EMFILE when the process is out of file
// descriptors, does not stop the TLS listener. See
// https://github.com/etcd-io/etcd/issues/20165.
func TestTLSListenerAcceptAfterAcceptError(t *testing.T) {
	tlsInfo, err := createSelfCert(t)
	require.NoError(t, err)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	fl := &failingListener{
		Listener: ln,
		failures: 3,
		err:      &net.OpError{Op: "accept", Net: "tcp", Addr: ln.Addr(), Err: errors.New("too many open files")},
	}
	tln, err := NewTLSListener(fl, tlsInfo)
	require.NoError(t, err)

	type acceptResult struct {
		conn net.Conn
		err  error
	}
	accepted := make(chan acceptResult, 1)
	go func() {
		conn, aerr := tln.Accept()
		accepted <- acceptResult{conn, aerr}
	}()

	dialer := &net.Dialer{Timeout: 5 * time.Second}
	cli, err := tls.DialWithDialer(dialer, "tcp", ln.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	require.NoError(t, err)
	defer cli.Close()

	select {
	case res := <-accepted:
		require.NoError(t, res.err)
		res.conn.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("TLS listener did not accept a connection after the underlying Accept failed")
	}

	require.NoError(t, tln.Close())
	_, err = tln.Accept()
	assert.ErrorIs(t, err, net.ErrClosed)
}

func TestNextAcceptRetryDelay(t *testing.T) {
	tests := []struct {
		prev time.Duration
		want time.Duration
	}{
		{prev: 0, want: minAcceptRetryDelay},
		{prev: minAcceptRetryDelay, want: 2 * minAcceptRetryDelay},
		{prev: 600 * time.Millisecond, want: maxAcceptRetryDelay},
		{prev: maxAcceptRetryDelay, want: maxAcceptRetryDelay},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, nextAcceptRetryDelay(tt.prev))
	}
}
