<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Third-party dependencies of the operator

Policy: `kingres/docs/dev/coding-standards.md`, section 3 (standard library first; a licence compatible with AGPL-3.0; MIT, BSD, ISC and Apache-2.0 are accepted, and MPL-2.0 was accepted by the owner; GPL-only and AGPL-only code is not). This module is separate from `kingres/control-plane` so that these modules never enter `kingresd` (decision K-k, design F28 and section 18); nothing in `kingres/control-plane/go.mod` changes. The `internal/formation` and `internal/kingres` packages use the standard library only, so that the one-shot Job of the chart does not carry the controller libraries.

Licences were read from the LICENSE file of each module version in the module cache and classified by their text (Apache License, MIT, BSD three-clause with the "neither the name" clause, BSD two-clause, ISC). No module is under a licence other than these five, and none is under the MPL, the GPL or the AGPL. The lists were produced with `go list -deps` on 2026-11-30; the decision is recorded in [ADR 0053](../docs/adr/0053-kingresdb-on-kubernetes-is-a-helm-chart-and-an-operator-that-leave-failover-to-kingresd.md) and the module count is spike S7 of the design.

## Direct requirements (`go.mod`)

| Module | Version | Licence | Why the standard library is not enough |
|---|---|---|---|
| `k8s.io/apimachinery` | v0.37.3 | Apache-2.0 | The types of metadata, conditions and the runtime scheme of the API. |
| `k8s.io/client-go` | v0.37.3 | Apache-2.0 | The Kubernetes client and the scheme of the built-in types (dependency of controller-runtime, imported for the scheme). |
| `sigs.k8s.io/controller-runtime` | v0.25.3 | Apache-2.0 | The manager, the work queue, leader election, the cached client and the fake client of the tests. The reason for the module (K-k): the conventions every operator uses. |
| `sigs.k8s.io/yaml` | v1.6.0 | Apache-2.0 | Reads the REST contract and the CRD in the tests (YAML to JSON with the field names of the types). |
| `k8s.io/apiextensions-apiserver` | v0.37.3 | Apache-2.0 | Test only: the CRD validation, the schema defaulting and the CEL validator of the API server, so that the CEL rules of the CRD are compiled, costed and run without a cluster. |
| `k8s.io/apiserver` | v0.37.3 | Apache-2.0 | Test only: the CEL cost budget of the API server (dependency of the CEL validator). |

## Linked into the `kingres-operator` binary (64 modules, with the operator itself)

Every one is a dependency of controller-runtime and client-go (the Kubernetes API machinery, the JSON and YAML libraries, the logging and metrics libraries).

| Module | Version | Licence |
|---|---|---|
| `github.com/beorn7/perks` | v1.0.1 | MIT |
| `github.com/cespare/xxhash/v2` | v2.3.0 | MIT |
| `github.com/davecgh/go-spew` | v1.1.2-0.20180830191138-d8f796af33cc | ISC |
| `github.com/emicklei/go-restful/v3` | v3.13.0 | MIT |
| `github.com/evanphx/json-patch/v5` | v5.9.11 | BSD-3-Clause |
| `github.com/fsnotify/fsnotify` | v1.9.0 | BSD-3-Clause |
| `github.com/fxamacker/cbor/v2` | v2.9.1 | MIT |
| `github.com/go-logr/logr` | v1.4.4 | Apache-2.0 |
| `github.com/go-logr/zapr` | v1.3.0 | Apache-2.0 |
| `github.com/go-openapi/jsonpointer` | v1.0.0 | Apache-2.0 |
| `github.com/go-openapi/jsonreference` | v1.0.0 | Apache-2.0 |
| `github.com/go-openapi/swag` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/cmdutils` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/conv` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/fileutils` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/jsonutils` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/loading` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/mangling` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/netutils` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/pools` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/stringutils` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/typeutils` | v0.28.0 | Apache-2.0 |
| `github.com/go-openapi/swag/yamlutils` | v0.28.0 | Apache-2.0 |
| `github.com/google/gnostic-models` | v0.7.1 | Apache-2.0 |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause |
| `github.com/json-iterator/go` | v1.1.12 | MIT |
| `github.com/modern-go/concurrent` | v0.0.0-20180306012644-bacd9c7ef1dd | Apache-2.0 |
| `github.com/modern-go/reflect2` | v1.0.3-0.20250322232337-35a7c28c31ee | Apache-2.0 |
| `github.com/munnerz/goautoneg` | v0.0.0-20191010083416-a7dc8b61c822 | BSD-3-Clause |
| `github.com/pmezard/go-difflib` | v1.0.1-0.20181226105442-5d4384ee4fb2 | BSD-2-Clause |
| `github.com/prometheus/client_golang` | v1.24.0 | Apache-2.0 |
| `github.com/prometheus/client_model` | v0.6.2 | Apache-2.0 |
| `github.com/prometheus/common` | v0.70.0 | Apache-2.0 |
| `github.com/prometheus/procfs` | v0.21.1 | Apache-2.0 |
| `github.com/spf13/pflag` | v1.0.10 | BSD-3-Clause |
| `github.com/x448/float16` | v0.8.4 | MIT |
| `go.uber.org/multierr` | v1.11.0 | MIT |
| `go.uber.org/zap` | v1.27.1 | MIT |
| `go.yaml.in/yaml/v2` | v2.4.4 | Apache-2.0 |
| `go.yaml.in/yaml/v3` | v3.0.6 | Apache-2.0 |
| `golang.org/x/net` | v0.63.0 | BSD-3-Clause |
| `golang.org/x/oauth2` | v0.36.0 | BSD-3-Clause |
| `golang.org/x/sync` | v0.25.0 | BSD-3-Clause |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause |
| `golang.org/x/term` | v0.48.0 | BSD-3-Clause |
| `golang.org/x/text` | v0.44.0 | BSD-3-Clause |
| `golang.org/x/time` | v0.15.0 | BSD-3-Clause |
| `gomodules.xyz/jsonpatch/v2` | v2.4.0 | Apache-2.0 |
| `google.golang.org/protobuf` | v1.36.12 | BSD-3-Clause |
| `gopkg.in/evanphx/json-patch.v4` | v4.13.0 | BSD-3-Clause |
| `gopkg.in/inf.v0` | v0.9.1 | BSD-3-Clause |
| `k8s.io/api` | v0.37.3 | Apache-2.0 |
| `k8s.io/apiextensions-apiserver` | v0.37.3 | Apache-2.0 |
| `k8s.io/apimachinery` | v0.37.3 | Apache-2.0 |
| `k8s.io/client-go` | v0.37.3 | Apache-2.0 |
| `k8s.io/klog/v2` | v2.140.0 | Apache-2.0 |
| `k8s.io/kube-openapi` | v0.0.0-20260721132016-d427ff9ee9ad | Apache-2.0 |
| `k8s.io/utils` | v0.0.0-20260626114624-be93311217bd | Apache-2.0 |
| `sigs.k8s.io/controller-runtime` | v0.25.3 | Apache-2.0 |
| `sigs.k8s.io/json` | v0.0.0-20250730193827-2d320260d730 | Apache-2.0 |
| `sigs.k8s.io/randfill` | v1.0.0 | Apache-2.0 |
| `sigs.k8s.io/structured-merge-diff/v6` | v6.4.2 | Apache-2.0 |
| `sigs.k8s.io/yaml` | v1.6.0 | Apache-2.0 |

