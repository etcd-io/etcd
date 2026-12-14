# Introduction to performance testing

The ClusterLoader2 tests deploy etcd and benchmark clients in a Kubernetes cluster, collect metrics through Prometheus, and report results to [PerfDash][single-member-dashboard].

![PerfDash views of throughput, latency, CPU use, and memory use](images/perfdash-example.png)

The image combines four dashboard views captured on December 13, 2026.
This guide will change as the performance site evolves.

Three periodic jobs run the same etcd test configuration with different cluster sizes and maintenance workloads.

| Lane | etcd members | Defragmentation | PerfDash |
| --- | ---: | --- | --- |
| [Single-member writes][single-member-job] | 1 | Disabled | [Dashboard][single-member-dashboard] |
| [Three-member writes][three-member-job] | 3 | Disabled | [Dashboard][three-member-dashboard] |
| [Writes with defragmentation][defrag-job] | 1 | Each writer requests it at regular intervals | [Dashboard][defrag-dashboard] |

The jobs load initial keys with serialized Pod objects as values, measure writes during the workload, and request physical compaction at regular intervals.
The target Put rate is the number of writer replicas multiplied by the configured request rate per writer.

Known limitations: the jobs do not enforce separate machines for clients and servers, so resource contention can affect repeatability.
In the defragmentation lane, each writer has its own timer, so requests can overlap.

## How the tests run

| Component | Responsibility |
| --- | --- |
| Prow | Starts jobs and publishes logs and artifacts. |
| `kubernetes/test-infra` | Defines job schedules, source revisions, commands, and machines. |
| `etcd-io/etcd` | Provides the server under test. |
| `kubernetes/perf-tests` | Provides ClusterLoader2, the etcd test configuration, and the benchmark client and image. |

The [Prow periodic jobs][cluster-jobs] provision Kubernetes clusters and run the [etcd test configuration][test-configuration] through ClusterLoader2.
The [cluster specification][etcd-cluster-template] selects the etcd version, member count, storage, and server configuration.

The test runs these stages:

1. Install etcd-operator and create the benchmark etcd cluster.
2. Load the initial keys.
3. Create the writer Deployment and wait for its pods.
4. Start measurements and run the workload.
5. Gather measurements and delete the writer Deployment.

For detailed steps, see the [ClusterLoader2 etcd benchmark guide][benchmark-guide].

[TestGrid][testgrid-example] shows numbered steps and their pass/fail results across runs.
Open a [Prow run][prow-example] for logs and artifacts, including the [raw build log][prow-log-example].

To run this test locally with kind, follow the [local-run instructions][local-run] in the perf-tests README.

```text
Prow job                            Test cluster
  ClusterLoader2 -----------------> Kubernetes API
       |                              |
       |                              +--> etcd-operator --> etcd pods
       |                              +--> Benchmark client pods
       |                              +--> Prometheus
       |
       +--- Collect measurements <--- Prometheus

  Benchmark client pods --> etcd Service --> etcd pods
  Prometheus -----------------------------> etcd metrics
```

ClusterLoader2 already provides Prometheus metric collection and reports for PerfDash.
Reusing these was the main reason for the [original integration][cl2-etcd-integration].

## The benchmark client

The client is `request-benchmark etcd-put` from `kubernetes/perf-tests`.
Its implementation is in [mode_etcd_put.go][etcd-put-client], separate from the `benchmark` command in the etcd repository.
It uses the etcd Go client to send writes at a configured rate, with serialized Pod objects or random bytes as values.
It also supports background compaction and defragmentation.

The [writer Deployment template][writer-template] selects the client image and passes the workload parameters as command arguments.
The image is built from [util-images/request-benchmark][client-source] and published using its [Makefile][request-benchmark-image].

## Limits of the benchmark inside the job container

When a job uses the [local benchmark script][benchmark-script], etcd and its client run inside the same job container.
They share host resources, so client load and host contention can affect throughput and latency across runs.
This makes performance changes harder to attribute to etcd and limits repeatability.

## Results

Results include throughput and latency.
ClusterLoader2 also collects fdatasync latency, database size, and cpu and memory resource use through Prometheus.
The [measurement definitions][measurements] contain the queries.

| View | Use |
| --- | --- |
| [Prow run][prow-example] | Read logs, source revisions, and artifacts for a run. |
| [TestGrid][testgrid-example] | Track job history and results for individual steps. |
| [PerfDash][perfdash] | Compare performance across runs. |

