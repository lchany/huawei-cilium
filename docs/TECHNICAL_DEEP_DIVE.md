# Cilium、IPAM 与华为云 Sub-ENI 技术深潜报告

本文面向“还不理解 Cilium、IPAM、云网络”的技术人员。 本文不假设读者已经熟悉 Kubernetes 网络模型。 本文也不假设读者已经熟悉 VPC、ENI、eBPF 或云厂商网卡产品。 本文的目标不是罗列名词。 本文的目标是把“为什么要这么设计、各组件如何协作、我们这份实现到底做了什么”连成一条完整因果链。

阅读完成后，建议至少能回答以下问题。

- Pod 为什么必须有独立 IP。
- kubelet 和 CNI 的边界在哪里。
- Cilium 为什么既是 CNI，又不只是 CNI。
- 云上原生网络里，VPC、子网、路由表、ENI 分别承担什么职责。
- 华为云 Sub-ENI 为什么适合做 Pod 级别的原生网络承载。
- Cilium 的 CRD 型 IPAM 是怎样把“云上资源管理”和“节点本地发 IP”拆开的。
- 在本项目里，一个 Pod 从创建到拿到 IP，再到释放 IP，完整经历了哪些代码路径。
- eBPF 在数据面里做什么，IPAM 又在控制面里做什么。

本文尽量用“系统图 + 时序图 + 状态机 + 代码索引表”的方式讲清楚。 如果只看抽象概念，很容易觉得一切都在“自动完成”。 而一旦把自动化过程拆开，就会发现它本质上只是几个清晰的状态机在协作。

---

## 第一章：为什么需要这些东西

### 1.1 Pod 需要 IP

先从 Kubernetes 的一个基本前提出发。 Kubernetes 规定：每个 Pod 都应该拥有自己的网络身份。 这个网络身份最直接的体现，就是 Pod 拥有自己的 IP。

为什么不能像 Docker 早期默认桥接那样，所有容器躲在宿主机后面做 NAT？

因为 Kubernetes 网络模型追求的是“扁平网络”。 所谓扁平，不是说二层真的完全打平。 它的核心要求是：从任何一个 Pod 看另一个 Pod，都应该像访问一个普通 IP 一样自然。

这会带来几个直接收益。

- Pod 到 Pod 通信不需要额外端口映射。
- Pod 到 Service 的寻址不需要感知宿主机中间层。
- NetworkPolicy 可以直接基于 Pod IP、身份、标签做控制。
- 观测系统看到的源地址、目的地址更接近真实业务实体。
- Sidecar、Service Mesh、DNS、健康检查等组件都可以假定“Pod 是一等网络对象”。

如果大量依赖 NAT，会出现几个问题。

- 源地址可能被改写，策略表达会变复杂。
- 回包路径需要额外追踪连接状态。
- 宿主机端口会成为共享稀缺资源。
- 节点间跨主机通信更依赖隧道和地址转换配合。
- 可观测性会被宿主机地址遮蔽。

更关键的是，Kubernetes 调度的是 Pod，而不是“宿主机上的端口号”。 如果网络模型不把 Pod 当成一级对象，就会处处和编排系统打架。

因此，Pod 需要 IP，不是为了“好看”。 而是为了让编排层、服务发现层、策略层、可观测层、应用层说的是同一种语言。

这个语言就是：IP。

但是，Pod IP 从哪里来？ 谁来分配？ 如何保证不冲突？ 如何回收？ 如何与云上的真实网络资源对应？

这就是 IPAM 要解决的问题。

IPAM 是 IP Address Management。 直译就是 IP 地址管理。 如果把 Kubernetes 看成一个“不断创建和销毁网络身份”的系统，那么 IPAM 就是它的地址簿管理员。

再进一步。 如果集群跑在公有云上，这个地址簿管理员还不能只活在节点内存里。 它得知道云网络的边界条件。

例如。

- 节点所在 VPC 是什么。
- 能用哪些子网。
- 每台机器最多还能挂多少张逻辑网卡。
- 每张网卡能承载多少地址。
- 安全组如何继承或单独绑定。

所以，Kubernetes 要的不只是“一个能发 IP 的函数”。 它需要的是一整套把编排系统和云网络资源接起来的机制。

### 1.2 CNI 是什么

CNI 是 Container Network Interface。 它不是一个具体实现。 它首先是一个规范。

这个规范定义了两件事。

- 谁在什么时机调用网络插件。
- 网络插件调用时需要输入什么，返回什么。

在 Kubernetes 里，实际触发调用的一方通常是 kubelet。 当 kubelet 需要把一个 Pod 沙箱真正创建出来时，它会调用容器运行时。 容器运行时又会按 CNI 规范调用配置好的网络插件。

最常见的操作有三类。

- ADD：为新 Pod 建网络。
- DEL：为删除中的 Pod 清网络。
- CHECK：检查网络状态是否符合预期。

从职责边界看，CNI 插件一般要完成以下工作。

- 给 Pod 分配 IP。
- 创建或接入 Pod 网卡。
- 在 Pod 网络命名空间中配置地址、路由、链路属性。
- 在宿主机侧建立与数据面的衔接。
- 把结果返回给调用方。

这里有一个非常重要的理解误区。 很多人第一次接触 CNI 时，会以为“CNI 就是网络系统本身”。 其实不是。

CNI 更像一个入口协议。 它告诉系统：Pod 来了，请你们把后面的复杂动作做完。

后面的复杂动作可能包括。

- 向本地 agent 请求 IP。
- 从 CRD 中选择可用地址。
- 让 operator 预热云上网卡或地址池。
- 安装 eBPF 程序。
- 配置路由、策略路由、邻居项、ARP/NDP 行为。

因此，CNI 更像“按门铃”。 真正开门、搬货、登记、铺路的人，往往是后面的 agent、operator、内核数据面组件。

结合本仓库的代码看，CNI ADD 入口在：

- `plugins/cilium-cni/cmd/cmd.go`
- 关键函数：`func (cmd *Cmd) Add(args *skel.CmdArgs) (err error)`

在这个入口里可以看到几个关键动作。

- 解析网络配置。
- 连接本地 cilium-agent。
- 获取 agent 配置。
- 调用 `allocateIPsWithCiliumAgent()` 向本地 agent 申请地址。
- 准备 endpoint 配置。
- 建立 veth 或 netkit。
- 在 ENI / Azure / 阿里云 / 华为云模式下调用 `interfaceAdd()` 衔接云原生接口数据路径。
- 最后把结果作为 CNI 标准结果返回。

所以，CNI 做的是“接入流程控制”。 它不负责全局地址池管理。 它也不直接负责周期性补货。 它更像一次请求入口。

### 1.3 Cilium 不只是 CNI

如果只把 Cilium 理解为“一个 CNI 插件”，会低估它至少一半。

Cilium 当然提供 CNI 能力。 但它更核心的价值在于： 它把网络、策略、可观测性、负载均衡等数据平面能力建立在 eBPF 之上。

从本报告关心的视角看，可以把 Cilium 粗略拆成三个关键组件。

- cilium-cni：被 kubelet 间接调用的入口组件。
- cilium-agent：每个节点上的本地控制面与数据面编排者。
- cilium-operator：集群级控制器，负责跨节点、跨云 API 的全局资源协调。

这三个组件的分工非常关键。

如果把整个系统想成一家医院。

- cilium-cni 像挂号窗口。
- cilium-agent 像本地接诊医生。
- cilium-operator 像后方资源调度中心。

Pod 来了，挂号窗口先受理。 本地医生先看有没有现成资源。 后方资源调度中心负责预热、扩容、和外部资源系统对接。

而 eBPF 则像医院里真正执行“治疗动作”的手术器械。 它不做资源决策。 它负责高性能执行。

