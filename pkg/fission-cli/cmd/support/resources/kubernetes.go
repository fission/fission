// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package resources

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sync"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/fission/fission/pkg/fission-cli/console"
)

const (
	KubernetesService    = "Service"
	KubernetesDeployment = "Deployment"
	KubernetesPod        = "Pod"
	KubernetesHPA        = "HPA"
	KubernetesNode       = "Node"
	KubernetesDaemonSet  = "DaemonSet"
)

// Kubernetes Version
type KubernetesVersion struct {
	client kubernetes.Interface
}

func NewKubernetesVersion(clientset kubernetes.Interface) Resource {
	return KubernetesVersion{client: clientset}
}

func (res KubernetesVersion) Dump(ctx context.Context, dumpDir string) {
	serverVer, err := res.client.Discovery().ServerVersion()
	if err != nil {
		console.Error(fmt.Sprintf("Error setting up kubernetes client: %v", err))
		return
	}

	file := fmt.Sprintf("%v/%v", dumpDir, "kubernetes-version.txt")
	writeToFile(file, serverVer)
}

// Kubernetes Object Dumper
type KubernetesObjectDumper struct {
	client   kubernetes.Interface
	objType  string
	selector string
}

func NewKubernetesObjectDumper(clientset kubernetes.Interface, objType string, selector string) Resource {
	return KubernetesObjectDumper{
		client:   clientset,
		objType:  objType,
		selector: selector,
	}
}

func (res KubernetesObjectDumper) Dump(ctx context.Context, dumpDir string) {
	switch res.objType {
	case KubernetesService:
		objs, err := res.client.CoreV1().Services(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: res.selector})
		if err != nil {
			console.Error(fmt.Sprintf("Error getting %v list with selector %v: %v", res.objType, res.selector, err))
			return
		}

		for _, item := range objs.Items {
			item = serviceClean(item)
			f := getFileName(dumpDir, item.ObjectMeta)
			writeToFile(f, item)
		}

	case KubernetesDeployment:
		objs, err := res.client.AppsV1().Deployments(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: res.selector})
		if err != nil {
			console.Error(fmt.Sprintf("Error getting %v list with selector %v: %v", res.objType, res.selector, err))
			return
		}

		for _, item := range objs.Items {
			f := getFileName(dumpDir, item.ObjectMeta)
			writeToFile(f, item)
		}

	case KubernetesPod:
		objs, err := res.client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: res.selector})
		if err != nil {
			console.Error(fmt.Sprintf("Error getting %v list with selector %v: %v", res.objType, res.selector, err))
			return
		}

		for _, item := range objs.Items {
			f := getFileName(dumpDir, item.ObjectMeta)
			writeToFile(f, item)
		}

	case KubernetesHPA:
		objs, err := res.client.AutoscalingV2().HorizontalPodAutoscalers(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: res.selector})
		if err != nil {
			console.Error(fmt.Sprintf("Error getting %v list with selector %v: %v", res.objType, res.selector, err))
			return
		}

		for _, item := range objs.Items {
			f := getFileName(dumpDir, item.ObjectMeta)
			writeToFile(f, item)
		}

	case KubernetesDaemonSet:
		objs, err := res.client.AppsV1().DaemonSets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: res.selector})
		if err != nil {
			console.Error(fmt.Sprintf("Error getting %v list with selector %v: %v", res.objType, res.selector, err))
			return
		}

		for _, item := range objs.Items {
			f := getFileName(dumpDir, item.ObjectMeta)
			writeToFile(f, item)
		}

	case KubernetesNode:
		objs, err := res.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{LabelSelector: res.selector})
		if err != nil {
			console.Error(fmt.Sprintf("Error getting %v list with selector %v: %v", res.objType, res.selector, err))
			return
		}

		for _, item := range objs.Items {
			item = nodeClean(item)
			// Node doesn't have namespace value, use name here
			f := filepath.Clean(fmt.Sprintf("%v/%v", dumpDir, item.Name))
			writeToFile(f, item)
		}

	default:
		console.Error(fmt.Sprintf("Unknown type: %v", res.objType))
		return
	}
}

