// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/dispatch"
	"github.com/fission/fission/pkg/executor/executortype"
	"github.com/fission/fission/pkg/executor/fscache"
)

// Use the real capacity counter and move leadership immediately after
// admission, before the handler reaches its dispatch gate.
type reservationExecutor struct {
	executortype.ExecutorType
	pool         *fscache.PoolCache
	afterReserve func()
}

func (r *reservationExecutor) ReserveCapacity(_ context.Context, m *metav1.ObjectMeta, _ int) error {
	err := r.pool.ReserveCapacity(crd.CacheKeyUGFromMeta(m), 1, 0)
	r.afterReserve()
	return err
}

func (r *reservationExecutor) GetFuncSvcFromCache(ctx context.Context, fn *fv1.Function) (*fscache.FuncSvc, error) {
	svc, err := r.pool.GetSvcValue(ctx, crd.CacheKeyUGFromMeta(&fn.ObjectMeta), 1, 1)
	r.afterReserve()
	return svc, err
}

func (r *reservationExecutor) MarkSpecializationFailure(_ context.Context, m *metav1.ObjectMeta) {
	r.pool.MarkSpecializationFailure(crd.CacheKeyUGFromMeta(m))
}

func (r *reservationExecutor) GetFuncSvc(context.Context, *fv1.Function) (*fscache.FuncSvc, error) {
	return nil, ferror.MakeError(ferror.ErrorInvalidArgument, "failed specialization")
}

func reservationFixture() (*Executor, *reservationExecutor) {
	logger := logr.Discard()
	r := &reservationExecutor{pool: fscache.NewPoolCache(logger), afterReserve: func() {}}
	e := &Executor{
		logger:         logger,
		leaderElection: true,
		executorTypes:  map[fv1.ExecutorType]executortype.ExecutorType{fv1.ExecutorTypePoolmgr: r},
		dispatcher:     dispatch.New[*fscache.FuncSvc](logger, 0),
	}
	e.isLeader.Store(true)
	e.cachesSynced.Store(true)
	return e, r
}

func TestL1NoLeak(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v2/ensureCapacity", "/v2/getServiceForFunction"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			e, r := reservationFixture()
			r.afterReserve = func() { e.isLeader.Store(false) }
			fn := poolmgrFn("fn")
			body := capacityBody(t, fn)
			if path == "/v2/getServiceForFunction" {
				b, err := json.Marshal(fn)
				require.NoError(t, err)
				body = bytes.NewBuffer(b)
			}
			rec := httptest.NewRecorder()
			e.GetHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, body))
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.NoError(t, r.pool.ReserveCapacity(crd.CacheKeyUGFromMeta(&fn.ObjectMeta), 1, 0), "the next leader must be able to use the slot")
		})
	}
}

func TestL2NoForeignRelease(t *testing.T) {
	t.Parallel()
	e, r := reservationFixture()
	fn := poolmgrFn("fn")
	fn.Spec.OnceOnly = true
	key := crd.CacheKeyUGFromMeta(&fn.ObjectMeta)
	require.NoError(t, r.pool.ReserveCapacity(key, 1, 0))
	b, err := json.Marshal(fn)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	e.GetHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v2/getServiceForFunction", bytes.NewReader(b)))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.True(t, ferror.IsTooManyRequests(r.pool.ReserveCapacity(key, 1, 0)), "a bypassed request cannot release another caller's slot")
}

func (r *reservationExecutor) GetReservedFuncSvc(ctx context.Context, fn *fv1.Function) (*fscache.FuncSvc, error) {
	svc := &fscache.FuncSvc{Function: &fn.ObjectMeta, Address: "new"}
	r.pool.SetSvcValue(ctx, crd.CacheKeyUGFromMeta(svc.Function), svc.Address, svc, resource.Quantity{}, 1, 0)
	return svc, nil
}

func (r *reservationExecutor) IsValid(context.Context, *fscache.FuncSvc) bool { return false }

func (r *reservationExecutor) DeleteFuncSvcFromCache(ctx context.Context, svc *fscache.FuncSvc) {
	_ = r.pool.DeleteValue(ctx, crd.CacheKeyUGFromMeta(svc.Function), svc.Address)
}

func TestL1InvalidHitReservesReplacement(t *testing.T) {
	t.Parallel()
	e, r := reservationFixture()
	fn := poolmgrFn("fn")
	key := crd.CacheKeyUGFromMeta(&fn.ObjectMeta)
	old := &fscache.FuncSvc{Function: &fn.ObjectMeta, Address: "old"}
	r.pool.SetSvcValue(t.Context(), key, old.Address, old, resource.Quantity{}, 1, 0)
	r.pool.MarkAvailable(key, old.Address)
	b, err := json.Marshal(fn)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	e.GetHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v2/getServiceForFunction", bytes.NewReader(b)))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "new", rec.Body.String())
	require.NoError(t, r.pool.DeleteValue(t.Context(), key, "new"))
	require.NoError(t, r.pool.ReserveCapacity(key, 1, 0))
}

func TestDefaultPoolDispatch(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v2/getServiceForFunction", "/v2/ensureCapacity"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			e, _ := reservationFixture()
			fn := poolmgrFn("fn")
			fn.Spec.InvokeStrategy.ExecutionStrategy.ExecutorType = ""
			body := capacityBody(t, fn)
			if path == "/v2/getServiceForFunction" {
				b, err := json.Marshal(fn)
				require.NoError(t, err)
				body = bytes.NewBuffer(b)
			}
			rec := httptest.NewRecorder()
			e.GetHandler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, body))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			assert.Equal(t, "new", rec.Body.String())
		})
	}
}
