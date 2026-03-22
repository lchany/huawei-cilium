# Cilium IPAM 接口完整参考 - 华为云实现指南

## 1. 核心接口定义

### 1.1 NodeOperations 接口（必须实现）

**位置**: `/tmp/cilium/pkg/ipam/node_manager.go` (lines 38-103)

```go
type NodeOperations interface {
	// UpdatedNode 在 CiliumNode 更新时调用
	UpdatedNode(obj *v2.CiliumNode)

	// PopulateStatusFields 填充 CiliumNode.Status 中的云厂商特定字段
	PopulateStatusFields(resource *v2.CiliumNode)

	// CreateInterface 创建新网络接口并分配 IP
	// 返回: (分配的IP数, 错误代码, 错误)
	CreateInterface(ctx context.Context, allocation *AllocationAction, scopedLog *logrus.Entry) (int, string, error)

	// ResyncInterfacesAndIPs 同步所有网络接口和 IP
	// 返回: (可用IP映射, 接口统计, 错误)
	ResyncInterfacesAndIPs(ctx context.Context, scopedLog *logrus.Entry) (ipamTypes.AllocationMap, ipamStats.InterfaceStats, error)

	// PrepareIPAllocation 计算可分配的 IP 数量
	PrepareIPAllocation(scopedLog *logrus.Entry) (*AllocationAction, error)

	// AllocateIPs 执行 IP 分配
	AllocateIPs(ctx context.Context, allocation *AllocationAction) error

	// PrepareIPRelease 计算需要释放的 IP
	PrepareIPRelease(excessIPs int, scopedLog *logrus.Entry) *ReleaseAction

	// ReleaseIPs 执行 IP 释放
	ReleaseIPs(ctx context.Context, release *ReleaseAction) error

	// GetMaximumAllocatableIPv4 返回实例最大可分配 IPv4 数
	GetMaximumAllocatableIPv4() int

	// GetMinimumAllocatableIPv4 返回实例最小必须分配 IPv4 数
	GetMinimumAllocatableIPv4() int

	// IsPrefixDelegated 是否支持前缀委派
	IsPrefixDelegated() bool

	// GetUsedIPWithPrefixes 返回已使用的 IP 数（包括前缀）
	GetUsedIPWithPrefixes() int
}
```

### 1.2 AllocationImplementation 接口（必须实现）

**位置**: `/tmp/cilium/pkg/ipam/node_manager.go` (lines 105-133)

```go
type AllocationImplementation interface {
	// CreateNode 为新节点创建 NodeOperations 实现
	CreateNode(obj *v2.CiliumNode, node *Node) NodeOperations

	// GetPoolQuota 获取所有 IP 池的配额
	GetPoolQuota() ipamTypes.PoolQuotaMap

	// Resync 定期同步状态
	Resync(ctx context.Context) time.Time

	// InstanceSync 同步特定实例的状态
	InstanceSync(ctx context.Context, instanceID string) time.Time

	// HasInstance 检查实例是否存在
	HasInstance(instanceID string) bool

	// DeleteInstance 删除实例
	DeleteInstance(instanceID string)
}
```

### 1.3 AllocationAction 结构体

**位置**: `/tmp/cilium/pkg/ipam/node.go` (lines 约 150-180)

```go
type AllocationAction struct {
	// InterfaceID 要分配 IP 的网络接口 ID
	InterfaceID string

	// Interface 网络接口对象
	Interface ipamTypes.InterfaceRevision

	// PoolID 要分配的 IP 池 ID（通常是子网 ID）
	PoolID ipamTypes.PoolID

	// EmptyInterfaceSlots 可创建的新接口数量
	EmptyInterfaceSlots int

	// IPv4 IPv4 分配动作
	IPv4 IPAllocationAction
}

type IPAllocationAction struct {
	// AvailableForAllocation 可分配的 IP 数量
	AvailableForAllocation int

	// MaxIPsToAllocate 最多分配的 IP 数量（由核心 IPAM 层设置）
	MaxIPsToAllocate int

	// InterfaceCandidates 有可用 IP 的接口数量
	InterfaceCandidates int
}
```

### 1.4 ReleaseAction 结构体

