package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/huaweicloud/huaweicloud-sdk-go-v3/core/auth"
	coreregion "github.com/huaweicloud/huaweicloud-sdk-go-v3/core/region"
	hwECS "github.com/huaweicloud/huaweicloud-sdk-go-v3/services/ecs/v2"
	ecsmodel "github.com/huaweicloud/huaweicloud-sdk-go-v3/services/ecs/v2/model"
	hwECSRegion "github.com/huaweicloud/huaweicloud-sdk-go-v3/services/ecs/v2/region"
	hwVPC "github.com/huaweicloud/huaweicloud-sdk-go-v3/services/vpc/v3"
	vpcmodel "github.com/huaweicloud/huaweicloud-sdk-go-v3/services/vpc/v3/model"
	hwVPCRegion "github.com/huaweicloud/huaweicloud-sdk-go-v3/services/vpc/v3/region"

	"github.com/cilium/cilium/pkg/api/helpers"
	"github.com/cilium/cilium/pkg/cidr"
	eniTypes "github.com/cilium/cilium/pkg/huaweicloud/eni/types"
	hwTypes "github.com/cilium/cilium/pkg/huaweicloud/types"
	ipamTypes "github.com/cilium/cilium/pkg/ipam/types"
)

type HuaweiCloudAPI interface {
	CreateSubNetworkInterface(ctx context.Context, subnetID, parentID string, securityGroups []string) (string, *eniTypes.SubENI, error)
	BatchCreateSubNetworkInterfaces(ctx context.Context, count int, subnetID, parentID string, securityGroups []string) ([]*eniTypes.SubENI, error)
	DeleteSubNetworkInterface(ctx context.Context, subENIID string) error
	ShowSubNetworkInterface(ctx context.Context, subENIID string) (*eniTypes.SubENI, error)
	ListSubNetworkInterfaces(ctx context.Context, parentID string) ([]*eniTypes.SubENI, error)
	GetInstance(ctx context.Context, instanceID string) (*ipamTypes.Instance, error)
	GetInstances(ctx context.Context, vpcs ipamTypes.VirtualNetworkMap, subnets ipamTypes.SubnetMap) (*ipamTypes.InstanceMap, error)
	GetSubnets(ctx context.Context, vpcID string) (ipamTypes.SubnetMap, error)
	GetVPCs(ctx context.Context) (ipamTypes.VirtualNetworkMap, error)
	GetSecurityGroups(ctx context.Context, vpcID string) (hwTypes.SecurityGroupMap, error)
}

type Client struct {
	vpcClient *hwVPC.VpcClient
	ecsClient *hwECS.EcsClient
	limiter   *helpers.APILimiter
}

type noOpRateLimitMetrics struct{}

func (n noOpRateLimitMetrics) ObserveRateLimit(operation string, duration time.Duration) {}

var _ HuaweiCloudAPI = &Client{}

func NewClient(accessKey, secretKey, projectID, region, endpoint string) (*Client, error) {
	credentials, err := auth.NewBasicCredentialsBuilder().
		WithAk(accessKey).
		WithSk(secretKey).
		WithProjectId(projectID).
		SafeBuild()
	if err != nil {
		return nil, err
	}

	vpcBuilder := hwVPC.VpcClientBuilder().WithCredential(credentials)
	ecsBuilder := hwECS.EcsClientBuilder().WithCredential(credentials)

	if strings.TrimSpace(endpoint) != "" {
		vpcBuilder = vpcBuilder.WithEndpoint(endpoint)
		ecsBuilder = ecsBuilder.WithEndpoint(endpoint)
	} else {
		if strings.TrimSpace(region) == "" {
			return nil, fmt.Errorf("region is required when endpoint is empty")
		}

		vpcRegion, err := hwVPCRegion.SafeValueOf(region)
		if err != nil {
			vpcRegion = coreregion.NewRegion(region, fmt.Sprintf("https://vpc.%s.myhuaweicloud.com", region))
		}
		ecsRegion, err := hwECSRegion.SafeValueOf(region)
		if err != nil {
			ecsRegion = coreregion.NewRegion(region, fmt.Sprintf("https://ecs.%s.myhuaweicloud.com", region))
		}

		vpcBuilder = vpcBuilder.WithRegion(vpcRegion)
		ecsBuilder = ecsBuilder.WithRegion(ecsRegion)
	}

	vpcHTTPClient, err := vpcBuilder.SafeBuild()
	if err != nil {
		return nil, err
	}
	ecsHTTPClient, err := ecsBuilder.SafeBuild()
	if err != nil {
		return nil, err
	}

	return &Client{
		vpcClient: hwVPC.NewVpcClient(vpcHTTPClient),
		ecsClient: hwECS.NewEcsClient(ecsHTTPClient),
		limiter:   helpers.NewAPILimiter(noOpRateLimitMetrics{}, 20.0, 40),
	}, nil
}

