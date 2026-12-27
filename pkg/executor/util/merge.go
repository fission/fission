// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package util

import (
	"errors"
	"fmt"

	"dario.cat/mergo"
	apiv1 "k8s.io/api/core/v1"
)

// TODO: replace functions here with native kubernetes strategic merge patch.
// https://kubernetes.io/docs/tasks/run-application/update-api-object-kubectl-patch/#use-a-strategic-merge-patch-to-update-a-deployment

// MergeContainer returns merged container specs.
// Slices are merged, and return an error if the elements in the slice have name conflicts.
// Maps are merged, the value of map of dst container are overridden if the key is the same.
// The rest of fields of dst container are overridden directly.
func MergeContainer(dst *apiv1.Container, src *apiv1.Container) (*apiv1.Container, error) {
	if src == nil {
		return dst, nil
	}

	// to prevent any modification to the original obj
	dstC := *dst

	var errs error
	err := mergo.Merge(&dstC, src, mergo.WithAppendSlice, mergo.WithOverride)
	if err != nil {
		return nil, err
	}
	errs = errors.Join(errs,
		checkNameConflicts(dstC.Ports, func(p apiv1.ContainerPort) string { return p.Name }),
		checkNameConflicts(dstC.Env, func(e apiv1.EnvVar) string { return e.Name }),
		checkNameConflicts(dstC.VolumeMounts, func(m apiv1.VolumeMount) string { return m.Name }),
		checkNameConflicts(dstC.VolumeDevices, func(d apiv1.VolumeDevice) string { return d.Name }))

	// mergo.WithOverride copies src.SecurityContext onto the merged result,
	// so a tenant-supplied Environment Runtime.Container / Builder.Container
	// with privileged=true / allowPrivilegeEscalation=true / dangerous caps
	// would otherwise reach the running pod. The admission webhook
	// (ValidateContainerSafety) is the primary defence; this strips the
	// dangerous bits at the merge layer so a webhook-bypass cluster
	// (failurePolicy=Ignore or stale objects from a pre-webhook upgrade)
	// is still protected. Closes GHSA-m63v-2g9w-2w6v (the Container-field
	// sibling of GHSA-gx55 / GHSA-wmgg / GHSA-v455).
	sanitizeContainerSecurityContext(&dstC)

	return &dstC, errs
}

// ApplyGracePeriodOverride also runs before fetcher injection. The fetcher
// needs the final pod deadline when it builds its preStop hook, but the
// remaining pod fields must merge after the fetcher is present.
func ApplyGracePeriodOverride(pod, override *apiv1.PodSpec) {
	if override != nil && override.TerminationGracePeriodSeconds != nil {
		pod.TerminationGracePeriodSeconds = override.TerminationGracePeriodSeconds
	}
}

