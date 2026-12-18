// Copyright 2023 The etcd Authors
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

package e2e

import (
	"fmt"
	"testing"

	"github.com/coreos/go-semver/semver"
	"github.com/stretchr/testify/assert"

	"go.etcd.io/etcd/client/pkg/v3/transport"
)

func TestTLSArgsCustomCertificates(t *testing.T) {
	cfg := NewConfigTLS()
	cfg.ServerConfig.ClientTLSInfo = transport.TLSInfo{
		CertFile: "server.crt", KeyFile: "server.key", TrustedCAFile: "client-ca.crt", ClientCertAuth: true,
	}
	cfg.ServerConfig.PeerTLSInfo = transport.TLSInfo{
		CertFile: "peer.crt", KeyFile: "peer.key", TrustedCAFile: "peer-ca.crt", ClientCertAuth: true,
	}
	assert.Equal(t, []string{
		"--cert-file", "server.crt", "--key-file", "server.key", "--trusted-ca-file", "client-ca.crt", "--client-cert-auth",
		"--peer-cert-file", "peer.crt", "--peer-key-file", "peer.key", "--peer-trusted-ca-file", "peer-ca.crt", "--peer-client-cert-auth",
	}, cfg.TLSArgs())
}

func TestTLSArgsIncompleteCertificatePairs(t *testing.T) {
	// Unit tests do not initialize the fixture paths used by the e2e suite.
	oldCert, oldKey := CertPath, PrivateKeyPath
	t.Cleanup(func() { CertPath, PrivateKeyPath = oldCert, oldKey })
	CertPath, PrivateKeyPath = "fixture.crt", "fixture.key"

	cfg := NewConfigTLS()
	cfg.ServerConfig.ClientTLSInfo.CertFile = "server.crt"
	cfg.ServerConfig.PeerTLSInfo.KeyFile = "peer.key"
	assert.Equal(t, []string{
		"--cert-file", "server.crt", "--key-file", "", "--trusted-ca-file", CaPath,
		"--peer-cert-file", "", "--peer-key-file", "peer.key", "--peer-trusted-ca-file", CaPath,
	}, cfg.TLSArgs())
}

