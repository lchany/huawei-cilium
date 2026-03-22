// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package types

import (
	"testing"

	ipamTypes "github.com/cilium/cilium/pkg/ipam/types"
	"github.com/stretchr/testify/assert"
)

func TestSubENIForeachAddress(t *testing.T) {
	s := &SubENI{
		ID:               "sub-eni-123",
		PrivateIPAddress: "192.168.1.100",
		SubnetID:         "subnet-abc",
	}

	var calls int
	var gotInstanceID, gotInterfaceID, gotIP, gotSubnet string

	err := s.ForeachAddress("instance-1", func(instanceID, interfaceID, ip, subnetID string, iface ipamTypes.Address) error {
		calls++
		gotInstanceID = instanceID
		gotInterfaceID = interfaceID
		gotIP = ip
		gotSubnet = subnetID
		return nil
	})

	assert.NoError(t, err)
	assert.Equal(t, 1, calls, "ForeachAddress should call fn exactly once per Sub-ENI")
	assert.Equal(t, "instance-1", gotInstanceID)
	assert.Equal(t, "sub-eni-123", gotInterfaceID)
	assert.Equal(t, "192.168.1.100", gotIP)
	assert.Equal(t, "subnet-abc", gotSubnet)
}

func TestSubENIForeachAddress_EmptyIP(t *testing.T) {
	s := &SubENI{ID: "sub-eni-empty"}
	var calls int
	err := s.ForeachAddress("instance-1", func(instanceID, interfaceID, ip, subnetID string, iface ipamTypes.Address) error {
		calls++
		return nil
	})
	assert.NoError(t, err)
	assert.Equal(t, 0, calls, "ForeachAddress with empty IP should not call fn")
}

func TestDeepCopy_SubENI(t *testing.T) {
	original := &SubENI{
		ID:               "sub-eni-1",
		PrivateIPAddress: "10.0.1.5",
		SecurityGroups:   []string{"sg-1", "sg-2"},
		State:            "ACTIVE",
		VlanID:           100,
	}

	copy := original.DeepCopy()
	assert.Equal(t, original.ID, copy.ID)
	assert.Equal(t, original.SecurityGroups, copy.SecurityGroups)

	copy.SecurityGroups[0] = "sg-modified"
	assert.Equal(t, "sg-1", original.SecurityGroups[0])
}

func TestSubENIInterfaceID(t *testing.T) {
	s := &SubENI{ID: "sub-eni-xyz"}
	assert.Equal(t, "sub-eni-xyz", s.InterfaceID())
}