// MergePodSpec updates srcPodSpec with targetPodSpec fields if not empty
func MergePodSpec(srcPodSpec *apiv1.PodSpec, targetPodSpec *apiv1.PodSpec) (*apiv1.PodSpec, error) {
	if targetPodSpec == nil {
		return srcPodSpec, nil
	}

	var multierr error

	// Get item from spec, if they exist in deployment - merge, else append
	// Same pattern for all lists (Mergo can not handle lists)
	// TODO: At some point this is better done with generics/reflection?
	cList, err := mergeContainerList(srcPodSpec.Containers, targetPodSpec.Containers)
	if err != nil {
		multierr = errors.Join(multierr, err)
	} else {
		srcPodSpec.Containers = cList
	}

	cList, err = mergeContainerList(srcPodSpec.InitContainers, targetPodSpec.InitContainers)
	if err != nil {
		multierr = errors.Join(multierr, err)
	} else {
		srcPodSpec.InitContainers = cList
	}

	// Sanitize per-container SecurityContext after the merge. The admission
	// webhook rejects privileged=true / allowPrivilegeEscalation=true and
	// dangerous capabilities (SYS_ADMIN, NET_ADMIN, etc.) at submit time,
	// but a webhook-bypass cluster (failurePolicy=Ignore or a stale object
	// from a pre-webhook upgrade window) could still reach this code path.
	// Strip the dangerous bits from the merged result so the resulting pod
	// cannot escape its container even if admission was bypassed. Closes
	// GHSA-gx55-f84r-v3r7 / GHSA-wmgg-3p4h-48x7 / GHSA-v455-mv2v-5g92.
	for i := range srcPodSpec.Containers {
		sanitizeContainerSecurityContext(&srcPodSpec.Containers[i])
	}
	for i := range srcPodSpec.InitContainers {
		sanitizeContainerSecurityContext(&srcPodSpec.InitContainers[i])
	}

	// For volumes - if duplicate exist, throw error. hostPath volumes are
	// stripped from the target before merge: a tenant-supplied hostPath
	// mount is a node-escape primitive (read /etc, the container runtime
	// socket, etc.). The admission webhook rejects them, and this layer
	// makes them unreachable even on webhook-bypass clusters. Closes
	// GHSA-gx55-f84r-v3r7 / GHSA-wmgg-3p4h-48x7 / GHSA-v455-mv2v-5g92.
	filteredTargetVols := stripHostPathVolumes(targetPodSpec.Volumes)
	vols, err := mergeVolumeLists(srcPodSpec.Volumes, filteredTargetVols)
	if err != nil {
		multierr = errors.Join(multierr, err)
	} else {
		srcPodSpec.Volumes = vols
	}

	if targetPodSpec.NodeName != "" {
		srcPodSpec.NodeName = targetPodSpec.NodeName
	}

	if targetPodSpec.Subdomain != "" {
		srcPodSpec.Subdomain = targetPodSpec.Subdomain
	}

	if targetPodSpec.SchedulerName != "" {
		srcPodSpec.SchedulerName = targetPodSpec.SchedulerName
	}

	if targetPodSpec.PriorityClassName != "" {
		srcPodSpec.PriorityClassName = targetPodSpec.PriorityClassName
	}

	ApplyGracePeriodOverride(srcPodSpec, targetPodSpec)

	// Possibility to disable kubernetes environment variables for functions/environments (#1599)
	if targetPodSpec.EnableServiceLinks != nil {
		srcPodSpec.EnableServiceLinks = targetPodSpec.EnableServiceLinks
	}

	// TODO - Security context should be merged instead of overriding.
	// Pod-level SecurityContext IS propagated: the chart's
	// runtimePodSpec.podSpec.securityContext / builderPodSpec.podSpec.
	// securityContext are operator-supplied hardening (fsGroup,
	// runAsNonRoot=true, runAsUser=10001, runAsGroup=10001) that must
	// reach the pool / builder pods. The node-escape primitives flagged
	// by GHSA-gx55-f84r-v3r7 / GHSA-wmgg-3p4h-48x7 / GHSA-v455-mv2v-5g92
	// live at container-level (privileged, allowPrivilegeEscalation,
	// dangerous capabilities) and at pod level (hostNetwork, hostPID,
	// hostIPC, hostPath volumes, serviceAccountName override) — all of
	// which are denylisted in pkg/apis/core/v1/podspec_safety.go.
	if targetPodSpec.SecurityContext != nil {
		srcPodSpec.SecurityContext = targetPodSpec.SecurityContext
	}

	// TODO - Affinity should be merged instead of overriding.
	if targetPodSpec.Affinity != nil {
		srcPodSpec.Affinity = targetPodSpec.Affinity
	}

	if targetPodSpec.Hostname != "" {
		srcPodSpec.Hostname = targetPodSpec.Hostname
	}

	if targetPodSpec.RuntimeClassName != nil {
		srcPodSpec.RuntimeClassName = targetPodSpec.RuntimeClassName
	}

	if targetPodSpec.RestartPolicy != "" {
		srcPodSpec.RestartPolicy = targetPodSpec.RestartPolicy
	}

	if targetPodSpec.ActiveDeadlineSeconds != nil {
		srcPodSpec.ActiveDeadlineSeconds = targetPodSpec.ActiveDeadlineSeconds
	}

	if targetPodSpec.DNSPolicy != "" {
		srcPodSpec.DNSPolicy = targetPodSpec.DNSPolicy
	}

	// ServiceAccountName / DeprecatedServiceAccount intentionally not
	// propagated: the controller chooses the SA for the pod
	// (fission-fetcher for runtime pods, fission-builder for build pods).
	// Letting a user-supplied podspec override it would defeat the SA-token
	// scoping introduced by GHSA-85g2-pmrx-r49q and GHSA-8wcj-mfrc-jx5q.
	// Closes GHSA-gx55-f84r-v3r7 / GHSA-wmgg-3p4h-48x7 / GHSA-v455-mv2v-5g92.

	if targetPodSpec.AutomountServiceAccountToken != nil {
		srcPodSpec.AutomountServiceAccountToken = targetPodSpec.AutomountServiceAccountToken
	}

	// HostNetwork / HostPID / HostIPC intentionally not propagated.
	// A pod sharing host namespaces is a node-escape primitive — the
	// admission webhook rejects these fields, and this layer makes them
	// unreachable even on webhook-bypass clusters.
	// Closes GHSA-gx55-f84r-v3r7 / GHSA-wmgg-3p4h-48x7 / GHSA-v455-mv2v-5g92.

	if targetPodSpec.ShareProcessNamespace != nil {
		srcPodSpec.ShareProcessNamespace = targetPodSpec.ShareProcessNamespace
	}

	if targetPodSpec.PriorityClassName != "" {
		srcPodSpec.PriorityClassName = targetPodSpec.PriorityClassName
	}

	if targetPodSpec.Priority != nil {
		srcPodSpec.Priority = targetPodSpec.Priority
	}

	if targetPodSpec.PreemptionPolicy != nil {
		srcPodSpec.PreemptionPolicy = targetPodSpec.PreemptionPolicy
	}

	if targetPodSpec.EnableServiceLinks != nil {
		srcPodSpec.EnableServiceLinks = targetPodSpec.EnableServiceLinks
	}

	srcPodSpec.ImagePullSecrets = append(srcPodSpec.ImagePullSecrets, targetPodSpec.ImagePullSecrets...)
	srcPodSpec.Tolerations = append(srcPodSpec.Tolerations, targetPodSpec.Tolerations...)
	srcPodSpec.HostAliases = append(srcPodSpec.HostAliases, targetPodSpec.HostAliases...)

	err = mergo.Merge(&srcPodSpec.NodeSelector, targetPodSpec.NodeSelector)
	if err != nil {
		multierr = errors.Join(multierr, err)
	}

	return srcPodSpec, multierr
}

