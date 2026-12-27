// Copyright 2016 The etcd Authors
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

package concurrency

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"

	pb "go.etcd.io/etcd/api/v3/etcdserverpb"
	v3 "go.etcd.io/etcd/client/v3"
)

// ErrLocked is returned by TryLock when Mutex is already locked by another session.
var (
	ErrLocked         = errors.New("mutex: Locked by another session")
	ErrSessionExpired = errors.New("mutex: session is expired")
	ErrLockReleased   = errors.New("mutex: lock has already been released")
)

// Mutex implements the sync Locker interface with etcd
type Mutex struct {
	s *Session

	pfx   string
	myKey string
	myRev int64
	hdr   *pb.ResponseHeader

	// token is the value this mutex wrote to myKey when it created the key.
	// Every Mutex on the same session and prefix shares the key name, so the
	// value tells mutexes apart: a key is only deleted while its value still
	// matches the token that wrote it. The token is kept across retries while
	// its key has not been deleted, so a failed cleanup can be retried.
	token string

	// held is true while this mutex owns the lock: Lock or TryLock acquired
	// the key and Unlock has not released it since. The key is then the lock
	// itself, so cleanup must leave it alone when a repeated Lock or TryLock
	// fails.
	held bool
}

func NewMutex(s *Session, pfx string) *Mutex {
	return &Mutex{s: s, pfx: pfx + "/", myRev: -1}
}

// TryLock locks the mutex if not already locked by another session.
// If lock is held by another session, return immediately after attempting necessary cleanup
// The ctx argument is used for the sending/receiving Txn RPC.
func (m *Mutex) TryLock(ctx context.Context) error {
	resp, err := m.tryAcquire(ctx)
	if err != nil {
		m.cleanup()
		return err
	}
	// if no key on prefix / the minimum rev is key, already hold the lock
	ownerKey := resp.Responses[1].GetResponseRange().Kvs
	if len(ownerKey) == 0 || ownerKey[0].CreateRevision == m.myRev {
		m.hdr = resp.Header
		m.held = true
		return nil
	}
	// Cannot lock, so delete the key
	if _, err := m.deleteOwnKey(ctx); err != nil {
		// The delete may have failed because ctx expired after the
		// transaction created the key; try again with the client context
		// so this session's key is not left behind.
		m.cleanup()
		return err
	}
	m.myKey = "\x00"
	m.myRev = -1
	m.token = ""
	m.held = false
	return ErrLocked
}

// Lock locks the mutex with a cancelable context. If the context is canceled
// while trying to acquire the lock, the mutex tries to clean its stale lock entry.
func (m *Mutex) Lock(ctx context.Context) error {
	resp, err := m.tryAcquire(ctx)
	if err != nil {
		// tryAcquire may have created the lock key even when the
		// transaction returned an error (for example, the response was lost
		// or arrived after ctx expired). Release the key so the lock is not
		// left taken until the session expires.
		m.cleanup()
		return err
	}
	// if no key on prefix / the minimum rev is key, already hold the lock
	ownerKey := resp.Responses[1].GetResponseRange().Kvs
	if len(ownerKey) == 0 || ownerKey[0].CreateRevision == m.myRev {
		m.hdr = resp.Header
		m.held = true
		return nil
	}
	client := m.s.Client()
	// wait for deletion revisions prior to myKey
	// TODO: early termination if the session key is deleted before other session keys with smaller revisions.
	werr := waitDeletes(ctx, client, m.pfx, m.myRev-1)
	// release lock key if wait failed
	if werr != nil {
		m.Unlock(client.Ctx())
		return werr
	}

	// make sure the session is not expired, and the owner key still exists.
	gresp, werr := client.Get(ctx, m.myKey)
	if werr != nil {
		m.Unlock(client.Ctx())
		return werr
	}

	if len(gresp.Kvs) == 0 { // is the session key lost?
		m.held = false
		return ErrSessionExpired
	}
	m.hdr = gresp.Header
	m.held = true

	return nil
}