因此，Cilium 不是“装个 CNI 完事”。 它是一个把控制面与数据面一体化设计的云原生网络系统。

对于本文的主题来说，最重要的三条认识是。

- CNI 只是 Pod 网络接入入口。
- IPAM 是控制面的地址资源管理能力。
- eBPF 是数据面的高速执行引擎。

只有把这三层拆开，后面看华为云 Sub-ENI 实现时才不会混乱。

---

## 第二章：云网络基础

### 2.1 VPC

VPC 是 Virtual Private Cloud。 可以把它理解成云厂商给你划出来的一块“逻辑私有网络”。

它不是一根真实的网线。 它更像一套被软件定义出来的网络边界。

VPC 解决的第一件事，是隔离。 不同租户、不同业务系统、不同环境，不应该天然互通。 VPC 把这种“默认不互通”的边界先建立起来。

在 VPC 里，常见的基本对象包括。

- 子网。
- 路由表。
- 安全组。
- 网关。
- 网卡接口。

子网是什么？ 子网就是 VPC 内更细颗粒度的地址段切分。 例如一个 VPC 可能是 `10.0.0.0/16`。 其中再切几个子网。

- `10.0.1.0/24` 给应用节点。
- `10.0.2.0/24` 给数据库节点。
- `10.0.3.0/24` 给网关组件。

这样做的好处是。

- 地址管理更清晰。
- 路由和安全策略更容易按区域划分。
- 资源配额更容易控制。

路由表是什么？ 路由表定义了“去某个网段的流量应该发往哪里”。

例如。

- 去本子网，直接二层可达。
- 去其他子网，可能经由 VPC 内部路由。
- 去公网，可能经由 NAT 网关或 EIP。
- 去专线目标，可能经由企业网关。

安全组是什么？ 安全组是一个状态防火墙策略集合。 它决定某个网卡允许收哪些包、发哪些包。

把 VPC、子网、路由表、安全组合起来看，就能得到一个简化认知。

- VPC 决定网络边界。
- 子网决定地址池片区。
- 路由表决定报文走向。
- 安全组决定报文能不能通过。

当我们说“Pod 直接跑在 VPC 原生网络里”时，真正的含义不是一句口号。 而是 Pod 的 IP、路由、安全控制都能映射到这套云网络对象上。

### 2.2 ENI 弹性网卡

ENI 可以理解为云主机上的“逻辑网卡资源”。 不同云厂商命名不同。 但核心思想接近。

它和物理网卡的关系是什么？

- 物理网卡是宿主服务器真实存在的硬件设备。
- ENI 是云平台虚拟化出来、可编排、可挂载、可解绑的逻辑接口。

为什么云上不直接把物理网卡暴露给用户？

因为公有云需要多租户隔离、弹性调度、快速编排。 逻辑网卡比物理网卡更适合被 API 管理。

ENI 一般携带以下属性。

- MAC 地址。
- 一个或多个私网 IP。
- 绑定的子网信息。
- 绑定的安全组信息。
- 附着在哪台实例上。

它的“弹性”主要体现在几个方面。

- 可以热插拔。
- 可以独立绑定和解绑。
- 可以追加地址。
- 可以跟安全组一起迁移。

这里的“热插拔”很重要。 因为它意味着云控制器可以在节点运行中，动态为其增加网络承载能力。

如果没有热插拔能力，节点网络容量就会被开机时固定死。 那就很难应对 Pod 数量动态波动。

从 Pod 网络的角度看，ENI 模型的价值在于。

- 它让云 API 可以按节点动态扩展网络资源。
- 它让 Pod 地址不一定要依赖 overlay 隧道虚拟出来。
- 它让安全策略可以更贴近真实云网络设施。

但是传统 ENI 模型也有瓶颈。

- 一台云主机能挂的主 ENI 数量通常有限。
- 单个 ENI 可挂的地址数量也有限。
- 如果多个 Pod 共用一张 ENI，安全组粒度通常还是 ENI 级，不是 Pod 级。

因此，云厂商又继续演进出更细粒度的接口产品。 华为云的 Sub-ENI 就是这种演进的一种代表。

### 2.3 华为云 Sub-ENI

华为云 Sub-ENI 可以理解成“挂在父 ENI 之下的子接口”。 它不是传统意义上“再挂一张完整 PCI 设备出来”。 而是通过更轻量的虚拟化手段，扩展一台机器可承载的网络身份数量。

这里最关键的是父子关系。

- Parent ENI 是宿主的主弹性网卡。
- Sub-ENI 是从属于 Parent ENI 的子接口。

为什么要有父子关系？

因为真正限制云主机网络扩展能力的一个现实问题，是 PCI 设备数量和虚拟硬件暴露成本。 如果每增加一个 Pod 都等价于挂一张完整虚拟网卡，扩展性和成本都不理想。

华为云 Sub-ENI 的设计思路，是借助 VLAN Trunking 与 802.1Q 标记，把多个逻辑接口复用在父网卡承载链路之上。

可以把它类比成。

- 父 ENI 是一条干线。
- 每个 Sub-ENI 是这条干线上的一个独立车道编号。
- VLAN Tag 用来区分不同逻辑子接口的流量归属。

这样做有几个直接好处。

- 不必为每个 Pod 消耗一个完整 PCI 级虚拟网卡槽位。
- 扩展密度更高。
- 每个逻辑接口仍然保留自己的网络身份。

根据本项目约束，华为云 Sub-ENI 可以概括为一句话。

`1 Sub-ENI = 1 IP + 1 MAC + 独立安全组`

这句话非常关键。 因为它直接解释了为什么它天然适合承载 Pod。

Pod 最需要的就是独立网络身份。 而 Sub-ENI 恰好给出。

- 独立 IP。
- 独立 MAC。
- 独立安全组绑定能力。

这意味着什么？

- Pod 可以更像真实云主机那样被网络识别。
- 安全控制可以从“节点级”收缩到“Pod 级”。
- 运维排障看到的对象更接近真实业务实例。

从代码结构上，也能看到这一点。 `pkg/huaweicloud/eni/types/types.go` 里的 `SubENI` 结构体包含。

- `ID`
- `PrivateIPAddress`
- `MACAddress`
- `VlanID`
- `SubnetID`
- `SecurityGroups`
- `State`
- `ParentID`
- `VPCID`

这基本就是一个完整的、可被云网络识别的逻辑接口身份对象。

### 2.4 三大云厂商对比表

下表总结本报告关心的核心差异。

| 维度 | AWS ENI | 阿里云 ENI+辅助IP | 华为云 Sub-ENI |
|------|---------|------------------|---------------|
| Pod 隔离 | 共享 ENI | 共享 ENI | 独立 Sub-ENI |
| 安全组粒度 | ENI 级 | ENI 级 | Pod 级 |
| 扩展机制 | Prefix Delegation /28 | 多 IP 预热 | VLAN Trunking 802.1Q |
| 单节点密度 | ~50 Pod | ~50 Pod | ~256 Pod |
| 子网灵活性 | Pod 与 Node 同子网 | 同子网 | Pod 可不同子网 |

这个表最值得注意的，不是“谁数字更大”。 而是设计哲学差异。

AWS ENI 方案更像。

- 给节点挂一些 ENI。
- 在 ENI 上挂多个地址。
- Pod 共享这些 ENI 资源。

阿里云 ENI+辅助 IP 也类似。

- 仍以 ENI 作为主要资源单位。
- 通过多 IP 预热来提高 Pod 申请速度。

而华为云 Sub-ENI 更像。

- 仍利用父 ENI 的承载能力。
- 但把 Pod 的网络身份进一步独立到子接口级别。

这种模型更接近“每个 Pod 都有一张自己的轻量级云网卡”。

