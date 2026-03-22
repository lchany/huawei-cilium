// SPDX-License-Identifier: Apache-2.0
// Copyright Authors of Cilium

package mock

import (
	"context"
	"fmt"
	"net"

	"github.com/google/uuid"

	eniTypes "github.com/cilium/cilium/pkg/huaweicloud/eni/types"
	hwTypes "github.com/cilium/cilium/pkg/huaweicloud/types"
	"github.com/cilium/cilium/pkg/ipam/service/ipallocator"
	ipamTypes "github.com/cilium/cilium/pkg/ipam/types"
	"github.com/cilium/cilium/pkg/lock"
)

type SubENIMap map[string]*eniTypes.SubENI

type API struct {
	mutex           lock.RWMutex
	subENIs         map[string]*eniTypes.SubENI
	instanceSubENIs map[string]SubENIMap
	subnets         map[string]*ipamTypes.Subnet
	vpcs            map[string]*ipamTypes.VirtualNetwork
	securityGroups  map[string]*hwTypes.SecurityGroup
	allocator       *ipallocator.Range
}

func NewAPI(subnets []*ipamTypes.Subnet, vpcs []*ipamTypes.VirtualNetwork, securityGroups []*hwTypes.SecurityGroup) *API {
	_, cidr, _ := net.ParseCIDR("10.0.0.0/8")

	api := &API{
		subENIs:         map[string]*eniTypes.SubENI{},
		instanceSubENIs: map[string]SubENIMap{},
		subnets:         map[string]*ipamTypes.Subnet{},
		vpcs:            map[string]*ipamTypes.VirtualNetwork{},
		securityGroups:  map[string]*hwTypes.SecurityGroup{},
		allocator:       ipallocator.NewCIDRRange(cidr),
	}

	for _, subnet := range subnets {
		api.AddSubnet(subnet)
	}
	for _, vpc := range vpcs {
		api.AddVPC(vpc)
	}
	for _, securityGroup := range securityGroups {
		api.AddSecurityGroup(securityGroup)
	}

	return api
}

func (a *API) AddSubENI(instanceID string, subENI *eniTypes.SubENI) {
	if subENI == nil {
		return
	}

	a.mutex.Lock()
	defer a.mutex.Unlock()

	cloned := subENI.DeepCopy()
	if cloned.ID == "" {
		cloned.ID = uuid.NewString()
	}
	if cloned.State == "" {
		cloned.State = "ACTIVE"
	}

	a.subENIs[cloned.ID] = cloned

	if instanceID != "" {
		if _, ok := a.instanceSubENIs[instanceID]; !ok {
			a.instanceSubENIs[instanceID] = SubENIMap{}
		}
		a.instanceSubENIs[instanceID][cloned.ID] = cloned.DeepCopy()
	}
}

func (a *API) GetSubENIs(instanceID string) map[string]*eniTypes.SubENI {
	a.mutex.RLock()
	defer a.mutex.RUnlock()

	result := map[string]*eniTypes.SubENI{}

	if instanceID == "" {
		for id, subENI := range a.subENIs {
			result[id] = subENI.DeepCopy()
		}
		return result
	}

	for id, subENI := range a.instanceSubENIs[instanceID] {
		result[id] = subENI.DeepCopy()
	}

	return result
}

func (a *API) AddVPC(vpc *ipamTypes.VirtualNetwork) {
	if vpc == nil {
		return
	}

	a.mutex.Lock()
	a.vpcs[vpc.ID] = vpc.DeepCopy()
	a.mutex.Unlock()
}

func (a *API) AddSubnet(subnet *ipamTypes.Subnet) {
	if subnet == nil {
		return
	}

	a.mutex.Lock()
	a.subnets[subnet.ID] = subnet.DeepCopy()
	a.mutex.Unlock()
}

func (a *API) AddSecurityGroup(securityGroup *hwTypes.SecurityGroup) {
	if securityGroup == nil {
		return
	}

	a.mutex.Lock()
	a.securityGroups[securityGroup.ID] = copySecurityGroup(securityGroup)
	a.mutex.Unlock()
}

func (a *API) CreateSubNetworkInterface(ctx context.Context, subnetID, parentID string, securityGroups []string) (string, *eniTypes.SubENI, error) {
	_ = ctx

	a.mutex.Lock()
	defer a.mutex.Unlock()

	subnet, ok := a.subnets[subnetID]
	if !ok {
		return "", nil, fmt.Errorf("subnet %s not found", subnetID)
	}

	ip, err := a.allocator.AllocateNext()
	if err != nil {
		return "", nil, err
	}

	id := uuid.NewString()
	generated := &eniTypes.SubENI{
		ID:               id,
		PrivateIPAddress: ip.String(),
		MACAddress:       randomMAC(),
		SubnetID:         subnetID,
		SecurityGroups:   append([]string(nil), securityGroups...),
		State:            "ACTIVE",
		ParentID:         parentID,
		VPCID:            subnet.VirtualNetworkID,
	}

	a.subENIs[id] = generated

	return id, generated.DeepCopy(), nil
}

