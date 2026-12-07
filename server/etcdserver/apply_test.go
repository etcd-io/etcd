package etcdserver

import (
	"context"
	"crypto/sha256"
	"github.com/stretchr/testify/require"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	"go.etcd.io/etcd/server/v3/lease"
	"go.etcd.io/etcd/server/v3/mvcc"
	betesting "go.etcd.io/etcd/server/v3/mvcc/backend/testing"
)

func TestReadonlyTxnError(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	defer betesting.Close(t, b)
	s := mvcc.New(zap.NewExample(), b, &lease.FakeLessor{}, mvcc.StoreConfig{})
	defer s.Close()

	// setup minimal server to get access to applier
	srv := &EtcdServer{lgMu: new(sync.RWMutex), lg: zap.NewExample(), r: *newRaftNode(raftNodeConfig{lg: zap.NewExample(), Node: newNodeRecorder()})}
	srv.kv = s
	srv.be = b

	a := srv.newApplierV3Backend()

	// setup cancelled context
	ctx, cancel := context.WithCancel(context.TODO())
	cancel()

	// put some data to prevent early termination in rangeKeys
	// we are expecting failure on cancelled context check
	s.Put([]byte("foo"), []byte("bar"), lease.NoLease)

	txn := &pb.TxnRequest{
		Success: []*pb.RequestOp{
			{
				Request: &pb.RequestOp_RequestRange{
					RequestRange: &pb.RangeRequest{
						Key: []byte("foo"),
					},
				},
			},
		},
	}

	_, _, err := a.Txn(ctx, txn)
	if err == nil || !strings.Contains(err.Error(), "applyTxn: failed Range: rangeKeys: context cancelled: context canceled") {
		t.Fatalf("Expected context canceled error, got %v", err)
	}
}

func TestWriteTxnPanic(t *testing.T) {
	b, bePath := betesting.NewDefaultTmpBackend(t)
	s := mvcc.New(zap.NewExample(), b, &lease.FakeLessor{}, mvcc.StoreConfig{})
	defer s.Close()

	// setup minimal server to get access to applier
	srv := &EtcdServer{lgMu: new(sync.RWMutex), lg: zap.NewExample(), r: *newRaftNode(raftNodeConfig{lg: zap.NewExample(), Node: newNodeRecorder()})}
	srv.kv = s
	srv.be = b

	a := srv.newApplierV3Backend()

	// setup cancelled context
	ctx, cancel := context.WithCancel(context.TODO())
	cancel()

	// write txn that puts some data and then fails in range due to cancelled context
	txn := &pb.TxnRequest{
		Success: []*pb.RequestOp{
			{
				Request: &pb.RequestOp_RequestPut{
					RequestPut: &pb.PutRequest{
						Key:   []byte("foo"),
						Value: []byte("bar"),
					},
				},
			},
			{
				Request: &pb.RequestOp_RequestRange{
					RequestRange: &pb.RangeRequest{
						Key: []byte("foo"),
					},
				},
			},
		},
	}

	// compute DB file hash before applying the txn
	dbHashBefore, err := computeFileHash(bePath)
	require.NoErrorf(t, err, "failed to compute DB file hash before txn")

	// we verify the following properties below:
	// 1. server panics after a write txn aply fails (invariant: server should never try to move on from a failed write)
	// 2. no writes from the txn are applied to the backend (invariant: failed write should have no side-effect on DB state besides panic)
	assert.Panics(t, func() { a.Txn(ctx, txn) }, "Expected panic in Txn with writes")
	dbHashAfter, err := computeFileHash(bePath)
	require.NoErrorf(t, err, "failed to compute DB file hash after txn")
	require.Equalf(t, dbHashBefore, dbHashAfter, "mismatch in DB hash before and after failed write txn")
}

func computeFileHash(filePath string) (string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer file.Close()

	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return "", err
	}
	return string(h.Sum(nil)), nil
}

