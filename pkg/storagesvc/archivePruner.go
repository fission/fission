// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"context"
	"fmt"
	"math"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/go-logr/logr"
	"golang.org/x/sync/errgroup"

	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/utils"
)

type ArchivePruner struct {
	logger        logr.Logger
	crdClient     versioned.Interface
	storageClient *StorageClient
	pruneInterval time.Duration
}

const defaultPruneInterval int = 60 // in minutes

func MakeArchivePruner(logger logr.Logger, clientGen crd.ClientGeneratorInterface, storageClient *StorageClient, pruneInterval time.Duration) (*ArchivePruner, error) {
	fissionClient, err := clientGen.GetFissionClient()
	if err != nil {
		return nil, fmt.Errorf("failed to get fission client: %w", err)
	}

	return &ArchivePruner{
		logger:        logger.WithName("archive_pruner"),
		crdClient:     fissionClient,
		storageClient: storageClient,
		pruneInterval: pruneInterval,
	}, nil
}

// Scan storage first. A package created during a slow listing must be
// visible to the reference check, and the grace period starts at scan time.
func (pruner *ArchivePruner) getOrphanArchives(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	archivesInStorage, err := pruner.storageClient.getItemIDsWithFilter(pruner.storageClient.filterItemsNewerThan(time.Now(), time.Minute))
	if err != nil {
		pruner.logger.Error(err, "error getting items from storage")
		return
	}
	if len(archivesInStorage) == 0 || ctx.Err() != nil {
		return
	}
	archivesRefByPkgs := make([]string, 0)
	var archiveID string

	// Storage spans every tenant. In dynamic and cluster mode a tenant can
	// join after startup, and legacy IDs do not identify their owner.
	wide := utils.CrdWatchClusterWide()
	namespaces := utils.DefaultNSResolver().FissionResourceNamespaces()
	if wide {
		namespaces = map[string]string{metav1.NamespaceAll: metav1.NamespaceAll}
	}
	if len(namespaces) == 0 {
		return
	}
	for _, namespace := range namespaces {
		pkgList, err := pruner.crdClient.CoreV1().Packages(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			pruner.logger.Error(err, "error getting package list from kubernetes")
			return
		}

		// extract archives referenced by these pkgs
		for _, pkg := range pkgList.Items {
			if pkg.Spec.Deployment.URL != "" {
				archiveID, err = getQueryParamValue(pkg.Spec.Deployment.URL, "id")
				if err != nil {
					pruner.logger.Error(err, "error extracting value of archiveID from deployment url", "url", pkg.Spec.Deployment.URL)
					return
				}
				archivesRefByPkgs = append(archivesRefByPkgs, archiveID)
			}
			if pkg.Spec.Source.URL != "" {
				archiveID, err = getQueryParamValue(pkg.Spec.Source.URL, "id")
				if err != nil {
					pruner.logger.Error(err, "error extracting value of archiveID from source url", "url", pkg.Spec.Source.URL)
					return
				}
				archivesRefByPkgs = append(archivesRefByPkgs, archiveID)
			}
		}
	}

	// Keep scanning and deletion in the same goroutine. A receiver cannot
	// close a channel while a scan is still producing candidates.
	for _, id := range getDifferenceOfLists(archivesInStorage, archivesRefByPkgs) {
		if ctx.Err() != nil {
			return
		}
		if !wide {
			owner := archiveNamespace(id)
			if _, scanned := namespaces[owner]; owner != "" && !scanned {
				continue
			}
		}
		if err := pruner.storageClient.removeFileByID(id); err != nil {
			pruner.logger.Error(err, "error deleting orphan archive", "archive_id", id)
		}
	}
}

// Start runs one scan per tick. The caller already runs Start in its group.
// Retain the group parameter for existing callers.
func (pruner *ArchivePruner) Start(ctx context.Context, _ *errgroup.Group) {
	minutes := pruner.pruneInterval
	if minutes <= 0 || minutes > math.MaxInt64/time.Minute {
		minutes = time.Duration(defaultPruneInterval)
		pruner.logger.Info("invalid prune interval, using default", "minutes", minutes)
	}
	ticker := time.NewTicker(minutes * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			pruner.getOrphanArchives(ctx)
		case <-ctx.Done():
			return
		}
	}
}
