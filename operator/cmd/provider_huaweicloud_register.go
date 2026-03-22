// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

//go:build ipam_provider_huaweicloud

package cmd

import (
	allocatorHuaweiCloud "github.com/cilium/cilium/pkg/ipam/allocator/huaweicloud"
	ipamOption "github.com/cilium/cilium/pkg/ipam/option"
)

func init() {
	allocatorProviders[ipamOption.IPAMHuaweiCloud] = &allocatorHuaweiCloud.AllocatorHuaweiCloud{}
}