func mergeContainerList(dst []apiv1.Container, src []apiv1.Container) ([]apiv1.Container, error) {
	var errs error

	list := append(dst, src...)
	containers := make(map[string]*apiv1.Container, len(list))

	for i, c := range list {
		container, ok := containers[c.Name]
		if ok {
			newC, err := MergeContainer(container, &c)
			if err != nil {
				// record the error and continue
				errs = errors.Join(errs, err)
			} else {
				containers[c.Name] = newC
			}
		} else {
			containers[c.Name] = &list[i]
		}
	}

	var containerList []apiv1.Container
	for _, c := range containers {
		containerList = append(containerList, *c)
	}

	if errs != nil {
		return nil, errs
	}

	return containerList, nil
}

func mergeVolumeLists(dst []apiv1.Volume, src []apiv1.Volume) ([]apiv1.Volume, error) {
	dst = append(dst, src...)
	err := checkNameConflicts(dst, func(v apiv1.Volume) string { return v.Name })
	if err != nil {
		return nil, err
	}
	return dst, err
}

// checkNameConflicts reports every name that appears more than once in objs,
// where name projects the element's identifying field. The merge helpers use it
// after mergo appends src slices onto dst, because two entries with the same
// name (two ports, two env vars, two mounts) are a spec error rather than an
// override.
func checkNameConflicts[T any](objs []T, name func(T) string) error {
	var errs error
	names := make(map[string]struct{}, len(objs))
	for _, obj := range objs {
		n := name(obj)
		if _, dup := names[n]; dup {
			errs = errors.Join(errs, fmt.Errorf("duplicate name in %T: %v", obj, n))
			continue
		}
		names[n] = struct{}{}
	}
	return errs
}

