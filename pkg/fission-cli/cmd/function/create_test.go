// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package function

import (
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	fv1 "github.com/fission/fission/pkg/apis/core/v1"
	"github.com/fission/fission/pkg/fission-cli/cliwrapper/driver/dummy"
	"github.com/fission/fission/pkg/fission-cli/cmd"
	flagkey "github.com/fission/fission/pkg/fission-cli/flag/key"
	fissionfake "github.com/fission/fission/pkg/generated/clientset/versioned/fake"
	"github.com/fission/fission/pkg/utils/uuid"
)

func TestGeneratePackageName(t *testing.T) {
	for _, test := range []struct {
		name     string
		fnName   string
		expected int
	}{
		{
			name:     "name of package should be less than or equal to 63 characters, if function name is equal to 26 characters",
			fnName:   "test-function-with-26-char",
			expected: 63,
		},
		{
			name:     "name of package should be less than or equal to 63 characters, if function name is more than 26 characters",
			fnName:   "testfunctionwithmorethan26character",
			expected: 63,
		},
		{
			name:     "name of package should be less than or equal to 63 characters, if function name is less than 26 characters",
			fnName:   "fission-function",
			expected: 63,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			pkgName := generatePackageName(test.fnName, uuid.NewString())
			if len(pkgName) > test.expected {
				t.Errorf("expected len of package to be %v, got %v", test.expected, len(pkgName))
			}
		})
	}
}

// The function is created between the package lookup and the first watch poll.
func TestCreateWatchExistingBuild(t *testing.T) {
	// The CLI test client is global.
	for _, tc := range []struct{ name, request, want string }{
		{"finished", "initial", "build failed"},
		{"superseded", "other", "build request changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pkg := &fv1.Package{
				ObjectMeta: metav1.ObjectMeta{Name: "source", Namespace: "default", UID: "original"},
				Spec:       fv1.PackageSpec{Environment: fv1.EnvironmentReference{Name: "python"}},
				Status:     fv1.PackageStatus{BuildStatus: fv1.BuildStatusRunning, BuildRequestID: "initial"},
			}
			fc := fissionfake.NewSimpleClientset(pkg) //nolint:staticcheck
			cmd.ResetClientsetForTest()
			t.Cleanup(cmd.ResetClientsetForTest)
			cmd.SetClientset(cmd.Client{FissionClientSet: fc, KubernetesClient: k8sfake.NewClientset(), Namespace: pkg.Namespace})
			in := dummy.TestFlagSetWith(dummy.String(flagkey.Namespace, pkg.Namespace), dummy.String(flagkey.FnName, "hello"),
				dummy.String(flagkey.FnPackageName, pkg.Name), dummy.String(flagkey.FnEnvironmentName, "python"),
				dummy.Int(flagkey.FnExecutionTimeout, 30))
			in.SetBool(flagkey.PkgWatch, true)
			opts := &CreateSubCommand{}
			require.NoError(t, opts.complete(in))
			pkg.Status.BuildRequestID = tc.request
			pkg.Status.BuildStatus = fv1.BuildStatusFailed
			_, err := fc.CoreV1().Packages(pkg.Namespace).UpdateStatus(t.Context(), pkg, metav1.UpdateOptions{})
			require.NoError(t, err)
			require.ErrorContains(t, opts.run(in), tc.want)
			_, err = fc.CoreV1().Functions(pkg.Namespace).Get(t.Context(), "hello", metav1.GetOptions{})
			require.NoError(t, err)
		})
	}
}