func (a *API) BatchCreateSubNetworkInterfaces(ctx context.Context, count int, subnetID, parentID string, securityGroups []string) ([]*eniTypes.SubENI, error) {
	if count <= 0 {
		return nil, fmt.Errorf("count must be positive")
	}
	if count > 10 {
		return nil, fmt.Errorf("batch create count exceeds max 10")
	}

	result := make([]*eniTypes.SubENI, 0, count)
	for i := 0; i < count; i++ {
		_, subENI, err := a.CreateSubNetworkInterface(ctx, subnetID, parentID, securityGroups)
		if err != nil {
			return nil, err
		}
		result = append(result, subENI)
	}

	return result, nil
}

func (a *API) DeleteSubNetworkInterface(ctx context.Context, subENIID string) error {
	_ = ctx

	a.mutex.Lock()
	defer a.mutex.Unlock()

	subENI, ok := a.subENIs[subENIID]
	if !ok {
		return fmt.Errorf("sub-eni %s not found", subENIID)
	}

	delete(a.subENIs, subENIID)
	for instanceID, subENIs := range a.instanceSubENIs {
		if _, ok := subENIs[subENIID]; ok {
			delete(subENIs, subENIID)
			if len(subENIs) == 0 {
				delete(a.instanceSubENIs, instanceID)
			}
		}
	}

	if parsedIP := net.ParseIP(subENI.PrivateIPAddress); parsedIP != nil {
		a.allocator.Release(parsedIP)
	}

	return nil
}

func (a *API) ShowSubNetworkInterface(ctx context.Context, subENIID string) (*eniTypes.SubENI, error) {
	_ = ctx

	a.mutex.RLock()
	defer a.mutex.RUnlock()

	subENI, ok := a.subENIs[subENIID]
	if !ok {
		return nil, fmt.Errorf("sub-eni %s not found", subENIID)
	}

	return subENI.DeepCopy(), nil
}

func (a *API) ListSubNetworkInterfaces(ctx context.Context, parentID string) ([]*eniTypes.SubENI, error) {
	_ = ctx

	a.mutex.RLock()
	defer a.mutex.RUnlock()

	result := make([]*eniTypes.SubENI, 0)
	for _, subENI := range a.subENIs {
		if parentID == "" || subENI.ParentID == parentID {
			result = append(result, subENI.DeepCopy())
		}
	}

	return result, nil
}

func (a *API) GetInstance(ctx context.Context, instanceID string) (*ipamTypes.Instance, error) {
	_ = ctx

	instance := &ipamTypes.Instance{Interfaces: map[string]ipamTypes.InterfaceRevision{}}

	a.mutex.RLock()
	defer a.mutex.RUnlock()

	for subENIID, subENI := range a.instanceSubENIs[instanceID] {
		instance.Interfaces[subENIID] = ipamTypes.InterfaceRevision{Resource: subENI.DeepCopy()}
	}

	return instance, nil
}

func (a *API) GetInstances(ctx context.Context, vpcs ipamTypes.VirtualNetworkMap, subnets ipamTypes.SubnetMap) (*ipamTypes.InstanceMap, error) {
	_ = ctx
	_ = vpcs
	_ = subnets

	instances := ipamTypes.NewInstanceMap()

	a.mutex.RLock()
	defer a.mutex.RUnlock()

	for instanceID, subENIs := range a.instanceSubENIs {
		for _, subENI := range subENIs {
			instances.Update(instanceID, ipamTypes.InterfaceRevision{Resource: subENI.DeepCopy()})
		}
	}

	return instances, nil
}

func (a *API) GetSubnets(ctx context.Context, vpcID string) (ipamTypes.SubnetMap, error) {
	_ = ctx

	result := ipamTypes.SubnetMap{}

	a.mutex.RLock()
	defer a.mutex.RUnlock()

	for _, subnet := range a.subnets {
		if vpcID != "" && subnet.VirtualNetworkID != vpcID {
			continue
		}
		result[subnet.ID] = subnet.DeepCopy()
	}

	return result, nil
}

func (a *API) GetVPCs(ctx context.Context) (ipamTypes.VirtualNetworkMap, error) {
	_ = ctx

	result := ipamTypes.VirtualNetworkMap{}

	a.mutex.RLock()
	defer a.mutex.RUnlock()

	for _, vpc := range a.vpcs {
		result[vpc.ID] = vpc.DeepCopy()
	}

	return result, nil
}

func (a *API) GetSecurityGroups(ctx context.Context, vpcID string) (hwTypes.SecurityGroupMap, error) {
	_ = ctx

	result := hwTypes.SecurityGroupMap{}

	a.mutex.RLock()
	defer a.mutex.RUnlock()

	for _, securityGroup := range a.securityGroups {
		if vpcID != "" && securityGroup.VPCID != vpcID {
			continue
		}
		result[securityGroup.ID] = copySecurityGroup(securityGroup)
	}

	return result, nil
}

func randomMAC() string {
	id := uuid.New()
	return fmt.Sprintf("fa:16:3e:%02x:%02x:%02x", id[0], id[1], id[2])
}

func copySecurityGroup(in *hwTypes.SecurityGroup) *hwTypes.SecurityGroup {
	if in == nil {
		return nil
	}

	out := &hwTypes.SecurityGroup{
		ID:    in.ID,
		VPCID: in.VPCID,
	}

	if in.Tags != nil {
		out.Tags = make(map[string]string, len(in.Tags))
		for key, value := range in.Tags {
			out.Tags[key] = value
		}
	}

	return out
}