func (c *Client) CreateSubNetworkInterface(ctx context.Context, subnetID, parentID string, securityGroups []string) (string, *eniTypes.SubENI, error) {
	option := &vpcmodel.CreateSubNetworkInterfaceOption{VirsubnetId: subnetID, ParentId: parentID}
	if len(securityGroups) > 0 {
		option.SecurityGroups = &securityGroups
	}
	request := &vpcmodel.CreateSubNetworkInterfaceRequest{Body: &vpcmodel.CreateSubNetworkInterfaceRequestBody{SubNetworkInterface: option}}

	c.limiter.Limit(ctx, "CreateSubNetworkInterface")
	response, err := c.vpcClient.CreateSubNetworkInterface(request)
	if err != nil {
		return "", nil, err
	}
	if response.SubNetworkInterface == nil {
		return "", nil, fmt.Errorf("empty sub_network_interface in create response")
	}

	subENI := parseSubENI(response.SubNetworkInterface)
	return subENI.ID, subENI, nil
}

func (c *Client) BatchCreateSubNetworkInterfaces(ctx context.Context, count int, subnetID, parentID string, securityGroups []string) ([]*eniTypes.SubENI, error) {
	if count <= 0 {
		return nil, fmt.Errorf("count must be positive")
	}
	if count > 10 {
		return nil, fmt.Errorf("batch create count exceeds max 10")
	}

	option := &vpcmodel.BatchCreateSubNetworkInterfaceOption{VirsubnetId: subnetID, ParentId: parentID}
	if len(securityGroups) > 0 {
		option.SecurityGroups = &securityGroups
	}
	request := &vpcmodel.BatchCreateSubNetworkInterfaceRequest{Body: &vpcmodel.BatchCreateSubNetworkInterfaceRequestBody{SubNetworkInterface: option, Count: int32(count)}}

	c.limiter.Limit(ctx, "BatchCreateSubNetworkInterface")
	response, err := c.vpcClient.BatchCreateSubNetworkInterface(request)
	if err != nil {
		return nil, err
	}

	result := make([]*eniTypes.SubENI, 0)
	if response.SubNetworkInterfaces == nil {
		return result, nil
	}
	for _, item := range *response.SubNetworkInterfaces {
		result = append(result, parseSubENI(&item))
	}

	return result, nil
}

func (c *Client) DeleteSubNetworkInterface(ctx context.Context, subENIID string) error {
	request := &vpcmodel.DeleteSubNetworkInterfaceRequest{SubNetworkInterfaceId: subENIID}
	c.limiter.Limit(ctx, "DeleteSubNetworkInterface")
	_, err := c.vpcClient.DeleteSubNetworkInterface(request)
	return err
}

func (c *Client) ShowSubNetworkInterface(ctx context.Context, subENIID string) (*eniTypes.SubENI, error) {
	request := &vpcmodel.ShowSubNetworkInterfaceRequest{SubNetworkInterfaceId: subENIID}
	c.limiter.Limit(ctx, "ShowSubNetworkInterface")
	response, err := c.vpcClient.ShowSubNetworkInterface(request)
	if err != nil {
		return nil, err
	}
	if response.SubNetworkInterface == nil {
		return nil, fmt.Errorf("sub-eni %s not found", subENIID)
	}
	return parseSubENI(response.SubNetworkInterface), nil
}

func (c *Client) ListSubNetworkInterfaces(ctx context.Context, parentID string) ([]*eniTypes.SubENI, error) {
	request := &vpcmodel.ListSubNetworkInterfacesRequest{}
	limit := int32(2000)
	request.Limit = &limit
	if parentID != "" {
		parentIDs := []string{parentID}
		request.ParentId = &parentIDs
	}

	c.limiter.Limit(ctx, "ListSubNetworkInterfaces")
	response, err := c.vpcClient.ListSubNetworkInterfaces(request)
	if err != nil {
		return nil, err
	}

	result := make([]*eniTypes.SubENI, 0)
	if response.SubNetworkInterfaces == nil {
		return result, nil
	}
	for _, item := range *response.SubNetworkInterfaces {
		result = append(result, parseSubENI(&item))
	}

	return result, nil
}

