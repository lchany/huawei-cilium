## [2026-03-22] Task 1: 克隆基线 + SDK 验证

### 关键发现

1. **Cilium v1.16.19 克隆成功**
   - 位置: /home/lchych/project/hw-sdk-cilium
   - HEAD: 011fab6e Prepare for release v1.16.19

2. **华为云 SDK 版本**: v0.1.189（比研究阶段的 v0.1.188 新一个版本）

3. **SubNetworkInterface struct 字段确认（v0.1.189 实际字段）**：
   - `Id` string — 唯一标识 UUID
   - `VirsubnetId` string — 虚拟子网 ID
   - `PrivateIpAddress` string — 私有 IPv4
   - `Ipv6IpAddress` string — IPv6（我们不用）
   - `MacAddress` string — MAC 地址
   - `ParentDeviceId` string — 设备 ID
   - `ParentId` string — 宿主网络接口 ID ⭐
   - `Description` string
   - `VpcId` string
   - `VlanId` int32 — VLAN ID（1-4094）
   - `SecurityGroups` []string — 安全组 ID 列表
   - `Tags` []ResourceTag
   - `ProjectId` string
   - `CreatedAt` *sdktime.SdkTime
   - `AllowedAddressPairs` []AllowedAddressPair
   - `State` string — 当前状态 ⭐
   - `InstanceId` string
   - `InstanceType` string
   - `Scope` string
   - `SecurityEnabled` bool

4. **IPAMAlibabaCloud 引用点统计**: 17 个文件（非计划中的 16 个），含以下文件：
   - cilium-health/launch/endpoint.go (1 处)
   - daemon/cmd/ipam.go (3 处)
   - operator/cmd/flags.go (4 处)
   - operator/cmd/provider_alibabacloud_register.go (1 处)
   - operator/cmd/root.go (1 处)
   - pkg/clustermesh/types/option.go (1 处)
   - pkg/datapath/iptables/iptables.go (2 处)
   - pkg/datapath/orchestrator/localnodeconfig.go (1 处)
   - pkg/endpoint/endpoint.go (1 处)
   - pkg/ipam/crd.go (2 处)
   - pkg/ipam/ipam.go (1 处)
   - pkg/ipam/option/option.go (1 处)
   - pkg/metrics/features/metrics.go (1 处)
   - pkg/nodediscovery/nodediscovery.go (1 处)
   - pkg/option/config.go (1 处)
   - plugins/cilium-cni/cmd/cmd.go (1 处)
   - pkg/k8s/apis/cilium.io/v2/... (需要单独确认)

5. **注意**: `daemon/infraendpoints/infra_ip_allocation.go` 确认不存在（Metis 预警正确）
   对应功能在 `daemon/cmd/ipam.go` 中实现

### 新增文件（相比计划预期）
- `cilium-health/launch/endpoint.go` — 需要添加 IPAMHuaweiCloud
- `pkg/endpoint/endpoint.go` — 需要添加 IPAMHuaweiCloud
- `pkg/metrics/features/metrics.go` — 需要添加 IPAMHuaweiCloud
- `plugins/cilium-cni/cmd/cmd.go` — 需要添加 IPAMHuaweiCloud
- `operator/cmd/root.go` — 需要添加 IPAMHuaweiCloud

## [2026-03-22] Task 3: 华为云 metadata 客户端

### 关键发现

1. 华为云元数据实现可沿用阿里云结构（5 个 Get 方法 + getMetadata），仅替换路径：
   - EC2 兼容路径：`/latest/meta-data/instance-id`、`/instance-type`、`/placement/availability-zone`
   - OpenStack JSON 路径：`/openstack/latest/meta_data.json`

2. 为了可测试性，需要将 URL 从常量改为包级变量：
   - `metadataEC2URL`
   - `metadataOpenStackURL`
   这样可在单元测试中临时替换成 `httptest.Server` 地址，做真实 HTTP 请求测试。

3. `GetVPCID` 必须从 OpenStack JSON 的 `meta.vpc_id` 解析，缺失时返回明确错误。

4. `GetRegionID` 通过 AZ 推导（`cn-north-4a` → `cn-north-4`），当前实现从 OpenStack JSON 的 `availability_zone` 获取 AZ。

## [2026-03-22] Task 2: 华为云类型定义

### 关键发现
1. 华为云 Sub-ENI 类型可以严格镜像阿里云 `pkg/alibabacloud/eni/types/` 的包结构，但地址模型必须改成“单网卡单 IP”，因此 `ForeachAddress()` 只回调 1 次。
2. `pkg/k8s/apis/cilium.io/v2/types.go` 已可直接扩展 HuaweiCloud Spec/Status 字段，放在 AlibabaCloud 字段之后即可保持结构对齐。
3. 当前仓库 vendor 状态与 go.mod 不一致，构建/测试需显式使用 `-mod=mod`，否则会被 `inconsistent vendoring` 阻塞。

