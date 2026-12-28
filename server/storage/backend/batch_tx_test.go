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

package backend_test

import (
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	bolt "go.etcd.io/bbolt"
	"go.etcd.io/etcd/server/v3/storage/backend"
	betesting "go.etcd.io/etcd/server/v3/storage/backend/testing"
	"go.etcd.io/etcd/server/v3/storage/schema"
)

func TestBatchTxPut(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()

	tx.Lock()

	// create bucket
	tx.UnsafeCreateBucket(schema.Test)

	// put
	v := []byte("bar")
	tx.UnsafePut(schema.Test, []byte("foo"), v)

	tx.Unlock()

	// check put result before and after tx is committed
	for k := 0; k < 2; k++ {
		tx.Lock()
		_, gv := tx.UnsafeRange(schema.Test, []byte("foo"), nil, 0)
		tx.Unlock()
		if !reflect.DeepEqual(gv[0], v) {
			t.Errorf("v = %s, want %s", gv[0], v)
		}
		tx.Commit()
	}
}

func TestBatchTxRange(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	defer tx.Unlock()

	tx.UnsafeCreateBucket(schema.Test)
	// put keys
	allKeys := [][]byte{[]byte("foo"), []byte("foo1"), []byte("foo2")}
	allVals := [][]byte{[]byte("bar"), []byte("bar1"), []byte("bar2")}
	for i := range allKeys {
		tx.UnsafePut(schema.Test, allKeys[i], allVals[i])
	}

	tests := []struct {
		key    []byte
		endKey []byte
		limit  int64

		wkeys [][]byte
		wvals [][]byte
	}{
		// single key
		{
			[]byte("foo"), nil, 0,
			allKeys[:1], allVals[:1],
		},
		// single key, bad
		{
			[]byte("doo"), nil, 0,
			nil, nil,
		},
		// key range
		{
			[]byte("foo"), []byte("foo1"), 0,
			allKeys[:1], allVals[:1],
		},
		// key range, get all keys
		{
			[]byte("foo"), []byte("foo3"), 0,
			allKeys, allVals,
		},
		// key range, bad
		{
			[]byte("goo"), []byte("goo3"), 0,
			nil, nil,
		},
		// key range with effective limit
		{
			[]byte("foo"), []byte("foo3"), 1,
			allKeys[:1], allVals[:1],
		},
		// key range with limit
		{
			[]byte("foo"), []byte("foo3"), 4,
			allKeys, allVals,
		},
	}
	for i, tt := range tests {
		keys, vals := tx.UnsafeRange(schema.Test, tt.key, tt.endKey, tt.limit)
		if !reflect.DeepEqual(keys, tt.wkeys) {
			t.Errorf("#%d: keys = %+v, want %+v", i, keys, tt.wkeys)
		}
		if !reflect.DeepEqual(vals, tt.wvals) {
			t.Errorf("#%d: vals = %+v, want %+v", i, vals, tt.wvals)
		}
	}
}

func TestBatchTxDelete(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()

	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))

	tx.UnsafeDelete(schema.Test, []byte("foo"))

	tx.Unlock()

	// check put result before and after tx is committed
	for k := 0; k < 2; k++ {
		tx.Lock()
		ks, _ := tx.UnsafeRange(schema.Test, []byte("foo"), nil, 0)
		tx.Unlock()
		if len(ks) != 0 {
			t.Errorf("keys on foo = %v, want nil", ks)
		}
		tx.Commit()
	}
}

func TestBatchTxCommit(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.Unlock()

	tx.Commit()

	// check whether put happens via db view
	backend.DbFromBackendForTest(b).View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(schema.Test.Name())
		if bucket == nil {
			t.Errorf("bucket test does not exit")
			return nil
		}
		v := bucket.Get([]byte("foo"))
		if v == nil {
			t.Errorf("foo key failed to written in backend")
		}
		return nil
	})
}

func TestBatchTxBatchLimitCommit(t *testing.T) {
	// start backend with batch limit 1 so one write can
	// trigger a commit
	b, _ := betesting.NewTmpBackend(t, time.Hour, 1)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.Unlock()

	// batch limit commit should have been triggered
	// check whether put happens via db view
	backend.DbFromBackendForTest(b).View(func(tx *bolt.Tx) error {
		bucket := tx.Bucket(schema.Test.Name())
		if bucket == nil {
			t.Errorf("bucket test does not exit")
			return nil
		}
		v := bucket.Get([]byte("foo"))
		if v == nil {
			t.Errorf("foo key failed to written in backend")
		}
		return nil
	})
}