func (c *Client) GetInstance(ctx context.Context, instanceID string) (*ipamTypes.Instance, error) {
	request := &ecsmodel.ShowServerRequest{ServerId: instanceID}
	c.limiter.Limit(ctx, "ShowServer")
	serverResp, err := c.ecsClient.ShowServer(request)
	if err != nil {
		return nil, err
	}

	instance := &ipamTypes.Instance{Interfaces: map[string]ipamTypes.InterfaceRevision{}}
	if serverResp.Server == nil {
		return instance, nil
	}

	parentPorts := getParentPortsFromServer(serverResp.Server)
	if len(parentPorts) == 0 {
		return instance, nil
	}

	listRequest := &vpcmodel.ListSubNetworkInterfacesRequest{}
	limit := int32(2000)
	listRequest.Limit = &limit
	listRequest.ParentId = &parentPorts

	c.limiter.Limit(ctx, "ListSubNetworkInterfaces")
	listResp, err := c.vpcClient.ListSubNetworkInterfaces(listRequest)
	if err != nil {
		return nil, err
	}

	if listResp.SubNetworkInterfaces == nil {
		return instance, nil
	}
	for _, item := range *listResp.SubNetworkInterfaces {
		subENI := parseSubENI(&item)
		instance.Interfaces[subENI.ID] = ipamTypes.InterfaceRevision{Resource: subENI}
	}

	return instance, nil
}

func (c *Client) GetInstances(ctx context.Context, vpcs ipamTypes.VirtualNetworkMap, subnets ipamTypes.SubnetMap) (*ipamTypes.InstanceMap, error) {
	_ = vpcs
	_ = subnets

	limit := int32(1000)
	serversReq := &ecsmodel.ListServersDetailsRequest{Limit: &limit}
	c.limiter.Limit(ctx, "ListServersDetails")
	serversResp, err := c.ecsClient.ListServersDetails(serversReq)
	if err != nil {
		return nil, err
	}

	parentToInstance := map[string]string{}
	if serversResp.Servers != nil {
		for _, server := range *serversResp.Servers {
			for _, portID := range getParentPortsFromServer(&server) {
				parentToInstance[portID] = server.Id
			}
		}
	}

	listReq := &vpcmodel.ListSubNetworkInterfacesRequest{}
	listLimit := int32(2000)
	listReq.Limit = &listLimit
	c.limiter.Limit(ctx, "ListSubNetworkInterfaces")
	listResp, err := c.vpcClient.ListSubNetworkInterfaces(listReq)
	if err != nil {
		return nil, err
	}

	instances := ipamTypes.NewInstanceMap()
	if listResp.SubNetworkInterfaces == nil {
		return instances, nil
	}
	for _, item := range *listResp.SubNetworkInterfaces {
		subENI := parseSubENI(&item)
		instanceID := parentToInstance[subENI.ParentID]
		if instanceID == "" {
			instanceID = item.InstanceId
		}
		if instanceID == "" {
			continue
		}
		instances.Update(instanceID, ipamTypes.InterfaceRevision{Resource: subENI})
	}

	return instances, nil
}

func (c *Client) GetSubnets(ctx context.Context, vpcID string) (ipamTypes.SubnetMap, error) {
	request := &vpcmodel.ListVirsubnetsRequest{}
	limit := int32(2000)
	request.Limit = &limit
	if vpcID != "" {
		vpcIDs := []string{vpcID}
		request.VpcId = &vpcIDs
	}

	c.limiter.Limit(ctx, "ListVirsubnets")
	response, err := c.vpcClient.ListVirsubnets(request)
	if err != nil {
		return nil, err
	}

	result := ipamTypes.SubnetMap{}
	if response.Virsubnets == nil {
		return result, nil
	}
	for _, item := range *response.Virsubnets {
		subnet := &ipamTypes.Subnet{ID: item.Id, Name: item.Name, VirtualNetworkID: item.VpcId, AvailabilityZone: item.ZoneId, Tags: parseResponseTags(item.Tags)}
		for _, subnetCIDR := range item.SubnetCidrs {
			if subnetCIDR.IpVersion != "4" {
				continue
			}
			parsedCIDR, err := cidr.ParseCIDR(subnetCIDR.Cidr)
			if err == nil {
				subnet.CIDR = parsedCIDR
			}
			break
		}
		result[subnet.ID] = subnet
	}

	return result, nil
}

