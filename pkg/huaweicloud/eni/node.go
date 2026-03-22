// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package eni

import (
	"context"
	"errors"
	"fmt"

	"github.com/sirupsen/logrus"

	"github.com/cilium/cilium/pkg/defaults"
	"github.com/cilium/cilium/pkg/huaweicloud/eni/limits"
	eniTypes "github.com/cilium/cilium/pkg/huaweicloud/eni/types"
	"github.com/cilium/cilium/pkg/ipam"
	"github.com/cilium/cilium/pkg/ipam/stats"
	ipamTypes "github.com/cilium/cilium/pkg/ipam/types"
	v2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	"github.com/cilium/cilium/pkg/lock"
	"github.com/cilium/cilium/pkg/math"
)

const (
	errUnableToDetermineLimits   = "unable to determine limits"
	unableToDetermineLimits      = "unableToDetermineLimits"
	errUnableToGetSecurityGroups = "unable to get security groups"
	unableToGetSecurityGroups    = "unableToGetSecurityGroups"
	errUnableToDetermineParentENI = "unable to determine parent ENI"
	unableToDetermineParentENI    = "unableToDetermineParentENI"
	errUnableToCreateSubENI      = "unable to create Sub-ENI"
	unableToCreateSubENI         = "unableToCreateSubENI"
	unableToFindSubnet           = "unableToFindSubnet"
	maxSubENIBatchCreate         = 10
)

type ipamNodeActions interface {
	InstanceID() string
}

type Node struct {
	node       ipamNodeActions
	mutex      lock.RWMutex
	subENIs    map[string]eniTypes.SubENI
	k8sObj     *v2.CiliumNode
	manager    *InstancesManager
	instanceID string
}

var _ ipam.NodeOperations = (*Node)(nil)

func (n *Node) UpdatedNode(obj *v2.CiliumNode) {
	n.mutex.Lock()
	defer n.mutex.Unlock()
	n.k8sObj = obj
}

func (n *Node) PopulateStatusFields(resource *v2.CiliumNode) {
	if resource == nil {
		return
	}
	if resource.Status.HuaweiCloud == nil {
		resource.Status.HuaweiCloud = &eniTypes.ENIStatus{}
	}

	resource.Status.HuaweiCloud.SubENIs = map[string]eniTypes.SubENI{}
	n.manager.ForeachInstance(n.node.InstanceID(),
		func(instanceID, interfaceID string, rev ipamTypes.InterfaceRevision) error {
			e, ok := rev.Resource.(*eniTypes.SubENI)
			if ok {
				resource.Status.HuaweiCloud.SubENIs[interfaceID] = *e.DeepCopy()
			}
			return nil
		})
}

func (n *Node) CreateInterface(ctx context.Context, allocation *ipam.AllocationAction, scopedLog *logrus.Entry) (int, string, error) {
	l, limitsAvailable := n.getLimits()
	if !limitsAvailable {
		return 0, unableToDetermineLimits, errors.New(errUnableToDetermineLimits)
	}

	n.mutex.RLock()
	if n.k8sObj == nil {
		n.mutex.RUnlock()
		return 0, unableToDetermineLimits, errors.New(errUnableToDetermineLimits)
	}
	resource := n.k8sObj.DeepCopy()
	n.mutex.RUnlock()

	if resource.Spec.HuaweiCloud == nil {
		return 0, unableToDetermineLimits, errors.New(errUnableToDetermineLimits)
	}

	toAllocate := math.IntMin(allocation.IPv4.MaxIPsToAllocate, l.IPv4)
	toAllocate = math.IntMin(allocation.EmptyInterfaceSlots, toAllocate)
	toAllocate = math.IntMin(maxSubENIBatchCreate, toAllocate)
	if toAllocate == 0 {
		return 0, "", nil
	}

	spec := *resource.Spec.HuaweiCloud
	bestSubnet := n.manager.FindOneSubnet(spec, toAllocate)
	if bestSubnet == nil {
		return 0, unableToFindSubnet, fmt.Errorf(
			"no matching subnet for Sub-ENI creation (VPC=%s AZ=%s)",
			spec.VPCID,
			spec.AvailabilityZone,
		)
	}
	allocation.PoolID = ipamTypes.PoolID(bestSubnet.ID)

	securityGroupIDs, err := n.getSecurityGroupIDs(ctx, spec)
	if err != nil {
		return 0, unableToGetSecurityGroups, fmt.Errorf("%s: %w", errUnableToGetSecurityGroups, err)
	}

	parentENIID := n.getParentENIID()
	if parentENIID == "" {
		return 0, unableToDetermineParentENI, errors.New(errUnableToDetermineParentENI)
	}

	if scopedLog == nil {
		scopedLog = log
	}

	scopedLog = scopedLog.WithFields(logrus.Fields{
		"securityGroupIDs": securityGroupIDs,
		"subnetID":         bestSubnet.ID,
		"parentENIID":      parentENIID,
		"toAllocate":       toAllocate,
	})
	scopedLog.Info("Creating Sub-ENIs")

	subENIs, err := n.manager.api.BatchCreateSubNetworkInterfaces(ctx, toAllocate, bestSubnet.ID, parentENIID, securityGroupIDs)
	if err != nil {
		return 0, unableToCreateSubENI, fmt.Errorf("%s: %w", errUnableToCreateSubENI, err)
	}

	n.mutex.Lock()
	if n.subENIs == nil {
		n.subENIs = map[string]eniTypes.SubENI{}
	}
	instanceID := n.node.InstanceID()
	for _, subENI := range subENIs {
		if subENI == nil {
			continue
		}
		n.subENIs[subENI.ID] = *subENI
		n.manager.UpdateSubENI(instanceID, subENI)
	}
	n.mutex.Unlock()

	scopedLog.WithField("created", len(subENIs)).Info("Created Sub-ENIs")
	return len(subENIs), "", nil
}