### 2.5 为什么用 Sub-ENI 不用 Overlay

Overlay 网络的核心思想，是在底层网络之上再封一层虚拟网络。 常见方式是 VXLAN、Geneve 等隧道封装。

Overlay 的优点很明显。

- 与底层网络解耦。
- 不强依赖云厂商网卡能力。
- 跨环境可移植性较强。

但是在云原生生产环境里，Overlay 也有代价。

第一是性能代价。

- 多一层封装解封装。
- MTU 更紧张。
- 报文路径更长。
- 硬件 offload 机会更少。

第二是安全表达代价。

- 底层云安全组看见的可能只是节点地址。
- Pod 级隔离更多依赖集群内逻辑策略。
- 云侧原生安全设施不容易直接作用到 Pod。

第三是可见性代价。

- 云平台流日志和告警通常主要识别节点接口。
- 故障定位往往要在“Pod 地址空间”和“隧道地址空间”之间来回映射。
- 网络团队和平台团队很难共享同一视图。

Sub-ENI 模型则更偏向原生网络。

- Pod 地址直接来自云子网。
- Pod 接口直接对应云上的逻辑子接口。
- 安全组可以更细粒度绑定。
- 云侧观测看到的是更真实的业务网络身份。

因此，选择 Sub-ENI 而不是 Overlay，本质是在几项能力之间取舍。

- 牺牲部分云无关性。
- 换取更强的原生性能。
- 换取更强的安全隔离粒度。
- 换取更强的云侧可观测性与可运维性。

在本项目里，这个选择是合理的。 因为目标并不是“做一个任意环境都能跑的最抽象网络层”。 而是“在华为云环境中，把 Pod 直接、安全、高密度地放进 VPC 原生网络里”。

---

## 第三章：Cilium IPAM 架构

### 3.1 IPAM 定义和模式列表

IPAM 是地址分配控制面。 它至少回答四个问题。

- 地址从哪里来。
- 地址分给谁。
- 地址何时回收。
- 地址状态如何与外部系统一致。

在 Cilium 里，IPAM 不是单一实现。 它是一个可切换后端的框架。

从 `pkg/ipam/ipam.go` 的 `ConfigureAllocator()` 可以看到，Cilium 会根据配置选择不同模式。

- `kubernetes`
- `cluster-pool`
- `multi-pool`
- `crd`
- `eni`
- `azure`
- `alibaba-cloud`
- `huaweicloud`
- `delegated-plugin`

这些模式可以粗略分成三类。

第一类，主机本地 / CIDR 型。

- kubernetes
- cluster-pool

特点是地址更像“从某个网段里切出来”。 节点自己拿到一段可用 CIDR，再在本地发给 Pod。

第二类，CRD + 云资源型。

- crd
- eni
- azure
- alibaba-cloud
- huaweicloud

特点是“地址资源池”会反映到 `CiliumNode` CRD。 operator 负责和外部云资源同步。 agent 负责基于 CRD 本地分配。

第三类，委托型。

- delegated-plugin

特点是 Cilium 不直接做 IP 分配，而把这部分交给其他 IPAM 插件。

本项目使用的是 `huaweicloud`。 它属于“CRD 型 + 云厂商资源驱动”的模式。

这意味着系统有两个明显层次。

- 上层：operator 面向华为云 API 管理 Sub-ENI 和地址库存。
- 下层：agent 面向本地 Pod 请求，从 `CiliumNode` 中挑地址发放。

为什么要这么拆？

因为 Pod 创建是高频、本地、低延迟事件。 而云 API 调用是低频、远端、昂贵、带失败概率的事件。

如果每次 Pod 创建都直接去调云 API，会有几个问题。

- 延迟高。
- 稳定性差。
- 容易碰到限流。
- 云控制面波动会直接拖慢 kubelet 创建 Pod。

所以 Cilium 的思路是： 先把云上资源预热到节点的 `CiliumNode.spec.ipam.pool` 里。 等 Pod 真来时，本地 agent 只做“库存扣减”。

这就是典型的“远端慢资源预热 + 本地快路径消费”。

### 3.2 三个进程分工

围绕本项目最重要的三个进程，分别是。

- `cilium-cni`
- `cilium-agent`
- `cilium-operator`

#### cilium-cni 做什么

- 接收 kubelet 间接触发的 CNI ADD/DEL/CHECK 调用。
- 向本地 cilium-agent 请求为 Pod 分配 IP。
- 创建或移动 veth / netkit。
- 在 Pod netns 配置地址、路由、网卡属性。
- 返回标准 CNI Result。

#### cilium-cni 不做什么

- 不维护集群级地址池。
- 不直接调用华为云 API 批量创建 Sub-ENI。
- 不负责周期性补货。
- 不负责全局节点状态同步。

#### cilium-agent 做什么

- 在本地承接 CNI 请求。
- 初始化本机 IPAM allocator。
- 订阅 `CiliumNode`，把 `spec.ipam.pool` 视作可分配库存。
- 从本地库存为 Pod 发 IP。
- 把已用地址写入 `status.ipam.used`。
- 把释放握手结果写入 `status.ipam.release-ips`。
- 配置本地数据面衔接信息。

#### cilium-agent 不做什么

- 不直接决定“云上要不要新建 Sub-ENI”。
- 不负责全局遍历所有节点做容量管理。
- 不直接作为集群级云 API 控制器。

#### cilium-operator 做什么

- 初始化华为云 allocator。
- 创建 `InstancesManager`。
- 创建 `NodeManager`。
- 周期性与华为云 API 同步 VPC、子网、安全组、实例、Sub-ENI 状态。
- 观察各节点 `CiliumNode` 水位。
- 在地址不足时创建 Sub-ENI。
- 在地址过剩时按握手流程回收 Sub-ENI。
- 把最新可用资源反映到 `CiliumNode.spec.ipam.pool` 和 `status.huaweicloud.sub-enis`。

#### cilium-operator 不做什么

- 不直接进入 Pod netns。
- 不直接执行 CNI ADD。
- 不直接为单个 Pod 做本地网卡配置。

这三个角色合在一起，形成一个非常经典的控制面分层。

- CNI：请求入口。
- agent：节点本地快速分配器。
- operator：集群级慢路径资源控制器。

### 3.3 CiliumNode CRD 结构

`CiliumNode` 是这套机制里的核心交换媒介。 它是 agent 和 operator 之间共享状态的账本。

可以把它理解成“某个节点的网络库存和使用情况说明书”。

对本项目最关键的字段是。

- `spec.instance-id`
- `spec.huaweicloud.*`
- `spec.ipam.pool`
- `status.ipam.used`
- `status.ipam.release-ips`
- `status.huaweicloud.sub-enis`

下面给出一个简化示意 YAML。

```yaml
apiVersion: cilium.io/v2
kind: CiliumNode
metadata:
  name: node-a
spec:
  instance-id: ecs-123456
  huaweicloud:
    instance-type: c7.large.4
    availability-zone: cn-north-4a
    vpc-id: vpc-001
    subnets:
      - subnet-aaa
      - subnet-bbb
    security-groups:
      - sg-pod-default
  ipam:
    pre-allocate: 8
    max-above-watermark: 4
    pool:
      10.10.1.21:
        resource: subeni-001
      10.10.1.22:
        resource: subeni-002
status:
  ipam:
    used:
      10.10.1.21:
        owner: default/nginx-5c6d8f
        resource: subeni-001
    release-ips:
      10.10.1.22: marked-for-release
  huaweicloud:
    sub-enis:
      subeni-001:
        id: subeni-001
        private-ip-address: 10.10.1.21
        mac-address: fa:16:3e:11:22:33
        vlan-id: 301
        subnet-id: subnet-aaa
        security-groups:
          - sg-pod-default
        state: ACTIVE
        parent-id: parent-eni-001
        vpc-id: vpc-001
      subeni-002:
        id: subeni-002
        private-ip-address: 10.10.1.22
        mac-address: fa:16:3e:11:22:44
        vlan-id: 302
        subnet-id: subnet-aaa
        security-groups:
          - sg-pod-default
        state: ACTIVE
        parent-id: parent-eni-001
        vpc-id: vpc-001
```