```go
type ReleaseAction struct {
	// InterfaceID 要释放 IP 的网络接口 ID
	InterfaceID string

	// PoolID 要释放的 IP 池 ID
	PoolID ipamTypes.PoolID

	// IPsToRelease 要释放的 IP 列表
	IPsToRelease []string
}
```

### 1.5 ipamTypes.Interface 接口

**位置**: `/tmp/cilium/pkg/ipam/types/types.go` (lines 390-400+)

```go
type Interface interface {
	// InterfaceID 返回接口标识符
	InterfaceID() string

	// ForeachAddress 遍历接口上的所有地址
	ForeachAddress(instanceID string, fn AddressIterator) error

	// DeepCopyInterface 返回接口的深拷贝
	DeepCopyInterface() Interface
}

type InterfaceRevision struct {
	// Resource 接口资源对象
	Resource Interface

	// Fingerprint 接口配置的指纹（可选）
	Fingerprint string
}

type AllocationMap map[string]AllocationIP

type AllocationIP struct {
	// Owner 所有者（Pod 名称或其他标识）
	Owner string `json:"owner,omitempty"`

	// Resource 关联的资源（如 ENI ID）
	Resource string `json:"resource,omitempty"`
}
```

---

## 2. 阿里云实现参考

### 2.1 Node 结构体实现

**位置**: `/tmp/cilium/pkg/alibabacloud/eni/node.go`

```go
type Node struct {
	// node 通用节点字段
	node ipamNodeActions

	// mutex 保护以下成员
	mutex lock.RWMutex

	// enis 节点上的 ENI 列表，按 ENI ID 索引
	enis map[string]eniTypes.ENI

	// k8sObj CiliumNode 自定义资源
	k8sObj *v2.CiliumNode

	// manager 负责此节点的 ECS 节点管理器
	manager *InstancesManager

	// instanceID 节点的实例 ID
	instanceID string
}
```

### 2.2 CreateInterface 实现流程

**关键步骤**:
1. 获取实例限制（网卡数、每网卡 IP 数）
2. 计算需要分配的 IP 数量（受限于实例限制和请求数量）
3. 查找最佳 vSwitch（子网）
4. 获取安全组 ID
5. 调用 API 创建 ENI
6. 调用 API 挂载 ENI 到实例
7. 等待 ENI 挂载完成
8. 更新本地缓存

**代码位置**: `/tmp/cilium/pkg/alibabacloud/eni/node.go` (lines 92-185)

### 2.3 ResyncInterfacesAndIPs 实现流程

**关键步骤**:
1. 获取实例限制
2. 计算节点容量（排除主网卡）
3. 遍历所有 ENI
4. 对每个 ENI，收集所有 IP 地址
5. 排除主 IP（不计入可分配池）
6. 返回可用 IP 映射和统计信息

**代码位置**: `/tmp/cilium/pkg/alibabacloud/eni/node.go` (lines 187-247)

### 2.4 PrepareIPAllocation 实现流程

**关键步骤**:
1. 遍历所有 Secondary ENI
2. 计算每个 ENI 上的可用 IP 数
3. 选择有可用 IP 的 ENI 作为候选
4. 检查子网是否有可用地址
5. 返回分配动作（包含选中的 ENI 和可分配 IP 数）

**代码位置**: `/tmp/cilium/pkg/alibabacloud/eni/node.go` (lines 249-299)

### 2.5 AllocateIPs 实现

**代码位置**: `/tmp/cilium/pkg/alibabacloud/eni/node.go` (lines 301-305)

```go
func (n *Node) AllocateIPs(ctx context.Context, a *ipam.AllocationAction) error {
	_, err := n.manager.api.AssignPrivateIPAddresses(ctx, a.InterfaceID, a.IPv4.AvailableForAllocation)
	return err
}
```

### 2.6 PrepareIPRelease 实现流程

**关键步骤**:
1. 遍历所有 Secondary ENI
2. 从 CiliumNode.Status 获取每个 ENI 上的 IP
3. 过滤出未被使用的 IP（不在 Status.IPAM.Used 中）
4. 选择有最多可释放 IP 的 ENI
5. 返回释放动作

**代码位置**: `/tmp/cilium/pkg/alibabacloud/eni/node.go` (lines 307-357)

### 2.7 ReleaseIPs 实现

