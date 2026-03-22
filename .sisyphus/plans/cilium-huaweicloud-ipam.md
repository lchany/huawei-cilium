# Cilium 华为云 VPC 原生网络 IPAM 实现

## TL;DR

> **快速摘要**: 在 Fork 的 Cilium v1.16.x 源码中新增 `pkg/huaweicloud/` 模块，实现基于辅助弹性网卡 (Sub-ENI) 的 IPAM Provider，让 K8s Pod 直接获取华为云 VPC 内真实私网 IP。完全参考阿里云 `alibabacloud` 模块的架构，结合华为云 SDK 的真实 API 进行落地实现。
> 
> **交付物**:
> - `pkg/huaweicloud/` — 完整的华为云 IPAM 模块（API 客户端、类型定义、节点管理、元数据、Mock 测试）
> - `pkg/ipam/allocator/huaweicloud/` — IPAM 分配器入口
> - 16 个 Cilium 源码注册点的修改（仅添加 HuaweiCloud 分支）
> - 全套 Mock + 单元测试（TDD，≥80% 覆盖率）
> 
> **预估工作量**: Large
> **并行执行**: YES — 4 个执行波次
> **关键路径**: Task 1 → Task 2 → Task 4 → Task 6 → Task 8 → Task 9 → Task 10

---

## Context

### 原始需求
在华为云 ECS 环境中部署 Cilium CNI，实现 VPC 原生网络。Pod 直接获取 VPC 子网内的真实私网 IP，消除 NAT 转换损耗，使 Pod 成为云网络一等公民。

### 面谈摘要
**关键决策**:
- 开发模式: Fork Cilium v1.16.x + 内部新增 huaweicloud 模块
- 核心原则: "大框架抄阿里云，细节用华为云 SDK 落地"
- 严禁修改阿里云源码，创建独立的 `pkg/huaweicloud/` 目录
- 采用辅助弹性网卡 (Sub-ENI) 模式，每个 Sub-ENI 自带 1 个独立 IP/MAC/安全组
- 认证: 仅 AK/SK（通过 SDK 默认凭证链）
- 安全组: 继承节点 + 可配置覆盖
- IPv6: 第一版仅 IPv4
- VLAN: 系统自动分配
- 测试: TDD + Mock API

**研究发现**:
- Cilium alibabacloud 模块逐文件分析完成，确认目录结构和接口契约
- 华为云 SDK API 签名全部从源码验证（VPC v3/v2、ECS v2）
- 1:1 API 映射表已建立，标注了 ✅/⚠️/❌ 状态
- Oracle 确认核心 IPAM 框架无需修改，Sub-ENI 可映射为 ipam.Interface

### Metis 审查
**发现的关键差距（已处理）**:
- 注册点从 3 个扩展到 16 个（完整钩子映射）
- 网关 IP 必须从子网 API 读取，不能用 CIDR 算术推导
- CRD 代码生成（deepcopy/deepequal）不可遗漏
- 父 ENI 选择策略、Sub-ENI 状态轮询、批量创建大小等需明确
- SDK 依赖兼容性需在实现前验证

---

## Work Objectives

### 核心目标
在 Cilium v1.16.x 中实现完整的华为云 IPAM Provider，通过 Sub-ENI 模式为 Pod 分配 VPC 真实 IP。

### 具体交付物
- `pkg/huaweicloud/` 完整模块（镜像 `pkg/alibabacloud/` 结构）
- `pkg/ipam/allocator/huaweicloud/` IPAM 分配器
- 16 个 Cilium 注册点修改
- Mock API + 全套单元测试

### 完成标准
- [ ] `go build ./...` 编译通过
- [ ] `go test ./pkg/huaweicloud/... -count=1` 全部 PASS
- [ ] `go test ./... -count=1 -timeout 10m` 无回归
- [ ] 华为云模块测试覆盖率 ≥ 80%

### Must Have
- Sub-ENI 创建/删除/查询（对应华为云 VPC v3 API）
- 实例元数据获取（169.254.169.254）
- 实例规格限制表（硬编码 + API 查询）
- NodeOperations 全部方法实现
- CiliumNode CRD 类型定义 + deepcopy 生成
- 16 个注册点修改
- Mock API + TDD 单元测试

### Must NOT Have（护栏）
- ❌ 不创建独立 operator 二进制（`cilium-operator-huaweicloud`）—— V1 注册在通用 operator
- ❌ 不实现 IPv6
- ❌ 不实现前缀委派（`IsPrefixDelegated()` 返回 false）
- ❌ 不实现 `AllocateStaticIP()`（返回 not-supported）
- ❌ 不修改任何已有 provider 代码（alibabacloud/aws/azure）
- ❌ 不添加 Helm Chart 修改
- ❌ 不写针对真实华为云 API 的 E2E 测试
- ❌ 不实现 ENI 热迁移/卸载
- ❌ 不创建新的数据面逻辑 —— 仅在已有 OR 链添加 `IPAMHuaweiCloud`
- ❌ 不引入 TMS（标签管理服务）SDK
- ❌ 不管理/创建安全组 —— 仅引用已有安全组 ID
- ❌ 不支持多 VPC

---

## Verification Strategy

> **零人工干预** — 所有验证均由 agent 执行，无例外。

### 测试决策
- **基础设施存在**: YES（Go 内置 `go test`）
- **自动化测试**: TDD（先写测试再写实现）
- **框架**: `go test`（Cilium 原生）
- **TDD 模式**: 每个任务遵循 RED（失败测试）→ GREEN（最小实现）→ REFACTOR

### QA 策略
每个任务必须包含 agent 执行的 QA 场景。
证据保存到 `.sisyphus/evidence/task-{N}-{scenario-slug}.{ext}`。

- **模块/库**: 使用 Bash（go test）— 运行测试、比对输出
- **编译验证**: 使用 Bash（go build）— 全量编译通过

---

## Execution Strategy

### 并行执行波次

