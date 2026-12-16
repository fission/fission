// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/crd"
	ferror "github.com/fission/fission/pkg/error"
	"github.com/fission/fission/pkg/executor/client"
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
	valid        bool
	afterPublish func()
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
	svc := deliveryPod(fn)
	r.pool.SetSvcValue(ctx, crd.CacheKeyUGFromMeta(svc.Function), svc.Address, svc, resource.Quantity{}, 1, 0)
	if r.afterPublish != nil {
		r.afterPublish()
	}
	return svc, nil
}

func (r *reservationExecutor) IsValid(context.Context, *fscache.FuncSvc) bool { return r.valid }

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

// BindAdmission identifies a pool slot for a router that supports release IDs.
func (r *reservationExecutor) BindAdmission(svc *fscache.FuncSvc, pending bool) string {
	return r.pool.BindAdmission(svc, pending)
}

// ConfirmAdmission transfers a pending slot to its router.
func (r *reservationExecutor) ConfirmAdmission(key crd.CacheKeyUG, address, id string, owner fscache.RouterOwner) bool {
	return r.pool.ConfirmAdmission(key, address, id, owner)
}

// ReleaseAdmission returns only the matching pool slot.
func (r *reservationExecutor) ReleaseAdmission(key crd.CacheKeyUG, address, id string) {
	r.pool.ReleaseAdmission(key, address, id)
}

func (r *reservationExecutor) ReleaseLocalRequest(svc *fscache.FuncSvc) {
	r.pool.ReleaseLocalRequest(svc)
}

func (r *reservationExecutor) UnTapService(_ context.Context, m *metav1.ObjectMeta, addr string) {
	r.pool.MarkAvailable(crd.CacheKeyUGFromMeta(m), addr)
}

func deliveryPod(fn *fv1.Function) *fscache.FuncSvc {
	return &fscache.FuncSvc{Name: "pod", Function: &fn.ObjectMeta, Address: "new", KubernetesObjects: []corev1.ObjectReference{{Kind: "Pod", UID: "original"}}}
}

type addressWriter struct {
	*httptest.ResponseRecorder
	write func([]byte) (int, error)
}

func (w addressWriter) Write(p []byte) (int, error) { return w.write(p) }

func TestAddressDelivery(t *testing.T) {
	t.Parallel()
	for mode, optIn := range map[string]bool{"legacy": false, "identified": true} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			checkAddressDelivery(t, optIn)
		})
	}
}

func checkAddressDelivery(t *testing.T, optIn bool) {
	t.Helper()
	for _, route := range []string{"cache", "cold", "capacity"} {
		for _, outcome := range []string{"failed", "short", "delivered", "replacement"} {
			t.Run(route+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				e, r := reservationFixture()
				fn := poolmgrFn("fn")
				key := crd.CacheKeyUGFromMeta(&fn.ObjectMeta)
				path := "/v2/getServiceForFunction"
				b, err := json.Marshal(fn)
				require.NoError(t, err)
				body := bytes.NewBuffer(b)
				if route == "capacity" {
					path = "/v2/ensureCapacity"
					body = capacityBody(t, fn)
				}
				if route == "cache" {
					r.valid = true
					svc := deliveryPod(fn)
					r.pool.SetSvcValue(t.Context(), key, svc.Address, svc, resource.Quantity{}, 1, 0)
					r.pool.MarkAvailable(key, svc.Address)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				writes := 0
				w := addressWriter{ResponseRecorder: httptest.NewRecorder(), write: func(p []byte) (int, error) {
					writes++
					require.Equal(t, "new", string(p))
					switch outcome {
					case "delivered":
						cancel() // Once accepted, the router owns the release.
						return len(p), nil
					case "short":
						return 1, nil
					case "replacement":
						svc := deliveryPod(fn)
						svc.KubernetesObjects[0].UID = "replacement"
						r.pool.SetSvcValue(t.Context(), key, svc.Address, svc, resource.Quantity{}, 1, 0)
					}
					return 0, io.ErrClosedPipe
				}}
				req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, body)
				if optIn {
					req.Header.Set("X-Fission-Admission", "1")
				}
				e.GetHandler().ServeHTTP(w, req)
				assert.Equal(t, optIn, w.Header().Get("X-Fission-Admission") != "")
				require.Equal(t, 1, writes)
				assert.Equal(t, "3", w.Header().Get("Content-Length"))
				_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
				if outcome == "delivered" || outcome == "replacement" {
					assert.True(t, ferror.IsTooManyRequests(err), "the current slot still has an owner")
				} else {
					assert.NoError(t, err, "undelivered address must not leave the only slot busy")
				}
			})
		}
	}
}