## Build and test only (not linked into the binary)

Pulled in by the tests (the fake client, the CRD validation with CEL, the test frameworks of the libraries). The list is what `go list -deps -test ./...` adds to the table above.

| Module | Version | Licence |
|---|---|---|
| `cel.dev/expr` | v0.25.3 | Apache-2.0 |
| `github.com/antlr4-go/antlr/v4` | v4.13.1 | BSD-2-Clause |
| `github.com/blang/semver/v4` | v4.0.0 | MIT |
| `github.com/cenkalti/backoff/v7` | v7.0.3 | MIT |
| `github.com/felixge/httpsnoop` | v1.1.0 | MIT |
| `github.com/go-logr/stdr` | v1.2.2 | Apache-2.0 |
| `github.com/google/cel-go` | v0.29.2 | Apache-2.0 |
| `github.com/grpc-ecosystem/grpc-gateway/v2` | v2.34.0 | BSD-3-Clause |
| `github.com/inconshreveable/mousetrap` | v1.1.0 | Apache-2.0 |
| `github.com/spf13/cobra` | v1.10.2 | Apache-2.0 |
| `go.opentelemetry.io/auto/sdk` | v1.2.2 | Apache-2.0 |
| `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` | v0.70.0 | Apache-2.0 |
| `go.opentelemetry.io/otel` | v1.48.0 | Apache-2.0 |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace` | v1.48.0 | Apache-2.0 |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc` | v1.48.0 | Apache-2.0 |
| `go.opentelemetry.io/otel/log` | v1.48.0 | Apache-2.0 |
| `go.opentelemetry.io/otel/metric` | v1.48.0 | Apache-2.0 |
| `go.opentelemetry.io/otel/sdk` | v1.48.0 | Apache-2.0 |
| `go.opentelemetry.io/otel/trace` | v1.48.0 | Apache-2.0 |
| `go.opentelemetry.io/proto/otlp` | v1.11.0 | Apache-2.0 |
| `golang.org/x/exp` | v0.0.0-20261113113407-e3970619a1a4 | BSD-3-Clause |
| `google.golang.org/genproto/googleapis/api` | v0.0.0-20261202194610-22e8acf14972 | Apache-2.0 |
| `google.golang.org/genproto/googleapis/rpc` | v0.0.0-20261202194610-22e8acf14972 | Apache-2.0 |
| `google.golang.org/grpc` | v1.85.0 | Apache-2.0 |
| `k8s.io/apiserver` | v0.37.3 | Apache-2.0 |
| `k8s.io/component-base` | v0.37.3 | Apache-2.0 |
| `sigs.k8s.io/apiserver-network-proxy/konnectivity-client` | v0.36.0 | Apache-2.0 |

## Generator (a tool, not linked into any binary)

`sigs.k8s.io/controller-tools` v0.23.0 (Apache-2.0) is pinned as a `tool` in `go.mod` and run as `go tool controller-gen` by `scripts/generate.sh`. It writes `zz_generated.deepcopy.go` and the CRD in `config/crd/bases`; both are committed, and `scripts/generate.sh --check` fails when they are out of date. Its own dependencies (52 modules, all under the five licences above) are in `go.sum` and are not part of the operator.

## Counts (spike S7)

`go list -m all`: 203 modules in the graph; 63 linked into the binary; 90 in the binary and its tests; 52 for the generator.