```
Wave 1（立即启动 — 基线 + 基础设施）:
├── Task 1: 克隆 Cilium v1.16.x + 创建基线 + 验证 SDK 依赖 [quick]
├── Task 2: IPAM 模式常量注册 + CiliumNode CRD 类型定义 [quick]
└── Task 3: 实例元数据客户端 [quick]

Wave 2（Wave 1 完成后 — 核心模块，最大并行）:
├── Task 4: API 客户端接口 + Mock 实现 [deep]
├── Task 5: 实例规格限制表 [quick]
└── Task 6: 全局类型 + 工具函数 [quick]

Wave 3（Wave 2 完成后 — 业务逻辑核心）:
├── Task 7: InstancesManager（AllocationImplementation 接口）[deep]
├── Task 8: NodeOperations 实现（node.go）[deep]
└── Task 9: IPAM 分配器入口 + Metrics [unspecified-high]

Wave 4（Wave 3 完成后 — 集成注册 + 验证）:
├── Task 10: 16 个 Cilium 注册点修改 [unspecified-high]
└── Task 11: 全量编译 + 回归测试 + CRD 代码生成 [deep]

Wave FINAL（所有任务完成后 — 独立审查，4 路并行）:
├── Task F1: 计划合规审计 (oracle)
├── Task F2: 代码质量审查 (unspecified-high)
├── Task F3: 真实 QA 验证 (unspecified-high)
└── Task F4: 范围一致性检查 (deep)

关键路径: Task 1 → Task 2 → Task 4 → Task 7 → Task 8 → Task 9 → Task 10 → Task 11
并行加速: ~60% 快于顺序执行
最大并发: 3（Wave 2）
```

### 依赖矩阵

| 任务 | 依赖 | 被依赖 | 波次 |
|------|------|--------|------|
| 1 | — | 2,3,4,5,6 | 1 |
| 2 | 1 | 7,8,10 | 1 |
| 3 | 1 | 9 | 1 |
| 4 | 1 | 7,8 | 2 |
| 5 | 1 | 7,8 | 2 |
| 6 | 1 | 7,8 | 2 |
| 7 | 2,4,5,6 | 9 | 3 |
| 8 | 2,4,5,6 | 9,10 | 3 |
| 9 | 3,7,8 | 10 | 3 |
| 10 | 2,8,9 | 11 | 4 |
| 11 | 10 | F1-F4 | 4 |

### Agent 分派摘要

- **Wave 1**: 3 任务 — T1 → `quick`, T2 → `quick`, T3 → `quick`
- **Wave 2**: 3 任务 — T4 → `deep`, T5 → `quick`, T6 → `quick`
- **Wave 3**: 3 任务 — T7 → `deep`, T8 → `deep`, T9 → `unspecified-high`
- **Wave 4**: 2 任务 — T10 → `unspecified-high`, T11 → `deep`
- **FINAL**: 4 任务 — F1 → `oracle`, F2 → `unspecified-high`, F3 → `unspecified-high`, F4 → `deep`

---

## TODOs

- [x] 1. 克隆 Cilium v1.16.x 基线 + 验证华为云 SDK 依赖兼容性

  **What to do**:
  - 查询 Cilium v1.16 最新稳定 tag（`git ls-remote --tags`）
  - `git clone --branch <tag> https://github.com/cilium/cilium.git` 到工作目录
  - 移除原始 remote，添加用户自己的 GitHub remote
  - 推送基线到 GitHub 公开仓库
  - 执行 `go get github.com/huaweicloud/huaweicloud-sdk-go-v3@latest`，验证无依赖冲突
  - 执行 `go mod tidy` 确认 go.mod 干净
  - **关键验证**: 检查华为云 SDK 中 `CreateSubNetworkInterfaceOption`、`SubNetworkInterface`、`BatchCreateSubNetworkInterfaceOption` 的实际字段是否与研究阶段记录一致
  - 用 `ast_grep_search` 搜索 `IPAMAlibabaCloud` 在全代码库中的引用，确认完整的 16 个注册点

  **Must NOT do**:
  - 不修改任何 Cilium 源文件（本任务仅建立基线）
  - 不开始写华为云代码

  **Recommended Agent Profile**:
  - **Category**: `quick`
  - **Skills**: [`git-master`]

  **Parallelization**:
  - **Can Run In Parallel**: NO（第一个任务，所有后续依赖它）
  - **Blocks**: Tasks 2, 3, 4, 5, 6
  - **Blocked By**: None

  **References**:
  - Cilium GitHub: `https://github.com/cilium/cilium` — 源码仓库
  - 华为云 SDK: `github.com/huaweicloud/huaweicloud-sdk-go-v3` — Go SDK
  - `pkg/alibabacloud/` — 搜索 `IPAMAlibabaCloud` 确认所有注册点

  **Acceptance Criteria**:
  - [ ] Git 仓库已推送到 GitHub，基线 tag 已创建
  - [ ] `go get github.com/huaweicloud/huaweicloud-sdk-go-v3` 无报错
  - [ ] `go mod tidy && go build ./...` 编译通过
  - [ ] 输出华为云 SDK 中 Sub-ENI 相关 struct 字段的实际内容（截图/文件留证）
  - [ ] 输出 `IPAMAlibabaCloud` 全部引用点列表

  **QA Scenarios**:
  ```
  Scenario: 基线仓库完整性
    Tool: Bash
    Steps:
      1. git log --oneline -5 — 确认有 Cilium 的 commit 历史
      2. git remote -v — 确认 remote 指向用户的 GitHub 仓库
      3. go build ./... — 编译通过，退出码 0
    Expected Result: 三条命令均成功
    Evidence: .sisyphus/evidence/task-1-baseline.txt

  Scenario: SDK 依赖兼容性
    Tool: Bash
    Steps:
      1. go get github.com/huaweicloud/huaweicloud-sdk-go-v3@latest
      2. go mod tidy
      3. go build ./...
    Expected Result: 无依赖冲突，编译通过
    Evidence: .sisyphus/evidence/task-1-sdk-compat.txt

  Scenario: 注册点完整性
    Tool: Bash (ast_grep_search)
    Steps:
      1. 搜索 IPAMAlibabaCloud 在全代码库中的所有引用
      2. 统计数量，与 Metis 发现的 16 个对比
    Expected Result: 找到 ≥ 16 个引用点
    Evidence: .sisyphus/evidence/task-1-hookpoints.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): init baseline and add SDK dependency`
  - Files: `go.mod, go.sum`
  - Pre-commit: `go mod tidy && go build ./...`