这个 CRD 里，`spec` 和 `status` 的语义要分清。

- `spec` 更像期望态与可分配库存。
- `status` 更像实际态与运行中观测结果。

在本项目语境里可以这样记。

- `spec.ipam.pool`：这台节点“手上可发”的 IP 库存。
- `status.ipam.used`：这些库存里哪些已经被某些 Pod 占用。
- `status.huaweicloud.sub-enis`：这些库存背后对应哪些真实 Sub-ENI 资源。

再看读写关系。

```text
                    +----------------------+
                    |  HuaweiCloud API     |
                    |  VPC / Subnet / SG   |
                    |  ECS / Sub-ENI       |
                    +----------+-----------+
                               ^
                               | 读写云资源
                               |
                     +---------+---------+
                     | cilium-operator   |
                     | NodeManager       |
                     | InstancesManager  |
                     +----+----------+---+
                          |          |
              写 spec.ipam.pool      | 写 status.huaweicloud.sub-enis
                          |          |
                          v          v
                    +----------------------+
                    |   CiliumNode CRD     |
                    | spec / status        |
                    +-----------+----------+
                                ^
                                |
                 读 spec.ipam.pool / 写 status.ipam.used
                                |
                       +--------+--------+
                       |  cilium-agent   |
                       |  crdAllocator   |
                       +--------+--------+
                                ^
                                |
                          本地 API 调用
                                |
                         +------+------+
                         | cilium-cni  |
                         +-------------+
```

这个图说明了一个关键事实。 `CiliumNode` 不是附属品。 它是整个 CRD 型 IPAM 的共享账本和状态同步枢纽。

---

## 第四章：Pod 获得 IP 的完整旅程

### 4.1 准备阶段

Pod 真正创建之前，系统已经做了两类准备工作。

第一类是 operator 侧准备。

- `pkg/ipam/allocator/huaweicloud/huaweicloud.go` 中 `AllocatorHuaweiCloud.Init()` 读取 AK/SK、ProjectID、Region、VPC 等配置。
- 如果 Region 未显式配置，会通过 `pkg/huaweicloud/metadata/metadata.go` 从元数据服务推导。
- `NewClient()` 创建华为云 API Client。
- `AllocatorHuaweiCloud.Start()` 创建 `InstancesManager`。
- `NewNodeManager()` 创建节点级 IPAM 管理器。
- `NodeManager.Start()` 先做一次阻塞式初始同步，再启动后台定时 Resync。

第二类是 agent 侧准备。

- `pkg/ipam/ipam.go` 的 `ConfigureAllocator()` 根据模式选择 `newCRDAllocator()`。
- `newCRDAllocator()` 会初始化共享 `nodeStore`。
- `nodeStore` 订阅本节点 `CiliumNode` 资源。
- agent 启动时还会通过 node discovery 填充本机 `CiliumNode.spec.huaweicloud`。

这里还有一个很重要的准备动作。

- `pkg/nodediscovery/nodediscovery.go` 会从元数据服务读取 `InstanceID`、`InstanceType`、`VPCID`、`ZoneID`。
- 然后写入 `CiliumNode.spec.instance-id` 与 `spec.huaweicloud.*`。

这一步为什么关键？

因为 operator 后续要据此知道。

- 这是哪台 ECS。
- 这台 ECS 的规格限制是什么。
- 它属于哪个 VPC。
- 它在哪个可用区。

没有这些信息，operator 就不知道该往哪台机器、哪个子网、哪条父 ENI 上去扩展 Sub-ENI。

准备阶段完成后，系统形成如下状态。

- agent 已经盯住 `CiliumNode`。
- operator 已经盯住云 API 和 `CiliumNode`。
- 本节点的 `spec.huaweicloud` 已写好基础身份信息。
- 如果预热成功，`spec.ipam.pool` 里已有一批可直接分配给 Pod 的地址。

### 4.2 Pod 创建时序图

下面用 ASCII 时序图串起关键流程。

```text
Pod创建请求
    |
    v
+-----------+        +------------+        +-------------+        +----------------+        +------------------+
| Scheduler |        |  kubelet   |        | cilium-cni  |        | cilium-agent   |        |   CiliumNode CRD |
+-----------+        +------------+        +-------------+        +----------------+        +------------------+
      |                     |                     |                         |                           |
      | 绑定到节点          |                     |                         |                           |
      |-------------------->|                     |                         |                           |
      |                     | 创建Pod沙箱         |                         |                           |
      |                     |-------------------->|                         |                           |
      |                     |                     | CNI ADD                 |                           |
      |                     |                     |------------------------>|                           |
      |                     |                     |                         | 读取本地IPAM配置         |
      |                     |                     |                         | 选择CRD allocator        |
      |                     |                     |                         |-------------------------->|
      |                     |                     |                         | 读取 spec.ipam.pool       |
      |                     |                     |                         |<--------------------------|
      |                     |                     |                         | 选择一个空闲IP            |
      |                     |                     |                         | 写 status.ipam.used       |
      |                     |                     |                         |-------------------------->|
      |                     |                     |<------------------------| 返回IP/MAC/资源关联       |
      |                     |                     | 在netns配置网卡/路由    |                           |
      |                     |                     | 创建endpoint并返回结果  |                           |
      |                     |<--------------------|                         |                           |
      |                     | Pod网络就绪         |                         |                           |
```

如果把 operator 也加进去，慢路径是这样的。

```text
+------------------+        +----------------+        +------------------+
|   CiliumNode CRD |        | cilium-operator|        | HuaweiCloud API  |
+------------------+        +----------------+        +------------------+
          ^                           |                         |
          |                           | 周期性Resync            |
          |                           |------------------------>|
          |                           | 读VPC/子网/SG/实例      |
          |                           | 读Sub-ENI状态           |
          |                           |<------------------------|
          |                           |                         |
          | 发现水位不足              |                         |
          |<--------------------------|                         |
          |                           | 创建Sub-ENI             |
          |                           |------------------------>|
          |                           |<------------------------|
          | 写 spec.ipam.pool         |                         |
          | 写 status.huaweicloud     |                         |
          |<--------------------------|                         |
```

快路径和慢路径叠在一起，就形成完整闭环。

- 快路径：Pod 来时，本地直接取库存。
- 慢路径：库存不足时，operator 去云上补货。

### 4.3 IP 池补充流程图

这部分是理解 CRD 型 IPAM 的关键。 因为 Pod 分配本身不复杂。 真正复杂的是“库存何时补、补多少、用什么资源补”。

```text
          +-----------------------------+
          | NodeManager.Resync()        |
          +-------------+---------------+
                        |
                        v
          +-----------------------------+
          | node.recalculate()          |
          | available / used / needed   |
          +-------------+---------------+
                        |
             neededIPs > 0 ?
                 /         \
               yes          no
               /             \
              v               v
 +-----------------------+   +----------------------+
 | node.poolMaintainer   |   | 保持现状 / 等待释放  |
 | Trigger()             |   +----------------------+
 +-----------+-----------+
             |
             v
 +------------------------------+
 | determineMaintenanceAction() |
 +-----------+------------------+
             |
             v
 +------------------------------+
 | ops.PrepareIPAllocation()    |
 | 计算空槽位、可分配数量         |
 +-----------+------------------+
             |
             v
  现有接口可继续分配？
        /            \
      yes             no
      /                \
     v                  v
+----------------+   +----------------------+
| AllocateIPs()  |   | CreateInterface()    |
| (本实现返回nil) |   | 创建 Sub-ENI         |
+----------------+   +----------+-----------+
                                |
                                v
               +-----------------------------------------+
               | Huawei API BatchCreateSubNetworkInterfaces |
               +-------------------+---------------------+
                                   |
                                   v
               +-----------------------------------------+
               | 更新 InstancesManager / SubENI 映射      |
               +-------------------+---------------------+
                                   |
                                   v
               +-----------------------------------------+
               | syncToAPIServer() 更新 CiliumNode        |
               | spec.ipam.pool + status.huaweicloud      |
               +-----------------------------------------+
```

