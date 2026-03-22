// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package limits

import (
	"sync"

	ipamTypes "github.com/cilium/cilium/pkg/ipam/types"
)

var limits struct {
	mutex sync.RWMutex
	table map[string]ipamTypes.Limits
}

func init() {
	limits.table = map[string]ipamTypes.Limits{}
	populateStaticLimits()
}

func populateStaticLimits() {
	update("c7.large.2", ipamTypes.Limits{Adapters: 1, IPv4: 4})
	update("c7.large.4", ipamTypes.Limits{Adapters: 1, IPv4: 4})
	update("c7.xlarge.2", ipamTypes.Limits{Adapters: 1, IPv4: 8})
	update("c7.xlarge.4", ipamTypes.Limits{Adapters: 1, IPv4: 8})
	update("c7.2xlarge.2", ipamTypes.Limits{Adapters: 1, IPv4: 16})
	update("c7.2xlarge.4", ipamTypes.Limits{Adapters: 1, IPv4: 16})

	update("m7.large.8", ipamTypes.Limits{Adapters: 1, IPv4: 4})
	update("m7.xlarge.8", ipamTypes.Limits{Adapters: 1, IPv4: 8})
	update("m7.2xlarge.8", ipamTypes.Limits{Adapters: 1, IPv4: 16})

	update("hc3.large.8", ipamTypes.Limits{Adapters: 1, IPv4: 4})
	update("hc3.xlarge.4", ipamTypes.Limits{Adapters: 1, IPv4: 8})
}

func update(instanceType string, l ipamTypes.Limits) {
	limits.table[instanceType] = l
}

func Get(instanceType string) (ipamTypes.Limits, bool) {
	limits.mutex.RLock()
	defer limits.mutex.RUnlock()

	l, ok := limits.table[instanceType]
	return l, ok
}

func Update(instanceType string, l ipamTypes.Limits) {
	limits.mutex.Lock()
	defer limits.mutex.Unlock()

	update(instanceType, l)
}
