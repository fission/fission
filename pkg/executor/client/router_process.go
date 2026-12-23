// SPDX-FileCopyrightText: The Fission Authors
//
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"

	"k8s.io/apimachinery/pkg/types"
)

// RouterIdentity names one router process within a Kubernetes pod.
// Process is public correlation data, never an authentication credential.
type RouterIdentity struct {
	Name    string
	UID     types.UID
	Process string
}

// RecordRouterProcess writes a fresh marker to the kubelet-provided file.
// The next container's LastTerminationState identifies just this process.
func RecordRouterProcess() (string, error) {
	return recordRouterProcess("/dev/termination-log")
}

func recordRouterProcess(path string) (string, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return "", err
	}
	marker, writeErr := writeRouterMarker(file)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return "", err
	}
	return marker, nil
}

func writeRouterMarker(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != 0 {
		return "", fmt.Errorf("router termination file is not an empty regular file")
	}
	marker := "fission-router:" + rand.Text()
	if _, err = file.WriteString(marker); err != nil {
		return "", err
	}
	return marker, nil
}
