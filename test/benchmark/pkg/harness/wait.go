// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package harness

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	apiv1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/test/benchmark/pkg/loadgen"
)

// WaitForPoolReady polls until at least minReady generic runtime pods for the
// environment are Ready, across all namespaces (pool pods may run in a dedicated
// function namespace depending on tenancy config). This lets cold-start
// scenarios wait for a warm pool without specializing it.
func (e *Env) WaitForPoolReady(ctx context.Context, envName string, minReady int, timeout time.Duration) error {
	selector := labels.SelectorFromSet(labels.Set{
		fv1.ENVIRONMENT_NAME: envName,
		"managed":            "true",
	}).String()
	return Poll(ctx, timeout, 2*time.Second, func(ctx context.Context) (bool, error) {
		pods, err := e.Clients.Kube.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return false, err
		}
		return countReady(pods.Items) >= minReady, nil
	})
}

// countReady returns how many of the pods are Running + Ready.
func countReady(pods []apiv1.Pod) int {
	ready := 0
	for i := range pods {
		if podReady(&pods[i]) {
			ready++
		}
	}
	return ready
}

// WaitForRoutable warms the function through the trigger's primary method.
// A GET probe can never reach a POST-only trigger.
func (e *Env) WaitForRoutable(ctx context.Context, route RouteOptions, timeout time.Duration) error {
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: loadgen.StopRedirect}
	_, err := probeRoute(ctx, client, route.allowedMethods()[0], e.routerURL+route.URL, timeout, time.Second)
	return err
}

// MeasureColdStart excludes leading 404 responses while a route propagates.
// A failed connection can hide provisioning, so retain its full duration.
func MeasureColdStart(ctx context.Context, url string, timeout time.Duration) (time.Duration, error) {
	client := &http.Client{CheckRedirect: loadgen.StopRedirect}
	return probeRoute(ctx, client, http.MethodGet, url, timeout, 200*time.Millisecond)
}

func probeRoute(ctx context.Context, client *http.Client, method, url string, timeout, interval time.Duration) (time.Duration, error) {
	begin := time.Now()
	var first time.Time
	var attempts, leading404, disconnected, incomplete, status int
	err := Poll(ctx, timeout, interval, func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, method, url, nil)
		if err != nil {
			return false, err
		}
		attempts++
		start := time.Now()
		resp, err := client.Do(req)
		if err == nil {
			status = resp.StatusCode
			defer resp.Body.Close()
			_, err = io.Copy(io.Discard, resp.Body)
			if err != nil {
				incomplete++
			}
		} else {
			status = 0
			disconnected++
		}
		if first.IsZero() {
			if status == http.StatusNotFound {
				leading404++
				return false, nil
			}
			first = start
		}
		return err == nil && status >= 200 && status < 300, nil
	})
	end := time.Now()
	if elapsed := end.Sub(begin); err != nil || elapsed >= 5*time.Second {
		fmt.Fprintf(os.Stderr, "route probe method=%s elapsed=%s attempts=%d leading404=%d transport_errors=%d incomplete=%d last_status=%d success=%t\n",
			method, elapsed, attempts, leading404, disconnected, incomplete, status, err == nil)
	}
	if err != nil {
		return 0, err
	}
	return end.Sub(first), nil
}

func podReady(pod *apiv1.Pod) bool {
	if pod.Status.Phase != apiv1.PodRunning {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == apiv1.PodReady {
			return c.Status == apiv1.ConditionTrue
		}
	}
	return false
}

// Poll invokes fn every interval until it returns true, ctx is cancelled, or the
// timeout elapses. It is the single polling primitive shared by every wait in
// the suite (pod readiness, routability, package build, cold-start probing).
func Poll(ctx context.Context, timeout, interval time.Duration, fn func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := fn(ctx)
		if err != nil {
			return err
		}
		if ok {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}