func (c *Client) GetVPCs(ctx context.Context) (ipamTypes.VirtualNetworkMap, error) {
	request := &vpcmodel.ListVpcsRequest{}
	limit := int32(2000)
	request.Limit = &limit

	c.limiter.Limit(ctx, "ListVpcs")
	response, err := c.vpcClient.ListVpcs(request)
	if err != nil {
		return nil, err
	}

	result := ipamTypes.VirtualNetworkMap{}
	if response.Vpcs == nil {
		return result, nil
	}
	for _, item := range *response.Vpcs {
		result[item.Id] = &ipamTypes.VirtualNetwork{ID: item.Id, PrimaryCIDR: item.Cidr, CIDRs: append([]string(nil), item.ExtendCidrs...)}
	}

	return result, nil
}

func (c *Client) GetSecurityGroups(ctx context.Context, vpcID string) (hwTypes.SecurityGroupMap, error) {
	request := &vpcmodel.ListSecurityGroupsRequest{}
	limit := int32(2000)
	request.Limit = &limit

	c.limiter.Limit(ctx, "ListSecurityGroups")
	response, err := c.vpcClient.ListSecurityGroups(request)
	if err != nil {
		return nil, err
	}

	result := hwTypes.SecurityGroupMap{}
	if response.SecurityGroups == nil {
		return result, nil
	}
	for _, item := range *response.SecurityGroups {
		result[item.Id] = &hwTypes.SecurityGroup{ID: item.Id, VPCID: vpcID, Tags: parseResourceTags(item.Tags)}
	}

	return result, nil
}

func (c *Client) WaitSubENIActive(ctx context.Context, subENIID string) (*eniTypes.SubENI, error) {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	timeout := time.NewTimer(60 * time.Second)
	defer timeout.Stop()

	for {
		subENI, err := c.ShowSubNetworkInterface(ctx, subENIID)
		if err != nil {
			return nil, err
		}
		switch subENI.State {
		case "ACTIVE":
			return subENI, nil
		case "ERROR":
			return nil, fmt.Errorf("sub-eni %s entered ERROR state", subENIID)
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timeout.C:
			return nil, fmt.Errorf("timed out waiting for sub-eni %s to become ACTIVE", subENIID)
		case <-ticker.C:
		}
	}
}

func parseSubENI(subENI *vpcmodel.SubNetworkInterface) *eniTypes.SubENI {
	if subENI == nil {
		return nil
	}
	return &eniTypes.SubENI{
		ID:               subENI.Id,
		PrivateIPAddress: subENI.PrivateIpAddress,
		MACAddress:       subENI.MacAddress,
		VlanID:           subENI.VlanId,
		SubnetID:         subENI.VirsubnetId,
		SecurityGroups:   append([]string(nil), subENI.SecurityGroups...),
		State:            subENI.State,
		ParentID:         subENI.ParentId,
		VPCID:            subENI.VpcId,
	}
}

func parseResourceTags(tags []vpcmodel.ResourceTag) map[string]string {
	result := map[string]string{}
	for _, tag := range tags {
		result[tag.Key] = tag.Value
	}
	return result
}

func parseResponseTags(tags []vpcmodel.ResponseTag) ipamTypes.Tags {
	result := ipamTypes.Tags{}
	for _, tag := range tags {
		result[tag.Key] = tag.Value
	}
	return result
}

func getParentPortsFromServer(server *ecsmodel.ServerDetail) []string {
	if server == nil {
		return nil
	}

	portSet := map[string]struct{}{}
	if server.NetworkInterfaces != nil {
		for _, networkInterface := range *server.NetworkInterfaces {
			if networkInterface.PortId != nil && *networkInterface.PortId != "" {
				portSet[*networkInterface.PortId] = struct{}{}
			}
		}
	}

	for _, addresses := range server.Addresses {
		for _, address := range addresses {
			if address.OSEXTIPSportId != nil && *address.OSEXTIPSportId != "" {
				portSet[*address.OSEXTIPSportId] = struct{}{}
			}
		}
	}

	result := make([]string, 0, len(portSet))
	for port := range portSet {
		result = append(result, port)
	}
	return result
}