// serviceClean remove sensitive data(e.g. public IP, external name) from service objects
func serviceClean(svc corev1.Service) corev1.Service {
	svc.Spec.ExternalIPs = []string{}
	svc.Spec.LoadBalancerIP = "" //nolint:staticcheck // Redact legacy addresses from support bundles.
	svc.Spec.LoadBalancerSourceRanges = []string{}
	svc.Spec.ExternalName = ""
	svc.Status.LoadBalancer = corev1.LoadBalancerStatus{}
	return svc
}

func nodeClean(node corev1.Node) corev1.Node {

	var nodeAddresses []corev1.NodeAddress
	for _, address := range node.Status.Addresses {
		// use whitelist to filter the necessary information for debugging
		if address.Type == "InternalIP" || address.Type == "Hostname" {
			nodeAddresses = append(nodeAddresses, address)
		}
	}
	node.Status.Addresses = nodeAddresses

	return node
}

type KubernetesPodLogDumper struct {
	client        kubernetes.Interface
	labelSelector string
}

func NewKubernetesPodLogDumper(clientset kubernetes.Interface, selector string) Resource {
	return KubernetesPodLogDumper{
		client:        clientset,
		labelSelector: selector,
	}
}

func (res KubernetesPodLogDumper) Dump(ctx context.Context, dumpDir string) {
	l, err := res.client.CoreV1().
		Pods(metav1.NamespaceAll).
		List(ctx, metav1.ListOptions{LabelSelector: res.labelSelector})
	if err != nil {
		console.Error(fmt.Sprintf("Error getting controller list: %v", err))
		return
	}

	wg := &sync.WaitGroup{}

	for _, p := range l.Items {
		wg.Go(func() {
			dumpPodContainerLogs(ctx, res.client, p, dumpDir)
		})
	}

	wg.Wait()
}

// dumpPodContainerLogs writes one file per container in pod.
func dumpPodContainerLogs(ctx context.Context, client kubernetes.Interface, pod corev1.Pod, dumpDir string) {
	// slices.Concat rather than append(Containers, InitContainers...): append
	// would write into Containers' spare capacity when it has any, editing the
	// pod object this function was handed.
	for _, container := range slices.Concat(pod.Spec.Containers, pod.Spec.InitContainers) {
		dumpOneContainerLog(ctx, client, pod, container.Name, dumpDir)
	}
}

// dumpOneContainerLog writes a single container's log.
//
// Every failure here is per-container. The common one is a container still
// PodInitializing, and since regular containers are streamed before init
// containers, aborting the pod on the first failure would leave the stuck pod —
// the one someone is collecting a bundle about — with no log files at all, which
// reads exactly like a pod that logged nothing.
func dumpOneContainerLog(ctx context.Context, client kubernetes.Interface,
	pod corev1.Pod, container, dumpDir string) {
	req := client.CoreV1().Pods(pod.Namespace).
		GetLogs(pod.Name, &corev1.PodLogOptions{Container: container})

	stream, err := req.Stream(ctx)
	if err != nil {
		console.Error(fmt.Sprintf("Error streaming logs for pod %v container %v: %v", pod.Name, container, err))
		return
	}
	defer stream.Close()

	reader := bufio.NewReader(stream)
	var buffer bytes.Buffer

	for {
		line, _, err := reader.ReadLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			// Keep what was read. A truncated log still shows how far the
			// container got, and the trailer keeps the reader from mistaking
			// the cut for the end of the container's output.
			console.Error(fmt.Sprintf("Error reading logs for pod %v container %v: %v", pod.Name, container, err))
			fmt.Fprintf(&buffer, "\n--- log collection failed after %v bytes: %v ---\n", buffer.Len(), err)
			break
		}
		buffer.Write(line)
		buffer.WriteByte('\n')
	}

	writeToFile(getPodFileName(dumpDir, pod.ObjectMeta, container), buffer.String())
}