## [2026-03-22] Task 4: HuaweiCloud API 客户端与 Mock

### 关键发现
1. `HuaweiCloudAPI` 按华为云真实能力定义 10 个方法即可覆盖当前 IPAM 需要：Sub-ENI 生命周期 + ECS 实例视图 + VPC/子网/安全组信息。
2. 华为云 VPC v3 的 Sub-ENI 批量创建有硬上限 10，客户端与 Mock 都应统一做前置校验，避免无意义 API 请求。
3. `SubNetworkInterface.SecurityGroups` 在 SDK 中是 `[]string`，可直接映射到项目 `SubENI.SecurityGroups`，无需结构体转换。
4. `WaitSubENIActive` 轮询逻辑可直接基于 `ShowSubNetworkInterface` 实现：`ACTIVE` 成功、`ERROR` 失败、60s 超时失败。
5. Mock 使用 `var _ api.HuaweiCloudAPI = (*API)(nil)` 做编译期接口约束，可以确保后续接口演进不会悄悄破坏测试替身。

### 补充修正
6. 由于 `pkg/huaweicloud/api/api_test.go` 已经通过 `var _ HuaweiCloudAPI = &mock.API{}` 做接口一致性校验，`mock` 包内不应再反向 import `api` 包，否则会在 `go test ./pkg/huaweicloud/api/...` 中触发测试期 import cycle。

## [2026-03-22] Task 1 复验补充

- 本机 Go 已安装到 /home/lchych/.local/go/bin/go，版本 go1.24.0。
-  后，go.mod 记录 。
- 直接  因 vendoring 不一致失败（rc=1）；使用  通过（rc=0）。
- Sub-ENI 三个关键 struct 的字段清单已落盘到 。
- IPAMAlibabaCloud 非测试引用点已落盘到 （24 行）。

## [2026-03-22] Task 1 复验补充（修正）

- 本机 Go 已安装到 /home/lchych/.local/go/bin/go，版本 go1.24.0。
- 执行 go get github.com/huaweicloud/huaweicloud-sdk-go-v3@latest 后，go.mod 记录 github.com/huaweicloud/huaweicloud-sdk-go-v3 v0.1.189（indirect）。
- 直接 go build ./... 因 inconsistent vendoring 失败（rc=1）；使用 GOFLAGS=-mod=mod go build ./... 通过（rc=0）。
- Sub-ENI 三个关键 struct 字段清单证据文件：.sisyphus/evidence/task-1-sdk-subeni-struct.txt。
- IPAMAlibabaCloud 非测试引用点证据文件：.sisyphus/evidence/task-1-hookpoints.txt（24 行）。

## [2026-03-22] Task 7: HuaweiCloud API 接口与 Client 骨架

### 关键发现
1. `HuaweiCloudAPI` 应严格对齐 `pkg/huaweicloud/api/mock/mock.go` 的公开方法集合（10 个方法），这样可以直接用 `mock.API` 作为替身实现，避免接口漂移。
2. `NewClient` 只需要先完成 SDK 封装骨架：AK/SK + projectID 构建 credentials，再分别通过 `VpcClientBuilder` 与 `EcsClientBuilder` 结合 region 构造客户端；业务方法先返回 `not implemented` 即可。
3. 接口一致性建议放在测试文件做编译期断言：`var _ HuaweiCloudAPI = &mock.API{}`，不污染生产依赖关系，同时可在 `go test` 阶段立即发现签名不一致。
4. 在当前仓库继续使用 `-mod=mod` 进行构建验证可稳定通过：
   - `go build -mod=mod ./pkg/huaweicloud/api/...`
   - `go test -mod=mod ./pkg/huaweicloud/api/... -count=1`

## [2026-03-22] Task 10: AlibabaCloud 引用位点补齐 HuaweiCloud

### 关键发现
1. 这批补点里真正需要修改的是 14 个文件、20 个逻辑位置；`pkg/nodediscovery/nodediscovery.go` 额外需要补 2 个 import，因此总变更文件数仍是 14。
2. `pkg/datapath/iptables/iptables.go:1085` 是 `switch { case 条件链: }` 形式，不是普通 `switch value`，补 HuaweiCloud 时要继续挂在同一条布尔 case 链末尾。
3. `pkg/ipam/crd.go` 的 HuaweiCloud 路由信息分支目前只能稳定回填 `PrimaryMAC` 与固定 `InterfaceNumber="0"`；网关不能复用 AlibabaCloud 的 CIDR 推导逻辑。
4. `pkg/nodediscovery/nodediscovery.go` 的 `switch` 各 `case` 共享作用域；新增 HuaweiCloud case 时若继续复用 `instanceID` / `instanceType` / `vpcID` / `zoneID` 的 `:=`，会触发重复声明问题，需改成独立变量名。
5. 在先构建变更子包预热缓存后，`go build -mod=mod ./pkg/...` 与 `go build -mod=mod ./operator/...` 可以完成通过。