- [x] 2. IPAM 模式常量注册 + CiliumNode CRD 类型定义

  **What to do**:
  - **TDD**: 先写类型的 DeepCopy 测试，再写类型定义
  - 在 `pkg/ipam/option/option.go` 添加 `IPAMHuaweiCloud = "huaweicloud"` 常量
  - 创建 `pkg/huaweicloud/eni/types/doc.go`（含 `+k8s:deepcopy-gen=package` 注解）
  - 创建 `pkg/huaweicloud/eni/types/types.go`：
    - `Spec` — 节点规格（InstanceType, AvailabilityZone, VPCID, SubnetIDs, SecurityGroupIDs, ParentENIID）
    - `SubENI` — 辅助弹性网卡资源（ID, PrivateIPAddress, MacAddress, VlanID, SubnetID, SecurityGroups, State, ParentID）
    - `ENIStatus` — 节点上的 Sub-ENI 状态（ENIs map）
    - 实现 `ipam.Interface` 接口：`InterfaceID()`, `ForeachAddress()`, `DeepCopyInterface()`
    - `ForeachAddress()` 对每个 Sub-ENI 只回调 1 次（因为每个 Sub-ENI 只有 1 个 IP）
  - 创建 `pkg/huaweicloud/types/types.go` — SecurityGroup、SecurityGroupMap
  - 在 `pkg/k8s/apis/cilium.io/v2/types.go` 的 CiliumNode Spec/Status 中添加 HuaweiCloud 字段
  - 运行 `make generate` 生成 `zz_generated.deepcopy.go` 和 `zz_generated.deepequal.go`

  **Must NOT do**:
  - 不修改已有的 AlibabaCloud/AWS/Azure 类型定义
  - 不在类型中添加 IPv6 相关字段

  **Recommended Agent Profile**:
  - **Category**: `quick`
  - **Skills**: []

  **Parallelization**:
  - **Can Run In Parallel**: YES（与 Task 3 并行）
  - **Parallel Group**: Wave 1
  - **Blocks**: Tasks 7, 8, 10
  - **Blocked By**: Task 1

  **References**:
  **Pattern References**:
  - `pkg/alibabacloud/eni/types/types.go` — ENI/Spec/VSwitch 类型定义模板，照此结构创建华为云版本
  - `pkg/alibabacloud/eni/types/doc.go` — deepcopy-gen 注解模板
  - `pkg/alibabacloud/types/types.go` — SecurityGroup 类型模板
  - `pkg/ipam/option/option.go` — IPAM 模式常量定义位置
  - `pkg/k8s/apis/cilium.io/v2/types.go` — CiliumNode CRD Spec/Status 中 AlibabaCloud 字段的位置

  **API/Type References**:
  - 华为云 SDK `model.SubNetworkInterface` — 字段: Id, VirsubnetId, PrivateIpAddress, MacAddress, ParentId, VpcId, VlanId, SecurityGroups, State, InstanceId, Tags, CreatedAt
  - `pkg/ipam/types/types.go` — `Interface` 接口定义：`InterfaceID()`, `ForeachAddress()`, `DeepCopyInterface()`

  **Acceptance Criteria**:
  - [ ] `IPAMHuaweiCloud` 常量存在于 `pkg/ipam/option/option.go`
  - [ ] `pkg/huaweicloud/eni/types/types.go` 包含 Spec, SubENI, ENIStatus
  - [ ] SubENI 实现了 `ipam.Interface` 接口
  - [ ] `zz_generated.deepcopy.go` 和 `zz_generated.deepequal.go` 已生成
  - [ ] `go build ./pkg/huaweicloud/...` 编译通过
  - [ ] DeepCopy 往返测试通过

  **QA Scenarios**:
  ```
  Scenario: 类型编译和接口满足
    Tool: Bash
    Steps:
      1. go build ./pkg/huaweicloud/eni/types/...
      2. go build ./pkg/huaweicloud/types/...
      3. go vet ./pkg/huaweicloud/...
    Expected Result: 全部通过，无错误
    Evidence: .sisyphus/evidence/task-2-types-build.txt

  Scenario: DeepCopy 往返测试
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/types/ -run TestDeepCopy -v
    Expected Result: PASS
    Evidence: .sisyphus/evidence/task-2-deepcopy.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): add IPAM type constant and CiliumNode CRD types`
  - Files: `pkg/ipam/option/option.go, pkg/huaweicloud/eni/types/*, pkg/huaweicloud/types/*, pkg/k8s/apis/cilium.io/v2/types.go`
  - Pre-commit: `go build ./... && go test ./pkg/huaweicloud/eni/types/...`

- [x] 3. 实例元数据客户端

  **What to do**:
  - **TDD**: 先写 Mock HTTP 服务器测试，再写元数据客户端
  - 创建 `pkg/huaweicloud/metadata/metadata.go`：
    - `GetInstanceID()` — `GET http://169.254.169.254/latest/meta-data/instance-id`
    - `GetInstanceType()` — `GET http://169.254.169.254/latest/meta-data/instance-type`
    - `GetZoneID()` — `GET http://169.254.169.254/latest/meta-data/placement/availability-zone`
    - `GetRegionID()` — `GET http://169.254.169.254/openstack/latest/meta_data.json` → 解析 JSON → `region_id`
    - `GetVPCID()` — `GET http://169.254.169.254/openstack/latest/meta_data.json` → 解析 JSON → `meta.vpc_id`
  - **注意**: 华为云元数据地址是 `169.254.169.254`（非阿里云的 `100.100.100.200`）
  - **注意**: Region 和 VPC ID 需要解析 JSON 响应（非纯文本路径）

  **Must NOT do**:
  - 不实现 V2 Token 方式（IMDSv2），第一版用简单 HTTP GET

  **Recommended Agent Profile**:
  - **Category**: `quick`
  - **Skills**: []

  **Parallelization**:
  - **Can Run In Parallel**: YES（与 Task 2 并行）
  - **Parallel Group**: Wave 1
  - **Blocks**: Task 9
  - **Blocked By**: Task 1

  **References**:
  **Pattern References**:
  - `pkg/alibabacloud/metadata/metadata.go` — 元数据客户端模板（替换 URL 和路径）

  **External References**:
  - 华为云元数据服务文档: `http://169.254.169.254` 路径列表

  **Acceptance Criteria**:
  - [ ] 5 个 Get 方法全部实现
  - [ ] Mock HTTP 服务器测试全部 PASS
  - [ ] `go test ./pkg/huaweicloud/metadata/... -v` 通过

  **QA Scenarios**:
  ```
  Scenario: 元数据获取测试
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/metadata/... -v -count=1
    Expected Result: 所有测试 PASS
    Evidence: .sisyphus/evidence/task-3-metadata.txt

  Scenario: JSON 解析正确性
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/metadata/ -run TestGetRegionID -v
      2. go test ./pkg/huaweicloud/metadata/ -run TestGetVPCID -v
    Expected Result: 从 OpenStack JSON 响应中正确提取 region_id 和 vpc_id
    Evidence: .sisyphus/evidence/task-3-json-parse.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): add metadata client for instance discovery`
  - Files: `pkg/huaweicloud/metadata/`
  - Pre-commit: `go test ./pkg/huaweicloud/metadata/...`

