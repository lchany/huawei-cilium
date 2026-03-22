// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package eni

import (
	"context"
	"testing"

	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cilium/cilium/pkg/huaweicloud/api/mock"
	"github.com/cilium/cilium/pkg/huaweicloud/eni/limits"
	eniTypes "github.com/cilium/cilium/pkg/huaweicloud/eni/types"
	hwTypes "github.com/cilium/cilium/pkg/huaweicloud/types"
	"github.com/cilium/cilium/pkg/ipam"
	ipamTypes "github.com/cilium/cilium/pkg/ipam/types"
	v2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type mockNodeActions struct {
	id string
}

func (m *mockNodeActions) InstanceID() string { return m.id }

func newTestNode() (*Node, *mock.API) {
	limits.Update("c7.large.4", ipamTypes.Limits{Adapters: 1, IPv4: 8})

	mockAPI := mock.NewAPI(
		[]*ipamTypes.Subnet{{ID: "subnet-1", VirtualNetworkID: "vpc-1", AvailabilityZone: "cn-north-4a", AvailableAddresses: 100}},
		[]*ipamTypes.VirtualNetwork{{ID: "vpc-1", PrimaryCIDR: "10.0.0.0/16"}},
		[]*hwTypes.SecurityGroup{{ID: "sg-1", VPCID: "vpc-1"}},
	)

	mgr := NewInstancesManager(mockAPI)
	mgr.Resync(context.Background())

	k8sObj := &v2.CiliumNode{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Spec: v2.NodeSpec{
			HuaweiCloud: &eniTypes.Spec{
				InstanceType:     "c7.large.4",
				AvailabilityZone: "cn-north-4a",
				VPCID:            "vpc-1",
				SecurityGroups:   []string{"sg-1"},
			},
		},
		Status: v2.NodeStatus{
			IPAM:        ipamTypes.IPAMStatus{Used: ipamTypes.AllocationMap{}},
			HuaweiCloud: &eniTypes.ENIStatus{SubENIs: map[string]eniTypes.SubENI{}},
		},
	}

	node := &Node{
		node:       &mockNodeActions{id: "instance-1"},
		k8sObj:     k8sObj,
		manager:    mgr,
		instanceID: "instance-1",
		subENIs:    map[string]eniTypes.SubENI{},
	}

	return node, mockAPI
}

func seedParentENI(node *Node, parentID string) {
	node.mutex.Lock()
	defer node.mutex.Unlock()
	node.subENIs["seed-parent"] = eniTypes.SubENI{ID: "seed-parent", ParentID: parentID}
}

func TestNodeCreateInterfaceRequiresParentENI(t *testing.T) {
	node, _ := newTestNode()

	a := &ipam.AllocationAction{
		IPv4:               ipam.IPAllocationAction{MaxIPsToAllocate: 3},
		EmptyInterfaceSlots: 3,
	}

	created, errStr, err := node.CreateInterface(context.Background(), a, logrus.NewEntry(logrus.New()))
	require.Error(t, err)
	assert.Equal(t, 0, created)
	assert.Equal(t, unableToDetermineParentENI, errStr)
}

func TestNodeCreateInterface(t *testing.T) {
	node, _ := newTestNode()
	seedParentENI(node, "parent-1")

	a := &ipam.AllocationAction{
		IPv4:               ipam.IPAllocationAction{MaxIPsToAllocate: 3},
		EmptyInterfaceSlots: 3,
	}

	created, errStr, err := node.CreateInterface(context.Background(), a, logrus.NewEntry(logrus.New()))
	require.NoError(t, err)
	assert.Empty(t, errStr)
	assert.Equal(t, 3, created)
	assert.Equal(t, ipamTypes.PoolID("subnet-1"), a.PoolID)
}

func TestNodeCreateInterfaceRespectsEmptySlots(t *testing.T) {
	node, _ := newTestNode()
	seedParentENI(node, "parent-1")

	a := &ipam.AllocationAction{
		IPv4:               ipam.IPAllocationAction{MaxIPsToAllocate: 5},
		EmptyInterfaceSlots: 2,
	}

	created, errStr, err := node.CreateInterface(context.Background(), a, logrus.NewEntry(logrus.New()))
	require.NoError(t, err)
	assert.Empty(t, errStr)
	assert.Equal(t, 2, created)
}

func TestNodePrepareIPAllocation(t *testing.T) {
	node, _ := newTestNode()

	a, err := node.PrepareIPAllocation(logrus.NewEntry(logrus.New()))
	require.NoError(t, err)
	assert.Equal(t, 0, a.IPv4.AvailableForAllocation)
	assert.Equal(t, 8, a.EmptyInterfaceSlots)
	assert.Equal(t, 8, a.IPv4.MaxIPsToAllocate)
}

func TestNodeAllocateIPsNoop(t *testing.T) {
	node, _ := newTestNode()
	err := node.AllocateIPs(context.Background(), &ipam.AllocationAction{})
	assert.NoError(t, err)
}

func TestNodeReleaseIPs(t *testing.T) {
	node, mockAPI := newTestNode()
	seedParentENI(node, "parent-1")

	a := &ipam.AllocationAction{
		IPv4:               ipam.IPAllocationAction{MaxIPsToAllocate: 2},
		EmptyInterfaceSlots: 2,
	}

	created, _, err := node.CreateInterface(context.Background(), a, logrus.NewEntry(logrus.New()))
	require.NoError(t, err)
	require.Equal(t, 2, created)

	var releaseID, releaseIP string
	node.mutex.RLock()
	for _, subENI := range node.subENIs {
		if subENI.PrivateIPAddress != "" {
			releaseID = subENI.ID
			releaseIP = subENI.PrivateIPAddress
			break
		}
	}
	node.mutex.RUnlock()
	require.NotEmpty(t, releaseID)
	require.NotEmpty(t, releaseIP)

	err = node.ReleaseIPs(context.Background(), &ipam.ReleaseAction{IPsToRelease: []string{releaseIP}})
	require.NoError(t, err)

	_, showErr := mockAPI.ShowSubNetworkInterface(context.Background(), releaseID)
	assert.Error(t, showErr)

	node.mutex.RLock()
	_, exists := node.subENIs[releaseID]
	node.mutex.RUnlock()
	assert.False(t, exists)
}

func TestNodeResyncInterfacesAndIPs(t *testing.T) {
	node, mockAPI := newTestNode()

	mockAPI.AddSubENI("instance-1", &eniTypes.SubENI{
		ID:               "subeni-100",
		PrivateIPAddress: "10.0.0.100",
		SubnetID:         "subnet-1",
		ParentID:         "parent-1",
	})
	mockAPI.AddSubENI("instance-1", &eniTypes.SubENI{
		ID:               "subeni-101",
		PrivateIPAddress: "10.0.0.101",
		SubnetID:         "subnet-1",
		ParentID:         "parent-1",
	})

	node.manager.Resync(context.Background())
	alloc, st, err := node.ResyncInterfacesAndIPs(context.Background(), logrus.NewEntry(logrus.New()))
	require.NoError(t, err)
	assert.Equal(t, 2, len(alloc))
	assert.Contains(t, alloc, "10.0.0.100")
	assert.Contains(t, alloc, "10.0.0.101")
	assert.Equal(t, 8, st.NodeCapacity)
	assert.Equal(t, 6, st.RemainingAvailableInterfaceCount)
}

func TestNodePopulateStatusFieldsInitializesHuaweiCloudStatus(t *testing.T) {
	node, mockAPI := newTestNode()

	mockAPI.AddSubENI("instance-1", &eniTypes.SubENI{
		ID:               "subeni-1",
		PrivateIPAddress: "10.0.0.10",
		SubnetID:         "subnet-1",
		ParentID:         "parent-1",
	})
	node.manager.Resync(context.Background())

	resource := &v2.CiliumNode{Status: v2.NodeStatus{}}
	node.PopulateStatusFields(resource)

	require.NotNil(t, resource.Status.HuaweiCloud)
	assert.Contains(t, resource.Status.HuaweiCloud.SubENIs, "subeni-1")
}

func TestNodeIsPrefixDelegated(t *testing.T) {
	node, _ := newTestNode()
	assert.False(t, node.IsPrefixDelegated())
}

func TestNodeGetUsedIPWithPrefixes(t *testing.T) {
	node, _ := newTestNode()
	assert.Equal(t, 0, node.GetUsedIPWithPrefixes())

	node.k8sObj.Status.IPAM.Used = ipamTypes.AllocationMap{
		"10.0.0.1": {},
		"10.0.0.2": {},
	}
	assert.Equal(t, 2, node.GetUsedIPWithPrefixes())
}
