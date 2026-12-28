// Copyright 2025 The etcd Authors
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

package integration

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"go.etcd.io/etcd/client/pkg/v3/testutil"
	"go.etcd.io/etcd/server/v3/config"
	"go.etcd.io/etcd/server/v3/etcdserver"
)

// captureFatalTB records the first Fatalf message without stopping the process.
type captureFatalTB struct {
	testing.TB
	fatal string
}

func (c *captureFatalTB) Fatalf(format string, args ...interface{}) {
	if c.fatal == "" {
		c.fatal = fmt.Sprintf(format, args...)
	}
	panic(c.fatal)
}

// TestClusterLaunchCloseServerRaceOnStartupFailure covers the Cluster.Launch
// error path from etcd-io/etcd#23199. With the launch wait-group fix, startup
// failure no longer races on Member.Server between Launch and Close.
func TestClusterLaunchCloseServerRaceOnStartupFailure(t *testing.T) {
	BeforeTest(t, WithoutGoLeakDetection())

	oldNewServer := memberNewEtcdServer
	t.Cleanup(func() {
		memberNewEtcdServer = oldNewServer
	})

	memberNewEtcdServer = func(cfg config.ServerConfig) (*etcdserver.EtcdServer, error) {
		if cfg.Name == "m1" {
			return nil, errors.New("injected member launch failure")
		}
		return oldNewServer(cfg)
	}

	c := newLaunchRaceCluster(t)
	tb := &captureFatalTB{TB: t}
	func() {
		defer func() { recover() }()
		c.Launch(tb)
	}()
	if tb.fatal == "" {
		t.Fatal("expected cluster launch to fail with injected member error")
	}
	c.Terminate(t)
}

func newLaunchRaceCluster(t *testing.T) *Cluster {
	t.Helper()
	c := &Cluster{Cfg: &ClusterConfig{Size: 2}}
	members := make([]*Member, 2)
	for i := range members {
		members[i] = c.MustNewMember(t)
	}
	c.Members = members
	if err := c.fillClusterForMembers(); err != nil {
		t.Fatalf("fillClusterForMembers failed: %v", err)
	}
	return c
}

// TestClusterLaunchWaitsForInFlightLaunchesOnStartupFailure verifies the fix:
// Cluster.Launch must wait for each member Launch goroutine to finish before
// calling Terminate when startup fails.
func TestClusterLaunchWaitsForInFlightLaunchesOnStartupFailure(t *testing.T) {
	BeforeTest(t, WithoutGoLeakDetection())

	oldNewServer := memberNewEtcdServer
	oldLaunchHook := launchSyncHook
	oldTerminateHook := clusterTerminateTestHook
	t.Cleanup(func() {
		memberNewEtcdServer = oldNewServer
		launchSyncHook = oldLaunchHook
		clusterTerminateTestHook = oldTerminateHook
	})

	releaseSlowLaunch := make(chan struct{})
	launchReached := make(chan struct{})
	var terminateEntered atomic.Bool

	launchSyncHook = func(m *Member, srv *etcdserver.EtcdServer) {
		if m.Name != "m0" {
			m.Server = srv
			return
		}
		close(launchReached)
		<-releaseSlowLaunch
		m.Server = srv
	}
	memberNewEtcdServer = func(cfg config.ServerConfig) (*etcdserver.EtcdServer, error) {
		if cfg.Name == "m1" {
			return nil, errors.New("injected member launch failure")
		}
		return oldNewServer(cfg)
	}
	clusterTerminateTestHook = func(testutil.TB) {
		terminateEntered.Store(true)
	}

	c := newLaunchRaceCluster(t)
	tb := &captureFatalTB{TB: t}
	launchDone := make(chan struct{})
	go func() {
		defer func() {
			recover()
			close(launchDone)
		}()
		c.Launch(tb)
	}()

	select {
	case <-launchReached:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for slow member launch to start")
	}
	if terminateEntered.Load() {
		t.Fatal("Cluster.Terminate started before the slow member finished Launch")
	}
	close(releaseSlowLaunch)

	select {
	case <-launchDone:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Cluster.Launch")
	}
	if !terminateEntered.Load() {
		t.Fatal("expected Cluster.Terminate after launch failure")
	}
	if tb.fatal == "" {
		t.Fatal("expected Launch to fail with injected member error")
	}
	c.Terminate(t)
}