- [x] 4. API 客户端接口定义 + Mock 实现

  **What to do**:
  - **TDD**: 先定义接口和 Mock，再由 Task 6 实现真实客户端
  - 创建 `pkg/huaweicloud/api/api.go`：
    - 定义 `HuaweiCloudAPI` 接口（参考阿里云的 `AlibabaCloudAPI` 接口）
    - 接口方法必须严格基于华为云 SDK 真实 API：
      - `CreateSubNetworkInterface(ctx, subnetID, parentID, securityGroups []string) (string, *eniTypes.SubENI, error)` — 创建单个 Sub-ENI
      - `BatchCreateSubNetworkInterface(ctx, count int, subnetID, parentID string, securityGroups []string) ([]*eniTypes.SubENI, error)` — 批量创建（最大 10 个）
      - `DeleteSubNetworkInterface(ctx, subENIID string) error` — 删除 Sub-ENI
      - `ShowSubNetworkInterface(ctx, subENIID string) (*eniTypes.SubENI, error)` — 查询详情
      - `ListSubNetworkInterfaces(ctx, parentID string) ([]*eniTypes.SubENI, error)` — 列出父 ENI 下所有 Sub-ENI
      - `GetInstance(ctx, vpcs, subnets, instanceID string) (*ipamTypes.Instance, error)` — 获取单个实例
      - `GetInstances(ctx, vpcs, subnets) (*ipamTypes.InstanceMap, error)` — 获取所有实例
      - `GetSubnets(ctx, vpcID string) (ipamTypes.SubnetMap, error)` — 获取子网列表
      - `GetVPC(ctx, vpcID string) (*ipamTypes.VirtualNetwork, error)` — 获取 VPC
      - `GetVPCs(ctx) (ipamTypes.VirtualNetworkMap, error)` — 获取所有 VPC
      - `GetSecurityGroups(ctx, vpcID string) (types.SecurityGroupMap, error)` — 获取安全组
      - `GetInstanceTypes(ctx) ([]ipamTypes.Limits, error)` — 获取实例规格限制
    - 定义 `Client` struct：封装华为云 VPC v3 + ECS v2 SDK 客户端 + 速率限制器
    - `NewClient()` 初始化函数（AK/SK 凭证 → SDK 客户端）
    - 速率限制：使用 `helpers.APILimiter`，默认 QPS=10（匹配华为云写操作限制）
    - 实现 `WaitSubENIActive()` 轮询方法 — 调用 ShowSubNetworkInterface 轮询 State 字段
      - 轮询间隔: 1s
      - 最大超时: 60s
      - 成功条件: `State == "ACTIVE"`
      - 失败条件: `State == "ERROR"` 或超时
  - 创建 `pkg/huaweicloud/api/mock/mock.go`：
    - 实现 `HuaweiCloudAPI` 接口的内存 Mock
    - 使用 `ipallocator.Range` 模拟 IP 分配（参考阿里云 mock.go）
    - 模拟 Sub-ENI 生命周期（创建→ACTIVE→删除）
    - 支持更新测试数据（UpdateSubnets, UpdateSecurityGroups）

  **Must NOT do**:
  - 不实现华为云不存在的 API（如 AssignPrivateIPAddresses、UnassignPrivateIPAddresses）
  - 不实现 IPv6 相关参数

  **Recommended Agent Profile**:
  - **Category**: `deep`
  - **Skills**: [`tdd-workflow`]

  **Parallelization**:
  - **Can Run In Parallel**: YES（与 Task 5, 6 并行）
  - **Parallel Group**: Wave 2
  - **Blocks**: Tasks 7, 8
  - **Blocked By**: Task 1

  **References**:
  **Pattern References**:
  - `pkg/alibabacloud/eni/instances.go:AlibabaCloudAPI` 接口定义 — 参考接口设计模式
  - `pkg/alibabacloud/api/api.go` — Client 结构、速率限制、API 封装模式
  - `pkg/alibabacloud/api/mock/mock.go` — Mock 实现模式（IP 分配器、ENI 生命周期模拟）
  - `pkg/aws/ec2/ec2.go` — 补充参考：速率限制、错误处理、重试模式

  **API/Type References**:
  - 华为云 VPC v3: `CreateSubNetworkInterface`, `BatchCreateSubNetworkInterface`, `DeleteSubNetworkInterface`, `ShowSubNetworkInterface`, `ListSubNetworkInterfaces`
  - 华为云 VPC v3: `ListVpcs`, `ListSecurityGroups`, `ListVirsubnets`
  - 华为云 ECS v2: `ListServersDetails`, `ShowServer`, `ListFlavors`

  **Acceptance Criteria**:
  - [ ] `HuaweiCloudAPI` 接口定义完整（12+ 方法）
  - [ ] Mock 实现满足接口（编译通过）
  - [ ] Mock 能正确模拟 Sub-ENI 创建/删除/查询
  - [ ] `go test ./pkg/huaweicloud/api/... -v` 全部 PASS
  - [ ] 覆盖率 ≥ 80%

  **QA Scenarios**:
  ```
  Scenario: Mock API 接口满足性
    Tool: Bash
    Steps:
      1. go build ./pkg/huaweicloud/api/...
      2. go build ./pkg/huaweicloud/api/mock/...
    Expected Result: 编译通过，Mock 实现了 HuaweiCloudAPI 接口
    Evidence: .sisyphus/evidence/task-4-api-build.txt

  Scenario: Mock Sub-ENI 生命周期
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/api/mock/ -run TestCreateSubENI -v
      2. go test ./pkg/huaweicloud/api/mock/ -run TestBatchCreate -v
      3. go test ./pkg/huaweicloud/api/mock/ -run TestDeleteSubENI -v
    Expected Result: 创建→查询→删除全流程 PASS
    Evidence: .sisyphus/evidence/task-4-mock-lifecycle.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): add API client interface and mock implementation`
  - Files: `pkg/huaweicloud/api/api.go, pkg/huaweicloud/api/mock/mock.go`
  - Pre-commit: `go test ./pkg/huaweicloud/api/...`

