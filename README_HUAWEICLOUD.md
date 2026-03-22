# 华为云 Cilium Sub-ENI IPAM 部署指南

本文是一份从零开始、面向新手的完整实操文档。你不需要先有 Cilium 经验，只要按顺序执行即可在华为云完成部署。
示例环境基于 Kubernetes v1.28.x 与 Cilium v1.16.19，其他小版本也可参考同样流程。

## 项目简介

本项目基于 Cilium v1.16.19，引入华为云 `huaweicloud` IPAM 模式，实现 Sub-ENI 方式的 Pod IP 分配。
它解决的是，Pod 在华为云中如何申请 VPC 内真实可路由 IP，并由 operator 写入 CiliumNode，再由 agent 在节点完成网络配置。
和纯 Overlay 思路相比，Sub-ENI 更贴近云网络对象模型，云侧排障路径更清晰。

### 项目基本信息

| 项目项 | 值 |
|------|------|
| 基线版本 | Cilium v1.16.19 |
| 华为云 SDK | `github.com/huaweicloud/huaweicloud-sdk-go-v3 v0.1.189` |
| IPAM 模式 | `huaweicloud` |
| Build tag | `ipam_provider_huaweicloud` |
| 仓库地址 | https://github.com/lchany/huawei-cilium |
| 分支 | `dev` |

### 部署成功后的目标状态

1. `cilium-operator` 可以正常调用华为云 API。
2. `cilium-agent` 可以在节点上完成 Pod 网络配置。
3. CiliumNode 资源中能看到 IPAM 与华为云分配状态。
4. `cilium connectivity test` 通过，跨节点通信正常。

## 架构概述

### 整体架构图（ASCII art）

```text
                        ┌─────────────────────────────────────────────┐
                        │              华为云 VPC                      │
                        │                                             │
                        │  ┌──────────────────────────────────────┐   │
                        │  │           ECS 节点 (Worker)           │   │
                        │  │                                      │   │
                        │  │  ┌─────────┐                         │   │
                        │  │  │ Primary │← 节点 IP                │   │
                        │  │  │  ENI    │                         │   │
                        │  │  └────┬────┘                         │   │
                        │  │       │                              │   │
                        │  │  ┌────┴────┐  ┌─────────┐           │   │
                        │  │  │Sub-ENI 1│  │Sub-ENI 2│  ...      │   │
                        │  │  │ Pod IP 1│  │ Pod IP 2│           │   │
                        │  │  └────┬────┘  └────┬────┘           │   │
                        │  │       │            │                 │   │
                        │  │  ┌────┴────┐  ┌────┴────┐           │   │
                        │  │  │  Pod A  │  │  Pod B  │           │   │
                        │  │  └─────────┘  └─────────┘           │   │
                        │  └──────────────────────────────────────┘   │
                        └─────────────────────────────────────────────┘
```

图中重点是，每台节点有 Primary ENI 作为节点主地址，同时根据 Pod 需求动态创建 Sub-ENI。
每个 Pod 地址最终绑定在独立 Sub-ENI 上，便于做对象级别定位与治理。

### 组件关系

```text
  ┌─────────────────────┐         ┌──────────────────┐
  │   cilium-operator   │         │   华为云 API      │
  │   (Deployment)      │────────▶│  VPC / ECS SDK   │
  │                     │◀────────│                  │
  │  - 监听 CiliumNode  │         └──────────────────┘
  │  - 分配 Sub-ENI     │
  │  - 写回 IP 状态     │
  └─────────┬───────────┘
            │ 更新 CiliumNode.status
            ▼
  ┌─────────────────────┐
  │   CiliumNode CRD    │
  │  (每节点一个)        │
  │  spec: 节点规格需求  │
  │  status: 已分配 IP   │
  └─────────┬───────────┘
            │ 读取分配的 IP
            ▼
  ┌─────────────────────┐
  │   cilium-agent      │
  │   (DaemonSet)       │
  │                     │
  │  - 配置 Pod 网络    │
  │  - eBPF 数据面      │
  │  - 健康检查         │
  └─────────────────────┘
```

组件职责可这样理解。

