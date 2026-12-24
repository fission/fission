// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package healthcheck

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/fatih/color"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/cli"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/console"
	"github.com/fission/fission/pkg/fission-cli/util"
	"github.com/fission/fission/pkg/svcinfo"
)

type CategoryID string

const (
	Kubernetes      CategoryID = "kubernetes"
	FissionServices CategoryID = "fission-services"
	FissionVersion  CategoryID = "fission-version"
	OCIDelivery     CategoryID = "oci-delivery"
)

var (
	okStatus   = color.New(color.FgGreen, color.Bold).SprintFunc()("\u221A") // √
	failStatus = color.New(color.FgRed, color.Bold).SprintFunc()("\u00D7")   // ×
)

// Category is a group of checkers
type Category struct {
	ID       CategoryID
	checkers []Checker
	enabled  bool
}

type Checker struct {
	successMsg string
	check      func(ctx context.Context, input cli.Input, client cmd.Client) error
}

type HealthChecker struct {
	categories       []*Category
	kubeAPI          kubernetes.Interface
	fissionNamespace string
}

func isCompatibleVersion(minimalRequirementVersion [3]int, actualVersion [3]int) bool {
	if minimalRequirementVersion[0] < actualVersion[0] {
		return true
	}

	if (minimalRequirementVersion[0] == actualVersion[0]) && minimalRequirementVersion[1] < actualVersion[1] {
		return true
	}

	if (minimalRequirementVersion[0] == actualVersion[0]) && (minimalRequirementVersion[1] == actualVersion[1]) && (minimalRequirementVersion[2] <= actualVersion[2]) {
		return true
	}

	return false
}

func (hc *HealthChecker) CheckKubeVersion() (err error) {

	version, err := hc.kubeAPI.Discovery().ServerVersion()
	if err != nil {
		return err
	}

	major, err := strconv.Atoi(version.Major)
	if err != nil {
		return fmt.Errorf("invalid Kubernetes major version %q: %w", version.Major, err)
	}
	// Managed clusters can append a plus sign to the minor version.
	minor, err := strconv.Atoi(strings.TrimSuffix(version.Minor, "+"))
	if err != nil {
		return fmt.Errorf("invalid Kubernetes minor version %q: %w", version.Minor, err)
	}
	apiVersion := [3]int{major, minor, 0}

	if !isCompatibleVersion(fv1.MinimumKubernetesVersion, apiVersion) {
		return fmt.Errorf("kubernetes is on version %d.%d.%d, but version %d.%d.%d or more recent is required",
			apiVersion[0], apiVersion[1], apiVersion[2],
			fv1.MinimumKubernetesVersion[0], fv1.MinimumKubernetesVersion[1], fv1.MinimumKubernetesVersion[2])
	}

	return nil
}

func (hc *HealthChecker) CheckServiceStatus(ctx context.Context, namespace, name, svcName string) (err error) {
	depl, err := hc.kubeAPI.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get %s deployment status", name)
	}

	if depl.Status.UnavailableReplicas > 0 || depl.Status.Replicas == 0 {
		return fmt.Errorf("%s deployment is not running", name)
	}

	_, err = hc.kubeAPI.CoreV1().Services(namespace).Get(ctx, svcName, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("failed to get %s service status", name)
	}

	return nil
}

func (hc *HealthChecker) CheckFissionVersion(ctx context.Context, input cli.Input, client cmd.Client) error {
	ver := util.GetVersion(ctx, input, client)

	clientVersion := ver.Client["fission/core"].Version
	serverVersion := ver.Server["fission/core"].Version

	console.Verbose(2, "clientVersion: %s", clientVersion)
	console.Verbose(2, "serverVersion: %s", serverVersion)

	// Judged against the support window in RELEASES.md rather than by string
	// equality. Exact equality failed on any patch difference — which the
	// policy explicitly permits — and on the ordinary state of a staged
	// rollout, where the CLI and the cluster are upgraded at different moments.
	verdict, detail := CheckVersionSkew(clientVersion, serverVersion)
	switch verdict {
	case SkewSame:
		return nil
	case SkewSupported, SkewUnknown:
		// Reported, not failed: both are states a healthy cluster is legitimately
		// in, and turning them into an error is what made this check something
		// users learned to ignore.
		console.Warn(detail)
		return nil
	default:
		return fmt.Errorf("unsupported version skew: %s", detail)
	}
}

