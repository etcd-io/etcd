// Copyright 2021 The etcd Authors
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

package endpoints

// TODO: The API is not yet implemented.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	clientv3 "go.etcd.io/etcd/client/v3"
	"go.etcd.io/etcd/client/v3/naming/endpoints/internal"
)

// resyncRetryInterval is how long the watch waits before it lists the endpoints
// again after a failed list.
const resyncRetryInterval = 100 * time.Millisecond

type endpointManager struct {
	// Client is an initialized etcd client.
	client *clientv3.Client
	target string
}

// NewManager creates an endpoint manager which implements the interface of 'Manager'.
func NewManager(client *clientv3.Client, target string) (Manager, error) {
	if client == nil {
		return nil, errors.New("invalid etcd client")
	}

	if target == "" {
		return nil, errors.New("invalid target")
	}

	em := &endpointManager{
		client: client,
		target: target,
	}
	return em, nil
}

func (m *endpointManager) Update(ctx context.Context, updates []*UpdateWithOpts) (err error) {
	ops := make([]clientv3.Op, 0, len(updates))
	for _, update := range updates {
		if !strings.HasPrefix(update.Key, m.target+"/") {
			return status.Errorf(codes.InvalidArgument, "endpoints: endpoint key should be prefixed with '%s/' got: '%s'", m.target, update.Key)
		}

		switch update.Op {
		case Add:
			internalUpdate := &internal.Update{
				Op:       internal.Add,
				Addr:     update.Endpoint.Addr,
				Metadata: update.Endpoint.Metadata,
			}

			var v []byte
			if v, err = json.Marshal(internalUpdate); err != nil {
				return status.Error(codes.InvalidArgument, err.Error())
			}
			ops = append(ops, clientv3.OpPut(update.Key, string(v), update.Opts...))
		case Delete:
			ops = append(ops, clientv3.OpDelete(update.Key, update.Opts...))
		default:
			return status.Error(codes.InvalidArgument, "endpoints: bad update op")
		}
	}
	_, err = m.client.KV.Txn(ctx).Then(ops...).Commit()
	return err
}

func (m *endpointManager) AddEndpoint(ctx context.Context, key string, endpoint Endpoint, opts ...clientv3.OpOption) error {
	return m.Update(ctx, []*UpdateWithOpts{NewAddUpdateOpts(key, endpoint, opts...)})
}

func (m *endpointManager) DeleteEndpoint(ctx context.Context, key string, opts ...clientv3.OpOption) error {
	return m.Update(ctx, []*UpdateWithOpts{NewDeleteUpdateOpts(key, opts...)})
}

func (m *endpointManager) NewWatchChannel(ctx context.Context) (WatchChannel, error) {
	key := m.target + "/"
	resp, err := m.client.Get(ctx, key, clientv3.WithPrefix(), clientv3.WithSerializable())
	if err != nil {
		return nil, err
	}

	lg := m.client.GetLogger()
	initUpdates := make([]*Update, 0, len(resp.Kvs))
	watched := make(map[string]*Update, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		var iup internal.Update
		if err := json.Unmarshal(kv.Value, &iup); err != nil {
			lg.Warn("unmarshal endpoint update failed", zap.String("key", string(kv.Key)), zap.Error(err))
			continue
		}
		up := &Update{
			Op:       Add,
			Key:      string(kv.Key),
			Endpoint: Endpoint{Addr: iup.Addr, Metadata: iup.Metadata},
		}
		initUpdates = append(initUpdates, up)
		watched[up.Key] = up
	}

	upch := make(chan []*Update, 1)
	if len(initUpdates) > 0 {
		upch <- initUpdates
	}
	go m.watch(ctx, resp.Header.Revision+1, watched, upch)
	return upch, nil
}