为什么本实现里的 `AllocateIPs()` 是空的，而重点落在 `CreateInterface()`？

因为华为云 Sub-ENI 模型是一种“1 Sub-ENI = 1 IP”的模型。 没有“在同一张已有子网卡上继续追加多个辅助 IP”的需求。

换句话说。

- 在 AWS / 阿里某些模式里，可能先考虑给现有 ENI 继续塞 IP。
- 在华为云 Sub-ENI 模式里，更自然的动作是：缺几个 Pod 地址，就创建几个 Sub-ENI。

因此，`CreateInterface()` 既是“创建接口”，也是“补充 IP 池”的核心动作。

### 4.4 IP 释放流程

释放流程比分配流程更值得重视。 因为错误释放地址会直接导致业务中断。

Cilium 在 CRD 型 IPAM 里没有采用“operator 看到空闲就立刻删”的粗暴策略。 它采用了握手机制。

从 `pkg/ipam/node.go` 的注释可见，释放状态机有四个状态。

- `marked-for-release`
- `ready-for-release`
- `do-not-release`
- `released`

这四个状态的含义是。

#### marked-for-release

operator 认为某个 IP 长时间空闲，且当前属于过量库存。 于是先标记它“候选可释放”。

此时并不真的删。 因为 operator 看到的“空闲”不一定是绝对真实。 可能只是状态传播稍有延迟。

#### ready-for-release

agent 检查后确认，这个 IP 现在确实安全可释放。 于是给出正向确认。

#### do-not-release

agent 检查后发现，这个 IP 虽然 operator 觉得空闲，但实际上不能释放。 例如状态滞后、Pod 刚好开始使用、或 ownership 判断不一致。

#### released

operator 调用云 API 释放成功。 之后 agent 在看到该 IP 已经从 pool 中移除后，会最终清理这条握手记录。

这套机制的价值在于。

- 避免由于状态延迟误删仍在使用的 IP。
- 把“控制器推测”变成“agent 最终确认”。
- 让回收动作有显式状态可观测。

对本实现而言，真正删除资源的动作在：

- `pkg/huaweicloud/eni/node.go`
- `func (n *Node) ReleaseIPs(ctx context.Context, r *ipam.ReleaseAction) error`

它会把待释放 IP 映射回对应 Sub-ENI ID。 然后调用。

- `DeleteSubNetworkInterface()`

也就是说，这里回收的不是“某个 ENI 上的一个辅助 IP”。 而是直接删除整个 Sub-ENI 资源。

这与“1 Sub-ENI = 1 IP”的模型完全一致。

### 4.5 关键代码路径索引表

下表把本报告反复提到的代码入口整理成索引。

| 主题 | 文件 | 关键函数/位置 | 作用 |
|------|------|---------------|------|
| CNI ADD 入口 | `plugins/cilium-cni/cmd/cmd.go` | `Add()`，约 L428 | 接收 CNI ADD，请求本地 agent 分配地址并配置 Pod 网络 |
| CNI 调本地 agent 发 IP | `plugins/cilium-cni/cmd/cmd.go` | `allocateIPsWithCiliumAgent()`，L142 | 通过本地 API 调用 `IPAMAllocate` |
| IPAM 模式分发 | `pkg/ipam/ipam.go` | `ConfigureAllocator()`，`huaweicloud` 在 L116 所在 case | 根据模式选择 allocator |
| CRD allocator 构造 | `pkg/ipam/crd.go` | `newCRDAllocator()`，L687 | 初始化 CRD 型分配器与共享 `nodeStore` |
| CiliumNode 订阅与本地账本 | `pkg/ipam/crd.go` | `newNodeStore()` | 监听本节点 `CiliumNode` 并维护本地视图 |
| IP 分配结果组装 | `pkg/ipam/crd.go` | `buildAllocationResult()`，华为云分支 L796 | 把 `resource=subeni-id` 还原成 MAC 等分配结果 |
| 节点管理器构造 | `pkg/ipam/node_manager.go` | `NewNodeManager()`，L188 | 建立全局节点管理器 |
| 节点管理器启动 | `pkg/ipam/node_manager.go` | `Start()`，L220 | 初始同步并启动后台 Resync |
| 新节点接入 | `pkg/ipam/node_manager.go` | `Upsert()`，L278 | 为每个 `CiliumNode` 创建 `ipam.Node` 与触发器 |
| 节点资源重算 | `pkg/ipam/node.go` | `recalculate()`，L448 | 计算 available/used/needed/excess |
| 节点池维护总入口 | `pkg/ipam/node.go` | `MaintainIPPool()`，L979 | 触发补货或释放 |
| operator 初始化 | `pkg/ipam/allocator/huaweicloud/huaweicloud.go` | `Init()`，L29 | 初始化华为云 client 与配置 |
| operator 启动 | `pkg/ipam/allocator/huaweicloud/huaweicloud.go` | `Start()`，L75 | 创建 `InstancesManager` 与 `NodeManager` |
| 云资源总缓存 | `pkg/huaweicloud/eni/instances.go` | `InstancesManager` | 缓存实例、子网、VPC、安全组、Sub-ENI |
| 全量云同步 | `pkg/huaweicloud/eni/instances.go` | `Resync()`，L74 | 同步 VPC、子网、安全组、实例信息 |
| 单节点 NodeOperations | `pkg/huaweicloud/eni/node.go` | `Node` | 华为云单节点 IPAM 行为实现 |
| 创建 Sub-ENI | `pkg/huaweicloud/eni/node.go` | `CreateInterface()`，L77 | 选子网、选安全组、找父 ENI、批量创建 Sub-ENI |
| 释放 Sub-ENI | `pkg/huaweicloud/eni/node.go` | `ReleaseIPs()`，L249 | 删除对应 Sub-ENI |
| API client 构造 | `pkg/huaweicloud/api/api.go` | `NewClient()`，L50 | 创建 ECS/VPC SDK 客户端 |
| 批量创建 Sub-ENI API | `pkg/huaweicloud/api/api.go` | `BatchCreateSubNetworkInterfaces()`，L120 | 调用华为云 VPC API 批量创子接口 |
| 元数据读取 | `pkg/huaweicloud/metadata/metadata.go` | `GetInstanceID()` 等 | 从实例元数据推导节点基础网络身份 |
| Node 初始身份填充 | `pkg/nodediscovery/nodediscovery.go` | 华为云分支，L592 起 | 写入 `spec.instance-id`、`spec.huaweicloud.*` |

这张表可以作为后续读代码时的快速导航地图。

---

## 第五章：我们的实现

### 5.1 代码架构图

如果从“框架层”和“我们实现层”拆开看，本项目结构大致如下。

