<!--
SPDX-FileCopyrightText: The Fission Authors

SPDX-License-Identifier: Apache-2.0
-->

# Fission e2e benchmarking suite

A Go-native, end-to-end performance benchmarking suite for Fission (RFC-0020).
It measures execution latency, autoscaling, the build pipeline, and control-plane scale against a running Fission installation, gates the results against thresholds, and can publish a time-series trend.

It replaces the previous bash + k6 scripts.
Load is generated in pure Go (no k6); resource setup uses the version-stable typed clientset, so the same binary can benchmark HEAD or a released chart.

This is a **separate Go module** (`github.com/fission/fission/test/benchmark`).
That keeps it out of the main module's code-coverage instrumentation and dependency graph; it imports the parent via a `replace` directive.

## Layout

```
cmd/fission-benchmark/   # the CLI: run / list / report / compare
pkg/loadgen/             # pure-Go load drivers + HDR-histogram percentiles (no Fission deps)
pkg/cluster/             # kube/fission clients, HMAC signing, Prometheus + pprof capture
pkg/harness/             # per-run Env + per-scenario Scope (resource lifecycle, readiness)
pkg/scenario/            # the scenario catalog
pkg/report/              # results schema, threshold gate, summary, trend, compare
config/                  # scenarios.default.yaml + thresholds.yaml
```

## Build

```
cd test/benchmark
go build -o fission-benchmark ./cmd/fission-benchmark
```

## Package setup and cleanup

For literal code, the harness waits up to 30 seconds for a usable deployment before it creates the Function.
The builder manager initializes package status when the API server strips it on creation.
The harness accepts a ready status returned by older clusters on creation.
Package setup runs before the first HTTP request.
The source build scenario keeps its two-second sampling interval and permits the builder to publish its deployment.

The harness records the UID returned by each scoped resource creation.
If another object takes the same name, Kubernetes rejects cleanup of the replacement.
The scope still attempts its other cleanup actions.

## Time limits and interrupted runs

Use `--scenario-timeout` to limit one scenario, including all repetitions.
The default is zero, which leaves the limit disabled.
The scheduled workflow uses 12 minutes per scenario.
The longest configured sweep has five 70-second levels.
Timeouts cancel work through the Go context.
A driver must observe cancellation, and detached cleanup has its own deadline.

The runner logs each scenario as it starts and finishes.
A timeout marks that scenario as failed and excludes its samples from trends.
The next scenario gets a fresh deadline.
Cancelling the parent stops the run.

With `--artifact-dir`, the runner saves completed results in `results.partial.json` before starting the next scenario.
After an interruption, check this file and the last start message in the job log.
The workflow uses only the final `results.json` for the report and trends.

## Scenarios

```
./fission-benchmark list
```

| Scenario | Tags | Measures |
|---|---|---|
| `cold-start-poolmgr` / `cold-start-newdeploy` | latency, coldstart | first-request latency (specialization / scale-from-zero) |
| `warm-path` | latency, throughput | steady-state p50/p95/p99 + throughput |
| `concurrency-sweep` | latency, sweep | latency/throughput across concurrency levels |
| `payload-sweep` | latency, sweep | request-copy overhead across body sizes |
| `autoscale-newdeploy` | autoscale | HPA scale-up time + peak replicas under load |
| `build-time-python` | build | builder compile time for a source package |
| `router-index-scale` | controlplane, scale | router footprint under N synthetic Services/EndpointSlices |
| `route-churn` | controlplane, scale | route-table reconcile under many HTTPTriggers |
| `eventing-topic` | eventing, throughput, queue | durable topic publish latency, HTTP 429 rate and time to release the backlog |

Select with `--scenarios name1,name2` and/or `--tags smoke,latency`.
The `smoke` tag is a fast subset (cold-start-poolmgr + warm-path).

### HTTP measurements

Route probes and HTTP load targets require a complete 2xx response from the requested route.
They do not follow redirects.
Cold-start latency excludes leading 404 responses during route propagation.
It includes the first connection failure or other response and all retries through the first success.
Slow probes (at least five seconds) and failed probes log elapsed time and retry counts to stderr.

### Eventing measurements

`publish_error_rate` includes all failed attempts after warm-up.
`publish_429_rate` and `publish_other_error_rate` divide those failures by the same total attempt count.
`retention_drain_seconds` runs from the last request until the topic has no retained tail.
This includes polling and retention scheduling.
`settled_throughput` divides all acknowledged publishes, including warm-up, by elapsed time from load start through that confirmation.
These replace `consume_seconds` and `consume_throughput`, which mixed different measurement windows.
The benchmark requires an empty error topic and a source head at least as high as the number of acknowledgments.
It cannot detect duplicate deliveries.

