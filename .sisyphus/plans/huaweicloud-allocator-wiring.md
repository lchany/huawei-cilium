# HuaweiCloud Allocator Runtime Wiring Plan

## Goal

把 `AllocatorHuaweiCloud.Start()` 从 stub 变成真正可运行的实现，使 HuaweiCloud IPAM 能在华为云上实际工作。

## Background

所有模块代码已完成并通过测试（33 个测试）。唯一缺失的是：
- `operator/option/config.go` — 缺少 HuaweiCloud 配置字段
- `operator/cmd/provider_huaweicloud_flags.go` — 空占位，未注册任何 flag
- `pkg/ipam/allocator/huaweicloud/huaweicloud.go` — `Init()`/`Start()` 是 stub

## User Decisions

- **VPC ID**: Flag 优先 + 元数据服务回退（和阿里云一样）
- **Region**: Flag 优先 + 元数据服务回退
- **Endpoint**: 暴露为可选 flag（私有云部署用）
- **AK/SK**: Flag + 环境变量都支持（通过 `option.BindEnv` 绑定）

## Architecture

参考 `pkg/ipam/allocator/alibabacloud/alibabacloud.go` 的完整实现模式。

### 新增配置项（operator/option/config.go）

| Constant | Flag | EnvVar | 必填 |
|----------|------|--------|------|
| `HuaweiCloudAccessKey` | `--huawei-cloud-access-key` | `HUAWEI_CLOUD_ACCESS_KEY` | ✅ |
| `HuaweiCloudSecretKey` | `--huawei-cloud-secret-key` | `HUAWEI_CLOUD_SECRET_KEY` | ✅ |
| `HuaweiCloudProjectID` | `--huawei-cloud-project-id` | `HUAWEI_CLOUD_PROJECT_ID` | ✅ |
| `HuaweiCloudRegion` | `--huawei-cloud-region` | `HUAWEI_CLOUD_REGION` | ❌（可从元数据获取）|
| `HuaweiCloudVPCID` | `--huawei-cloud-vpc-id` | `HUAWEI_CLOUD_VPC_ID` | ❌（可从元数据获取）|
| `HuaweiCloudEndpoint` | `--huawei-cloud-endpoint` | `HUAWEI_CLOUD_ENDPOINT` | ❌（私有云可选）|

### allocator Init() 逻辑

```
1. 验证 AK、SK、ProjectID 不为空（fail fast，错误信息明确字段名）
2. 解析 Region：flag 优先，空则 metadata.GetRegionID(ctx)
3. 解析 VPC ID：flag 优先，空则 metadata.GetVPCID(ctx)
4. 调用 api.NewClient(ak, sk, projectID, region, endpoint)
5. 存储 client 到 AllocatorHuaweiCloud.client 字段
```

### allocator Start() 逻辑

```
1. 设置 IPAM metrics（EnableMetrics → Prometheus，否则 NoOp）
2. instances := eni.NewInstancesManager(a.client)
3. nodeManager := ipam.NewNodeManager(instances, getterUpdater, iMetrics,
       operatorOption.Config.ParallelAllocWorkers,
       false,  // releaseExcessIPs（Sub-ENI 模型无此概念）
       false)  // prefixDelegation（不支持）
4. nodeManager.Start(ctx)
5. return nodeManager, nil
```

## TDD Strategy

**严格按 TDD 顺序执行**：先写测试（会失败），再实现，再验证通过。

### 测试文件

`pkg/ipam/allocator/huaweicloud/huaweicloud_test.go`（新建）

必须覆盖：
- `Init()` 缺少 AK → 错误包含 "access-key"
- `Init()` 缺少 SK → 错误包含 "secret-key"
- `Init()` 缺少 ProjectID → 错误包含 "project-id"
- `Init()` 缺少 Region（flag 和 metadata 都空）→ 返回错误
- `Init()` 全部字段完整（使用 mock API）→ 成功，client 不为 nil
- `Start()` 在 Init 成功后 → 返回非 nil NodeEventHandler

### 测试运行命令

```bash
# 运行 allocator 测试
go test -mod=mod -tags ipam_provider_huaweicloud ./pkg/ipam/allocator/huaweicloud/... -v

# 运行已有华为云测试（回归）
go test -mod=mod ./pkg/huaweicloud/... -v

# 构建验证
go build -mod=mod -tags ipam_provider_huaweicloud ./operator/cmd/...
go build -mod=mod -tags ipam_provider_huaweicloud ./pkg/ipam/allocator/huaweicloud/...
```

## Tasks

- [x] T1: 在 `operator/option/config.go` 添加 HuaweiCloud 常量、struct 字段、Populate 方法
- [x] T2: 在 `operator/cmd/provider_huaweicloud_flags.go` 注册所有 flags（含 BindEnv）
- [x] T3: 新建 `pkg/ipam/allocator/huaweicloud/huaweicloud_test.go`，写所有失败测试（TDD Red）
- [x] T4: 实现 `pkg/ipam/allocator/huaweicloud/huaweicloud.go` 真实 `Init()` 和 `Start()`（TDD Green）
- [x] T5: 运行所有测试验证（allocator 测试全绿 + 现有 pkg/huaweicloud 测试回归无损）
- [x] T6: 构建验证（带 build tag 编译 operator 和 allocator 包通过）
- [ ] T7: git commit（3 个原子提交）

## Commit Plan

1. `feat(operator): add HuaweiCloud config fields and flags`
   - `operator/option/config.go`
   - `operator/cmd/provider_huaweicloud_flags.go`

2. `feat(ipam): implement HuaweiCloud allocator Init and Start`
   - `pkg/ipam/allocator/huaweicloud/huaweicloud.go`

3. `test(ipam): add unit tests for HuaweiCloud allocator`
   - `pkg/ipam/allocator/huaweicloud/huaweicloud_test.go`

## Constraints

- MUST NOT 修改 `pkg/huaweicloud/` 下任何已实现文件
- MUST NOT 修改 `api.NewClient()` 签名（已有测试覆盖）
- MUST NOT 添加 `ReleaseExcessIPs` 配置（Sub-ENI 模型无此概念）
- MUST NOT 添加 `limits.UpdateFromAPI()`（华为云用静态 limits）
- MUST NOT 添加重试逻辑（所有 cloud allocator 都是 fatal-on-error）
- MUST 遵循 TDD 顺序：先写测试（红），后实现（绿）

## Final Wave

- [ ] F1: 构建验证：带 build tag 编译通过，无 lsp errors
- [ ] F2: 测试验证：allocator 单测全绿，pkg/huaweicloud 回归无损
- [ ] F3: 代码审查：逻辑符合阿里云参考模式，配置验证完整
