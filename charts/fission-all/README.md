# fission-all

[Fission](https://fission.io/) is a framework for serverless functions on Kubernetes.

## Prerequisites

- Kubernetes 1.28+
- Helm 3+

## Get Repo Info

```console
helm repo add fission-charts https://fission.github.io/fission-charts
helm repo update
```

_See [helm repo](https://helm.sh/docs/helm/helm_repo/) for command documentation._

## Install Chart

Replace `{{appVersion}}` with [the latest Fission version](https://github.com/fission/fission/releases/latest).
![GitHub release (latest SemVer)](https://img.shields.io/github/v/release/fission/fission)

```console
# Helm
$ export FISSION_NAMESPACE="fission"
$ kubectl create namespace $FISSION_NAMESPACE
$ kubectl create -k "github.com/fission/fission/crds/v1?ref={{appVersion}}"
$ helm install [RELEASE_NAME] fission-charts/fission-all --namespace fission
```

_See [configuration](#configuration) below._

_See [helm install](https://helm.sh/docs/helm/helm_install/) for command documentation._

## Dependencies

By default, this chart installs additional, dependent charts:

- [prometheus-community/prometheus](https://github.com/prometheus-community/helm-charts/tree/main/charts/prometheus)

To disable dependencies during installation, see [multiple releases](#multiple-releases) below.

_See [helm dependency](https://helm.sh/docs/helm/helm_dependency/) for command documentation._

## Uninstall Chart

```console
# Helm
$ helm uninstall [RELEASE_NAME]
```

This removes all the Kubernetes components associated with the chart and deletes the release.

_See [helm uninstall](https://helm.sh/docs/helm/helm_uninstall/) for command documentation._

CRDs are not removed by this chart and should be manually cleaned up:

`{{version}}` references the version you used during the installation of chart.
`{{appVersion}}` references the application version used during the installation of chart.

```console
kubectl delete -k "github.com/fission/fission/crds/v1?ref={{appVersion}}"
```

OR

You can list all Fission CRDs and clean them up with `kubectl delete crd` command.

```console
kubectl get crds| grep ".fission.io"
```

## Upgrading Chart

CRDs created by this chart are not updated by default and should be manually updated.

`{{appVersion}}` references the version you are upgrading to ![GitHub release (latest SemVer)](https://img.shields.io/github/v/release/fission/fission)

```console
kubectl replace -k "github.com/fission/fission/crds/v1?ref={{appVersion}}"
```

```console
# Helm
$ helm upgrade [RELEASE_NAME] fission-charts/fission-all
```

_See [configuration](#configuration) below._

_See [helm upgrade](https://helm.sh/docs/helm/helm_upgrade/) for command documentation._

### Webhook certificates

A standard Helm upgrade reuses the generated serving certificate when the release,
DNS names and Secret data still match and more than 30 days of validity remain.
The chart records the expiry in the `fission.io/cert-not-after` annotation on `fission-webhook-certs`.
New certificates last one year.
Helm checks expiry only during an upgrade.
Schedule an upgrade in the last 30 days before expiry or use cert-manager for automatic renewal.

The first upgrade from a chart without these annotations generates a new certificate.
To force rotation, set `webhook.regenerateCerts=true` for one upgrade and reset it to `false` afterward.
During rotation, Kubernetes can reject Fission resource writes until the webhook pods reload the Secret.
Admission stays fail-closed.

Offline renderers such as `helm template` cannot look up the installed Secret.
For GitOps, use `webhook.certManager.enabled=true` with cert-manager installed,
or supply a stable `webhook.crtPEM` and `webhook.keyPEM` pair through your deployment system.
The rotation flag applies only to chart-generated certificates.

### Upgrading an existing Release to a new major version

A major chart version change (like v1.2.3 -> v2.0.0) indicates that there is an incompatible breaking change needing manual actions.

### Upgrade from 1.18.x to 1.20.x

We have removed controller service from fission-all chart.

### Upgrade from 1.17.x to 1.18.x

With 1.18.x, we have major change in the way we are deploying Fission.
We have added parameters `defaultNamespace`, `additionalFissionNamespaces`, `functionNamespace` and `builderNamespace` to manage the namespaces.
We watch and manage specific namespaces for Fission resources configured via `defaultNamespace` and `additionalFissionNamespaces` parameters.
You dont need to worry about `builderNamespace` and `functionNamespace` parameters, unless you want to consider legacy Fission resources.

Please refer to [core changes](https://fission.io/docs/releases/v1.18.0/#fission-core-changes) for more details.

### Upgrade from 1.16.x to 1.17.x

By default, Fission runs with the default security context. This means that it will be run as root. We have added settings in Helm chart for securityContext across all services in Fission. You can enable recommended securityContext settings during Fission installation.

Please refer to [security context settings](https://fission.io/docs/releases/v1.17.0/#security-context-setting-for-fission-installation) for more details.

### Upgrade from 1.15.x to 1.16.x

If you have been using `prometheus.enabled=true` in your fission-all chart, you will need to deploy the prometheus using prometheus community supported chart.
We have removed prometheus dependency from fission-all chart.
We would recommend [prometheus-community/prometheus](https://artifacthub.io/packages/helm/prometheus-community/prometheus) or [prometheus-community/kube-prometheus-stack](https://artifacthub.io/packages/helm/prometheus-community/kube-prometheus-stack) chart.

### Upgrade from 1.14.x to 1.15.x

With 1.15.x release, following changes are made:

- `fission-core` chart is removed
- `fission-all` chart is made similar `fission-core` chart
- In the `fission-all` chart, the following components are disabled which were enabled by default earlier. If you want to enable them, please use `--set` flag.

  - nats - Set `nats.enabled=true` to enable Fission Nats integration
  - prometheus - Set `prometheus.enabled=true` to install Prometheus with Fission
  - canaryDeployment - Set `canaryDeployment.enabled=true` to enable Canary Deployment

## Migrating from fission-core chart

With the release of Fission v1.15.x, the fission-core chart was removed.
Fission-all is now exactly similar to fission-core and can be used to migrate from fission-core.

If you are upgrading from the fission-core chart, you can use the following command to migrate with required changes.

```console
 helm upgrade [RELEASE_NAME] fission-charts/fission-all --namespace fission
 ```

## Configuration

See [Customizing the Chart Before Installing](https://helm.sh/docs/intro/using_helm/#customizing-the-chart-before-installing). To see all configurable options with detailed comments:

```console
helm show values fission-charts/fission-all
```

You may also `helm show values` on this chart's [dependencies](#dependencies) for additional options.

### Multiple releases

The same chart can be used to run multiple Fission instances in the same cluster if required.
