// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package types

import (
	"github.com/cilium/cilium/pkg/ipam/types"
)

// Spec is the Sub-ENI specification of a node for HuaweiCloud.
// This specification is used by the cilium-operator to manage Sub-ENI based IPAM.
type Spec struct {
	// InstanceType is the ECS instance type, e.g. "c7.large.4"
	//
	// +kubebuilder:validation:Optional
	InstanceType string `json:"instance-type,omitempty"`

	// AvailabilityZone is the availability zone to use when allocating Sub-ENIs.
	//
	// +kubebuilder:validation:Optional
	AvailabilityZone string `json:"availability-zone,omitempty"`

	// VPCID is the VPC ID to use when allocating Sub-ENIs.
	//
	// +kubebuilder:validation:Optional
	VPCID string `json:"vpc-id,omitempty"`

	// Subnets is the list of subnet IDs available for Sub-ENI allocation.
	//
	// +kubebuilder:validation:Optional
	Subnets []string `json:"subnets,omitempty"`

	// SubnetTags is the list of tags to use when evaluating which
	// subnet to use for Sub-ENI allocation.
	//
	// +kubebuilder:validation:Optional
	SubnetTags map[string]string `json:"subnet-tags,omitempty"`

	// SecurityGroups is the list of security group IDs to attach to Sub-ENIs.
	// If empty, the node's security groups will be inherited.
	//
	// +kubebuilder:validation:Optional
	SecurityGroups []string `json:"security-groups,omitempty"`

	// SecurityGroupTags is the list of tags to use when evaluating which
	// security groups to use for the Sub-ENI.
	//
	// +kubebuilder:validation:Optional
	SecurityGroupTags map[string]string `json:"security-group-tags,omitempty"`
}

// SubENI represents a HuaweiCloud Supplementary Network Interface (辅助弹性网卡).
// Each SubENI has exactly one private IP address, independent MAC, and security groups.
type SubENI struct {
	// ID is the unique identifier of the Sub-ENI
	//
	// +optional
	ID string `json:"id,omitempty"`

	// PrivateIPAddress is the private IPv4 address of the Sub-ENI
	//
	// +optional
	PrivateIPAddress string `json:"private-ip-address,omitempty"`

	// MACAddress is the MAC address of the Sub-ENI
	//
	// +optional
	MACAddress string `json:"mac-address,omitempty"`

	// VlanID is the VLAN ID of the Sub-ENI (1-4094, assigned by system)
	//
	// +optional
	VlanID int32 `json:"vlan-id,omitempty"`

	// SubnetID is the subnet (virsubnet) to which the Sub-ENI belongs
	//
	// +optional
	SubnetID string `json:"subnet-id,omitempty"`

	// SecurityGroups is the list of security group IDs attached to this Sub-ENI
	//
	// +optional
	SecurityGroups []string `json:"security-groups,omitempty"`

	// State is the current state of the Sub-ENI (ACTIVE, BUILD, DOWN, ERROR)
	//
	// +optional
	State string `json:"state,omitempty"`

	// ParentID is the ID of the parent ENI (宿主网卡)
	//
	// +optional
	ParentID string `json:"parent-id,omitempty"`

	// VPCID is the VPC the Sub-ENI belongs to
	//
	// +optional
	VPCID string `json:"vpc-id,omitempty"`
}

// DeepCopyInterface returns a deep copy implementing the ipam.Interface interface
func (s *SubENI) DeepCopyInterface() types.Interface {
	return s.DeepCopy()
}

// InterfaceID returns the identifier of the Sub-ENI
func (s *SubENI) InterfaceID() string {
	return s.ID
}

// ForeachAddress iterates over the single IP address of this Sub-ENI and calls fn.
// Each Sub-ENI has exactly 1 private IP address (unlike ENI which can have multiple).
func (s *SubENI) ForeachAddress(instanceID string, fn types.AddressIterator) error {
	if s.PrivateIPAddress == "" {
		return nil
	}
	return fn(instanceID, s.ID, s.PrivateIPAddress, s.SubnetID, s)
}

// ENIStatus is the status of Sub-ENI addressing of the node
type ENIStatus struct {
	// SubENIs is the map of Sub-ENIs on the node, keyed by Sub-ENI ID
	//
	// +optional
	SubENIs map[string]SubENI `json:"sub-enis,omitempty"`
}
