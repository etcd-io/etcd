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

package adapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"google.golang.org/grpc/metadata"
)

// TestPipeStream_HandlerSuccessReturnsEOF verifies that when a server-streaming
// handler completes successfully (returns nil), the client receives io.EOF from
// RecvMsg. This matches the gRPC ClientStream contract:
//
//	"It returns io.EOF when the stream completes successfully."
//	https://github.com/grpc/grpc-go/blob/v1.80.0/stream.go#L139-L147
func TestPipeStream_HandlerSuccessReturnsEOF(t *testing.T) {
	cs := newPipeStream(context.Background(), func(ss chanServerStream) error {
		done := make(chan struct{})
		go func() {
			defer close(done)
			ss.SendMsg("msg1") //nolint:staticcheck
			ss.SendMsg("msg2") //nolint:staticcheck
		}()
		<-done
		return nil
	})

	for _, want := range []string{"msg1", "msg2"} {
		var v any
		if err := cs.RecvMsg(&v); err != nil { //nolint:staticcheck
			t.Fatalf("RecvMsg() = %v, want nil", err)
		}
		if v != want {
			t.Fatalf("RecvMsg() got %v, want %s", v, want)
		}
	}

	var v any
	if err := cs.RecvMsg(&v); !errors.Is(err, io.EOF) { //nolint:staticcheck
		t.Fatalf("RecvMsg() = %v, want io.EOF (per gRPC ClientStream contract)", err)
	}
}

// TestPipeStream_HandlerErrorPropagated verifies that when a handler returns a
// non-nil error, the client receives that exact error from RecvMsg.
func TestPipeStream_HandlerErrorPropagated(t *testing.T) {
	handlerErr := errors.New("handler failed")
	cs := newPipeStream(context.Background(), func(ss chanServerStream) error {
		done := make(chan struct{})
		go func() {
			defer close(done)
			ss.SendMsg("partial") //nolint:staticcheck
		}()
		<-done
		return handlerErr
	})

	var v any
	if err := cs.RecvMsg(&v); err != nil { //nolint:staticcheck
		t.Fatalf("RecvMsg() = %v, want nil", err)
	}
	if v != "partial" {
		t.Fatalf("RecvMsg() got %v, want partial", v)
	}

	if err := cs.RecvMsg(&v); !errors.Is(err, handlerErr) { //nolint:staticcheck
		t.Fatalf("RecvMsg() = %v, want %v", err, handlerErr)
	}
}

func TestPipeStream_Metadata(t *testing.T) {
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs("key", "value"))
	cs := newPipeStream(ctx, func(ss chanServerStream) error {
		incoming, ok := metadata.FromIncomingContext(ss.Context())
		if !ok {
			return errors.New("missing incoming metadata")
		}
		if got := incoming.Get("key"); len(got) != 1 || got[0] != "value" {
			return fmt.Errorf("unexpected incoming metadata: %v", incoming)
		}
		outgoing, _ := metadata.FromOutgoingContext(ss.Context())
		if len(outgoing) != 0 {
			return fmt.Errorf("unexpected outgoing metadata: %v", outgoing)
		}
		return nil
	})

	var v any
	if err := cs.RecvMsg(&v); !errors.Is(err, io.EOF) { //nolint:staticcheck
		t.Fatalf("RecvMsg() = %v, want io.EOF", err)
	}
}
