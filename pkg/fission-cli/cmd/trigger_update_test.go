// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package cmd_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ktesting "k8s.io/client-go/testing"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	"github.com/fission/fission/pkg/fission-cli/cmd/httptrigger"
	"github.com/fission/fission/pkg/fission-cli/cmd/mqtrigger"
	"github.com/fission/fission/pkg/fission-cli/cmd/timetrigger"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	_ "github.com/fission/fission/pkg/mqtrigger/messageQueue/kafka" // register the CLI topic validator
)

// These tests share the CLI client and cannot run in parallel.
func triggerClient(t *testing.T, obj runtime.Object) (*fissionfake.Clientset, dummy.Cli) {
	t.Helper()
	// The field-managed fake has no apply schema for trigger CRDs.
	fc := fissionfake.NewSimpleClientset(obj) //nolint:staticcheck
	cmd.ResetClientsetForTest()
	t.Cleanup(cmd.ResetClientsetForTest)
	cmd.SetClientset(cmd.Client{FissionClientSet: fc, Namespace: "default"})
	return fc, dummy.TestFlagSetWith(dummy.String(flagkey.Namespace, "default"), dummy.String("name", "test"))
}

func conflictOnce(t *testing.T, fc *fissionfake.Clientset, next runtime.Object) {
	t.Helper()
	first := true
	fc.PrependReactor("update", "*", func(action ktesting.Action) (bool, runtime.Object, error) {
		if !first {
			return false, nil, nil
		}
		first = false
		gvr := action.GetResource()
		require.NoError(t, fc.Tracker().Update(gvr, next, "default"))
		return true, nil, apierrors.NewConflict(gvr.GroupResource(), "test", errors.New("concurrent edit"))
	})
}

// Cobra supplies GET even when the user omits --method.
type defaultMethod struct{ dummy.Cli }

func (in defaultMethod) StringSlice(key string) []string {
	if key == flagkey.HtMethod && !in.IsSet(key) {
		return []string{"GET"}
	}
	return in.Cli.StringSlice(key)
}

func TestPartialRouteUpdate(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace bool
		prefix  bool
	}{
		{"exact", false, false}, {"prefix", false, true}, {"replacement", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ht := &fv1.HTTPTrigger{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", UID: "original"}}
			ht.Spec.RelativeURL = "/orders"
			if tc.prefix {
				ht.Spec.RelativeURL = ""
				ht.Spec.Prefix = new("/orders")
			}
			ht.Spec.Methods = []string{"POST"}
			fc, in := triggerClient(t, ht)
			next := ht.DeepCopy()
			next.Spec.Host = "latest.example.org"
			if tc.replace {
				next.UID = "replacement"
			}
			conflictOnce(t, fc, next)
			in.SetBool(flagkey.HtIngress, true)
			err := httptrigger.Update(defaultMethod{in})
			if tc.replace {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				next.Spec.CreateIngress = true
			}
			got, err := fc.CoreV1().HTTPTriggers("default").Get(t.Context(), "test", metav1.GetOptions{})
			require.NoError(t, err)
			assert.Equal(t, next.Spec, got.Spec)
		})
	}
}

func TestPartialTimeUpdate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(server.Close)
	t.Setenv("FISSION_ROUTER_URL", server.URL)
	t.Setenv("FISSION_AUTH_TOKEN", "")
	tt := &fv1.TimeTrigger{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", UID: "original"}}
	tt.Spec.Cron = "0 * * * *"
	fc, in := triggerClient(t, tt)
	next := tt.DeepCopy()
	next.Spec.Cron = "30 * * * *"
	conflictOnce(t, fc, next)
	in.SetString(flagkey.TtMethod, "PUT")
	require.NoError(t, timetrigger.Update(in))
	got, err := fc.CoreV1().TimeTriggers("default").Get(t.Context(), "test", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, next.Spec.Cron, got.Spec.Cron)
	assert.Equal(t, "PUT", got.Spec.Method)
}

func TestPartialQueueUpdate(t *testing.T) {
	mq := &fv1.MessageQueueTrigger{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", UID: "original"}}
	mq.Spec.MqtKind = "keda"
	mq.Spec.MessageQueueType = "kafka"
	fc, in := triggerClient(t, mq)
	next := mq.DeepCopy()
	next.Spec.Metadata = map[string]string{"group": "new"}
	conflictOnce(t, fc, next)
	in.SetStringSlice(flagkey.MqtMetadata, []string{"topic=events"})
	require.NoError(t, mqtrigger.Update(in))
	got, err := fc.CoreV1().MessageQueueTriggers("default").Get(t.Context(), "test", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"group": "new", "topic": "events"}, got.Spec.Metadata)
}

func TestRecheckRouteAfterConflict(t *testing.T) {
	ht := &fv1.HTTPTrigger{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default", UID: "original"}}
	ht.Spec.RelativeURL = "/first"
	ht.Spec.Methods = []string{"POST", "GET"}
	fc, in := triggerClient(t, ht)
	next := ht.DeepCopy()
	next.Spec.RelativeURL = "/second"
	conflictOnce(t, fc, next)
	other := next.DeepCopy()
	other.Name = "other"
	other.UID = "other"
	other.Spec.Host = "taken.example.org"
	other.Spec.Methods = []string{"GET", "POST"}
	routes := fc.CoreV1().HTTPTriggers("default")
	_, err := routes.Create(t.Context(), other, metav1.CreateOptions{})
	require.NoError(t, err)
	in.SetString(flagkey.HtHost, other.Spec.Host)
	require.ErrorContains(t, httptrigger.Update(defaultMethod{in}), "already exists")
	got, err := routes.Get(t.Context(), "test", metav1.GetOptions{})
	require.NoError(t, err)
	assert.Equal(t, next.Spec, got.Spec)
}

func TestQueueTopicValidation(t *testing.T) {
	for _, tc := range []struct {
		name, kind, flag string
		wantErr          bool
	}{
		{"classic input", "", flagkey.MqtTopic, true},
		{"classic error", "", flagkey.MqtErrorTopic, true},
		{"KEDA response", "keda", flagkey.MqtRespTopic, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mq := &fv1.MessageQueueTrigger{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"}}
			mq.Spec.MqtKind = tc.kind
			mq.Spec.MessageQueueType = "kafka"
			_, in := triggerClient(t, mq)
			in.SetString(tc.flag, "invalid/topic")
			err := mqtrigger.Update(in)
			if tc.wantErr {
				require.ErrorContains(t, err, "invalid topic")
				return
			}
			require.NoError(t, err)
		})
	}
}