- [x] 5. 实例规格限制表

  **What to do**:
  - **TDD**: 先写限制查询测试，再实现
  - 创建 `pkg/huaweicloud/eni/limits/limits.go`：
    - 参考 `pkg/alibabacloud/eni/limits/limits.go` 的模式
    - `Update(instanceType string, limits ipamTypes.Limits)` — 更新限制表
    - `Get(instanceType string) (ipamTypes.Limits, bool)` — 查询限制
    - `UpdateFromAPI(client)` — 从 `ListFlavors` API 查询并填充
    - 硬编码常用华为云规格作为兜底默认值（如 c7.large → 128 Sub-ENI）
    - Limits 结构: `Adapters`=父 ENI 数, `IPv4`=每父 ENI 可创建的 Sub-ENI 数

  **Must NOT do**:
  - 不硬编码所有华为云规格（只放最常用的 5-10 个）
  - 不实现 IPv6 限制

  **Recommended Agent Profile**:
  - **Category**: `quick`
  - **Skills**: []

  **Parallelization**:
  - **Can Run In Parallel**: YES（与 Task 4, 6 并行）
  - **Parallel Group**: Wave 2
  - **Blocks**: Tasks 7, 8
  - **Blocked By**: Task 1

  **References**:
  - `pkg/alibabacloud/eni/limits/limits.go` — 完整照搬此模式

  **Acceptance Criteria**:
  - [ ] `go test ./pkg/huaweicloud/eni/limits/... -v` 全部 PASS
  - [ ] 已知规格查询正确，未知规格返回 false

  **QA Scenarios**:
  ```
  Scenario: 限制查询
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/limits/ -v -count=1
    Expected Result: PASS
    Evidence: .sisyphus/evidence/task-5-limits.txt
  ```

  **Commit**: YES（与 Task 6 合并提交）
  - Message: `feat(huaweicloud): add instance limits and utils`

- [x] 6. 全局类型 + 工具函数

  **What to do**:
  - 创建 `pkg/huaweicloud/utils/utils.go`：
    - ENI 索引标签管理（参考 `pkg/alibabacloud/utils/utils.go`）
    - `GetSubENIIndexFromTags()`, `FillTagWithSubENIIndex()`
  - 创建 `pkg/huaweicloud/eni/log.go` — 日志实例

  **Recommended Agent Profile**:
  - **Category**: `quick`
  - **Skills**: []

  **Parallelization**:
  - **Can Run In Parallel**: YES（与 Task 4, 5 并行）
  - **Parallel Group**: Wave 2
  - **Blocks**: Tasks 7, 8
  - **Blocked By**: Task 1

  **References**:
  - `pkg/alibabacloud/utils/utils.go` — 标签工具模板
  - `pkg/alibabacloud/eni/log.go` — 日志实例模板

  **Acceptance Criteria**:
  - [ ] `go test ./pkg/huaweicloud/utils/... -v` PASS
  - [ ] `go build ./pkg/huaweicloud/...` 编译通过

  **QA Scenarios**:
  ```
  Scenario: 工具函数测试
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/utils/... -v -count=1
    Expected Result: PASS
    Evidence: .sisyphus/evidence/task-6-utils.txt
  ```

  **Commit**: YES（与 Task 5 合并）

- [x] 7. InstancesManager（AllocationImplementation 接口实现）

  **What to do**:
  - **TDD**: 先写 CreateNode/Resync/GetPoolQuota 测试，再实现
  - 创建 `pkg/huaweicloud/eni/instances.go`：
    - `InstancesManager` struct — 全局实例/Sub-ENI 缓存管理器
    - 实现 `AllocationImplementation` 接口：
      - `CreateNode()` — 为 CiliumNode 创建 Node 对象
      - `GetPoolQuota()` — 返回每个子网的可用 IP 配额
      - `Resync()` — 全量同步（调用 GetVPCs/GetSubnets/GetSecurityGroups/GetInstances）
      - `InstanceSync()` — 增量同步单个实例
      - `HasInstance()` / `DeleteInstance()`
    - 子网选择逻辑（`FindOneSubnet`）— 选择可用 IP 最多的子网
    - 安全组匹配逻辑（`FindSecurityGroupByTags`）
    - **网关 IP**: 从子网 API 响应的 `gateway_ip` 字段读取（不用 CIDR 推导）
    - **父 ENI 选择策略**: V1 始终使用主 ENI（最简单，与阿里云思路一致）

  **Must NOT do**:
  - 不实现多父 ENI 负载均衡（V1 仅用主 ENI）
  - 不实现跨 VPC 支持

  **Recommended Agent Profile**:
  - **Category**: `deep`
  - **Skills**: [`tdd-workflow`]

  **Parallelization**:
  - **Can Run In Parallel**: YES（与 Task 8 并行，但实际上 Task 8 可能依赖此任务的接口）
  - **Parallel Group**: Wave 3
  - **Blocks**: Task 9
  - **Blocked By**: Tasks 2, 4, 5, 6

  **References**:
  **Pattern References**:
  - `pkg/alibabacloud/eni/instances.go` — **主模板**：完全参考此文件的结构和逻辑
  - `pkg/alibabacloud/eni/instances_test.go` — 测试模式参考

  **API/Type References**:
  - `pkg/ipam/types/types.go` — AllocationImplementation 接口签名
  - `pkg/huaweicloud/api/api.go` — HuaweiCloudAPI 接口（Task 4 产出）

  **Acceptance Criteria**:
  - [ ] 实现 AllocationImplementation 全部方法
  - [ ] Resync 正确同步 VPC/Subnet/SecurityGroup/Instance
  - [ ] `go test ./pkg/huaweicloud/eni/ -run TestInstances -v` PASS
  - [ ] 覆盖率 ≥ 80%

  **QA Scenarios**:
  ```
  Scenario: 全量同步测试
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/ -run TestResync -v
    Expected Result: Mock 数据正确同步到缓存
    Evidence: .sisyphus/evidence/task-7-resync.txt

  Scenario: 子网选择测试
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/ -run TestFindOneSubnet -v
    Expected Result: 选择可用 IP 最多的子网
    Evidence: .sisyphus/evidence/task-7-subnet.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): add InstancesManager (AllocationImplementation)`
  - Files: `pkg/huaweicloud/eni/instances.go, instances_test.go`
  - Pre-commit: `go test ./pkg/huaweicloud/eni/...`

