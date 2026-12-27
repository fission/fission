// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package poolmgr

import (
	"context"
	"math"
	"time"

	apiv1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/fission/fission/pkg/executor/fscache"
	"github.com/fission/fission/pkg/utils"
)

func (gp *GenericPool) checkMetricsApi() bool {
	apiGroups, err := gp.metricsClient.Discovery().ServerGroups()
	if err != nil {
		gp.logger.Error(err, "failed to discover API groups")
		return false
	}
	return utils.SupportedMetricsAPIVersionAvailable(apiGroups)
}

func (gp *GenericPool) updateCPUUtilizationSvc(ctx context.Context, envUID types.UID) {
	available := gp.checkMetricsApi()
	ticker := time.NewTicker(fscache.CPUPollInterval)
	defer ticker.Stop()

	if !available {
		ticker.Reset(180 * time.Second)
		gp.logger.Info("Metrics API not available")
	}

	serviceFunc := func(ctx context.Context) {
		podMetricsList, err := gp.metricsClient.MetricsV1beta1().PodMetricses(gp.fnNamespace).List(ctx, metav1.ListOptions{
			LabelSelector: "managed=false",
		})
		if err != nil {
			gp.logger.Error(err, "failed to fetch pod metrics list")
			return
		}
		gp.logger.V(1).Info("pods found", "length", len(podMetricsList.Items))
		for _, val := range podMetricsList.Items {
			var usage resource.Quantity
			for _, container := range val.Containers {
				usage.Add(container.Usage[apiv1.ResourceCPU])
			}
			gp.fsCache.UpdatePodCPUAt(envUID, val.Namespace, val.Name, usage, val.Timestamp.Time)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !available {
				available = gp.checkMetricsApi()
				if !available {
					continue
				}
				ticker.Reset(fscache.CPUPollInterval)
			}
			serviceFunc(ctx)
		}
	}
}

// Use the same 85% CPU threshold on specialization and restart.
func podCPUThreshold(pod *apiv1.Pod) resource.Quantity {
	var total resource.Quantity
	for _, container := range pod.Spec.Containers {
		total.Add(*container.Resources.Limits.Cpu())
	}
	return *resource.NewMilliQuantity(int64(math.Ceil(float64(total.MilliValue())*0.85)), resource.DecimalSI)
}