// watch keeps upch populated with the endpoint updates of the target until ctx
// is done. A watch can end before that, for example when the revision it
// resumes from after a reconnect has been compacted. The endpoints still exist
// in etcd, so instead of closing upch and leaving the caller with the endpoints
// it saw last, the watch lists them again and watches on from that revision.
func (m *endpointManager) watch(ctx context.Context, rev int64, watched map[string]*Update, upch chan []*Update) {
	defer close(upch)

	lg := m.client.GetLogger()
	key := m.target + "/"
	for {
		wch := m.client.Watch(ctx, key, clientv3.WithRev(rev), clientv3.WithPrefix())

		var watchErr error
		for wresp := range wch {
			if err := wresp.Err(); err != nil {
				watchErr = err
				break
			}

			deltaUps := make([]*Update, 0, len(wresp.Events))
			for _, e := range wresp.Events {
				var iup internal.Update
				var err error
				var op Operation
				switch e.Type {
				case clientv3.EventTypePut:
					err = json.Unmarshal(e.Kv.Value, &iup)
					op = Add
					if err != nil {
						lg.Warn("unmarshal endpoint update failed", zap.String("key", string(e.Kv.Key)), zap.Error(err))
						continue
					}
				case clientv3.EventTypeDelete:
					iup = internal.Update{Op: internal.Delete}
					op = Delete
				default:
					continue
				}
				up := &Update{Op: op, Key: string(e.Kv.Key), Endpoint: Endpoint{Addr: iup.Addr, Metadata: iup.Metadata}}
				deltaUps = append(deltaUps, up)
			}
			if len(deltaUps) > 0 {
				upch <- deltaUps
			}
		}

		if ctx.Err() != nil {
			return
		}

		if watchErr != nil {
			lg.Warn("watch failed, listing endpoints again", zap.String("target", m.target), zap.Error(watchErr))
		} else {
			lg.Warn("watch closed, listing endpoints again", zap.String("target", m.target))
		}

		var ok bool
		if rev, ok = m.resync(ctx, watched, upch); !ok {
			return
		}
	}
}

// resync lists the endpoints of the target again and reports the changes
// against the ones watched so far on upch, so a caller that missed updates
// catches up. It returns the revision to watch on from, and false when ctx is
// done before the endpoints could be listed.
func (m *endpointManager) resync(ctx context.Context, watched map[string]*Update, upch chan []*Update) (int64, bool) {
	lg := m.client.GetLogger()
	key := m.target + "/"
	for {
		resp, err := m.client.Get(ctx, key, clientv3.WithPrefix(), clientv3.WithSerializable())
		if err != nil {
			if ctx.Err() != nil {
				return 0, false
			}
			lg.Warn("list endpoints failed, retrying", zap.String("target", m.target), zap.Error(err))
			select {
			case <-ctx.Done():
				return 0, false
			case <-time.After(resyncRetryInterval):
			}
			continue
		}

		listed := make(map[string]*Update, len(resp.Kvs))
		for _, kv := range resp.Kvs {
			var iup internal.Update
			if err := json.Unmarshal(kv.Value, &iup); err != nil {
				lg.Warn("unmarshal endpoint update failed", zap.String("key", string(kv.Key)), zap.Error(err))
				continue
			}
			listed[string(kv.Key)] = &Update{
				Op:       Add,
				Key:      string(kv.Key),
				Endpoint: Endpoint{Addr: iup.Addr, Metadata: iup.Metadata},
			}
		}

		deltaUps := make([]*Update, 0, len(listed)+len(watched))
		for k := range watched {
			if _, ok := listed[k]; !ok {
				deltaUps = append(deltaUps, &Update{Op: Delete, Key: k})
			}
		}
		for _, up := range listed {
			deltaUps = append(deltaUps, up)
		}

		for k := range watched {
			delete(watched, k)
		}
		for k, up := range listed {
			watched[k] = up
		}

		if len(deltaUps) > 0 {
			upch <- deltaUps
		}
		return resp.Header.Revision + 1, true
	}
}

func (m *endpointManager) List(ctx context.Context) (Key2EndpointMap, error) {
	key := m.target + "/"
	resp, err := m.client.Get(ctx, key, clientv3.WithPrefix(), clientv3.WithSerializable())
	if err != nil {
		return nil, err
	}

	eps := make(Key2EndpointMap)
	for _, kv := range resp.Kvs {
		var iup internal.Update
		if err := json.Unmarshal(kv.Value, &iup); err != nil {
			continue
		}

		eps[string(kv.Key)] = Endpoint{Addr: iup.Addr, Metadata: iup.Metadata}
	}
	return eps, nil
}
