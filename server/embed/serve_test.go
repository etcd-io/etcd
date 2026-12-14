// Copyright 2017 The etcd Authors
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

package embed

import (
	"context"
	"fmt"
	"io/ioutil"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/server/v3/auth"
)

// TestStartEtcdWrongToken ensures that StartEtcd with wrong configs returns with error.
func TestStartEtcdWrongToken(t *testing.T) {
	tdir, err := ioutil.TempDir(t.TempDir(), "token-test")

	if err != nil {
		t.Fatal(err)
	}

	cfg := NewConfig()

	// Similar to function in integration/embed/embed_test.go for setting up Config.
	urls := newEmbedURLs(2)
	curls := []url.URL{urls[0]}
	purls := []url.URL{urls[1]}
	cfg.ListenClientUrls, cfg.AdvertiseClientUrls = curls, curls
	cfg.ListenPeerUrls, cfg.AdvertisePeerUrls = purls, purls
	cfg.InitialCluster = ""
	for i := range purls {
		cfg.InitialCluster += ",default=" + purls[i].String()
	}
	cfg.InitialCluster = cfg.InitialCluster[1:]
	cfg.Dir = tdir
	cfg.AuthToken = "wrong-token"

	if _, err = StartEtcd(cfg); err != auth.ErrInvalidAuthOpts {
		t.Fatalf("expected %v, got %v", auth.ErrInvalidAuthOpts, err)
	}
}

func newEmbedURLs(n int) (urls []url.URL) {
	scheme := "unix"
	for i := 0; i < n; i++ {
		u, _ := url.Parse(fmt.Sprintf("%s://localhost:%d%06d", scheme, os.Getpid(), i))
		urls = append(urls, *u)
	}
	return urls
}

type mockKVServer struct {
	pb.UnimplementedKVServer
	mdC chan metadata.MD
}

func (s *mockKVServer) Range(ctx context.Context, _ *pb.RangeRequest) (*pb.RangeResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	s.mdC <- md
	return &pb.RangeResponse{}, nil
}

// TestGatewayMarksRequests ensures every request through the gRPC gateway
// carries the gateway mark, even if the caller sends no Accept header.
// The auth layer relies on this mark to ignore the gateway's own certificate CN.
func TestGatewayMarksRequests(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	kv := &mockKVServer{mdC: make(chan metadata.MD, 1)}
	gs := grpc.NewServer()
	pb.RegisterKVServer(gs, kv)
	go gs.Serve(ln)
	t.Cleanup(gs.Stop)

	sctx := newServeCtx(nil)
	gwmux, err := sctx.registerGateway(func(context.Context) (*grpc.ClientConn, error) {
		return grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		sctx.cancel()
		sctx.wg.Wait()
	})

	tcs := []struct {
		name   string
		accept string
	}{
		{name: "no Accept header"},
		{name: "with Accept header", accept: "application/json"},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v3/kv/range", strings.NewReader(`{"key":"Zm9v"}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.accept != "" {
				req.Header.Set("Accept", tc.accept)
			}
			rec := httptest.NewRecorder()
			gwmux.ServeHTTP(rec, req)
			require.Equalf(t, http.StatusOK, rec.Code, "unexpected response: %s", rec.Body.String())

			md := <-kv.mdC
			require.NotEmptyf(t, md.Get("grpcgateway-accept"), "gateway mark is missing, got metadata %v", md)
		})
	}
}