func NewCategory(id CategoryID, checkers []Checker, enabled bool) *Category {
	return &Category{
		ID:       id,
		checkers: checkers,
		enabled:  enabled,
	}
}

func (hc *HealthChecker) allCategories() []*Category {
	return []*Category{
		NewCategory(
			Kubernetes,
			[]Checker{
				{
					successMsg: "kubernetes version is compatible",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) (err error) {
						return hc.CheckKubeVersion()
					},
				},
			},
			false,
		),
		NewCategory(
			FissionServices,
			[]Checker{
				{
					successMsg: "executor is running fine",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) error {
						return hc.CheckServiceStatus(ctx, hc.fissionNamespace, "executor", svcinfo.SvcExecutor)
					},
				},
				{
					successMsg: "router is running fine",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) error {
						return hc.CheckServiceStatus(ctx, hc.fissionNamespace, "router", svcinfo.SvcRouter)
					},
				},
				{
					successMsg: "storagesvc is running fine",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) error {
						return hc.CheckServiceStatus(ctx, hc.fissionNamespace, "storagesvc", svcinfo.SvcStorage)
					},
				},
				{
					successMsg: "webhook is running fine",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) error {
						err := hc.CheckServiceStatus(ctx, hc.fissionNamespace, "webhook", svcinfo.SvcWebhook)
						if err != nil {
							console.Errorf("Error found: %s", err.Error())
						}

						return err
					},
				},
			},
			false,
		),
		NewCategory(
			FissionVersion,
			[]Checker{
				{
					successMsg: "fission is up-to-date",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) error {
						return hc.CheckFissionVersion(ctx, input, client)
					},
				},
			},
			false,
		),
		NewCategory(
			OCIDelivery,
			[]Checker{
				{
					successMsg: "package registry configuration is consistent",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) error {
						return hc.CheckOCIProducer(ctx)
					},
				},
				{
					successMsg: "image-volume delivery is supported by this cluster",
					check: func(ctx context.Context, input cli.Input, client cmd.Client) error {
						return hc.CheckOCIImageVolume(ctx)
					},
				},
			},
			false,
		),
	}
}

func NewHealthChecker(cmd cmd.Client, categoryIDs []CategoryID, fissionNamespace string) *HealthChecker {
	if fissionNamespace == "" {
		fissionNamespace = util.FISSION_DEFAULT_NAMESPACE
	}

	hc := &HealthChecker{
		kubeAPI:          cmd.KubernetesClient,
		fissionNamespace: fissionNamespace,
	}

	hc.categories = hc.allCategories()

	checkMap := map[CategoryID]struct{}{}
	for _, category := range categoryIDs {
		checkMap[category] = struct{}{}
	}
	for i := range hc.categories {
		if _, ok := checkMap[hc.categories[i].ID]; ok {
			hc.categories[i].enabled = true
		}
	}

	return hc
}

func RunChecks(ctx context.Context, input cli.Input, client cmd.Client, hc *HealthChecker) {
	for _, c := range hc.categories {
		if c.enabled {
			fmt.Println(c.ID)
			fmt.Println(strings.Repeat("-", 20))
			for _, checker := range c.checkers {
				err := checker.check(ctx, input, client)
				if err != nil {
					fmt.Printf("%s %s\n", failStatus, err)
				} else {
					fmt.Printf("%s %s\n", okStatus, checker.successMsg)
				}
			}
			fmt.Printf("\n")
		}
	}
}