func TestRangeAfterDeleteBucketMatch(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()

	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.Unlock()
	tx.Commit()

	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo")}, [][]byte{[]byte("bar")})

	tx.Lock()
	tx.UnsafeDeleteBucket(schema.Test)
	tx.Unlock()

	checkForEach(t, b.BatchTx(), b.ReadTx(), nil, nil)
}

func TestRangeAfterDeleteMatch(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()

	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.Unlock()
	tx.Commit()

	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo")}, [][]byte{[]byte("bar")})

	tx.Lock()
	tx.UnsafeDelete(schema.Test, []byte("foo"))
	tx.Unlock()

	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkForEach(t, b.BatchTx(), b.ReadTx(), nil, nil)
}

func TestRangeAfterUnorderedKeyWriteMatch(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()

	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo5"), []byte("bar5"))
	tx.UnsafePut(schema.Test, []byte("foo2"), []byte("bar2"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("bar1"))
	tx.UnsafePut(schema.Test, []byte("foo3"), []byte("bar3"))
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.UnsafePut(schema.Test, []byte("foo4"), []byte("bar4"))
	tx.Unlock()

	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 1)
}

func TestRangeAfterAlternatingBucketWriteMatch(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()

	tx.Lock()
	tx.UnsafeCreateBucket(schema.Key)
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafeSeqPut(schema.Key, []byte("key1"), []byte("val1"))
	tx.Unlock()

	tx.Lock()
	tx.UnsafeSeqPut(schema.Key, []byte("key2"), []byte("val2"))
	tx.Unlock()
	tx.Commit()
	// only in the 2nd commit the schema.Key key is removed from the readBuffer.buckets.
	// This makes sure to test the case when an empty writeBuffer.bucket
	// is used to replace the read buffer bucket.
	tx.Commit()

	tx.Lock()
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.Unlock()
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Key, []byte("key"), []byte("key5"), 100)
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), []byte("foo3"), 1)
}

func TestRangeAfterOverwriteMatch(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()

	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar2"))
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar0"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("bar10"))
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar1"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("bar11"))
	tx.Unlock()

	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), []byte("foo3"), 1)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo"), []byte("foo1")}, [][]byte{[]byte("bar1"), []byte("bar11")})
}

func TestRangeAfterDeleteThenPutMatch(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("old"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("keep"))
	tx.Unlock()
	tx.Commit()

	tx.Lock()
	tx.UnsafeDelete(schema.Test, []byte("foo"))
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("new"))
	tx.Unlock()

	// Read the read tx before touching the batch tx again: another
	// Lock/Unlock pair would trigger a second writeback and mask duplicate
	// entries left in the read buffer.
	ks, vs := readSingleKey(t, b.ReadTx(), schema.Test, []byte("foo"))
	if string(ks) != "foo" || string(vs) != "new" {
		t.Fatalf("read tx got %q=%q, want foo=new", ks, vs)
	}

	// The put after the delete wins in both the writable tx and the read buffer.
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)

	// A concurrent read tx takes a snapshot of the same read buffer.
	rtx := b.ConcurrentReadTx()
	rtx.RLock()
	cks, cvs := rtx.UnsafeRange(schema.Test, []byte("foo"), nil, 0)
	rtx.RUnlock()
	if len(cks) != 1 || string(cks[0]) != "foo" || string(cvs[0]) != "new" {
		t.Fatalf("concurrent read tx got keys=%q vals=%q, want foo=new", cks, cvs)
	}

	tx.Commit()
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo"), []byte("foo1")}, [][]byte{[]byte("new"), []byte("keep")})

	// A put followed by a delete of the same key in one batch must hide the
	// key in both range and forEach reads, even before the next commit.
	tx.Lock()
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("temp"))
	tx.UnsafeDelete(schema.Test, []byte("foo1"))
	tx.Unlock()

	if ks, vs := readSingleKey(t, b.ReadTx(), schema.Test, []byte("foo1")); len(ks) != 0 || len(vs) != 0 {
		t.Fatalf("read tx got %q=%q for put-then-delete key, want none", ks, vs)
	}
	rtx2 := b.ReadTx()
	rtx2.RLock()
	var keys [][]byte
	err := rtx2.UnsafeForEach(schema.Test, func(k, v []byte) error {
		keys = append(keys, append([]byte(nil), k...))
		return nil
	})
	rtx2.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || string(keys[0]) != "foo" {
		t.Fatalf("read tx ForEach keys = %q, want [foo]", keys)
	}
}