- [x] 8. NodeOperations 实现（node.go）— ★最核心任务★

  **What to do**:
  - **TDD**: 先写每个 NodeOperations 方法的测试，再实现
  - 创建 `pkg/huaweicloud/eni/node.go`：
    - `Node` struct — 实现 `NodeOperations` 接口
    - **CreateInterface()** — ★主分配路径★
      - 调用 `BatchCreateSubNetworkInterface()` 批量创建 Sub-ENI（批量大小=min(需求量, 10)）
      - 指定 ParentId=主 ENI ID、SubnetID、SecurityGroups
      - VlanId 不指定（系统自动分配）
      - 创建后调用 `WaitSubENIActive()` 等待状态变为 ACTIVE
      - 返回成功创建的 Sub-ENI 数量
    - **AllocateIPs()** — 返回 nil（Sub-ENI 模型下不需要）
    - **PrepareIPAllocation()** — 始终返回 `AvailableForAllocation=0`，`EmptyInterfaceSlots=剩余可创建数`
      - 迫使 core IPAM 走 CreateInterface() 路径
    - **ReleaseIPs()** — 根据 IP 反查 Sub-ENI ID → 调用 DeleteSubNetworkInterface()
    - **PrepareIPRelease()** — 找出未使用的 IP 对应的 Sub-ENI
    - **ReleaseIPPrefixes()** — 返回 nil（不支持前缀委派）
    - **ResyncInterfacesAndIPs()** — 调用 ListSubNetworkInterfaces → 构建 AllocationMap
      - 每个 Sub-ENI 的 IP 放入 map，Resource=subENIID
    - **UpdatedNode()** — 从 CiliumNode 更新本地缓存
    - **PopulateStatusFields()** — 填充 CiliumNode Status 中的华为云 ENI 信息
    - **GetMaximumAllocatableIPv4()** — 返回实例的最大 Sub-ENI 数量
    - **GetMinimumAllocatableIPv4()** — 返回预分配最小值
    - **IsPrefixDelegated()** — 返回 false
    - **AllocateStaticIP()** — 返回 not-supported error
    - **getSecurityGroupIDs()** — 三层降级：①配置指定 → ②标签匹配 → ③继承主 ENI

  **Must NOT do**:
  - 不在 AllocateIPs() 中创建 Sub-ENI（必须走 CreateInterface）
  - 不实现多父 ENI 选择
  - 不实现 IPv6 分配
  - 不实现静态 IP 分配

  **Recommended Agent Profile**:
  - **Category**: `deep`
  - **Skills**: [`tdd-workflow`]

  **Parallelization**:
  - **Can Run In Parallel**: YES（与 Task 7 在 Wave 3 中）
  - **Parallel Group**: Wave 3
  - **Blocks**: Tasks 9, 10
  - **Blocked By**: Tasks 2, 4, 5, 6

  **References**:
  **Pattern References**:
  - `pkg/alibabacloud/eni/node.go` — **主模板**：逐方法参考此文件
  - `pkg/alibabacloud/eni/node_test.go` — 测试模式
  - `pkg/alibabacloud/eni/node_stat_test.go` — 统计测试

  **API/Type References**:
  - `pkg/ipam/types/types.go` — NodeOperations 接口、AllocationAction、ReleaseAction
  - `pkg/huaweicloud/api/api.go` — HuaweiCloudAPI 接口

  **WHY Each Reference Matters**:
  - `node.go` 是整个项目最核心的文件，每一行都需要理解阿里云版本的意图再用华为云方式实现
  - 特别注意 `CreateInterface` vs `AllocateIPs` 的语义变化 — 华为云的主路径是 CreateInterface

  **Acceptance Criteria**:
  - [ ] 实现 NodeOperations 全部 13 个方法
  - [ ] PrepareIPAllocation 始终返回 AvailableForAllocation=0
  - [ ] CreateInterface 调用 BatchCreateSubNetworkInterface
  - [ ] AllocateIPs 返回 nil（no-op）
  - [ ] ReleaseIPs 正确反查 Sub-ENI 并删除
  - [ ] `go test ./pkg/huaweicloud/eni/ -run TestNode -v` PASS
  - [ ] 覆盖率 ≥ 80%

  **QA Scenarios**:
  ```
  Scenario: CreateInterface 主路径
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/ -run TestCreateInterface -v
    Expected Result: Mock API 的 BatchCreateSubNetworkInterface 被调用，返回正确的 IP 数
    Evidence: .sisyphus/evidence/task-8-create-interface.txt

  Scenario: PrepareIPAllocation 强制走 CreateInterface
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/ -run TestPrepareIPAllocation_ForcesCreateInterface -v
    Expected Result: AvailableForAllocation=0, EmptyInterfaceSlots>0
    Evidence: .sisyphus/evidence/task-8-prepare-alloc.txt

  Scenario: ReleaseIPs 删除 Sub-ENI
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/ -run TestReleaseIPs -v
    Expected Result: IP 被释放，对应的 Sub-ENI 被 Mock 删除
    Evidence: .sisyphus/evidence/task-8-release.txt

  Scenario: ResyncInterfacesAndIPs 枚举
    Tool: Bash
    Steps:
      1. go test ./pkg/huaweicloud/eni/ -run TestResyncInterfacesAndIPs -v
    Expected Result: 所有 Sub-ENI 的 IP 正确出现在 AllocationMap 中
    Evidence: .sisyphus/evidence/task-8-resync.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): add NodeOperations implementation`
  - Files: `pkg/huaweicloud/eni/node.go, node_test.go, node_stat_test.go`
  - Pre-commit: `go test ./pkg/huaweicloud/eni/...`

