// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package eni

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/cilium/cilium/pkg/huaweicloud/api/mock"
	eniTypes "github.com/cilium/cilium/pkg/huaweicloud/eni/types"
	hwTypes "github.com/cilium/cilium/pkg/huaweicloud/types"
	ipamTypes "github.com/cilium/cilium/pkg/ipam/types"
)

func newTestManager() (*InstancesManager, *mock.API) {
	mockAPI := mock.NewAPI(
		[]*ipamTypes.Subnet{
			{ID: "subnet-1", VirtualNetworkID: "vpc-1", AvailabilityZone: "cn-north-4a", AvailableAddresses: 100},
			{ID: "subnet-2", VirtualNetworkID: "vpc-1", AvailabilityZone: "cn-north-4a", AvailableAddresses: 200},
		},
		[]*ipamTypes.VirtualNetwork{{ID: "vpc-1", PrimaryCIDR: "10.0.0.0/16"}},
		[]*hwTypes.SecurityGroup{
			{ID: "sg-1", VPCID: "vpc-1", Tags: map[string]string{"role": "worker"}},
			{ID: "sg-2", VPCID: "vpc-2", Tags: map[string]string{"role": "worker"}},
		},
	)

	mgr := NewInstancesManager(mockAPI)
	return mgr, mockAPI
}

func TestInstancesResync(t *testing.T) {
	mgr, mockAPI := newTestManager()

	mockAPI.AddSubENI("instance-1", &eniTypes.SubENI{
		ID:               "subeni-1",
		PrivateIPAddress: "10.0.1.1",
		SubnetID:         "subnet-1",
		ParentID:         "parent-1",
		State:            "ACTIVE",
	})

	ts := mgr.Resync(context.Background())
	require.False(t, ts.IsZero())
	assert.True(t, mgr.HasInstance("instance-1"))
	assert.False(t, mgr.HasInstance("nonexistent"))
}

func TestInstancesGetPoolQuota(t *testing.T) {
	mgr, _ := newTestManager()
	mgr.Resync(context.Background())

	quota := mgr.GetPoolQuota()
	require.Len(t, quota, 2)
	assert.Equal(t, 100, quota[ipamTypes.PoolID("subnet-1")].AvailableIPs)
	assert.Equal(t, 200, quota[ipamTypes.PoolID("subnet-2")].AvailableIPs)
}

func TestInstancesFindOneSubnet(t *testing.T) {
	mgr, _ := newTestManager()
	mgr.Resync(context.Background())

	spec := eniTypes.Spec{VPCID: "vpc-1", AvailabilityZone: "cn-north-4a"}
	subnet := mgr.FindOneSubnet(spec, 1)
	require.NotNil(t, subnet)
	assert.Equal(t, "subnet-2", subnet.ID)

	spec.Subnets = []string{"subnet-1"}
	subnet = mgr.FindOneSubnet(spec, 1)
	require.NotNil(t, subnet)
	assert.Equal(t, "subnet-1", subnet.ID)
}

func TestInstancesDeleteInstance(t *testing.T) {
	mgr, mockAPI := newTestManager()
	mockAPI.AddSubENI("instance-1", &eniTypes.SubENI{ID: "subeni-1", PrivateIPAddress: "10.0.1.1", ParentID: "parent-1"})
	mgr.Resync(context.Background())
	assert.True(t, mgr.HasInstance("instance-1"))
	mgr.DeleteInstance("instance-1")
	assert.False(t, mgr.HasInstance("instance-1"))
}

func TestInstancesFindSecurityGroupByTags(t *testing.T) {
	mgr, _ := newTestManager()
	mgr.Resync(context.Background())

	groups := mgr.FindSecurityGroupByTags("vpc-1", ipamTypes.Tags{"role": "worker"})
	require.Len(t, groups, 1)
	assert.Equal(t, "sg-1", groups[0].ID)
}