```text
+----------------------------------------------------------------------------------+
|                              Cilium 通用框架层                                   |
+----------------------------------------------------------------------------------+
| plugins/cilium-cni/cmd                                                           |
|   - CNI ADD/DEL/CHECK 入口                                                       |
|                                                                                  |
| pkg/ipam/ipam.go                                                                 |
|   - IPAM 模式选择                                                                |
|                                                                                  |
| pkg/ipam/crd.go                                                                  |
|   - CRD allocator                                                                |
|   - CiliumNode 本地账本                                                          |
|                                                                                  |
| pkg/ipam/node_manager.go                                                         |
|   - NodeManager                                                                  |
|                                                                                  |
| pkg/ipam/node.go                                                                 |
|   - 通用节点池维护逻辑                                                           |
+-----------------------------------+----------------------------------------------+
                                    |
                                    | 通过接口扩展
                                    v
+----------------------------------------------------------------------------------+
|                              我们的华为云实现层                                  |
+----------------------------------------------------------------------------------+
| pkg/ipam/allocator/huaweicloud/huaweicloud.go                                    |
|   - operator 侧 allocator provider                                               |
|                                                                                  |
| pkg/huaweicloud/eni/instances.go                                                 |
|   - InstancesManager                                                             |
|   - 云资源缓存与 Resync                                                          |
|                                                                                  |
| pkg/huaweicloud/eni/node.go                                                      |
|   - NodeOperations 实现                                                          |
|   - CreateInterface / ReleaseIPs                                                 |
|                                                                                  |
| pkg/huaweicloud/api/api.go                                                       |
|   - 华为云 ECS / VPC SDK 封装                                                    |
|                                                                                  |
| pkg/huaweicloud/metadata/metadata.go                                             |
|   - ECS 元数据读取                                                               |
|                                                                                  |
| pkg/huaweicloud/eni/types/types.go                                               |
|   - Spec / SubENI / ENIStatus                                                    |
+----------------------------------------------------------------------------------+
```

这个图说明一个重要设计原则。 我们没有重写整套 Cilium IPAM 框架。 我们是把华为云能力“插”进了 Cilium 既有的抽象层。

这样做的优点是。

- 复用成熟的节点池维护逻辑。
- 复用 CRD 账本机制。
- 复用释放握手协议。
- 只把云厂商差异收敛到少数实现点。

### 5.2 接口实现映射

框架扩展点与本项目实现的映射关系如下。

| Cilium 抽象接口 | 我们的实现 | 说明 |
|----------------|-----------|------|
| `AllocationImplementation` | `pkg/huaweicloud/eni/instances.go: InstancesManager` | 集群级实例、子网、VPC、安全组、Sub-ENI 资源缓存与同步 |
| `AllocationImplementation.CreateNode()` | `InstancesManager.CreateNode()` | 为某个 `CiliumNode` 创建华为云 `NodeOperations` |
| `NodeOperations` | `pkg/huaweicloud/eni/node.go: Node` | 单节点维度的补货、释放、状态填充逻辑 |
| `NodeOperations.PopulateStatusFields()` | `Node.PopulateStatusFields()` | 把 Sub-ENI 列表写入 `status.huaweicloud.sub-enis` |
| `NodeOperations.ResyncInterfacesAndIPs()` | `Node.ResyncInterfacesAndIPs()` | 汇总当前节点已存在的 Sub-ENI 与可用 IP |
| `NodeOperations.PrepareIPAllocation()` | `Node.PrepareIPAllocation()` | 计算还可创建多少 Sub-ENI |
| `NodeOperations.CreateInterface()` | `Node.CreateInterface()` | 真正调用华为云 API 批量创建 Sub-ENI |
| `NodeOperations.AllocateIPs()` | `Node.AllocateIPs()` | 在本实现中为空，因为不是“同接口多 IP”模式 |
| `NodeOperations.PrepareIPRelease()` | `Node.PrepareIPRelease()` | 从空闲 Sub-ENI 中挑可释放候选 |
| `NodeOperations.ReleaseIPs()` | `Node.ReleaseIPs()` | 删除对应 Sub-ENI |

其中最值得强调的是这两个映射。

- `AllocationImplementation -> InstancesManager`
- `NodeOperations -> Node`

为什么这么拆很合理？

因为有些信息天然是“全局缓存型”的。 例如所有子网、所有安全组、所有实例资源。 这些适合放在 `InstancesManager`。

而有些动作天然是“单节点决策型”的。 例如当前节点缺多少地址、该选哪个子网、该删哪几个 Sub-ENI。 这些适合放在 `Node`。

这就是典型的“资源目录层 + 节点执行层”的设计。

### 5.3 华为云 API 调用映射表

从 `pkg/huaweicloud/api/api.go` 可以看到，本项目真正依赖的华为云 API 能力并不算多。 但每一项都对应一段明确的控制面职责。

| 本地函数 | 底层 API / 动作 | 用途 |
|----------|------------------|------|
| `NewClient()` | 创建 ECS/VPC SDK Client | 建立访问华为云控制面的基础连接 |
| `GetVPCs()` | 查询 VPC | 建立 VPC 目录缓存 |
| `GetSubnets()` | 查询子网 | 建立可选地址池目录 |
| `GetSecurityGroups()` | 查询安全组 | 支持按显式 ID 或标签解析安全组 |
| `GetInstances()` | 查询 ECS 列表 + 列举 Sub-ENI | 全量同步集群节点对应的云实例状态 |
| `GetInstance()` | 查询单个 ECS | 新发现节点时做单实例同步 |
| `ListSubNetworkInterfaces()` | 查询 Sub-ENI 列表 | 将云上子接口状态映射到本地缓存 |
| `ShowSubNetworkInterface()` | 查询单个 Sub-ENI | 精确读取某个子接口详情 |
| `CreateSubNetworkInterface()` | 创建单个 Sub-ENI | 低频单次创建能力 |
| `BatchCreateSubNetworkInterfaces()` | 批量创建 Sub-ENI | 节点缺货时高效批量补货 |
| `DeleteSubNetworkInterface()` | 删除 Sub-ENI | 回收过量库存 |

元数据侧也有一张对应关系表。

| 元数据函数 | 来源 | 用途 |
|------------|------|------|
| `GetInstanceID()` | EC2 兼容元数据路径 | 获取 ECS 实例 ID |
| `GetInstanceType()` | EC2 兼容元数据路径 | 获取实例规格，用于容量限制 |
| `GetZoneID()` | EC2 兼容元数据路径 | 获取可用区 |
| `GetRegionID()` | OpenStack 元数据 JSON | 由可用区推导 Region |
| `GetVPCID()` | OpenStack 元数据 JSON | 获取实例所在 VPC |

这两张表连起来，就能看出实现的完整依赖面。

- 节点自我识别：靠 metadata。
- 全局资源目录：靠查询型 API。
- 实际补货与回收：靠创建 / 删除型 API。

### 5.4 Sub-ENI 生命周期状态机

为了避免把 Sub-ENI 想成“创建出来就永远存在”的静态资源，最好把它看成一个生命周期对象。

下面给出一个工程化抽象状态机。

```text
          +----------------+
          |   NotExist     |
          +-------+--------+
                  |
                  | Node缺货，operator决定补货
                  v
          +----------------+
          |   Creating     |
          | 调 BatchCreate |
          +-------+--------+
                  |
                  | API成功，云侧返回Sub-ENI
                  v
          +----------------+
          |  Active-Free   |
          | 在pool里可分配  |
          +-------+--------+
                  |
                  | agent分配给Pod
                  v
          +----------------+
          |  Active-Used   |
          | 在used里登记    |
          +-------+--------+
                  |
                  | Pod删除/释放
                  v
          +----------------+
          |  Active-Free   |
          +-------+--------+
                  |
                  | operator判断过量
                  v
          +----------------------+
          | Marked-For-Release   |
          +----------+-----------+
                     |
          +----------+-----------+
          |                      |
          | agent确认可释放      | agent拒绝释放
          v                      v
 +-------------------+   +----------------+
 | Ready-For-Release |   | Do-Not-Release |
 +---------+---------+   +-------+--------+
           |                     |
           | operator删除        | 返回 Active-Free / Active-Used
           v                     v
 +-------------------+   +----------------+
 |     Deleting      |   |   Active-*     |
 +---------+---------+   +----------------+
           |
           | API成功
           v
 +-------------------+
 |      Deleted      |
 +-------------------+
```