**代码位置**: `/tmp/cilium/pkg/alibabacloud/eni/node.go` (lines 359-362)

```go
func (n *Node) ReleaseIPs(ctx context.Context, r *ipam.ReleaseAction) error {
	return n.manager.api.UnassignPrivateIPAddresses(ctx, r.InterfaceID, r.IPsToRelease)
}
```

---

## 3. InstancesManager 实现（AllocationImplementation）

**位置**: `/tmp/cilium/pkg/alibabacloud/eni/instances.go`

### 3.1 关键方法

```go
type InstancesManager struct {
	mutex          lock.RWMutex
	resyncLock     lock.RWMutex
	instances      *ipamTypes.InstanceMap
	vSwitches      ipamTypes.SubnetMap
	vpcs           ipamTypes.VirtualNetworkMap
	securityGroups types.SecurityGroupMap
	api            AlibabaCloudAPI
}

// CreateNode 为新节点创建 NodeOperations
func (m *InstancesManager) CreateNode(obj *v2.CiliumNode, node *ipam.Node) ipam.NodeOperations {
	return &Node{k8sObj: obj, manager: m, node: node, instanceID: node.InstanceID()}
}

// GetPoolQuota 获取所有子网的配额
func (m *InstancesManager) GetPoolQuota() ipamTypes.PoolQuotaMap {
	pool := ipamTypes.PoolQuotaMap{}
	for subnetID, subnet := range m.GetVSwitches() {
		pool[ipamTypes.PoolID(subnetID)] = ipamTypes.PoolQuota{
			AvailabilityZone: subnet.AvailabilityZone,
			AvailableIPs:     subnet.AvailableAddresses,
		}
	}
	return pool
}

// Resync 完整同步所有实例和子网
func (m *InstancesManager) Resync(ctx context.Context) time.Time {
	m.resyncLock.Lock()
	defer m.resyncLock.Unlock()
	return m.resync(ctx, "")
}

// InstanceSync 同步特定实例
func (m *InstancesManager) InstanceSync(ctx context.Context, instanceID string) time.Time {
	m.resyncLock.RLock()
	defer m.resyncLock.RUnlock()
	return m.resync(ctx, instanceID)
}
```

---

## 4. CiliumNode CRD 字段

### 4.1 AlibabaCloud Spec 字段

**位置**: `/tmp/cilium/pkg/alibabacloud/eni/types/types.go` (lines 18-62)

```go
type Spec struct {
	// InstanceType ECS 实例类型，如 "ecs.g6.2xlarge"
	InstanceType string `json:"instance-type,omitempty"`

	// AvailabilityZone 可用区
	AvailabilityZone string `json:"availability-zone,omitempty"`

	// VPCID VPC ID
	VPCID string `json:"vpc-id,omitempty"`

	// CIDRBlock VPC IPv4 CIDR
	CIDRBlock string `json:"cidr-block,omitempty"`

	// VSwitches 可用的 vSwitch ID 列表
	VSwitches []string `json:"vswitches,omitempty"`

	// VSwitchTags 用于选择 vSwitch 的标签
	VSwitchTags map[string]string `json:"vswitch-tags,omitempty"`

	// SecurityGroups 安全组 ID 列表
	SecurityGroups []string `json:"security-groups,omitempty"`

	// SecurityGroupTags 用于选择安全组的标签
	SecurityGroupTags map[string]string `json:"security-group-tags,omitempty"`
}
```

### 4.2 AlibabaCloud Status 字段

```go
type ENIStatus struct {
	// ENIs 节点上的 ENI 列表
	ENIs map[string]ENI `json:"enis,omitempty"`
}

type ENI struct {
	NetworkInterfaceID string        `json:"network-interface-id,omitempty"`
	MACAddress         string        `json:"mac-address,omitempty"`
	Type               string        `json:"type,omitempty"`  // "Primary" 或 "Secondary"
	InstanceID         string        `json:"instance-id,omitempty"`
	SecurityGroupIDs   []string      `json:"security-groupids,omitempty"`
	VPC                VPC           `json:"vpc,omitempty"`
	ZoneID             string        `json:"zone-id,omitempty"`
	VSwitch            VSwitch       `json:"vswitch,omitempty"`
	PrimaryIPAddress   string        `json:"primary-ip-address,omitempty"`
	PrivateIPSets      []PrivateIPSet `json:"private-ipsets,omitempty"`
	Tags               map[string]string `json:"tags,omitempty"`
}

type PrivateIPSet struct {
	PrivateIpAddress string `json:"private-ip-address,omitempty"`
	Primary          bool   `json:"primary,omitempty"`
}
```