- `cilium-operator (Deployment)`：负责调华为云 API、分配 Sub-ENI、写回状态。
- `cilium-agent (DaemonSet)`：负责读取状态、配置本地 Pod 网络、维护数据面。
- `CiliumNode CRD`：连接 operator 和 agent 的桥梁，`spec` 表达需求，`status` 表达结果。

### Sub-ENI 模型说明

核心定义：`1 Sub-ENI = 1 IP + 1 MAC + 独立安全组`。

这意味着地址分配粒度是“网卡对象”，而不是在同一 ENI 下挂多个辅助地址。

#### 与阿里云模型对比

| 维度 | 华为云 Sub-ENI | 阿里云 ENI 辅助 IP |
|------|----------------|--------------------|
| 地址承载单元 | 每个 IP 对应独立 Sub-ENI | 多个辅助 IP 共享同一 ENI |
| MAC 粒度 | 每个 IP 独立 MAC | 同一 ENI 共享 MAC |
| 安全组表达 | 可按 Sub-ENI 粒度表达 | 主要按 ENI 粒度表达 |
| 生命周期操作 | 偏网卡对象生命周期 | 偏地址对象生命周期 |

#### 对部署的直接影响

1. Pod 数量增加时，Sub-ENI 对象数量同步增加。
2. 节点实例规格会限制可挂载 Sub-ENI 上限。
3. 安全组和路由配置不当时，跨节点通信最先出问题。

## 前置条件

### 华为云资源准备

先准备云侧基础设施，再部署集群，成功率会高很多。

#### 1) 创建 VPC

控制台路径：`控制台 -> 网络 -> 虚拟私有云 VPC -> 创建VPC`
建议测试环境单独 VPC，避免与现有业务网段冲突，示例 CIDR 可用 `10.0.0.0/16`。

#### 2) 创建子网

最少 1 个子网可跑通，推荐 2 个子网。

- 节点子网：给 ECS 节点使用，例如 `10.0.0.0/24`
- Pod 子网：给 Sub-ENI 地址池使用，例如 `10.0.1.0/24`

地址分离后，扩容与排障更清晰。

#### 3) 安全组规则

控制台路径：`控制台 -> 计算 -> 弹性云服务器 ECS -> 安全组`
建议建立节点专用安全组，并挂到所有控制节点与工作节点。

| 方向 | 协议 | 端口 | 说明 |
|------|------|------|------|
| 入站 | TCP | 6443 | Kubernetes API Server |
| 入站 | TCP | 2379-2380 | etcd |
| 入站 | TCP | 10250 | Kubelet |
| 入站 | UDP | 8472 | VXLAN（若使用 Overlay 模式）|
| 入站 | TCP | 4240 | Cilium 健康检查 |
| 入站 | ICMP | - | Ping |
| 入站 | 全部 | 全部 | 集群节点间互通（推荐） |

说明。

- 若采用 `routingMode=native`，8472 通常非必需。
- 首次部署建议先保留，减少变量。

#### 4) ECS 实例建议

建议最小规格。

- 控制节点：2 vCPU，4 GiB RAM
- 工作节点：2 vCPU，4 GiB RAM，建议 2 台以上

建议系统。

- Ubuntu 22.04 LTS
- openEuler 22.03 LTS

建议内核不低于 5.10，可在节点确认。

```bash
uname -r
```

#### 5) 关闭“源/目的检查”（重点）

这一步没做时，跨节点 Pod 通信常见失败。

控制台路径示例：

`控制台 -> ECS -> 云服务器列表 -> 选择节点 -> 网络接口 -> 详情 -> 源/目的检查 -> 关闭`

请对全部工作节点执行，控制节点建议保持一致。

#### 6) DNS 与时间同步

节点需能解析华为云 API 域名，且 NTP 时间同步正常。签名请求对时间偏差很敏感。

### 获取华为云凭证

#### 获取 AK/SK

控制台路径：`控制台右上角账号 -> 我的凭证 -> 访问密钥`

步骤如下。

1. 打开“访问密钥”。
2. 点击“新增访问密钥”。
3. 完成验证并下载。
4. 安全保存密钥文件。

AK/SK 完整信息通常只在创建时展示一次。

#### 获取 ProjectID

控制台路径：`统一身份认证 IAM -> 项目`
在目标区域项目中复制 `Project ID`，它是必填项。

#### 获取 Region

控制台右上角可查看 Region，也可在 ECS 详情页确认。
虽然支持元数据自动识别，但新手阶段建议显式传入，日志更直观。