func TestEtcdServerProcessConfig(t *testing.T) {
	tls13 := NewConfigTLS()
	tls13.ServerConfig.TlsMinVersion = "TLS1.3"
	v3_6_0 := semver.Version{Major: 3, Minor: 6, Patch: 0}
	v3_7_0 := semver.Version{Major: 3, Minor: 7, Patch: 0}
	tcs := []struct {
		name                 string
		config               *EtcdProcessClusterConfig
		expectArgsEquals     []string
		expectArgsNotContain []string
		expectArgsContain    []string
		mockBinaryVersion    *semver.Version
	}{
		{
			name:   "Default",
			config: NewConfig(WithDataDirPath("/tmp/a")),
			expectArgsEquals: []string{
				"--name=TestEtcdServerProcessConfigDefault-test-0",
				"--listen-client-urls=http://localhost:0",
				"--advertise-client-urls=http://localhost:0",
				"--listen-peer-urls=http://localhost:1",
				"--initial-advertise-peer-urls=http://localhost:1",
				"--initial-cluster-token=new",
				"--data-dir=/tmp/a/member-0",
				"--snapshot-count=10000",
				"--initial-cluster-token=new",
			},
		},
		{
			name:   "SnapshotCount",
			config: NewConfig(WithSnapshotCount(42)),
			expectArgsContain: []string{
				"--snapshot-count=42",
			},
		},
		{
			name:   "QuotaBackendBytes",
			config: NewConfig(WithQuotaBackendBytes(123)),
			expectArgsContain: []string{
				"--quota-backend-bytes=123",
			},
		},
		{
			name:   "CorruptCheck",
			config: NewConfig(WithInitialCorruptCheck(true)),
			expectArgsContain: []string{
				"--feature-gates=InitialCorruptCheck=true",
			},
		},
		{
			name:   "StrictReconfigCheck",
			config: NewConfig(WithStrictReconfigCheck(false)),
			expectArgsContain: []string{
				"--strict-reconfig-check=false",
			},
		},
		{
			name:   "CatchUpEntries",
			config: NewConfig(WithSnapshotCatchUpEntries(100)),
			expectArgsContain: []string{
				"--snapshot-catchup-entries=100",
			},
			mockBinaryVersion: &v3_7_0,
		},
		{
			name:   "CatchUpEntriesNoVersion",
			config: NewConfig(WithSnapshotCatchUpEntries(100), WithVersion(LastVersion)),
			expectArgsNotContain: []string{
				"--snapshot-catchup-entries=100",
			},
		},
		{
			name:   "CatchUpEntriesOldVersion",
			config: NewConfig(WithSnapshotCatchUpEntries(100), WithVersion(LastVersion)),
			expectArgsContain: []string{
				"--snapshot-catchup-entries=100",
			},
			mockBinaryVersion: &v3_6_0,
		},
		{
			name:   "ClientHTTPSeparate",
			config: NewConfig(WithClientHTTPSeparate(true)),
			expectArgsContain: []string{
				"--listen-client-http-urls=http://localhost:4",
			},
		},
		{
			name:   "ForceNewCluster",
			config: NewConfig(WithForceNewCluster(true)),
			expectArgsContain: []string{
				"--force-new-cluster=true",
			},
		},
		{
			name:   "MetricsURL",
			config: NewConfig(WithMetricsURLScheme("http")),
			expectArgsContain: []string{
				"--listen-metrics-urls=http://localhost:2",
			},
		},
		{
			name:   "TLSMinVersion",
			config: tls13,
			expectArgsContain: []string{
				"--tls-min-version=TLS1.3",
			},
		},
		{
			name:   "ClientTLS",
			config: NewConfig(WithClientConnType(ClientTLS)),
			expectArgsContain: []string{
				"--cert-file",
				"--key-file",
				"--trusted-ca-file",
			},
			expectArgsNotContain: []string{
				"--auto-tls",
				"--client-cert-auth",
			},
		},
		{
			name:   "ClientTLSCA",
			config: NewConfig(WithClientConnType(ClientTLS), WithClientCertAuthority(true)),
			expectArgsContain: []string{
				"--cert-file",
				"--key-file",
				"--trusted-ca-file",
				"--client-cert-auth",
			},
			expectArgsNotContain: []string{
				"--auto-tls",
			},
		},
		{
			name:   "ClientAutoTLS",
			config: NewConfig(WithClientConnType(ClientTLS), WithClientAutoTLS(true)),
			expectArgsContain: []string{
				"--auto-tls",
			},
			expectArgsNotContain: []string{
				"--cert-file",
				"--key-file",
				"--trusted-ca-file",
				"--client-cert-auth",
			},
		},
		{
			name:   "PeerTLS",
			config: NewConfig(WithIsPeerTLS(true)),
			expectArgsContain: []string{
				"--peer-cert-file",
				"--peer-key-file",
				"--peer-trusted-ca-file",
			},
			expectArgsNotContain: []string{
				"--peer-auto-tls",
				"--peer-client-cert-auth",
			},
		},
		{
			name:   "PeerAutoTLS",
			config: NewConfig(WithIsPeerTLS(true), WithIsPeerAutoTLS(true)),
			expectArgsContain: []string{
				"--peer-auto-tls",
			},
			expectArgsNotContain: []string{
				"--peer-cert-file",
				"--peer-key-file",
				"--peer-trusted-ca-file",
				"--peer-client-cert-auth",
			},
		},
		{
			name:   "RevokeCerts",
			config: NewConfig(WithClientRevokeCerts(true)),
			expectArgsContain: []string{
				"--client-crl-file",
				"--client-cert-auth",
			},
		},
		{
			name:   "CipherSuites",
			config: NewConfig(WithCipherSuites([]string{"a", "b"})),
			expectArgsContain: []string{
				"--cipher-suites",
			},
		},
		{
			name:   "LogLevel",
			config: NewConfig(WithLogLevel("debug")),
			expectArgsContain: []string{
				"--log-level=debug",
			},
		},
		{
			name:   "DefaultLogLevelNotPassed",
			config: NewConfig(),
			expectArgsNotContain: []string{
				"--log-level=info",
			},
		},
	}
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			var mockGetVersionFromBinary func(binaryPath string) (*semver.Version, error)
			if tc.mockBinaryVersion == nil {
				mockGetVersionFromBinary = func(binaryPath string) (*semver.Version, error) {
					return nil, fmt.Errorf("could not get binary version")
				}
			} else {
				mockGetVersionFromBinary = func(binaryPath string) (*semver.Version, error) {
					return tc.mockBinaryVersion, nil
				}
			}
			setGetVersionFromBinary(t, mockGetVersionFromBinary)
			args := tc.config.EtcdServerProcessConfig(t, 0).Args
			if len(tc.expectArgsEquals) != 0 {
				assert.Equal(t, args, tc.expectArgsEquals)
			}
			if len(tc.expectArgsContain) != 0 {
				assert.Subset(t, args, tc.expectArgsContain)
			}
			if len(tc.expectArgsNotContain) != 0 {
				assert.NotSubset(t, args, tc.expectArgsNotContain)
			}
		})
	}
}