func TestAddressDeliveryContext(t *testing.T) {
	t.Parallel()
	for _, cached := range []bool{true, false} {
		for scenario, status := range map[string]int{"canceled": 499, "deadline": http.StatusRequestTimeout} {
			path := "cold"
			if cached {
				path = "cache"
			}
			t.Run(path+"/"+scenario, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					e, r := reservationFixture()
					fn := poolmgrFn("fn")
					key := crd.CacheKeyUGFromMeta(&fn.ObjectMeta)
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					defer cancel()
					interrupt := func() {
						if scenario == "deadline" {
							<-ctx.Done()
						} else {
							cancel()
						}
					}
					if cached {
						r.valid = true
						svc := deliveryPod(fn)
						r.pool.SetSvcValue(t.Context(), key, svc.Address, svc, resource.Quantity{}, 1, 0)
						r.pool.MarkAvailable(key, svc.Address)
						r.afterReserve = interrupt
					} else {
						r.afterPublish = interrupt
					}
					b, err := json.Marshal(fn)
					require.NoError(t, err)
					rec := httptest.NewRecorder()
					e.GetHandler().ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v2/getServiceForFunction", bytes.NewReader(b)))
					assert.Equal(t, status, rec.Code)
					_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
					assert.NoError(t, err)
				})
			})
		}
	}
}

func TestDelayedUnTap(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"duplicate", "replacement", "legacy"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			e, r := reservationFixture()
			fn := poolmgrFn("fn")
			key := crd.CacheKeyUGFromMeta(&fn.ObjectMeta)
			body, err := json.Marshal(fn)
			require.NoError(t, err)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v2/getServiceForFunction", bytes.NewReader(body))
			req.Header.Set("X-Fission-Admission", "1")
			rec := httptest.NewRecorder()
			e.GetHandler().ServeHTTP(rec, req)
			require.Equal(t, http.StatusOK, rec.Code)
			id := rec.Header().Get("X-Fission-Admission")
			require.NotEmpty(t, id)
			release := func(admission string) {
				b, err := json.Marshal(map[string]any{"FnMetadata": fn.ObjectMeta, "FnExecutorType": fn.GetExecutorType(), "ServiceURL": "new", "AdmissionID": admission})
				require.NoError(t, err)
				w := httptest.NewRecorder()
				e.GetHandler().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v2/unTapService", bytes.NewReader(b)))
				require.Equal(t, http.StatusOK, w.Code)
			}
			switch scenario {
			case "duplicate":
				release(id)
				_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
				require.NoError(t, err)
			case "replacement":
				svc := deliveryPod(fn)
				svc.KubernetesObjects[0].UID = "replacement"
				r.pool.SetSvcValue(t.Context(), key, svc.Address, svc, resource.Quantity{}, 1, 0)
			case "legacy":
				id = ""
			}
			release(id)
			_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
			assert.True(t, ferror.IsTooManyRequests(err), "an unrelated release freed the current slot")
		})
	}
}

