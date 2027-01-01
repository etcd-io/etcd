// Copyright 2015 The etcd Authors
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

package rafthttp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"go.etcd.io/raft/v3/raftpb"
)

func TestMessage(t *testing.T) {
	// Lower readBytesLimit to make test pass in restricted resources environment
	originalLimit := readBytesLimit
	readBytesLimit = 1000
	defer func() {
		readBytesLimit = originalLimit
	}()
	tests := []struct {
		msg       *raftpb.Message
		encodeErr error
		decodeErr error
	}{
		{
			&raftpb.Message{
				Type:    raftpb.MsgApp.Enum(),
				From:    new(uint64(1)),
				To:      new(uint64(2)),
				Term:    new(uint64(1)),
				LogTerm: new(uint64(1)),
				Index:   new(uint64(3)),
				Entries: []*raftpb.Entry{{Term: new(uint64(1)), Index: new(uint64(4))}},
			},
			nil,
			nil,
		},
		{
			&raftpb.Message{
				Type: raftpb.MsgProp.Enum(),
				From: new(uint64(1)),
				To:   new(uint64(2)),
				Entries: []*raftpb.Entry{
					{Data: []byte("some data")},
					{Data: []byte("some data")},
					{Data: []byte("some data")},
				},
			},
			nil,
			nil,
		},
		{
			&raftpb.Message{
				Type: raftpb.MsgProp.Enum(),
				From: new(uint64(1)),
				To:   new(uint64(2)),
				Entries: []*raftpb.Entry{
					{Data: bytes.Repeat([]byte("a"), int(readBytesLimit+10))},
				},
			},
			nil,
			ErrExceedSizeLimit,
		},
	}
	for i, tt := range tests {
		b := &bytes.Buffer{}
		enc := &messageEncoder{w: b}
		if err := enc.encode(tt.msg); !errors.Is(err, tt.encodeErr) {
			t.Errorf("#%d: encode message error expected %v, got %v", i, tt.encodeErr, err)
			continue
		}
		dec := &messageDecoder{r: b}
		m, err := dec.decode()
		if !errors.Is(err, tt.decodeErr) {
			t.Errorf("#%d: decode message error expected %v, got %v", i, tt.decodeErr, err)
			continue
		}
		if err == nil {
			if !proto.Equal(m, tt.msg) {
				t.Errorf("#%d: message = %+v, want %+v", i, m, tt.msg)
			}
		}
	}
}

// shortBody is a request body that declares a message length and then ends.
// It fails the read when the decoder asks for a buffer larger than maxBuffer,
// which is what allocating the declared length up front looks like.
type shortBody struct {
	head      []byte
	maxBuffer int
}

func (b *shortBody) Read(p []byte) (int, error) {
	if len(p) > b.maxBuffer {
		return 0, fmt.Errorf("read buffer of %d bytes, want at most %d", len(p), b.maxBuffer)
	}
	if len(b.head) == 0 {
		return 0, io.EOF
	}
	n := copy(p, b.head)
	b.head = b.head[n:]
	return n, nil
}

func TestDecodeLimitReadsWithoutAllocatingDeclaredLength(t *testing.T) {
	const declared = 8 * 1024 * 1024
	var head bytes.Buffer
	require.NoError(t, binary.Write(&head, binary.BigEndian, uint64(declared)))
	head.Write(make([]byte, 10))

	dec := &messageDecoder{r: &shortBody{head: head.Bytes(), maxBuffer: 64 * 1024}}
	_, err := dec.decodeLimit(2 * declared)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
}

func TestDecodeLimitRejectsLengthAboveLimit(t *testing.T) {
	var head bytes.Buffer
	require.NoError(t, binary.Write(&head, binary.BigEndian, uint64(1024)))

	dec := &messageDecoder{r: &head}
	_, err := dec.decodeLimit(512)
	require.ErrorIs(t, err, ErrExceedSizeLimit)
}

func TestDecodeLimitLargeMessage(t *testing.T) {
	m := &raftpb.Message{
		Type: raftpb.MsgSnap.Enum(),
		From: new(uint64(1)),
		To:   new(uint64(2)),
		Snapshot: &raftpb.Snapshot{
			Data: bytes.Repeat([]byte("a"), 2*1024*1024+1),
		},
	}
	var b bytes.Buffer
	require.NoError(t, (&messageEncoder{w: &b}).encode(m))

	got, err := (&messageDecoder{r: &b}).decodeLimit(readBytesLimit)
	require.NoError(t, err)
	require.True(t, proto.Equal(m, got))
}