### IAM 权限配置

#### 1) 创建策略

控制台路径：`统一身份认证 IAM -> 权限管理 -> 策略 -> 创建自定义策略`
选择 JSON 方式并粘贴如下内容。

```json
{
    "Version": "1.1",
    "Statement": [
        {
            "Effect": "Allow",
            "Action": [
                "vpc:vpcs:get",
                "vpc:vpcs:list",
                "vpc:subnets:get",
                "vpc:subnets:list",
                "vpc:securityGroups:get",
                "vpc:securityGroups:list",
                "vpc:ports:get",
                "vpc:ports:list",
                "vpc:ports:update",
                "vpc:subNetworkInterfaces:create",
                "vpc:subNetworkInterfaces:delete",
                "vpc:subNetworkInterfaces:get",
                "vpc:subNetworkInterfaces:list",
                "vpc:subNetworkInterfaces:update",
                "ecs:cloudServers:get",
                "ecs:cloudServers:list"
            ]
        }
    ]
}
```

#### 2) 绑定策略

推荐做法是创建专用 IAM 用户与用户组，例如 `cilium-operator-group`。
将该策略授权给组，再把专用用户加入组。

#### 3) 生效确认

授权后等待 1 到 3 分钟再部署。
若权限尚未生效，operator 日志通常出现鉴权失败或拒绝访问。

### Kubernetes 集群准备

本节使用 kubeadm，核心要求是不要安装默认 CNI。

#### 1) 所有节点系统初始化

```bash
swapoff -a
sudo sed -ri '/\sswap\s/s/^#?/#/' /etc/fstab
```

```bash
cat <<EOF | sudo tee /etc/modules-load.d/k8s.conf
overlay
br_netfilter
EOF
sudo modprobe overlay
sudo modprobe br_netfilter
```

```bash
cat <<EOF | sudo tee /etc/sysctl.d/99-kubernetes-cri.conf
net.bridge.bridge-nf-call-iptables  = 1
net.bridge.bridge-nf-call-ip6tables = 1
net.ipv4.ip_forward                 = 1
EOF
sudo sysctl --system
```

#### 2) 安装运行时与 kubeadm 组件

安装 `containerd`、`kubeadm`、`kubelet`、`kubectl`，建议版本保持在 v1.28.x 同一系列。

#### 3) 准备 kubeadm init 配置

```yaml
apiVersion: kubeadm.k8s.io/v1beta3
kind: ClusterConfiguration
kubernetesVersion: v1.28.0
networking:
  podSubnet: "10.244.0.0/16"
  serviceSubnet: "10.96.0.0/12"
---
apiVersion: kubeadm.k8s.io/v1beta3
kind: InitConfiguration
skipPhases:
  - addon/kube-proxy
```

这里跳过 kube-proxy，便于后续使用 Cilium 数据面。

#### 4) 初始化控制节点

```bash
sudo kubeadm init --config kubeadm-init.yaml
```

完成后配置 kubeconfig。

```bash
mkdir -p $HOME/.kube
sudo cp -i /etc/kubernetes/admin.conf $HOME/.kube/config
sudo chown $(id -u):$(id -g) $HOME/.kube/config
```

#### 5) 工作节点加入并验证

在每个工作节点执行 join 命令，随后检查节点状态。

```bash
kubectl get nodes -o wide
```

部署 Cilium 前看到 `NotReady` 属正常现象。

#### 6) 节点就绪检查表

- 至少 1 控制节点 + 2 工作节点
- 节点可访问华为云 API
- 节点间安全组互通
- 全部节点已关闭源/目的检查
- 集群尚未安装其它 CNI

## 编译构建

### 从源码构建 cilium-operator

若你需要自定义镜像，请执行本节。使用现成镜像可跳到部署章节。

#### 1) 拉取源码

```bash
git clone https://github.com/lchany/huawei-cilium.git
cd huawei-cilium
git checkout dev
```

#### 2) 编译 operator

```bash
go build -mod=mod -tags ipam_provider_huaweicloud ./operator/cmd/...
```

如果缺少 build tag，`huaweicloud` provider 不会进入二进制。

#### 3) 编译 allocator（可选）