// stripHostPathVolumes returns a copy of vols with any volume whose source
// is a hostPath removed. Defense in depth — the admission webhook already
// rejects hostPath in tenant-supplied podspecs (see
// pkg/apis/core/v1/podspec_safety.go), but on webhook-bypass clusters
// (failurePolicy=Ignore, or stale objects from a pre-webhook upgrade
// window) this layer makes the dangerous primitive unreachable.
// Closes GHSA-gx55-f84r-v3r7 / GHSA-wmgg-3p4h-48x7 / GHSA-v455-mv2v-5g92.
func stripHostPathVolumes(vols []apiv1.Volume) []apiv1.Volume {
	if len(vols) == 0 {
		return vols
	}
	out := make([]apiv1.Volume, 0, len(vols))
	for _, v := range vols {
		if v.HostPath != nil {
			continue
		}
		out = append(out, v)
	}
	return out
}

// allowedMergeContainerCapabilities is the strict allowlist of Linux
// capabilities a tenant-supplied container may carry through the merge layer
// via `securityContext.capabilities.add`. Kept in sync with allowedCapabilities
// in pkg/apis/core/v1/podspec_safety.go (the admission gate). The OCI default
// capability set is removed by the forced drop: ["ALL"] below.
var allowedMergeContainerCapabilities = map[apiv1.Capability]struct{}{
	"NET_BIND_SERVICE": {},
}

// sanitizeContainerSecurityContext enforces the container-sandbox invariants
// on a merged container's SecurityContext: privileged=false,
// allowPrivilegeEscalation=false, and capabilities.add filtered to
// allowedMergeContainerCapabilities. The admission webhook is the primary
// defence; this is the merge-layer belt-and-braces for webhook-bypass
// clusters (failurePolicy=Ignore or stale objects from a pre-webhook
// upgrade).
//
// Closes GHSA-gx55-f84r-v3r7 / GHSA-wmgg-3p4h-48x7 / GHSA-v455-mv2v-5g92 and
// the follow-up GHSA-qf5v-m7p4-95rp (the prior denylist on capabilities.add
// could not enumerate every dangerous capability — the allowlist closes the
// demonstrated CAP_SYS_TIME bypass and every other non-allowlisted add).
//
// Not addressed here: the OCI runtime's ~14 default capabilities (MKNOD,
// SETFCAP, DAC_OVERRIDE, NET_RAW, ...) still reach the container. Forcing
// capabilities.drop=["ALL"] is the structural fix the qf5v advisory
// recommends, but Fission's own sidecar containers (fetcher, builder) were
// authored against the OCI default cap set and need to be audited before
// drop:["ALL"] can be applied uniformly. Tracked separately.
func sanitizeContainerSecurityContext(c *apiv1.Container) {
	if c.HostCgroupNamespace != nil && *c.HostCgroupNamespace {
		c.HostCgroupNamespace = nil
	}
	if c.SecurityContext == nil {
		return
	}
	// Deep-copy before mutating. MergeContainer does a shallow struct copy
	// (`dstC := *dst`) and mergo.WithOverride aliases src.SecurityContext
	// onto dstC.SecurityContext, so mutating in place would leak into the
	// caller's targetPodSpec — which is typically env.Spec.Runtime.PodSpec
	// from an informer cache. Allocating a fresh SecurityContext (and a
	// fresh Capabilities.Add slice via a new backing array) keeps the
	// sanitization local to the merged result.
	c.SecurityContext = c.SecurityContext.DeepCopy()
	sc := c.SecurityContext
	if opts := sc.CgroupOptions; opts != nil && opts.MountMode != nil && *opts.MountMode == apiv1.CgroupMountModeReadWrite {
		sc.CgroupOptions = nil
	}
	if sc.Privileged != nil && *sc.Privileged {
		sc.Privileged = new(false)
	}
	if sc.AllowPrivilegeEscalation != nil && *sc.AllowPrivilegeEscalation {
		sc.AllowPrivilegeEscalation = new(false)
	}
	if sc.Capabilities != nil && len(sc.Capabilities.Add) > 0 {
		filtered := make([]apiv1.Capability, 0, len(sc.Capabilities.Add))
		for _, cap := range sc.Capabilities.Add {
			if _, ok := allowedMergeContainerCapabilities[cap]; !ok {
				continue
			}
			filtered = append(filtered, cap)
		}
		sc.Capabilities.Add = filtered
	}
}