func TestBufferedDeleteVisibility(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("bar1"))
	tx.Unlock()
	tx.Commit()

	before := backend.CommitsForTest(b)
	tx.Lock()
	tx.UnsafeDelete(schema.Test, []byte("foo"))
	tx.Unlock()
	if got := backend.CommitsForTest(b); got != before {
		t.Fatalf("buffered delete forced a commit: commits = %d, want %d", got, before)
	}

	// Read tx sees the tombstone even before the commit lands in bolt.
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), []byte("foo3"), 1)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo1")}, [][]byte{[]byte("bar1")})

	rtx := b.ConcurrentReadTx()
	rtx.RLock()
	ks, _ := rtx.UnsafeRange(schema.Test, []byte("foo"), nil, 0)
	rks, _ := rtx.UnsafeRange(schema.Test, []byte("foo"), []byte("foo3"), 1)
	var forEachKeys [][]byte
	_ = rtx.UnsafeForEach(schema.Test, func(k, v []byte) error {
		forEachKeys = append(forEachKeys, append([]byte(nil), k...))
		return nil
	})
	rtx.RUnlock()
	if len(ks) != 0 {
		t.Fatalf("concurrent read tx keys = %q, want none", ks)
	}
	if len(rks) != 1 || string(rks[0]) != "foo1" {
		t.Fatalf("concurrent read tx range keys = %q, want [foo1]", rks)
	}
	if len(forEachKeys) != 1 || string(forEachKeys[0]) != "foo1" {
		t.Fatalf("concurrent read tx ForEach keys = %q, want [foo1]", forEachKeys)
	}

	tx.Commit()
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo1")}, [][]byte{[]byte("bar1")})
}

func TestBufferedNilValuePutIsNotTombstone(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("nil"), nil)
	tx.UnsafePut(schema.Test, []byte("empty"), []byte{})
	tx.UnsafePut(schema.Test, []byte("gone"), []byte("x"))
	tx.UnsafeDelete(schema.Test, []byte("gone"))
	tx.Unlock()
	before := backend.CommitsForTest(b)

	check := func(name string, rtx backend.UnsafeReader) {
		ks, vs := rtx.UnsafeRange(schema.Test, []byte("nil"), nil, 0)
		if len(ks) != 1 || string(ks[0]) != "nil" || len(vs[0]) != 0 {
			t.Fatalf("%s: nil-value put got %q/%q, want key nil with empty value", name, ks, vs)
		}
		ks, vs = rtx.UnsafeRange(schema.Test, []byte("empty"), nil, 0)
		if len(ks) != 1 || string(ks[0]) != "empty" || len(vs[0]) != 0 {
			t.Fatalf("%s: empty-value put got %q/%q, want key empty with empty value", name, ks, vs)
		}
		ks, vs = rtx.UnsafeRange(schema.Test, []byte("gone"), nil, 0)
		if len(ks) != 0 || len(vs) != 0 {
			t.Fatalf("%s: deleted key got %q/%q, want none", name, ks, vs)
		}
		got := make(map[string]string)
		if err := rtx.UnsafeForEach(schema.Test, func(k, v []byte) error {
			got[string(k)] = string(v)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(map[string]string{"nil": "", "empty": ""}, got); diff != "" {
			t.Fatalf("%s: ForEach mismatch (-want +got):\n%s", name, diff)
		}
	}

	rtx := b.ReadTx()
	rtx.RLock()
	check("readTx", rtx)
	rtx.RUnlock()
	crtx := b.ConcurrentReadTx()
	crtx.RLock()
	check("concurrentReadTx", crtx)
	crtx.RUnlock()
	if got := backend.CommitsForTest(b); got != before {
		t.Fatalf("nil-value puts/deletes forced a commit: commits = %d, want %d", got, before)
	}

	// A nil-value put after a delete of the same key resurrects the key.
	tx.Lock()
	tx.UnsafeDelete(schema.Test, []byte("nil"))
	tx.UnsafePut(schema.Test, []byte("nil"), nil)
	tx.Unlock()
	rtx = b.ReadTx()
	rtx.RLock()
	ks, vs := rtx.UnsafeRange(schema.Test, []byte("nil"), nil, 0)
	rtx.RUnlock()
	if len(ks) != 1 || string(ks[0]) != "nil" || len(vs[0]) != 0 {
		t.Fatalf("delete then nil-value put got %q/%q, want key nil with empty value", ks, vs)
	}

	b.ForceCommit()
	rtx = b.ReadTx()
	rtx.RLock()
	check("readTx after commit", rtx)
	rtx.RUnlock()
}

func TestDeleteCommitBatching(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafeCreateBucket(schema.Key)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("bar1"))
	tx.UnsafeSeqPut(schema.Key, []byte("rev1"), []byte("kv1"))
	tx.Unlock()
	b.ForceCommit()

	// Non-safe-range bucket deletes are buffered like puts and do not force
	// a commit on unlock.
	before := backend.CommitsForTest(b)
	tx.Lock()
	tx.UnsafeDelete(schema.Test, []byte("foo"))
	tx.UnsafeDelete(schema.Test, []byte("missing"))
	tx.Unlock()
	if got := backend.CommitsForTest(b); got != before {
		t.Fatalf("non-safe-range delete forced a commit: commits = %d, want %d", got, before)
	}
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)

	// The buffered delete is flushed by the next commit and the key stays gone.
	b.ForceCommit()
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo1")}, [][]byte{[]byte("bar1")})

	// Safe-range bucket deletes still force a commit.
	before = backend.CommitsForTest(b)
	tx.Lock()
	tx.UnsafeDelete(schema.Key, []byte("rev1"))
	tx.Unlock()
	if got := backend.CommitsForTest(b); got != before+1 {
		t.Fatalf("safe-range delete did not force a commit: commits = %d, want %d", got, before+1)
	}
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Key, []byte("rev1"), nil, 0)
}