func TestMkGteRange(t *testing.T) {
	tests := []struct {
		name     string
		rangeEnd []byte
		want     []byte
		wantNil  bool
	}{
		{name: "nil is a single key", rangeEnd: nil, wantNil: true},
		{name: "empty non-nil is a single key", rangeEnd: []byte{}, wantNil: true},
		{name: "zero byte is a >= range", rangeEnd: []byte{0}, want: []byte{}},
		{name: "regular range end is unchanged", rangeEnd: []byte("zoo"), want: []byte("zoo")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mkGteRange(tt.rangeEnd)
			if tt.wantNil {
				require.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			require.Equal(t, tt.want, got)
		})
	}
}

// TestEmptyRangeEndIsSingleKey ensures that a zero-length but non-nil range end
// is treated as a single key, the same as a nil range end, instead of being
// served as an open-ended range. A hand-crafted request can carry such a value
// on branches whose protobuf decoder keeps a present-but-empty field as []byte{},
// and an in-process caller can pass one on any branch.
func TestEmptyRangeEndIsSingleKey(t *testing.T) {
	b, _ := betesting.NewDefaultTmpBackend(t)
	defer betesting.Close(t, b)
	s := mvcc.New(zap.NewExample(), b, &lease.FakeLessor{}, mvcc.StoreConfig{})
	defer s.Close()

	// setup minimal server to get access to applier
	srv := &EtcdServer{lgMu: new(sync.RWMutex), lg: zap.NewExample(), r: *newRaftNode(raftNodeConfig{lg: zap.NewExample(), Node: newNodeRecorder()})}
	srv.kv = s
	srv.be = b
	a := srv.newApplierV3Backend()

	// each key's value is its own name so a Compare can tell a single key
	// from a range
	for _, k := range []string{"foo", "goo", "zoo"} {
		s.Put([]byte(k), []byte(k), lease.NoLease)
	}
	ctx := context.TODO()

	t.Run("Range", func(t *testing.T) {
		resp, err := a.Range(ctx, nil, &pb.RangeRequest{Key: []byte("foo"), RangeEnd: []byte{}})
		require.NoError(t, err)
		require.Len(t, resp.Kvs, 1)
		require.Equal(t, "foo", string(resp.Kvs[0].Key))
	})

	t.Run("Txn", func(t *testing.T) {
		req := &pb.TxnRequest{
			Success: []*pb.RequestOp{
				{
					Request: &pb.RequestOp_RequestRange{
						RequestRange: &pb.RangeRequest{Key: []byte("foo"), RangeEnd: []byte{}},
					},
				},
			},
		}
		resp, _, err := a.Txn(ctx, req)
		require.NoError(t, err)
		require.Len(t, resp.Responses, 1)
		kvs := resp.Responses[0].GetResponseRange().Kvs
		require.Len(t, kvs, 1)
		require.Equal(t, "foo", string(kvs[0].Key))
	})

	t.Run("Compare", func(t *testing.T) {
		// "foo" == "foo" holds for a single key. If the empty range end were
		// served as an open-ended range, "goo" and "zoo" would be compared
		// too and the comparison would fail.
		req := &pb.TxnRequest{
			Compare: []*pb.Compare{
				{
					Key:         []byte("foo"),
					RangeEnd:    []byte{},
					Target:      pb.Compare_VALUE,
					Result:      pb.Compare_EQUAL,
					TargetUnion: &pb.Compare_Value{Value: []byte("foo")},
				},
			},
		}
		resp, _, err := a.Txn(ctx, req)
		require.NoError(t, err)
		require.True(t, resp.Succeeded)
	})

	// Keep this last: it deletes "foo".
	t.Run("DeleteRange", func(t *testing.T) {
		resp, err := a.DeleteRange(nil, &pb.DeleteRangeRequest{Key: []byte("foo"), RangeEnd: []byte{}})
		require.NoError(t, err)
		require.Equal(t, int64(1), resp.Deleted)

		rresp, err := a.Range(ctx, nil, &pb.RangeRequest{Key: []byte("goo"), RangeEnd: []byte("zzz")})
		require.NoError(t, err)
		require.Len(t, rresp.Kvs, 2)
	})
}