- [x] 9. IPAM 分配器入口 + Metrics

  **What to do**:
  - 创建 `pkg/ipam/allocator/huaweicloud/huaweicloud.go`：
    - `AllocatorHuaweiCloud` struct
    - `Init()` — 初始化：
      1. 从元数据服务获取 RegionID
      2. 创建华为云 VPC v3 + ECS v2 SDK 客户端（AK/SK 凭证链）
      3. 创建 API Client（含速率限制器）
      4. 调用 `limits.UpdateFromAPI()` 获取实例规格限制
    - `Start()` — 启动：
      1. 创建 InstancesManager
      2. 创建 NodeManager
      3. 开始分配循环
  - 创建 `pkg/ipam/allocator/huaweicloud/metrics.go`：
    - Prometheus 指标：API 调用计数、延迟、错误率
  - 创建 `operator/cmd/provider_huaweicloud_register.go` — Operator 侧 provider 注册（使用 `//go:build ipam_provider_huaweicloud` 构建标签）
  - 创建 `operator/cmd/provider_huaweicloud_flags.go` — 华为云特有的 flag 定义

  **Must NOT do**:
  - 不创建独立的 operator 二进制
  - 不使用 Hive cell 注册方式（v1.16.x 使用构建标签文件模式）

  **Recommended Agent Profile**:
  - **Category**: `unspecified-high`
  - **Skills**: [`tdd-workflow`]

  **Parallelization**:
  - **Can Run In Parallel**: NO（依赖 Wave 3 的 Task 7, 8）
  - **Blocks**: Task 10
  - **Blocked By**: Tasks 3, 7, 8

  **References**:
  - `pkg/ipam/allocator/alibabacloud/alibabacloud.go` — **主模板**（Metrics 集成在此文件内，v1.16.x 无独立 metrics.go）
  - `operator/cmd/provider_alibabacloud_register.go` — Operator 注册模板（构建标签模式）
  - `operator/cmd/provider_alibabacloud_flags.go` — Flag 定义模板

  **Acceptance Criteria**:
  - [ ] `go test ./pkg/ipam/allocator/huaweicloud/... -v` PASS
  - [ ] Allocator 可以初始化（使用 Mock）
  - [ ] `operator/cmd/provider_huaweicloud_register.go` 存在且使用正确的构建标签

  **QA Scenarios**:
  ```
  Scenario: 分配器初始化
    Tool: Bash
    Steps:
      1. go test ./pkg/ipam/allocator/huaweicloud/ -v -count=1
    Expected Result: PASS
    Evidence: .sisyphus/evidence/task-9-allocator.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): add IPAM allocator entry point and metrics`
  - Files: `pkg/ipam/allocator/huaweicloud/*, operator/cmd/provider_huaweicloud_register.go, operator/cmd/provider_huaweicloud_flags.go`
  - Pre-commit: `go test ./pkg/ipam/allocator/huaweicloud/...`

- [x] 10. 16 个 Cilium 注册点修改

  **What to do**:
  - 使用 `lsp_find_references` 和 `ast_grep_search` 搜索 `IPAMAlibabaCloud` 确认所有注册点
  - 逐个修改以下 16 个文件（仅添加 `IPAMHuaweiCloud` 到 OR 链或 switch）：

  | # | 文件 | 修改内容 |
  |---|---|---|
  | 1 | `pkg/ipam/option/option.go` | 已在 Task 2 完成 |
  | 2 | `pkg/ipam/ipam.go` | ConfigureAllocator() switch 添加 huaweicloud case |
  | 3 | `pkg/ipam/crd.go` | 原生路由 CIDR 自动检测条件添加 IPAMHuaweiCloud |
  | 4 | `pkg/ipam/crd.go` (deriveGatewayIP) | 添加新 case —— **从子网 API 读取 gateway_ip，不用 CIDR 算术** |
  | 5 | `operator/cmd/provider_huaweicloud_register.go` | **新建文件** — 参考 `provider_alibabacloud_register.go` 创建，使用 `//go:build ipam_provider_huaweicloud` 构建标签 |
  | 6 | `operator/cmd/provider_huaweicloud_flags.go` | **新建文件** — 参考 `provider_alibabacloud_flags.go` 创建 |
  | 7 | `operator/cmd/allocator_providers.go` | 在 provider map 中添加 huaweicloud 条目 |
  | 8 | `pkg/nodediscovery/nodediscovery.go` | **关键**: Agent 节点启动 — 从元数据填充 CiliumNode.Spec.HuaweiCloud |
  | 9 | `pkg/nodediscovery/nodediscovery.go` imports | 添加 huaweicloud types+metadata import |
  | 10 | `pkg/datapath/iptables/iptables.go` | iptables 接口前缀条件添加 IPAMHuaweiCloud |
  | 11 | `pkg/datapath/iptables/iptables.go` (另一处) | ENI 多节点 NodePort 规则 |
  | 12 | `pkg/datapath/orchestrator/localnodeconfig.go` | 禁用 ENI 模式下本地节点路由 |
  | 13 | `pkg/clustermesh/types/option.go` | 集群 ID 验证条件 |
  | 14 | `pkg/k8s/apis/cilium.io/v2/types.go` | 已在 Task 2 完成 |

  **注意**: v1.16.x 中 `daemon/infraendpoints/infra_ip_allocation.go` **不存在**。此文件在 main 分支才有。
  执行时应通过 `ast_grep_search` 搜索 `IPAMAlibabaCloud` 确认 v1.16.x 中的所有实际引用点，而非依赖此固定列表。

  **Must NOT do**:
  - 不修改已有 provider 的逻辑
  - 不创建新的数据面逻辑 — 仅添加到已有 OR 链
  - 特别注意 `deriveGatewayIP()` — 华为云必须从子网读取，不能用 CIDR 偏移

  **Recommended Agent Profile**:
  - **Category**: `unspecified-high`
  - **Skills**: []

  **Parallelization**:
  - **Can Run In Parallel**: NO
  - **Blocks**: Task 11
  - **Blocked By**: Tasks 2, 8, 9

  **References**:
  - Metis 审查中的 16 个注册点完整列表
  - 每个文件中 `IPAMAlibabaCloud` 的上下文 — 理解为什么需要添加，再决定是否用同样方式

  **Acceptance Criteria**:
  - [ ] `grep -r "IPAMHuaweiCloud" pkg/ operator/ daemon/ | wc -l` ≥ 16
  - [ ] `go build ./...` 编译通过
  - [ ] `go vet ./...` 无新增警告

  **QA Scenarios**:
  ```
  Scenario: 注册点完整性
    Tool: Bash
    Steps:
      1. grep -r "IPAMHuaweiCloud" pkg/ operator/ daemon/ | wc -l
    Expected Result: ≥ 16
    Evidence: .sisyphus/evidence/task-10-hookpoints.txt

  Scenario: 编译通过（零回归）
    Tool: Bash
    Steps:
      1. go build ./...
      2. go vet ./...
    Expected Result: 无错误
    Evidence: .sisyphus/evidence/task-10-build.txt
  ```

  **Commit**: YES
  - Message: `feat(huaweicloud): register HuaweiCloud IPAM in Cilium core`
  - Files: 14 个注册点文件（2 个已在之前任务完成）
  - Pre-commit: `go build ./...`