---

## 5. IPAM 分配器注册点

### 5.1 IPAM 模式常量

**位置**: `/tmp/cilium/pkg/ipam/option/option.go`

```go
const (
	IPAMCRD = "crd"
	IPAMENI = "eni"
	IPAMAzure = "azure"
	IPAMAlibabaCloud = "alibabacloud"
	IPAMMultiPool = "multi-pool"
	IPAMDelegatedPlugin = "delegated-plugin"
)
```

### 5.2 ConfigureAllocator 中的注册

**位置**: `/tmp/cilium/pkg/ipam/ipam.go` (lines 88-136)

```go
func (ipam *IPAM) ConfigureAllocator() {
	switch ipam.config.IPAMMode() {
	case ipamOption.IPAMCRD, ipamOption.IPAMENI, ipamOption.IPAMAzure, ipamOption.IPAMAlibabaCloud:
		log.Info("Initializing CRD-based IPAM")
		if ipam.config.IPv6Enabled() {
			ipam.IPv6Allocator = newCRDAllocator(IPv6, ipam.config, ipam.nodeDiscovery, ipam.localNodeStore, ipam.clientset, ipam.k8sEventReg, ipam.mtuConfig)
		}
		if ipam.config.IPv4Enabled() {
			ipam.IPv4Allocator = newCRDAllocator(IPv4, ipam.config, ipam.nodeDiscovery, ipam.localNodeStore, ipam.clientset, ipam.k8sEventReg, ipam.mtuConfig)
		}
	}
}
```

### 5.3 Allocator 入口

**位置**: `/tmp/cilium/pkg/ipam/allocator/alibabacloud/alibabacloud.go`

```go
type AllocatorAlibabaCloud struct {
	client *openapi.Client
}

func (a *AllocatorAlibabaCloud) Init(ctx context.Context) error {
	// 初始化 SDK 客户端
	// 获取 VPC ID、Region ID
	// 创建 VPC 和 ECS 客户端
	// 更新实例类型限制表
}

func (a *AllocatorAlibabaCloud) Start(ctx context.Context, getterUpdater ipam.CiliumNodeGetterUpdater) (allocator.NodeEventHandler, error) {
	// 创建 InstancesManager
	// 创建 NodeManager
	// 启动 NodeManager
	// 返回 NodeManager 作为事件处理器
}
```

---

## 6. 数据流：Operator → Agent → Pod

```
Operator 启动
  ↓
ConfigureAllocator() 选择 IPAM 模式
  ↓
AllocatorAlibabaCloud.Init() 初始化 SDK
  ↓
AllocatorAlibabaCloud.Start() 创建 InstancesManager 和 NodeManager
  ↓
NodeManager 监听 CiliumNode 资源变化
  ↓
有新节点加入时:
  → NodeManager.Upsert(CiliumNode)
  → InstancesManager.CreateNode() 创建 Node 对象
  → Node 实现 NodeOperations 接口
  ↓
定期维护 IP 池:
  → Node.ResyncInterfacesAndIPs() 获取当前 ENI 和 IP
  → Node.PrepareIPAllocation() 计算需要分配的 IP
  → 如果有可用 IP：Node.AllocateIPs() 分配 IP
  → 如果需要新 ENI：Node.CreateInterface() 创建 ENI
  → 更新 CiliumNode.Status.IPAM.Pool
  ↓
Agent 侧（无需修改）:
  → Watch CiliumNode
  → 从 Status.IPAM.Pool 中取 IP
  → 通过 IPAM.AllocateNext() 分配给 Pod
  ↓
Pod 获得 IP
```

---

## 7. 华为云适配关键差异

### 7.1 资源模型差异