在真实代码里，这个状态并不是集中在一个 enum 里定义的。 它分散在几个地方。

- 云侧 Sub-ENI 自身 `State` 字段，例如 `ACTIVE`、`BUILD`、`DOWN`、`ERROR`。
- `CiliumNode.spec.ipam.pool` 中是否存在该 IP。
- `CiliumNode.status.ipam.used` 中是否登记为已用。
- `CiliumNode.status.ipam.release-ips` 中的握手状态。

所以，Sub-ENI 的真正状态不是“看一个字段就知道”。 而是要结合云态、库存态、占用态、释放握手态共同判断。

这也是分布式控制面常见的设计方式。 状态并不总是集中编码。 而是分布在多个账本视角里。

---

## 第六章：数据面—eBPF

### 6.1 eBPF 简介

eBPF 可以简单理解为“运行在内核里的可验证小程序”。 它最初用于包过滤。 但今天已经扩展到网络、可观测性、安全、追踪等很多领域。

对 Cilium 来说，eBPF 的价值主要体现在。

- 在内核态执行网络策略。
- 在内核态做服务负载均衡。
- 在内核态维护连接跟踪状态。
- 在内核态做高性能报文转发与重定向。
- 在内核态采集流量可观测信息。

这和传统依赖 iptables 的方案相比，有几个明显优势。

- 执行路径更短。
- 可编程性更强。
- 状态存储可借助 BPF map 更精细。
- 在大规模规则场景下性能与维护性更优。

但这里一定要分清。 eBPF 不是用来“决定该发哪个 Pod IP”的。 那个是 IPAM 的职责。

eBPF 负责的是： 当一个报文已经有了源身份和目标身份之后，怎样高速、正确、安全地处理它。

### 6.2 数据包路径

下图给出一个简化的数据包路径示意。

```text
                 Pod Namespace
        +--------------------------------+
        |  eth0 (Pod IP / Pod MAC)       |
        +---------------+----------------+
                        |
                        | veth / netkit peer
                        v
Host namespace  +-------+---------------------------------------------+
                | tc ingress eBPF                                     |
                | - endpoint identity lookup                          |
                | - policy check                                      |
                | - service LB / CT                                   |
                +-------+---------------------------------------------+
                        |
                        | 需要本地转发？
              +---------+----------+
              |                    |
              v                    v
   +-------------------+   +------------------------------+
   | 本机其它 endpoint  |   | 发往 VPC / 远端节点 / 外部服务 |
   +-------------------+   +---------------+--------------+
                                           |
                                           | 主机路由 / 邻居解析
                                           v
                                 +---------+---------+
                                 | native device /   |
                                 | parent ENI path   |
                                 +---------+---------+
                                           |
                                           v
                                 +-------------------+
                                 | Huawei VPC fabric |
                                 +-------------------+
```

在华为云 Sub-ENI 模式下，应重点理解两层映射。

第一层，控制面映射。

- Pod IP 映射到某个 `SubENI ID`。
- `SubENI ID` 映射到某个 `MAC / ParentID / SubnetID / SG`。

第二层，数据面执行。

- eBPF 根据 endpoint 身份、策略、服务规则处理报文。
- Linux 网络栈与路由把报文送到正确的宿主设备路径。

也就是说，IPAM 负责“身份分配和资源准备”。 eBPF 负责“身份生效后的报文处理”。

### 6.3 eBPF 与 IPAM 的关系

很多初学者会把 eBPF 和 IPAM 搅在一起。 这是因为二者都会影响“Pod 能不能通信”。

但本质上，它们解决的是两种完全不同的问题。

#### IPAM 解决什么

- 给 Pod 什么 IP。
- 这个 IP 属于哪个资源池。
- 这个 IP 背后对应哪个 Sub-ENI。
- 节点还剩多少可发库存。
- 不够时如何扩容。
- 多了时如何安全回收。

#### eBPF 解决什么

- 这个报文要不要放行。
- 这个 Service 后端该选谁。
- 连接状态是否命中已有 CT 记录。
- 这个流量是否需要做隧道、转发、重定向、策略判断。

二者的边界可以用一句话概括。

- IPAM 决定“你是谁”。
- eBPF 决定“你怎么走”。

二者又不是毫无关系。 它们通过几个关键数据点耦合。

- Pod IP：IPAM 分配，eBPF 使用。
- MAC / 接口信息：IPAM 通过分配结果提供，数据面需要它完成邻接与接口衔接。
- Endpoint 身份：Pod 创建后 agent 会把网络身份与安全身份一起注册给数据面。

所以最准确的理解是。

- IPAM 是数据面的前置条件。
- eBPF 是拿到这些前置条件之后的高性能执行器。

---

## 第七章：总结

### 7.1 全景图

最后用一张大图把全景串起来。

```text
                                    Kubernetes Control Plane
         +----------------------------------------------------------------------------------+
         | API Server / Scheduler / Controller Manager                                      |
         +--------------------------------------+-------------------------------------------+
                                                |
                                                | Pod 被调度到 node-a
                                                v
                                   +------------+------------+
                                   |        kubelet          |
                                   +------------+------------+
                                                |
                                                | CNI ADD
                                                v
                                   +------------+------------+
                                   |       cilium-cni        |
                                   | - 解析网络配置          |
                                   | - 请求本地 agent 发IP   |
                                   | - 配置 Pod netns        |
                                   +------------+------------+
                                                |
                                                | 本地 API
                                                v
                          +---------------------+----------------------+
                          |               cilium-agent                |
                          | - ConfigureAllocator()                    |
                          | - newCRDAllocator()                       |
                          | - 从 CiliumNode.spec.ipam.pool 选 IP      |
                          | - 写 CiliumNode.status.ipam.used          |
                          | - 安装/衔接本地数据面                     |
                          +---------------------+----------------------+
                                                |
                                     读写共享账本 |
                                                v
                          +---------------------+----------------------+
                          |               CiliumNode CRD              |
                          | spec.huaweicloud                           |
                          | spec.ipam.pool                             |
                          | status.ipam.used                           |
                          | status.ipam.release-ips                    |
                          | status.huaweicloud.sub-enis                |
                          +---------------------+----------------------+
                                                ^
                                   watch/update |
                                                |
                          +---------------------+----------------------+
                          |             cilium-operator               |
                          | - AllocatorHuaweiCloud                    |
                          | - InstancesManager                        |
                          | - NodeManager                             |
                          | - 补货 / 回收 / Resync                    |
                          +---------------------+----------------------+
                                                |
                                                | ECS / VPC SDK API
                                                v
         +----------------------------------------------------------------------------------+
         | HuaweiCloud Control Plane                                                        |
         | - VPC                                                                            |
         | - Subnet                                                                         |
         | - Security Group                                                                 |
         | - ECS                                                                            |
         | - Parent ENI / Sub-ENI                                                           |
         +--------------------------------------+-------------------------------------------+
                                                |
                                                | 真实网络资源承载
                                                v
                              +-----------------+------------------+
                              |   Parent ENI + VLAN Trunking       |
                              |   Sub-ENI(1 IP + 1 MAC + 1 SG)     |
                              +-----------------+------------------+
                                                |
                                                | 报文进出
                                                v
                              +-----------------+------------------+
                              |   eBPF datapath / Linux routing    |
                              |   policy / CT / LB / forwarding    |
                              +------------------------------------+
```