func TestBufferedDeleteRandomizedConsistency(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()
	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.Unlock()
	tx.Commit()

	rng := rand.New(rand.NewSource(23))
	keys := []string{"k00", "k01", "k02", "k03", "k04", "k05", "k06", "k07", "k08", "k09"}
	model := make(map[string]string)

	for step := 0; step < 1500; step++ {
		tx.Lock()
		switch rng.Intn(10) {
		case 0, 1, 2, 3, 4:
			k := keys[rng.Intn(len(keys))]
			v := fmt.Sprintf("v%d", step)
			tx.UnsafePut(schema.Test, []byte(k), []byte(v))
			model[k] = v
		case 5, 6, 7:
			k := keys[rng.Intn(len(keys))]
			tx.UnsafeDelete(schema.Test, []byte(k))
			delete(model, k)
		default:
			// A delete followed by a put of the same key in one batch.
			k := keys[rng.Intn(len(keys))]
			if rng.Intn(2) == 0 {
				tx.UnsafeDelete(schema.Test, []byte(k))
				v := fmt.Sprintf("r%d", step)
				tx.UnsafePut(schema.Test, []byte(k), []byte(v))
				model[k] = v
			} else {
				v := fmt.Sprintf("p%d", step)
				tx.UnsafePut(schema.Test, []byte(k), []byte(v))
				tx.UnsafeDelete(schema.Test, []byte(k))
				delete(model, k)
			}
		}
		tx.Unlock()

		if step%5 == 0 {
			tx.Lock()
			checkModelMap(t, step, "batchTx", tx, model)
			tx.Unlock()

			check := func(name string, rtx backend.UnsafeReader) {
				checkModelMap(t, step, name, rtx, model)
				for _, k := range keys {
					ks, vs := rtx.UnsafeRange(schema.Test, []byte(k), nil, 0)
					wantV, ok := model[k]
					if !ok {
						if len(ks) != 0 || len(vs) != 0 {
							t.Fatalf("step %d %s: single key %q got %q/%q, want absent", step, name, k, ks, vs)
						}
						continue
					}
					if len(ks) != 1 || string(ks[0]) != k || string(vs[0]) != wantV {
						t.Fatalf("step %d %s: single key %q got %q/%q, want %q", step, name, k, ks, vs, wantV)
					}
					// A limited range starting at a possibly deleted key must skip tombstones.
					rks, rvs := rtx.UnsafeRange(schema.Test, []byte(k), []byte(k+"~"), 1)
					var expK []byte
					for _, ek := range keys {
						if ek >= k {
							if _, ok := model[ek]; ok {
								expK = []byte(ek)
								break
							}
						}
					}
					if expK == nil {
						if len(rks) != 0 {
							t.Fatalf("step %d %s: range from %q got %q, want none", step, name, k, rks)
						}
					} else if len(rks) != 1 || string(rks[0]) != string(expK) || string(rvs[0]) != model[string(expK)] {
						t.Fatalf("step %d %s: range from %q got %q/%q, want %q/%q", step, name, k, rks, rvs, expK, model[string(expK)])
					}
				}
			}
			rtx := b.ReadTx()
			rtx.RLock()
			check("readTx", rtx)
			rtx.RUnlock()
			crtx := b.ConcurrentReadTx()
			crtx.RLock()
			check("concurrentReadTx", crtx)
			crtx.RUnlock()
		}
		if step%47 == 0 {
			b.ForceCommit()
		}
	}
	b.ForceCommit()
	tx.Lock()
	checkModelMap(t, 1500, "final batchTx", tx, model)
	tx.Unlock()
	checkModelMap(t, 1500, "final readTx", b.ReadTx(), model)
}