[benchmark-script]: https://github.com/etcd-io/etcd/blob/7f54168187ec0a0d129e2126afcc9b3dba15fcdb/scripts/benchmark_test.sh
[request-benchmark-image]: https://github.com/kubernetes/perf-tests/blob/b604c93e31a4aa02346da023b6d55384f036086b/util-images/request-benchmark/Makefile
[client-source]: https://github.com/kubernetes/perf-tests/tree/b604c93e31a4aa02346da023b6d55384f036086b/util-images/request-benchmark
[etcd-put-client]: https://github.com/kubernetes/perf-tests/blob/b604c93e31a4aa02346da023b6d55384f036086b/util-images/request-benchmark/mode_etcd_put.go
[writer-template]: https://github.com/kubernetes/perf-tests/blob/b604c93e31a4aa02346da023b6d55384f036086b/clusterloader2/testing/etcd/modules/writer/deployment.yaml
[test-configuration]: https://github.com/kubernetes/perf-tests/blob/b604c93e31a4aa02346da023b6d55384f036086b/clusterloader2/testing/etcd/config.yaml
[benchmark-guide]: https://github.com/kubernetes/perf-tests/tree/b604c93e31a4aa02346da023b6d55384f036086b/clusterloader2/testing/etcd
[local-run]: https://github.com/kubernetes/perf-tests/blob/b604c93e31a4aa02346da023b6d55384f036086b/clusterloader2/testing/etcd/README.md#run-locally-with-kind
[cl2-etcd-integration]: https://github.com/kubernetes/perf-tests/pull/4356
[etcd-cluster-template]: https://github.com/kubernetes/perf-tests/blob/b604c93e31a4aa02346da023b6d55384f036086b/clusterloader2/testing/etcd/modules/cluster/cluster.yaml
[measurements]: https://github.com/kubernetes/perf-tests/blob/b604c93e31a4aa02346da023b6d55384f036086b/clusterloader2/testing/etcd/modules/measurements.yaml
[cluster-jobs]: https://github.com/kubernetes/test-infra/blob/cde9a1026a946512228b1cf1b20495c4e8db32a3/config/jobs/kubernetes/sig-scalability/sig-scalability-periodic-jobs.yaml#L1042-L1302
[single-member-job]: https://github.com/kubernetes/test-infra/blob/cde9a1026a946512228b1cf1b20495c4e8db32a3/config/jobs/kubernetes/sig-scalability/sig-scalability-periodic-jobs.yaml#L1042-L1127
[three-member-job]: https://github.com/kubernetes/test-infra/blob/cde9a1026a946512228b1cf1b20495c4e8db32a3/config/jobs/kubernetes/sig-scalability/sig-scalability-periodic-jobs.yaml#L1129-L1214
[defrag-job]: https://github.com/kubernetes/test-infra/blob/cde9a1026a946512228b1cf1b20495c4e8db32a3/config/jobs/kubernetes/sig-scalability/sig-scalability-periodic-jobs.yaml#L1216-L1302
[single-member-dashboard]: https://perf-dash.k8s.io/#/?jobname=benchmark%20etcd%20write%20throughput&metriccategoryname=GenericMeasurements&metricname=EtcdServerRequestRate&type=Put
[three-member-dashboard]: https://perf-dash.k8s.io/#/?jobname=benchmark%203-node%20etcd%20cluster%20write%20throughput&metriccategoryname=GenericMeasurements&metricname=EtcdServerRequestRate&type=Put
[defrag-dashboard]: https://perf-dash.k8s.io/#/?jobname=benchmark%20etcd%20write%20throughput%20defrag&metriccategoryname=GenericMeasurements&metricname=EtcdServerRequestRate&type=Put
[prow-example]: https://prow.k8s.io/view/gs/kubernetes-ci-logs/logs/ci-kubernetes-benchmark-3-node-etcd-cluster-write-throughput/2132523393226903552
[prow-log-example]: https://storage.googleapis.com/kubernetes-ci-logs/logs/ci-kubernetes-benchmark-3-node-etcd-cluster-write-throughput/2132523393226903552/build-log.txt
[testgrid-example]: https://testgrid.k8s.io/sig-scalability-benchmarks#gce-benchmark-3-node-etcd-cluster-write-throughput
[perfdash]: https://perf-dash.k8s.io/