```bash
go build -mod=mod -tags ipam_provider_huaweicloud ./pkg/ipam/allocator/huaweicloud/...
```

#### 4) 构建并推送镜像

```bash
docker build -t <YOUR_OPERATOR_IMAGE> -f images/cilium-operator/Dockerfile .
docker push <YOUR_OPERATOR_IMAGE>
```

若 Dockerfile 路径不同，请把 `-f` 改成仓库内实际路径。

## 部署步骤（核心章节，最详细）

### 方式一：Helm 部署（推荐）

#### 第零步：准备工具与上下文

需要 `kubectl`、`helm`、`cilium` CLI，并确认当前上下文指向目标集群。

```bash
kubectl config current-context
kubectl get ns kube-system
```

#### 第一步：创建华为云凭证 Secret

命令方式。

```bash
kubectl -n kube-system create secret generic cilium-huaweicloud \
  --from-literal=HUAWEI_CLOUD_ACCESS_KEY="<YOUR_AK>" \
  --from-literal=HUAWEI_CLOUD_SECRET_KEY="<YOUR_SK>" \
  --from-literal=HUAWEI_CLOUD_PROJECT_ID="<YOUR_PROJECT_ID>"
```

YAML 方式。

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: cilium-huaweicloud
  namespace: kube-system
type: Opaque
stringData:
  HUAWEI_CLOUD_ACCESS_KEY: "<YOUR_AK>"
  HUAWEI_CLOUD_SECRET_KEY: "<YOUR_SK>"
  HUAWEI_CLOUD_PROJECT_ID: "<YOUR_PROJECT_ID>"
```

应用并验证。

```bash
kubectl apply -f cilium-huaweicloud-secret.yaml
kubectl -n kube-system get secret cilium-huaweicloud
```

#### 第二步：安装 Cilium

在仓库根目录执行。

```bash
helm install cilium ./install/kubernetes/cilium \
  --namespace kube-system \
  --set ipam.mode=huaweicloud \
  --set routingMode=native \
  --set enableIPv4Masquerade=false \
  --set endpointRoutes.enabled=true \
  --set operator.image.override=<YOUR_OPERATOR_IMAGE> \
  --set operator.extraArgs[0]="--huawei-cloud-access-key=<AK>" \
  --set operator.extraArgs[1]="--huawei-cloud-secret-key=<SK>" \
  --set operator.extraArgs[2]="--huawei-cloud-project-id=<PROJECT_ID>"
```

关键 values 说明。

- `ipam.mode=huaweicloud`：启用华为云 IPAM。
- `routingMode=native`：使用原生路由。
- `enableIPv4Masquerade=false`：按示例关闭 IPv4 SNAT。
- `endpointRoutes.enabled=true`：开启 endpoint routes。
- `operator.image.override`：使用自定义 operator 镜像。
- `operator.extraArgs`：注入 AK/SK/ProjectID 参数。

提示，首次验证可用参数注入，生产建议改为 Secret 注入，避免凭证出现在历史命令。

安装后等待滚动完成。

```bash
kubectl -n kube-system rollout status deployment/cilium-operator
kubectl -n kube-system rollout status daemonset/cilium
```

#### 第三步：验证部署

先做基础检查。

```bash
kubectl get pods -n kube-system
cilium status
cilium connectivity test
```

再执行完整验证命令。

```bash
# 检查 Cilium Pod 状态
kubectl -n kube-system get pods -l app.kubernetes.io/name=cilium

# 检查 operator 日志
kubectl -n kube-system logs -l app.kubernetes.io/name=cilium-operator -f

# 检查 CiliumNode 资源
kubectl get ciliumnodes -o yaml

# 检查 Pod IP 是否从 VPC 子网分配
kubectl get pods -o wide

# 连通性测试
cilium connectivity test
```

通过标准。

1. `cilium-operator` 与 `cilium-agent` 都是 Running。
2. CiliumNode 中存在 `status.ipam` 与华为云状态信息。
3. `cilium connectivity test` 成功。

### 方式二：手动部署

手动方式适合调试参数，生产环境依旧推荐 Helm。

#### operator 参数方式启动

```bash
cilium-operator \
  --ipam=huaweicloud \
  --huawei-cloud-access-key=<YOUR_AK> \
  --huawei-cloud-secret-key=<YOUR_SK> \
  --huawei-cloud-project-id=<YOUR_PROJECT_ID> \
  --huawei-cloud-region=<YOUR_REGION> \
  --huawei-cloud-vpc-id=<YOUR_VPC_ID> \
  --huawei-cloud-endpoint=<YOUR_ENDPOINT>
