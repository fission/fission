// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package storagesvc

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	"github.com/fission/fission/pkg/generated/clientset/versioned"
	"github.com/fission/fission/pkg/generated/clientset/versioned/fake"
)

type pruneClients struct {
	crd.ClientGeneratorInterface
	client versioned.Interface
}

func (p pruneClients) GetFissionClient() (versioned.Interface, error) { return p.client, nil }

type pruneStore struct {
	objectStore
	listing chan struct{}
	resume  chan struct{}
	removed []string
}

func (s *pruneStore) list(string) ([]objectInfo, error) {
	close(s.listing)
	<-s.resume
	old := time.Now().Add(-2 * time.Minute)
	return []objectInfo{{id: "candidate", lastMod: old}, {id: "recent", lastMod: time.Now()}}, nil
}

func (s *pruneStore) remove(id string) error {
	s.removed = append(s.removed, id)
	return nil
}

func TestArchivePrunerInFlight(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"cancel", "referenced during scan", "orphan", "invalid interval"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				backend := &pruneStore{listing: make(chan struct{}), resume: make(chan struct{})}
				sc := &StorageClient{backend: backend, config: &storageConfig{storage: localStorage{}}, logger: logr.Discard()}
				fc := fake.NewSimpleClientset()
				pruner, err := MakeArchivePruner(logr.Discard(), pruneClients{client: fc}, sc, 1)
				require.NoError(t, err)
				if scenario == "invalid interval" {
					pruner.pruneInterval = 0
				}
				started := time.Now()
				var mgr errgroup.Group
				mgr.Go(func() error { pruner.Start(ctx, &mgr); return nil })
				<-backend.listing
				switch scenario {
				case "invalid interval":
					assert.Equal(t, time.Hour, time.Since(started))
					cancel()
				case "cancel":
					cancel()
					synctest.Wait()
				case "referenced during scan":
					p := &fv1.Package{Name: "pkg", Namespace: "default"}
					p.Spec.Deployment.URL = "http://storagesvc/v1/archive?id=candidate"
					_, err := fc.CoreV1().Packages("default").Create(ctx, p, metav1.CreateOptions{})
					require.NoError(t, err)
				}
				close(backend.resume)
				synctest.Wait()
				cancel()
				require.NoError(t, mgr.Wait())
				if scenario == "orphan" {
					assert.Equal(t, []string{"candidate"}, backend.removed)
				} else {
					assert.Empty(t, backend.removed)
				}
			})
		})
	}
}