func checkModelMap(t *testing.T, step int, name string, rtx backend.UnsafeReader, model map[string]string) {
	t.Helper()
	got := make(map[string]string)
	err := rtx.UnsafeForEach(schema.Test, func(k, v []byte) error {
		if _, dup := got[string(k)]; dup {
			t.Fatalf("step %d %s: duplicate key %q in ForEach", step, name, k)
		}
		got[string(k)] = string(v)
		return nil
	})
	if err != nil {
		t.Fatalf("step %d %s: ForEach error: %v", step, name, err)
	}
	if diff := cmp.Diff(model, got); diff != "" {
		t.Fatalf("step %d %s: ForEach state mismatch (-want +got):\n%s", step, name, diff)
	}
}

func readSingleKey(t *testing.T, rtx backend.ReadTx, bucket backend.Bucket, key []byte) ([]byte, []byte) {
	t.Helper()
	rtx.RLock()
	defer rtx.RUnlock()
	ks, vs := rtx.UnsafeRange(bucket, key, nil, 0)
	if len(ks) == 0 {
		return nil, nil
	}
	return ks[0], vs[0]
}

func TestRangeAfterOverwriteAndDeleteMatch(t *testing.T) {
	b, _ := betesting.NewTmpBackend(t, time.Hour, 10000)
	defer betesting.Close(t, b)

	tx := b.BatchTx()

	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar2"))
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar0"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("bar10"))
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar1"))
	tx.UnsafePut(schema.Test, []byte("foo1"), []byte("bar11"))
	tx.Unlock()

	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo"), []byte("foo1")}, [][]byte{[]byte("bar1"), []byte("bar11")})

	tx.Lock()
	tx.UnsafePut(schema.Test, []byte("foo"), []byte("bar3"))
	tx.UnsafeDelete(schema.Test, []byte("foo1"))
	tx.Unlock()

	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo"), nil, 0)
	checkRangeResponseMatch(t, b.BatchTx(), b.ReadTx(), schema.Test, []byte("foo1"), nil, 0)
	checkForEach(t, b.BatchTx(), b.ReadTx(), [][]byte{[]byte("foo")}, [][]byte{[]byte("bar3")})
}

func checkRangeResponseMatch(t *testing.T, tx backend.BatchTx, rtx backend.ReadTx, bucket backend.Bucket, key, endKey []byte, limit int64) {
	tx.Lock()
	ks1, vs1 := tx.UnsafeRange(bucket, key, endKey, limit)
	tx.Unlock()

	rtx.RLock()
	ks2, vs2 := rtx.UnsafeRange(bucket, key, endKey, limit)
	rtx.RUnlock()

	if diff := cmp.Diff(ks1, ks2); diff != "" {
		t.Errorf("keys on read and batch transaction doesn't match, diff: %s", diff)
	}
	if diff := cmp.Diff(vs1, vs2); diff != "" {
		t.Errorf("values on read and batch transaction doesn't match, diff: %s", diff)
	}
}