- [x] 11. 全量编译 + 回归测试 + CRD 代码生成验证

  **What to do**:
  - 确认 CRD 代码生成完整（`make generate` 如果 Task 2 未运行）
  - 运行全量编译: `go build ./...`
  - 运行华为云模块完整测试: `go test ./pkg/huaweicloud/... -v -count=1 -coverprofile=cover.out`
  - 检查覆盖率: `go tool cover -func=cover.out | grep total` — 必须 ≥ 80%
  - 运行 IPAM 相关测试（回归）: `go test ./pkg/ipam/... -count=1`
  - 运行 nodediscovery 测试: `go test ./pkg/nodediscovery/... -count=1`
  - 运行 datapath 测试: `go test ./pkg/datapath/... -count=1`
  - 运行 operator 测试: `go test ./operator/... -count=1`

  **Recommended Agent Profile**:
  - **Category**: `deep`
  - **Skills**: [`tdd-workflow`]

  **Parallelization**:
  - **Can Run In Parallel**: NO
  - **Blocks**: F1-F4
  - **Blocked By**: Task 10

  **Acceptance Criteria**:
  - [ ] `go build ./...` PASS
  - [ ] `go test ./pkg/huaweicloud/... -count=1` 全部 PASS
  - [ ] 覆盖率 ≥ 80%
  - [ ] `go test ./pkg/ipam/... -count=1` 无回归
  - [ ] `go test ./pkg/nodediscovery/... -count=1` 无回归

  **QA Scenarios**:
  ```
  Scenario: 全量验证
    Tool: Bash
    Steps:
      1. go build ./...
      2. go test ./pkg/huaweicloud/... -v -count=1 -coverprofile=cover.out
      3. go tool cover -func=cover.out | grep total
      4. go test ./pkg/ipam/... -count=1
    Expected Result: 编译通过，测试全过，覆盖率≥80%
    Evidence: .sisyphus/evidence/task-11-final.txt
  ```

  **Commit**: YES
  - Message: `test(huaweicloud): verify full compilation and regression tests`

---

## Final Verification Wave

- [ ] F1. **计划合规审计** — `oracle`
  逐项检查计划的 Must Have / Must NOT Have。验证每个交付物的实现文件存在。检查 `.sisyphus/evidence/` 下的证据文件。对比交付物与计划。
  输出: `Must Have [N/N] | Must NOT Have [N/N] | Tasks [N/N] | VERDICT: APPROVE/REJECT`

- [ ] F2. **代码质量审查** — `unspecified-high`
  运行 `go build ./...` + `go vet ./pkg/huaweicloud/...` + `go test ./pkg/huaweicloud/... -count=1`。审查所有变更文件：检查 `as any`、空 catch、console.log、注释掉的代码、未使用 import。检查 AI 生成代码常见问题：过度注释、过度抽象、泛化命名。
  输出: `Build [PASS/FAIL] | Vet [PASS/FAIL] | Tests [N pass/N fail] | Files [N clean/N issues] | VERDICT`

- [ ] F3. **真实 QA 验证** — `unspecified-high`
  从干净状态开始。执行每个任务的 QA 场景。测试跨任务集成。保存到 `.sisyphus/evidence/final-qa/`。
  输出: `Scenarios [N/N pass] | Integration [N/N] | VERDICT`

- [ ] F4. **范围一致性检查** — `deep`
  对每个任务：读"What to do"，读实际 diff。验证 1:1 对应 —— 计划中的一切都已构建，未构建计划外内容。检查 Must NOT 合规。检测跨任务文件污染。
  输出: `Tasks [N/N compliant] | Contamination [CLEAN/N issues] | VERDICT`

---

## Commit Strategy

| 波次 | 提交消息 | 涉及文件 | 预提交验证 |
|------|---------|---------|-----------|
| 1 | `feat(huaweicloud): init baseline and add SDK dependency` | go.mod, go.sum | `go mod tidy` |
| 1 | `feat(huaweicloud): add IPAM type constant and CiliumNode CRD types` | option.go, pkg/huaweicloud/eni/types/ | `go build ./...` |
| 1 | `feat(huaweicloud): add metadata client` | pkg/huaweicloud/metadata/ | `go test ./pkg/huaweicloud/metadata/...` |
| 2 | `feat(huaweicloud): add API client interface and mock` | pkg/huaweicloud/api/ | `go test ./pkg/huaweicloud/api/...` |
| 2 | `feat(huaweicloud): add instance limits and utils` | pkg/huaweicloud/eni/limits/, utils/ | `go test ./pkg/huaweicloud/...` |
| 3 | `feat(huaweicloud): add InstancesManager` | pkg/huaweicloud/eni/instances.go | `go test ./pkg/huaweicloud/eni/...` |
| 3 | `feat(huaweicloud): add NodeOperations implementation` | pkg/huaweicloud/eni/node.go | `go test ./pkg/huaweicloud/eni/...` |
| 3 | `feat(huaweicloud): add IPAM allocator entry point` | pkg/ipam/allocator/huaweicloud/ | `go test ./pkg/ipam/allocator/huaweicloud/...` |
| 4 | `feat(huaweicloud): register HuaweiCloud IPAM in Cilium core` | ~14 个注册点文件 | `go build ./...` |
| 4 | `test(huaweicloud): verify full compilation and regression` | — | `go test ./... -count=1 -timeout 10m` |

---

## Success Criteria

### 验证命令
```bash
# 编译通过
go build ./...

# 华为云模块测试全部通过
go test ./pkg/huaweicloud/... -v -count=1

# 覆盖率 ≥ 80%
go test ./pkg/huaweicloud/... -coverprofile=cover.out && go tool cover -func=cover.out | grep total

# IPAM 分配器测试通过
go test ./pkg/ipam/allocator/huaweicloud/... -v -count=1

# 全量回归无失败
go test ./... -count=1 -timeout 10m

# 注册点验证
grep -r "IPAMHuaweiCloud" pkg/ operator/ daemon/ | wc -l  # 期望 ≥ 16
```

### 最终检查清单
- [ ] 所有 Must Have 全部实现
- [ ] 所有 Must NOT Have 均未出现
- [ ] 全部测试通过
- [ ] 覆盖率 ≥ 80%
- [ ] `go vet` 无警告
- [ ] 未修改 alibabacloud/aws/azure 任何文件