| 方面 | 阿里云 | 华为云 Sub-ENI |
|------|-------|----------------|
| 分配单位 | 1 ENI → N 辅助私网 IP | 1 父 ENI → N Sub-ENI（每个 1 IP） |
| 创建 API | CreateNetworkInterface | CreateSubNetworkInterface |
| 批量创建 | AssignPrivateIPAddresses | BatchCreateSubNetworkInterface |
| 删除 API | UnassignPrivateIPAddresses | DeleteSubNetworkInterface |
| 独立性 | 辅助 IP 共享 ENI 的 MAC/安全组 | 每个 Sub-ENI 有独立 MAC/IP/安全组 |

### 7.2 华为云 API 对应关系

| Cilium 方法 | 华为云 SDK 对应 | 说明 |
|-----------|----------------|------|
| CreateNetworkInterface | CreateSubNetworkInterface | 创建 Sub-ENI |
| AttachNetworkInterface | 不需要 | Sub-ENI 创建时指定 ParentId 自动关联 |
| AssignPrivateIPAddresses | BatchCreateSubNetworkInterface | 批量创建 Sub-ENI |
| UnassignPrivateIPAddresses | DeleteSubNetworkInterface | 删除 Sub-ENI |
| DescribeNetworkInterface | ShowSubNetworkInterface | 查询 Sub-ENI |
| GetInstances | ListServersDetails + ListSubNetworkInterfaces | 获取实例和 Sub-ENI |
| GetVSwitches | ListSubnets (v2) 或 ListVirsubnets (v3) | 获取子网 |
| GetVPCs | ListVpcs (v3) | 获取 VPC |
| GetSecurityGroups | ListSecurityGroups (v3) | 获取安全组 |

---

## 8. 关键实现要点

### 8.1 PrepareIPAllocation 中的 Sub-ENI 适配

对于华为云 Sub-ENI 模式，由于每个 Sub-ENI 只有 1 个 IP，需要调整逻辑：

```go
func (n *Node) PrepareIPAllocation(scopedLog *logrus.Entry) (*ipam.AllocationAction, error) {
	a := &ipam.AllocationAction{}
	
	// 对于 Sub-ENI 模式：
	// - 不需要在现有 ENI 上分配 IP（因为每个 Sub-ENI 只有 1 个 IP）
	// - 返回 AvailableForAllocation = 0
	// - 让核心 IPAM 走 CreateInterface 路径创建新 Sub-ENI
	
	a.IPv4.AvailableForAllocation = 0  // Sub-ENI 模式下总是 0
	a.EmptyInterfaceSlots = limits.Adapters - len(n.subnets)  // 可创建的 Sub-ENI 数
	
	return a, nil
}
```

### 8.2 CreateInterface 中的 Sub-ENI 创建

```go
func (n *Node) CreateInterface(ctx context.Context, allocation *ipam.AllocationAction, scopedLog *logrus.Entry) (int, string, error) {
	// 计算需要创建的 Sub-ENI 数量
	toAllocate := math.IntMin(allocation.IPv4.MaxIPsToAllocate, l.IPv4)
	toAllocate = math.IntMin(maxSubENIPerCreate, toAllocate)  // 单次最多创建 10 个
	
	// 调用 BatchCreateSubNetworkInterface 批量创建 Sub-ENI
	// 每个 Sub-ENI 自动分配 1 个 IP
	
	return toAllocate, "", nil
}
```

### 8.3 AllocateIPs 在 Sub-ENI 模式下

```go
func (n *Node) AllocateIPs(ctx context.Context, allocation *ipam.AllocationAction) error {
	// Sub-ENI 模式下，IP 分配已在 CreateInterface 中完成
	// 此方法可以返回 not supported 或直接返回 nil
	return nil
}
```

---

## 9. 元数据服务差异

| 字段 | 阿里云 (100.100.100.200) | 华为云 (169.254.169.254) |
|------|------------------------|------------------------|
| Instance ID | `/latest/meta-data/instance-id` | `/latest/meta-data/instance-id` |
| Instance Type | `/latest/meta-data/instance/instance-type` | `/latest/meta-data/instance-type` |
| Region | `/latest/meta-data/region-id` | `/openstack/latest/meta_data.json` → 解析 JSON |
| Zone | `/latest/meta-data/zone-id` | `/latest/meta-data/placement/availability-zone` |
| VPC ID | 需通过网卡 MAC 查询 | `/openstack/latest/meta_data.json` → 解析 JSON |

