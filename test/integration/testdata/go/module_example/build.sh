#!/bin/sh
# SPDX-FileCopyrightText: The Fission Authors
#
# SPDX-License-Identifier: Apache-2.0

set -eu
export GOPROXY="file://$PWD/proxy"
exec build