func checkForEach(t *testing.T, tx backend.BatchTx, rtx backend.ReadTx, expectedKeys, expectedValues [][]byte) {
	tx.Lock()
	checkUnsafeForEach(t, tx, expectedKeys, expectedValues)
	tx.Unlock()

	rtx.RLock()
	checkUnsafeForEach(t, rtx, expectedKeys, expectedValues)
	rtx.RUnlock()
}

func checkUnsafeForEach(t *testing.T, tx backend.UnsafeReader, expectedKeys, expectedValues [][]byte) {
	var ks, vs [][]byte
	tx.UnsafeForEach(schema.Test, func(k, v []byte) error {
		ks = append(ks, k)
		vs = append(vs, v)
		return nil
	})

	if diff := cmp.Diff(ks, expectedKeys); diff != "" {
		t.Errorf("keys on transaction doesn't match expected, diff: %s", diff)
	}
	if diff := cmp.Diff(vs, expectedValues); diff != "" {
		t.Errorf("values on transaction doesn't match expected, diff: %s", diff)
	}
}

// runWriteback is used test the txWriteBuffer.writeback function, which is called inside tx.Unlock().
// The parameters are chosen based on defaultBatchLimit = 10000
func runWriteback(tb testing.TB, kss, vss [][]string, isSeq bool) {
	b, _ := betesting.NewTmpBackend(tb, time.Hour, 10000)
	defer betesting.Close(tb, b)

	tx := b.BatchTx()

	tx.Lock()
	tx.UnsafeCreateBucket(schema.Test)
	tx.UnsafeCreateBucket(schema.Key)
	tx.Unlock()

	for i, ks := range kss {
		vs := vss[i]
		tx.Lock()
		for j := 0; j < len(ks); j++ {
			if isSeq {
				tx.UnsafeSeqPut(schema.Key, []byte(ks[j]), []byte(vs[j]))
			} else {
				tx.UnsafePut(schema.Test, []byte(ks[j]), []byte(vs[j]))
			}
		}
		tx.Unlock()
	}
}

func BenchmarkWritebackSeqBatches1BatchSize10000(b *testing.B) { benchmarkWriteback(b, 1, 10000, true) }

func BenchmarkWritebackSeqBatches10BatchSize1000(b *testing.B) { benchmarkWriteback(b, 10, 1000, true) }

func BenchmarkWritebackSeqBatches100BatchSize100(b *testing.B) { benchmarkWriteback(b, 100, 100, true) }

func BenchmarkWritebackSeqBatches1000BatchSize10(b *testing.B) { benchmarkWriteback(b, 1000, 10, true) }

func BenchmarkWritebackNonSeqBatches1000BatchSize1(b *testing.B) {
	// for non sequential writes, the batch size is usually small, 1 or the order of cluster size.
	benchmarkWriteback(b, 1000, 1, false)
}

func BenchmarkWritebackNonSeqBatches10000BatchSize1(b *testing.B) {
	benchmarkWriteback(b, 10000, 1, false)
}

func BenchmarkWritebackNonSeqBatches100BatchSize10(b *testing.B) {
	benchmarkWriteback(b, 100, 10, false)
}

func BenchmarkWritebackNonSeqBatches1000BatchSize10(b *testing.B) {
	benchmarkWriteback(b, 1000, 10, false)
}

func benchmarkWriteback(b *testing.B, batches, batchSize int, isSeq bool) {
	// kss and vss are key and value arrays to write with size batches*batchSize
	var kss, vss [][]string
	for i := 0; i < batches; i++ {
		var ks, vs []string
		for j := i * batchSize; j < (i+1)*batchSize; j++ {
			k := fmt.Sprintf("key%d", j)
			v := fmt.Sprintf("val%d", j)
			ks = append(ks, k)
			vs = append(vs, v)
		}
		if !isSeq {
			// make sure each batch is shuffled differently but the same for different test runs.
			shuffleList(ks, i*batchSize)
		}
		kss = append(kss, ks)
		vss = append(vss, vs)
	}
	b.ResetTimer()
	for n := 1; n < b.N; n++ {
		runWriteback(b, kss, vss, isSeq)
	}
}

func shuffleList(l []string, seed int) {
	r := rand.New(rand.NewSource(int64(seed)))
	for i := 0; i < len(l); i++ {
		j := r.Intn(i + 1)
		l[i], l[j] = l[j], l[i]
	}
}