func (n *Node) ResyncInterfacesAndIPs(ctx context.Context, scopedLog *logrus.Entry) (ipamTypes.AllocationMap, stats.InterfaceStats, error) {
	l, limitsAvailable := n.getLimits()
	if !limitsAvailable {
		return nil, stats.InterfaceStats{}, fmt.Errorf(errUnableToDetermineLimits)
	}

	st := stats.InterfaceStats{NodeCapacity: l.IPv4}
	instanceID := n.node.InstanceID()
	available := ipamTypes.AllocationMap{}

	n.mutex.Lock()
	defer n.mutex.Unlock()
	n.subENIs = map[string]eniTypes.SubENI{}

	subENICount := 0
	n.manager.ForeachInstance(instanceID,
		func(instanceID, interfaceID string, rev ipamTypes.InterfaceRevision) error {
			e, ok := rev.Resource.(*eniTypes.SubENI)
			if !ok {
				return nil
			}

			n.subENIs[e.ID] = *e
			subENICount++

			if e.PrivateIPAddress != "" {
				available[e.PrivateIPAddress] = ipamTypes.AllocationIP{Resource: e.ID}
			}

			return nil
		})

	st.RemainingAvailableInterfaceCount = math.IntMax(l.IPv4-subENICount, 0)
	return available, st, nil
}

func (n *Node) PrepareIPAllocation(scopedLog *logrus.Entry) (*ipam.AllocationAction, error) {
	l, limitsAvailable := n.getLimits()
	if !limitsAvailable {
		return nil, errors.New(errUnableToDetermineLimits)
	}

	a := &ipam.AllocationAction{}

	n.mutex.RLock()
	defer n.mutex.RUnlock()

	currentCount := len(n.subENIs)
	a.IPv4.AvailableForAllocation = 0
	a.EmptyInterfaceSlots = math.IntMax(l.IPv4-currentCount, 0)
	a.IPv4.MaxIPsToAllocate = a.EmptyInterfaceSlots

	return a, nil
}

func (n *Node) AllocateIPs(ctx context.Context, allocation *ipam.AllocationAction) error {
	return nil
}

func (n *Node) PrepareIPRelease(excessIPs int, scopedLog *logrus.Entry) *ipam.ReleaseAction {
	r := &ipam.ReleaseAction{}

	n.mutex.RLock()
	defer n.mutex.RUnlock()

	if n.k8sObj == nil {
		return r
	}

	var freeIPs []string
	for _, subENI := range n.subENIs {
		if subENI.PrivateIPAddress == "" {
			continue
		}

		_, used := n.k8sObj.Status.IPAM.Used[subENI.PrivateIPAddress]
		if !used {
			freeIPs = append(freeIPs, subENI.PrivateIPAddress)
		}
	}

	if len(freeIPs) > 0 {
		toRelease := math.IntMin(len(freeIPs), excessIPs)
		if toRelease > 0 {
			r.IPsToRelease = freeIPs[:toRelease]
		}
	}

	return r
}

