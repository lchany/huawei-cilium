// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package huaweicloud

import (
	"context"
	"fmt"

	"github.com/cilium/cilium/pkg/ipam"
	"github.com/cilium/cilium/pkg/ipam/allocator"
)

type AllocatorHuaweiCloud struct{}

func (a *AllocatorHuaweiCloud) Init(ctx context.Context) error {
	return nil
}

func (a *AllocatorHuaweiCloud) Start(ctx context.Context, getterUpdater ipam.CiliumNodeGetterUpdater) (allocator.NodeEventHandler, error) {
	return nil, fmt.Errorf("HuaweiCloud IPAM allocator: SDK client initialization not yet implemented, requires AK/SK credentials")
}