## Run against a cluster

Any cluster reachable by your kubeconfig works.
Port-forward the router (and, optionally, Prometheus/pprof) first:

```
kubectl port-forward svc/router          8888:80   -n fission &
kubectl port-forward svc/router-internal 8889:8889 -n fission &
# optional, enables server-side capture:
kubectl port-forward svc/prometheus-operated 9090:9090 -n monitoring &

export PYTHON_RUNTIME_IMAGE=ghcr.io/fission/python-env   # scenarios skip if their image is unset

./fission-benchmark run \
  --tags smoke --duration 15s --warmup 5s --concurrency 20 \
  --router-url http://127.0.0.1:8888 \
  --api-call-counts \
  --prometheus-url http://127.0.0.1:9090 \
  --out results.json
```

Use `--api-call-counts` to include `apiserver_calls`.
The benchmark workflow enables this option.
It requires permission to list pods and get `pods/proxy` in the Fission namespace.
The harness reads `/metrics` on port 8080 of each router, executor and buildermgr pod before and after each scenario.
It compares each `rest_client_requests_total` label set per pod and checks the component and process start time.
New series count from zero.
If a series disappears or decreases, growth in another series cannot hide the loss.
For each valid repetition, stderr shows the total and nonzero counts by component, HTTP method and response code.
Host labels stay out of the log.
A missing component, failed read, restart, changed pod set or counter reset omits the count and prints a warning.
A valid zero remains zero.
The measurement includes background work in these processes.
The workflow combines the `kind-ci` and `benchmark` Skaffold profiles for HEAD.
The benchmark cluster has no Gateway API CRDs, so the second profile disables the HTTPRoute watch.
Earlier HEAD runs can include background requests that returned HTTP 404 for the missing API.
The benchmark profile also disables debug logging and router access logs to match the release charts.
CI checks the router deployment in both installations before measuring traffic.
Earlier HEAD runs with verbose logging include per-request connection tracing and access log overhead.
Compare those results separately.
The reads are sequential and each snapshot has a five-second timeout.

Earlier reports used the latest Prometheus scrapes.
A short scenario could get a zero count or include a previous scenario's requests.
Use direct measurements for both sides of a comparison.
`--prometheus-url` alone still enables the other Prometheus metrics.

The harness reads the router-internal HMAC secret from the `fission-internal-auth` Secret automatically (or `FISSION_INTERNAL_AUTH_SECRET`); the public-router data path needs no signing.
Each scenario runs in its own dedicated set of resources and cleans them up afterwards, even on failure.

## Report, gate, and compare

```
# Summary + threshold gate (exits non-zero on breach) + trend files:
./fission-benchmark report --in results.json \
  --thresholds config/thresholds.yaml \
  --summary summary.md \
  --trend-smaller trend-smaller.json --trend-bigger trend-bigger.json

# Version-vs-version (or gates on/off) comparison:
./fission-benchmark compare --base v1.26.json --head head.json --fail-on-regression
```

`thresholds.yaml` holds absolute SLOs; `compare` checks relative regressions.
Trend files are in the `benchmark-action/github-action-benchmark` format (latency = `customSmallerIsBetter`, throughput = `customBiggerIsBetter`).

## Configuration

`config/scenarios.default.yaml` sets counts, durations, concurrency, and sweeps; flags override it.
Tune the scale counts (`indexScaleCount`, `routeChurnCount`, `concurrencyLevels`) up for a large multi-node cluster — the defaults are sized for single-node kind.

## CI

`.github/workflows/benchmark.yaml` runs the suite on manual dispatch, a weekly schedule, and a smoke subset on pushes to `main`.
The weekly run also benchmarks released chart versions for baselining and publishes the gh-pages trend.
CI sends public requests to the router NodePort on the kind node.
The internal router and diagnostic endpoints still use local port forwards.
For high concurrency tests, use a reachable public service address with `--router-url`.
A separate port-forward stream per connection can exhaust containerd threads.
Compare latency and throughput across runs that use the same network path.

## Interpreting results

- Cold-start scenarios report a percentile distribution over N sequential iterations; the first iteration is typically the slowest.
- Warm-path/sweep latencies isolate router + proxy overhead (a single warm pod serves the load).
- Control-plane scenarios pair client-side counts with a server-side Prometheus/pprof snapshot under `--artifact-dir`.
- A scenario whose required runtime image is unset is reported as skipped, not failed.