func (n *Node) ReleaseIPs(ctx context.Context, r *ipam.ReleaseAction) error {
	if r == nil || len(r.IPsToRelease) == 0 {
		return nil
	}

	n.mutex.RLock()
	ipToSubENI := make(map[string]string, len(n.subENIs))
	for _, subENI := range n.subENIs {
		if subENI.PrivateIPAddress != "" {
			ipToSubENI[subENI.PrivateIPAddress] = subENI.ID
		}
	}
	n.mutex.RUnlock()

	for _, ip := range r.IPsToRelease {
		subENIID, ok := ipToSubENI[ip]
		if !ok {
			continue
		}

		if err := n.manager.api.DeleteSubNetworkInterface(ctx, subENIID); err != nil {
			return fmt.Errorf("failed to delete Sub-ENI %s (IP %s): %w", subENIID, ip, err)
		}

		n.mutex.Lock()
		delete(n.subENIs, subENIID)
		n.mutex.Unlock()
	}

	return nil
}

func (n *Node) GetMaximumAllocatableIPv4() int {
	n.mutex.RLock()
	defer n.mutex.RUnlock()

	l, ok := n.getLimitsLocked()
	if !ok {
		return 0
	}

	return l.IPv4
}

func (n *Node) GetMinimumAllocatableIPv4() int {
	return defaults.IPAMPreAllocation
}

func (n *Node) IsPrefixDelegated() bool {
	return false
}

func (n *Node) GetUsedIPWithPrefixes() int {
	if n.k8sObj == nil {
		return 0
	}

	return len(n.k8sObj.Status.IPAM.Used)
}

func (n *Node) getLimits() (ipamTypes.Limits, bool) {
	n.mutex.RLock()
	l, ok := n.getLimitsLocked()
	n.mutex.RUnlock()
	return l, ok
}

func (n *Node) getLimitsLocked() (ipamTypes.Limits, bool) {
	if n.k8sObj == nil || n.k8sObj.Spec.HuaweiCloud == nil {
		return ipamTypes.Limits{}, false
	}

	return limits.Get(n.k8sObj.Spec.HuaweiCloud.InstanceType)
}

func (n *Node) getSecurityGroupIDs(ctx context.Context, spec eniTypes.Spec) ([]string, error) {
	if len(spec.SecurityGroups) > 0 {
		return spec.SecurityGroups, nil
	}

	if len(spec.SecurityGroupTags) > 0 {
		groups := n.manager.FindSecurityGroupByTags(spec.VPCID, spec.SecurityGroupTags)
		if len(groups) > 0 {
			ids := make([]string, 0, len(groups))
			for _, sg := range groups {
				ids = append(ids, sg.ID)
			}
			return ids, nil
		}
	}

	securityGroups := make([]string, 0)
	seen := map[string]struct{}{}

	n.manager.ForeachInstance(n.node.InstanceID(),
		func(instanceID, interfaceID string, rev ipamTypes.InterfaceRevision) error {
			e, ok := rev.Resource.(*eniTypes.SubENI)
			if !ok || len(e.SecurityGroups) == 0 {
				return nil
			}

			for _, secGroupID := range e.SecurityGroups {
				if secGroupID == "" {
					continue
				}
				if _, ok := seen[secGroupID]; ok {
					continue
				}
				seen[secGroupID] = struct{}{}
				securityGroups = append(securityGroups, secGroupID)
			}

			return nil
		})

	if len(securityGroups) > 0 {
		return securityGroups, nil
	}

	return nil, errors.New("failed to get security group ids")
}

func (n *Node) getParentENIID() string {
	n.mutex.RLock()
	for _, subENI := range n.subENIs {
		if subENI.ParentID != "" {
			parentID := subENI.ParentID
			n.mutex.RUnlock()
			return parentID
		}
	}
	n.mutex.RUnlock()

	var parentENIID string
	n.manager.ForeachInstance(n.node.InstanceID(),
		func(instanceID, interfaceID string, rev ipamTypes.InterfaceRevision) error {
			if parentENIID != "" {
				return nil
			}

			e, ok := rev.Resource.(*eniTypes.SubENI)
			if ok && e.ParentID != "" {
				parentENIID = e.ParentID
			}

			return nil
		})

	return parentENIID
}