如果把这张图压缩成一句话。

就是：

`operator 负责把云上的 Sub-ENI 预热成节点库存，agent 负责把库存快速发给 Pod，eBPF 负责让拿到身份的流量高效跑起来。`

### 7.2 关键术语表

下面给出一个面向初学者的术语速查表。

#### Pod

Kubernetes 中最小部署单元。 一个 Pod 内的容器共享网络命名空间。

#### Pod IP

Pod 的独立网络地址。 Kubernetes 网络模型要求 Pod 之间可以直接基于 IP 通信。

#### Node

集群中的工作节点。 在云上通常对应一台 ECS / VM 实例。

#### kubelet

运行在每个节点上的 Kubernetes 组件。 负责创建 Pod、调用容器运行时、间接触发 CNI。

#### CNI

Container Network Interface。 一个容器网络插件规范，而不是单一实现。

#### cilium-cni

Cilium 的 CNI 插件入口。 处理 CNI ADD/DEL/CHECK 请求。

#### cilium-agent

运行在每个节点上的 Cilium 核心 agent。 负责本地 IPAM、endpoint 管理和数据面编排。

#### cilium-operator

集群级控制器。 负责跨节点资源协调、云 API 对接、地址池维护。

#### IPAM

IP Address Management。 管理地址分配、回收、库存与同步。

#### allocator

地址分配器。 在 Cilium 中是一个按模式切换的抽象实现。

#### CRD

Custom Resource Definition。 Kubernetes 可扩展资源类型机制。

#### CiliumNode

Cilium 自定义节点资源。 承载节点网络库存与状态账本。

#### spec.ipam.pool

`CiliumNode` 中“可分配地址池”的字段。 可理解为节点本地库存。

#### status.ipam.used

`CiliumNode` 中“已被 Pod 使用”的地址表。

#### release-ips

地址释放握手状态字段。 用于 operator 和 agent 之间做安全回收确认。

#### watermark

水位。 表示节点希望维持的最小可用地址库存目标。

#### pre-allocate

预分配水位。 表示希望节点始终保留多少可立即分配的地址。

#### max-above-watermark

高于水位的最大冗余库存。 用于限制一次性过度补货。

#### VPC

Virtual Private Cloud。 云上的逻辑私有网络边界。

#### Subnet

子网。 VPC 内更细粒度的地址段切分。

#### Route Table

路由表。 定义报文去不同网段时的下一跳或目标路径。

#### Security Group

安全组。 云上的状态防火墙策略集合。

#### ENI

Elastic Network Interface。 云主机上的逻辑网卡资源。

#### Parent ENI

承载 Sub-ENI 的父接口。

#### Sub-ENI

华为云子弹性网卡。 在本项目里可视作 Pod 级网络身份资源。

#### VLAN Trunking

通过 trunk 链路承载多个 VLAN 的机制。 在这里用于在父接口之上承载多个逻辑子接口。

#### 802.1Q

VLAN 打标标准。 用于区分不同逻辑网络流量。

#### MAC

二层链路地址。 Sub-ENI 和 Pod 网络身份映射中非常重要。

#### Native Routing

原生路由模式。 流量尽量依赖底层网络原生转发，而不是额外 overlay 隧道。

#### Overlay

覆盖网络。 通过隧道在底层网络之上再构建一个虚拟网络平面。

#### veth

虚拟以太网对。 一端在宿主机，一端在 Pod netns，常用于容器接入。

#### netns

Linux network namespace。 网络命名空间。 Pod 网络通常隔离在独立 netns 中。

#### eBPF

可在内核中运行的可验证程序机制。 用于高性能网络策略、负载均衡、观测等。

#### BPF map

eBPF 程序共享状态的键值存储结构。

#### CT

Connection Tracking。 连接跟踪。

#### LB

Load Balancing。 负载均衡。

#### Endpoint

Cilium 中通常指一个被管理的网络终端对象。 Pod 往往对应一个 endpoint。

#### Resync

重新同步。 控制器定期把本地缓存与外部真实状态对齐。

#### InstancesManager

本项目里华为云实现的全局资源缓存管理器。 负责同步实例、VPC、子网、安全组、Sub-ENI。

#### NodeManager

Cilium 通用的节点池维护器。 根据节点水位决定补货或回收。

#### NodeOperations

单节点 IPAM 操作接口。 华为云实现由 `pkg/huaweicloud/eni/node.go` 提供。

#### AllocationImplementation

更高层的集群资源实现接口。 华为云实现由 `InstancesManager` 提供。

#### Metadata Service

云主机实例元数据服务。 用于发现实例 ID、规格、AZ、VPC 等信息。

#### AK/SK

Access Key / Secret Key。 访问云 API 的鉴权凭据。

#### Project ID

华为云 API 调用中常用的项目级标识。

#### AZ

Availability Zone。 可用区。

#### Region

区域。 通常由多个可用区组成。

#### Pool Quota

某个资源池当前可用地址数量。 在这里通常与子网余量相关。

#### Interface Slot

可再附着接口的剩余槽位。 在 Sub-ENI 模式中体现为还能再创建多少个子接口。

#### Hot Plug

热插拔。 节点运行过程中动态增加网络接口能力。

#### Eventually Consistent

最终一致。 云 API 的视图更新可能存在短暂延迟。 这也是为什么补货和回收都要容忍重试和同步滞后。

#### Fast Path

快路径。 本地 agent 从现成库存分配地址给 Pod。

#### Slow Path

慢路径。 operator 调用云 API 增减 Sub-ENI 资源。

### 7.3 进一步阅读链接

以下资料适合继续深入。

- Cilium 官方文档：https://docs.cilium.io/
- Cilium IPAM 文档：https://docs.cilium.io/en/stable/network/concepts/ipam/
- Cilium eBPF 与架构介绍：https://docs.cilium.io/en/stable/overview/intro/
- Cilium Kubernetes 网络概念：https://docs.cilium.io/en/stable/network/kubernetes/
- CNI 规范仓库：https://github.com/containernetworking/cni
- Kubernetes Pod 网络模型：https://kubernetes.io/docs/concepts/cluster-administration/networking/
- Kubernetes CNI 网络模型说明：https://kubernetes.io/docs/concepts/extend-kubernetes/compute-storage-net/network-plugins/
- eBPF.io：https://ebpf.io/
- Linux Network Namespaces 简介：https://man7.org/linux/man-pages/man7/network_namespaces.7.html
- 华为云 VPC 文档：https://support.huaweicloud.com/vpc/
- 华为云弹性网卡文档：https://support.huaweicloud.com/eni/
- 华为云子网与安全组文档：https://support.huaweicloud.com/usermanual-vpc/

如果继续阅读本仓库代码，推荐顺序如下。

1. 先看 `plugins/cilium-cni/cmd/cmd.go`，理解 Pod 请求入口。
2. 再看 `pkg/ipam/ipam.go` 与 `pkg/ipam/crd.go`，理解 agent 如何把 `CiliumNode` 当库存账本。
3. 然后看 `pkg/ipam/node_manager.go` 与 `pkg/ipam/node.go`，理解 operator 的通用池维护逻辑。
4. 最后看 `pkg/huaweicloud/eni/instances.go`、`pkg/huaweicloud/eni/node.go`、`pkg/huaweicloud/api/api.go`，理解华为云特定实现。

至此，整个链路就会非常清楚。

- Kubernetes 负责提出“我要创建 Pod”。
- CNI 负责把请求接进来。
- agent 负责从本地库存快速发放网络身份。
- operator 负责让这个库存持续充足。
- 华为云 Sub-ENI 负责提供 Pod 级原生网络载体。
- eBPF 负责让这些身份对应的流量高效、安全地运行。

这就是本项目的全貌。