func TestLostAddressResponse(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/v2/getServiceForFunction", "/v2/ensureCapacity"} {
		for mode, confirm := range map[string]bool{"lost": false, "confirmed": true} {
			t.Run(mode+path, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					e, r := reservationFixture()
					fn := poolmgrFn("fn")
					key := crd.CacheKeyUGFromMeta(&fn.ObjectMeta)
					b, err := json.Marshal(fn)
					require.NoError(t, err)
					body := bytes.NewBuffer(b)
					if path == "/v2/ensureCapacity" {
						body = capacityBody(t, fn)
					}
					req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, body)
					req.Header.Set("X-Fission-Admission", "1")
					req.Header.Set("X-Fission-Confirm-Admission", "1")
					rec := httptest.NewRecorder()
					e.GetHandler().ServeHTTP(rec, req)
					require.Equal(t, http.StatusOK, rec.Code)
					var offer client.PendingAdmission
					require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &offer))
					require.NotEmpty(t, offer.ID)
					require.Equal(t, "new", offer.Address)
					send := func(op string, want int) {
						t.Helper()
						data, err := json.Marshal(client.TapServiceRequest{FnMetadata: fn.ObjectMeta, FnExecutorType: fn.GetExecutorType(), ServiceURL: offer.Address, AdmissionID: offer.ID})
						require.NoError(t, err)
						w := httptest.NewRecorder()
						e.GetHandler().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v2/"+op, bytes.NewReader(data)))
						require.Equal(t, want, w.Code)
					}
					if confirm {
						send("confirmAdmission", http.StatusOK)
					}
					// Advance beyond the pending deadline, even if the response was lost.
					time.Sleep(time.Minute)
					synctest.Wait()
					if confirm {
						send("confirmAdmission", http.StatusOK)
						_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
						require.True(t, ferror.IsTooManyRequests(err), "confirmed slot expired during a long invocation")
						send("unTapService", http.StatusOK)
					}
					send("confirmAdmission", http.StatusConflict)
					_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
					require.NoError(t, err, "a lost address left the only slot busy")
				})
			})
		}
	}
}

func TestAdmissionWireContract(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"cold", "capacity", "cached"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			e, r := reservationFixture()
			fn := poolmgrFn("fn")
			key := crd.CacheKeyUGFromMeta(&fn.ObjectMeta)
			srv := httptest.NewServer(e.GetHandler())
			t.Cleanup(srv.Close)
			c := client.MakeRouterClient(logr.Discard(), srv.URL, nil, client.RouterIdentity{Name: "router-a", UID: "owner", Process: "fission-router:previous"})
			var id, addr string
			var err error
			ctx := client.WithAdmission(t.Context(), &id)
			if path == "cached" {
				r.valid = true
				_, err = r.GetReservedFuncSvc(ctx, fn)
				require.NoError(t, err)
				r.pool.MarkAvailable(key, "new")
			}
			if path == "capacity" {
				addr, err = c.EnsureCapacity(ctx, fn, 1, 1)
			} else {
				addr, err = c.GetServiceForFunction(ctx, fn)
			}
			require.NoError(t, err)
			require.NotEmpty(t, id)
			require.Equal(t, "new", addr)
			require.True(t, r.pool.ConfirmAdmission(key, addr, id, fscache.RouterOwner{Name: "router-a", UID: "owner", Process: "fission-router:previous"}))
			_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
			require.True(t, ferror.IsTooManyRequests(err))
			release := func() {
				t.Helper()
				require.NoError(t, c.UnTapService(client.WithAdmission(t.Context(), &id), fn.ObjectMeta, fn.GetExecutorType(), &url.URL{Scheme: "http", Host: addr}))
			}
			release()
			_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
			require.NoError(t, err)
			// Replay the old release after another request has taken the slot.
			release()
			_, err = r.pool.GetSvcValue(t.Context(), key, 1, 1)
			require.True(t, ferror.IsTooManyRequests(err))
		})
	}
}

// BenchmarkAdmissionHTTP includes lookup and release over loopback.
// The cached executor path isolates confirmation from pod startup time.
func BenchmarkAdmissionHTTP(b *testing.B) {
	for _, mode := range []string{"legacy", "confirmed"} {
		b.Run(mode, func(b *testing.B) {
			e, r := reservationFixture()
			r.valid = true
			fn := poolmgrFn("fn")
			_, err := r.GetReservedFuncSvc(b.Context(), fn)
			require.NoError(b, err)
			r.pool.MarkAvailable(crd.CacheKeyUGFromMeta(&fn.ObjectMeta), "new")
			srv := httptest.NewServer(e.GetHandler())
			b.Cleanup(srv.Close)
			c := client.MakeClient(logr.Discard(), srv.URL, nil)
			b.ReportAllocs()
			for b.Loop() {
				ctx := b.Context()
				var id string
				if mode == "confirmed" {
					ctx = client.WithAdmission(ctx, &id)
				}
				addr, err := c.GetServiceForFunction(ctx, fn)
				if err != nil {
					b.Fatal(err)
				}
				if mode == "confirmed" && id == "" {
					b.Fatal("missing admission ID")
				}
				if err := c.UnTapService(ctx, fn.ObjectMeta, fn.GetExecutorType(), &url.URL{Scheme: "http", Host: addr}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