```

说明。

- `--huawei-cloud-region`、`--huawei-cloud-vpc-id`、`--huawei-cloud-endpoint` 可选。
- 未显式提供时，会按配置和元数据逻辑回退解析。

#### operator 环境变量方式启动

```bash
export HUAWEI_CLOUD_ACCESS_KEY=<YOUR_AK>
export HUAWEI_CLOUD_SECRET_KEY=<YOUR_SK>
export HUAWEI_CLOUD_PROJECT_ID=<YOUR_PROJECT_ID>
export HUAWEI_CLOUD_REGION=<YOUR_REGION>
export HUAWEI_CLOUD_VPC_ID=<YOUR_VPC_ID>
export HUAWEI_CLOUD_ENDPOINT=<YOUR_ENDPOINT>

cilium-operator --ipam=huaweicloud
```

#### 手动部署核对项

1. 二进制是否包含 `ipam_provider_huaweicloud`。
2. 是否显式设置 `--ipam=huaweicloud`。
3. AK/SK/ProjectID 是否同一账号与区域上下文。
4. 节点源/目的检查是否全部关闭。

## 配置参数参考

完整参数表如下。

| Flag | 环境变量 | 必填 | 说明 |
|------|----------|------|------|
| `--huawei-cloud-access-key` | `HUAWEI_CLOUD_ACCESS_KEY` | 是 | 华为云 API 访问密钥 |
| `--huawei-cloud-secret-key` | `HUAWEI_CLOUD_SECRET_KEY` | 是 | 华为云 API 密钥 |
| `--huawei-cloud-project-id` | `HUAWEI_CLOUD_PROJECT_ID` | 是 | 华为云项目 ID |
| `--huawei-cloud-region` | `HUAWEI_CLOUD_REGION` | 否 | 区域（可从实例元数据自动获取）|
| `--huawei-cloud-vpc-id` | `HUAWEI_CLOUD_VPC_ID` | 否 | VPC ID（可从实例元数据自动获取）|
| `--huawei-cloud-endpoint` | `HUAWEI_CLOUD_ENDPOINT` | 否 | 自定义端点（私有云部署用）|

建议。

- 调试阶段优先显式 flag。
- 批量部署优先 Secret + 环境变量。
- 必填项只有三个，AK、SK、ProjectID。

## 验证与排障

### 部署验证

推荐按下面顺序执行。

#### 1) 查看 operator 日志

```bash
kubectl -n kube-system logs -l app.kubernetes.io/name=cilium-operator -f
```

关注关键词：鉴权失败、无权限、子网不存在、创建 Sub-ENI 失败。

#### 2) 查看 CiliumNode 资源

```bash
kubectl get ciliumnodes
kubectl get ciliumnodes -o yaml
```

重点检查 `status.ipam` 与 `status.huaweicloud`。

#### 3) 查看 Pod IP 分配

```bash
kubectl get pods -A -o wide
```

确认 Pod IP 来自你规划的 VPC 子网。

#### 4) 查看节点与核心组件

```bash
kubectl get nodes -o wide
kubectl -n kube-system get pods -l app.kubernetes.io/name=cilium
kubectl -n kube-system get pods -l app.kubernetes.io/name=cilium-operator
```

#### 5) 连通性测试

```bash
cilium connectivity test
```

### 常见问题

先给出常用排障命令。

```bash
# operator 启动报错
kubectl -n kube-system logs deployment/cilium-operator --tail=50

# 查看 CiliumNode 状态
kubectl get ciliumnode <node-name> -o jsonpath='{.status.ipam}'