// deleteOwnKey deletes myKey only while its value is still the token this
// mutex attempt wrote to it, so a key created by another holder (including
// another Mutex on the same session and prefix) is never removed. It reports
// whether the key was deleted.
func (m *Mutex) deleteOwnKey(ctx context.Context) (bool, error) {
	if m.token == "" {
		return false, nil
	}
	resp, err := m.s.Client().Txn(ctx).
		If(v3.Compare(v3.Value(m.myKey), "=", m.token)).
		Then(v3.OpDelete(m.myKey)).
		Commit()
	if err != nil {
		return false, err
	}
	return resp.Succeeded, nil
}

// cleanup deletes the lock key this mutex may have created when the outcome
// of tryAcquire is unknown. It does nothing while this mutex holds the lock:
// the key is then the lock itself, not a key left behind by a failed attempt.
// The key name includes this session's lease ID and is shared by every Mutex
// on the same session and prefix, so the key is only deleted while its value
// is still the token this attempt wrote; a key that belongs to another holder
// is left alone. The client context is used because the context passed to Lock
// may already be done.
func (m *Mutex) cleanup() {
	if m.held || m.myKey == "" || m.myKey == "\x00" || m.token == "" {
		return
	}
	client := m.s.Client()
	if _, err := m.deleteOwnKey(client.Ctx()); err != nil {
		// Keep the token and key so a later cleanup or TryLock retry can
		// delete the key while it is still this mutex's.
		return
	}
	m.myKey = "\x00"
	m.myRev = -1
	m.token = ""
}

func (m *Mutex) tryAcquire(ctx context.Context) (*v3.TxnResponse, error) {
	s := m.s
	client := m.s.Client()

	key := fmt.Sprintf("%s%x", m.pfx, s.Lease())
	if m.myKey != key || m.token == "" {
		m.myKey = key
		// The value is unique to this mutex and kept until the key it guards
		// is deleted, so a cleanup that failed can retry the guarded delete
		// on a later attempt without the token changing under it.
		m.token = rand.Text()
	}
	cmp := v3.Compare(v3.CreateRevision(m.myKey), "=", 0)
	// put self in lock waiters via myKey; oldest waiter holds lock.
	// The value is unique to this attempt so cleanup can tell this attempt's
	// key apart from a key another Mutex wrote to the same name.
	put := v3.OpPut(m.myKey, m.token, v3.WithLease(s.Lease()))
	// reuse key in case this session already holds the lock
	get := v3.OpGet(m.myKey)
	// fetch current holder to complete uncontended path with only one RPC
	getOwner := v3.OpGet(m.pfx, v3.WithFirstCreate()...)
	resp, err := client.Txn(ctx).If(cmp).Then(put, getOwner).Else(get, getOwner).Commit()
	if err != nil {
		return nil, err
	}
	m.myRev = resp.Header.Revision
	if !resp.Succeeded {
		m.myRev = resp.Responses[0].GetResponseRange().Kvs[0].CreateRevision
	}
	return resp, nil
}

func (m *Mutex) Unlock(ctx context.Context) error {
	if m.myKey == "" || m.myRev <= 0 || m.myKey == "\x00" {
		return ErrLockReleased
	}

	if !strings.HasPrefix(m.myKey, m.pfx) {
		return fmt.Errorf("invalid key %q, it should have prefix %q", m.myKey, m.pfx)
	}

	client := m.s.Client()
	if _, err := client.Delete(ctx, m.myKey); err != nil {
		return err
	}
	m.myKey = "\x00"
	m.myRev = -1
	m.token = ""
	m.held = false
	return nil
}

func (m *Mutex) IsOwner() v3.Cmp {
	return v3.Compare(v3.CreateRevision(m.myKey), "=", m.myRev)
}

func (m *Mutex) Key() string { return m.myKey }

// Header is the response header received from etcd on acquiring the lock.
func (m *Mutex) Header() *pb.ResponseHeader { return m.hdr }

type lockerMutex struct{ *Mutex }

func (lm *lockerMutex) Lock() {
	client := lm.s.Client()
	if err := lm.Mutex.Lock(client.Ctx()); err != nil {
		panic(err)
	}
}

func (lm *lockerMutex) Unlock() {
	client := lm.s.Client()
	if err := lm.Mutex.Unlock(client.Ctx()); err != nil {
		panic(err)
	}
}

// NewLocker creates a sync.Locker backed by an etcd mutex.
func NewLocker(s *Session, pfx string) sync.Locker {
	return &lockerMutex{NewMutex(s, pfx)}
}
