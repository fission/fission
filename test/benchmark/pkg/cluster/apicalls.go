// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"math"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

type requestSeries struct {
	method, code, otherLabels string
}

type processCounters struct {
	component string
	start     float64
	calls     map[requestSeries]float64
}

// APICounters records the client-go counters for each measured process.
type APICounters map[types.UID]processCounters

// ReadAPICounters samples the same three components on every run. Reading
// /metrics through the pod proxy avoids stale or staggered Prometheus scrapes.
// The harness's own Kubernetes requests are outside these process counters.
func ReadAPICounters(ctx context.Context, kube kubernetes.Interface, namespace string) (APICounters, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pods := kube.CoreV1().Pods(namespace)
	list, err := pods.List(ctx, metav1.ListOptions{LabelSelector: "svc in (router,executor,buildermgr)"})
	if err != nil {
		return nil, fmt.Errorf("list control plane: %w", err)
	}
	missing := map[string]bool{"router": true, "executor": true, "buildermgr": true}
	snapshot := make(APICounters)
	for i := range list.Items {
		pod := &list.Items[i]
		if pod.DeletionTimestamp != nil || pod.UID == "" {
			return nil, fmt.Errorf("unstable pod %s", pod.Name)
		}
		raw, err := pods.ProxyGet("http", pod.Name, "8080", "metrics", nil).DoRaw(ctx)
		if err != nil {
			return nil, fmt.Errorf("read metrics from %s: %w", pod.Name, err)
		}
		counters, err := parseCounters(raw)
		if err != nil {
			return nil, fmt.Errorf("metrics from %s: %w", pod.Name, err)
		}
		counters.component = pod.Labels["svc"]
		snapshot[pod.UID] = counters
		delete(missing, pod.Labels["svc"])
	}
	for component := range missing {
		return nil, fmt.Errorf("missing %s pod", component)
	}
	return snapshot, nil
}

func parseCounters(raw []byte) (processCounters, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(bytes.NewReader(raw))
	if err != nil {
		return processCounters{}, err
	}
	start := families["process_start_time_seconds"].GetMetric()
	requests := families["rest_client_requests_total"].GetMetric()
	if len(start) != 1 || len(requests) == 0 {
		return processCounters{}, fmt.Errorf("missing process start or request counters")
	}
	c := processCounters{start: start[0].GetGauge().GetValue(), calls: make(map[requestSeries]float64, len(requests))}
	if !(c.start > 0) || math.IsInf(c.start, 0) {
		return processCounters{}, fmt.Errorf("invalid process start time")
	}
	for _, sample := range requests {
		counter := sample.GetCounter()
		v := counter.GetValue()
		if counter == nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return processCounters{}, fmt.Errorf("invalid request counter")
		}
		labels := make(map[string]string)
		for _, pair := range sample.GetLabel() {
			labels[pair.GetName()] = pair.GetValue()
		}
		key := requestSeries{method: labels["method"], code: labels["code"]}
		delete(labels, "method")
		delete(labels, "code")
		// Host and any future labels distinguish counters even when method
		// and status match. Keep their values out of the diagnostic log.
		encoded, err := json.Marshal(labels, json.Deterministic(true))
		if err != nil {
			return processCounters{}, fmt.Errorf("encode counter labels: %w", err)
		}
		key.otherLabels = string(encoded)
		if _, exists := c.calls[key]; exists {
			return processCounters{}, fmt.Errorf("duplicate request counter")
		}
		c.calls[key] = v
	}
	return c, nil
}

// Delta returns the total number of requests across comparable snapshots.
func (after APICounters) Delta(before APICounters) (float64, bool) {
	total, _, ok := after.Breakdown(before)
	return total, ok
}

// Breakdown checks every existing series before combining hosts and replicas.
// A new series starts at zero. A missing or decreasing series makes the
// measurement unreliable even when other counters on that pod grew.
func (after APICounters) Breakdown(before APICounters) (float64, map[string]float64, bool) {
	if len(before) == 0 || len(after) != len(before) {
		return 0, nil, false
	}
	var total float64
	byOperation := make(map[string]float64)
	for uid, a := range after {
		b, ok := before[uid]
		if !ok || a.start != b.start || a.component != b.component {
			return 0, nil, false
		}
		for key, old := range b.calls {
			if current, exists := a.calls[key]; !exists || current < old {
				return 0, nil, false
			}
		}
		for key, current := range a.calls {
			diff := current - b.calls[key]
			if diff != 0 {
				byOperation[a.component+"/"+key.method+"/"+key.code] += diff
				total += diff
			}
		}
	}
	if math.IsNaN(total) || math.IsInf(total, 0) {
		return 0, nil, false
	}
	return total, byOperation, true
}