# 查看华为云 Sub-ENI 分配
kubectl get ciliumnode <node-name> -o jsonpath='{.status.huaweicloud}'
```

#### 问题 1：operator 报错 `access-key is required`

现象：operator 重启，日志提示缺少 access key。
原因：未传 `--huawei-cloud-access-key`，或 `HUAWEI_CLOUD_ACCESS_KEY` 未注入。
处理：检查 Helm 参数或环境变量，修正后重启 operator。

#### 问题 2：Pod 一直 Pending，提示 IP 不足

现象：业务 Pod 长时间 Pending，事件中出现 IP 分配失败。
原因：Sub-ENI 已达节点上限，地址池不足，或 IAM 权限不完整。
处理步骤。

1. 查看 CiliumNode IPAM 状态。
2. 查看 operator 日志里的 Sub-ENI 失败原因。
3. 扩容节点或升级节点规格。
4. 扩大 Pod 子网地址池。
5. 检查 `vpc:subNetworkInterfaces:*` 权限。

#### 问题 3：跨节点通信失败（源/目的检查未关闭）

现象：同节点通信正常，跨节点失败。
原因：至少一台节点源/目的检查未关闭，或安全组未放通节点间互通。
处理：逐台核对“源/目的检查”，补齐安全组规则，再运行 `cilium connectivity test`。

## 开发指南

### 测试命令

```bash
go test -mod=mod ./pkg/huaweicloud/... -v
go test -mod=mod -tags ipam_provider_huaweicloud ./pkg/ipam/allocator/huaweicloud/... -v
```

### 构建命令

```bash
go build -mod=mod -tags ipam_provider_huaweicloud ./operator/cmd/...
go build -mod=mod -tags ipam_provider_huaweicloud ./pkg/ipam/allocator/huaweicloud/...
```

### 测试覆盖概况

- 39 个单元测试全部通过
- `pkg/huaweicloud/...`：33 个
- `pkg/ipam/allocator/huaweicloud/...`：6 个

## 目录结构

```text
.
├── operator/
│   └── cmd/
│       ├── provider_huaweicloud_register.go
│       └── provider_huaweicloud_flags.go
├── pkg/
│   ├── huaweicloud/
│   │   ├── api/
│   │   ├── eni/
│   │   │   ├── limits/
│   │   │   └── types/
│   │   ├── metadata/
│   │   ├── types/
│   │   └── utils/
│   ├── ipam/
│   │   └── allocator/
│   │       └── huaweicloud/
│   └── k8s/apis/cilium.io/v2/
├── daemon/
├── plugins/cilium-cni/
└── install/kubernetes/cilium/
```

### 注册点修改清单（18 个文件）

- `cilium-health/launch/endpoint.go`
- `daemon/cmd/ipam.go`
- `operator/cmd/flags.go`
- `operator/cmd/root.go`
- `operator/option/config.go`
- `pkg/clustermesh/types/option.go`
- `pkg/datapath/iptables/iptables.go`
- `pkg/datapath/orchestrator/localnodeconfig.go`
- `pkg/endpoint/endpoint.go`
- `pkg/ipam/crd.go`
- `pkg/ipam/ipam.go`
- `pkg/ipam/option/option.go`
- `pkg/metrics/features/metrics.go`
- `pkg/nodediscovery/nodediscovery.go`
- `pkg/option/config.go`
- `plugins/cilium-cni/cmd/cmd.go`
- `pkg/k8s/apis/cilium.io/v2/types.go`
- `pkg/k8s/apis/cilium.io/v2/zz_generated.deepcopy.go`

## 设计决策

1. 参考阿里云 provider 架构模式。
2. 独立目录实现，不修改阿里云源码。
3. 第一版仅支持 IPv4。
4. 实例规格 limits 采用静态映射。
5. Sub-ENI 模型不引入 ReleaseExcessIPs 概念。
6. 在 18 个文件完成 22 处注册点接线。

## 开发计划

### 已完成

- [x] Sub-ENI API 客户端 + Mock
- [x] InstancesManager + NodeOperations
- [x] 元数据客户端
- [x] 实例限额静态映射
- [x] Allocator Init/Start
- [x] Operator config/flags
- [x] 22 个注册点接线
- [x] 39 个单元测试

### 待完成

- [ ] 真实华为云环境 E2E 测试
- [ ] Helm Chart 完整集成（values.yaml + templates）
- [ ] IPv6 支持
- [ ] 动态 limits（从 API 获取）
- [ ] CI/CD 流水线
- [ ] 自定义 operator Docker 镜像发布

## 致谢

感谢 Cilium 社区积累的 IPAM 设计经验，感谢阿里云 provider 的架构参考，也感谢所有参与测试和反馈的同学。
