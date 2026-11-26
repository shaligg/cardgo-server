# 后端技术架构设计（卡牌休闲 MVP）

## -1. 文档定位

本文档是卡牌休闲游戏 MVP 的后端技术架构细节文档。

本文档负责说明：

- 网络层、协议层、会话层、鉴权与断线重连。
- dispatcher、goroutine 并发模型、背压、限流和慢客户端治理。
- 本机运行态、Redis、DB、Repository 和一致性策略。
- A 类数据事务、普通请求近期防重复、强幂等业务边界、资产流水和经济日志。
- MVP 业务服务接口、op_code、时序图和压测验收。

文档关系：

- [architecture_v2.md](/Users/bigfish/Project/go_orm_1/architecture_v2.md)：项目级后端架构总览。
- [backend_technical_architecture.md](/Users/bigfish/Project/go_orm_1/backend_technical_architecture.md)：后端技术架构细节，也就是本文档。
- [architecture_v2_task_breakdown.md](/Users/bigfish/Project/go_orm_1/architecture_v2_task_breakdown.md)：基础架构与 Prototype 主链路落地记录。

## 0. 本期范围引用（MVP）
本文档不维护玩法数量、关卡数量、卡牌数量、设施数量等产品范围细节。

权威来源：

- Prototype/MVP 功能范围、数量和出口标准，见 [docs/design/mvp_scope.md](/Users/bigfish/Project/go_orm_1/docs/design/mvp_scope.md)。
- 各玩法细节，见 `docs/` 下对应系统设计文档。
- 后端模块、目录、协议、接口、数据表和压测细节，维护在本文档。

后端本期关注点：

1. 登录发票、WS 首帧验票、会话建立、单点踢线。
2. 玩家初始化、核心读写链路、A 类数据事务与请求重试保护。
3. 资产、背包、卡牌、卡组、订单/关卡、局内逻辑、工坊等 MVP 主链路的后端承载。
4. `Service -> Repository -> Model -> DB` 数据访问链路。
5. 连接上限、限流、背压、慢客户端治理、监控与压测验收。
6. `globalcore/globalserver` 只建立代码边界，完整公共玩法业务以后续范围文档为准。

## 1. 文档目标
- 给出单个 GameServer 节点可落地、可水平增加多个节点的游戏服架构方案。
- 目标承载：每个 GameServer 稳定 `2000` 在线，登录模块始终通过共享节点注册表分配节点。
- 约束：LoginServer 始终独立部署，一个登录入口供一个或多个 GameServer 共享。
- 方法：先模块化单体，后续按瓶颈平滑拆分。
- 实现策略：LoginServer 与 GameServer 独立部署；GameServer 业务保持模块化单体。
- 业务目标：支撑卡牌休闲游戏 MVP 主链路，即登录、建号、进入关卡、完成订单、结算奖励、卡牌成长、工坊成长。
- 既有基础架构落地记录见：[architecture_v2_task_breakdown.md](/Users/bigfish/Project/go_orm_1/architecture_v2_task_breakdown.md)

## 2. 架构结论
1. 形态：模块化单体（非微服务），一个 `GameServer` 进程承载实时链路。
2. 职责划分：
- 独立 LoginServer：自建账号登录态、节点分配与入场票；首期契约见 6.0/19.1，已实现，验收记录见账号域任务。
- 游戏服：验票接入、会话管理、卡牌/订单/工坊等实时业务、状态持久化。
3. 设计边界：
- 登录入口独立为 LoginServer；realtime/state/repo 等仍在各 GameServer 内组装。
- 模块之间只走接口与 DTO，不直接引用内部实现，预留远程化替换点。
- 每个 GameServer 进程启动后都把自身节点状态注册到 Redis；独立 LoginServer 不注册为游戏节点。本地配置只有一个节点，不使用另一套静态单节点运行逻辑。
4. 数据访问链路：
- `Service -> Repository -> Model -> DB`
5. 状态分层：
- GameServer 本机内存：在线状态、局内状态、近期请求结果和策划配置
- Redis：节点注册、玩家归属及未来排行榜等跨进程共享数据
- MySQL：玩家资产、成长、结算和流水等持久化权威数据
6. 接入方案：
- MVP 采用“登录服短连接分配真实 GameServer 地址，客户端直连 GameServer”的方案。
- `AccessGateway` 不进入 MVP 主链路，只作为未来统一入口、隐藏源站或安全防护的演进方案。

## 3. 边界定义
1. 账号认证由独立单实例 LoginServer 中的 `account` 模块负责，分配与签票由 `login` 负责；GameServer 不创建 LoginService 或 TicketIssuer。
2. `login` 与 `realtime` 通过接口边界交互，不直接共享内部实现细节。
3. GM 后台为独立系统，不进入实时主链路。
4. 当前阶段不引入策划分服逻辑；只保留性能扩容能力。
5. 好友/聊天/公会基础闭环已在 `globalcore` 落地；互助、公会成长、聊天治理及邮件/排行完整业务后置。
6. Demo 阶段优先“可用闭环”，生产增强项（复杂风控、跨地域容灾）后置。
7. `globalcore` 以同进程公共领域核心存在；`globalserver` 在 MVP 就建立代码边界，但不独立启动、不做网络传输层。

## 4. 总体架构
```text
Client
  -> LoginServer :8080 (独立进程)
      - account service -> 账号 MySQL（注册、认证、会话与退出）
      - login service -> node allocator + ticket issuer（进入与重连）
      - Redis 节点表与最近归属读取（不写玩家归属）
      - login 返回 session_token；enter 返回 server_id + GameServer ws_addr + enter_ticket

 Client
  -> GameServer gateway/ws :8081 (客户端直连，管理 HTTP :8082)
      - auth
      - session
      - dispatcher
      - game services(player/asset/card/deck/order/battle/workshop)
      - globalcore(friend/chat/guild/mail/rank/notice domain core)
      - globalserver(same-process global jobs/service process boundary)
      - state manager
      - repository
      - inproc event bus
  -> Redis
  -> MySQL
```

### 4.1 文字简图（分层）
```text
[Client]
   |
   +--> [LoginServer HTTP] --> [Account Service / 账号 MySQL]
   |                              |
   |                              +-- enter 验证会话 --> [Redis NodeAllocator] --> [TicketIssuer]
   |
   +--> [WebSocket Gateway] --> [Auth] --> [Session]
                                      |
                                      +--> [Redis: node registry/player owner/control notice]
                                      |
                                      +--> [Dispatcher(uid%N)]
                                                |
                                                +--> [Game Services]
                                                |        |
                                                |        +--> [Player/Asset]
                                                |        +--> [Card/Deck]
                                                |        +--> [Order/Battle]
                                                |        +--> [Workshop]
                                                |        +--> [Economy config helpers]
                                                |
                                                +--> [globalcore: Friend/Chat/Guild/Mail/Rank/Notice domain core]
                                                +--> [globalserver: same-process global jobs/service process boundary]
                                                |
                                                +--> [Runtime: BattleSession/CommandCache]
                                                |
                                                +--> [Repository] --> [DB]
```

### 4.2 文字简图（主链路：登录 + 实时）
```text
账号注册（已有账号跳过）与登录:
[Client] -> [LoginServer POST /api/register] -> [AccountService / 账号 MySQL]
         <- [uid]
[Client] -> [LoginServer POST /api/login] -> [AccountService / 账号 MySQL]
         <- [uid, session_token, session_expire_at]

进入与重连发票:
[Client] -> [LoginServer POST /api/enter + Bearer session_token] -> [AccountService 验证并续期]
         -> [LoginService] -> [Redis NodeAllocator] -> [TicketIssuer]
         <- [GameServer ws_addr, server_id, enter_ticket]

建连鉴权:
[Client] -> [GameServer WS /ws] -> [auth_req(ticket)] -> [Gateway] -> [AuthVerifier]
         -> [NonceStore(consume once)] -> [PreparePlayer(DB)] -> [Session.Bind] -> [Redis Owner.Claim]
         <- [auth_ack(uid, session_id)]

业务写入:
[Client] -> [biz_req(op_code, req_id, payload)] -> [Gateway(limit/validate)]
         -> [Dispatcher(uid%N + recent result cache)] -> [GameService(player/card/order/workshop)]
         -> [Repository] -> [DB(tx + asset_log)]
         -> [update online state]
         <- [biz_ack(result)]
```

### 4.3 接入方案选择
MVP 明确采用方案 1。

```text
方案 1：登录服分配真实 GameServer 地址，客户端直连

Client -> LoginServer /api/enter（会话认证）-> LoginService/NodeAllocator
       <- server_id + GameServer ws_addr + enter_ticket
Client -> GameServer gateway/ws
```

选择原因：

- 单 GameServer 目标约 `2000` 在线，总在线 `2 万`、约 `15` 个 GameServer 的规模下，不需要额外引入长连接代理层。
- 登录服只处理登录和重连短请求，游戏消息不经过登录服。
- GameServer 内部 `gateway/ws` 直接负责 WS 接入、验票、心跳、限流、背压和协议编解码。
- 链路短、延迟低、排障简单，最适合 MVP 快速闭环。

未来可演进但不进入 MVP：

```text
方案 2：AccessGateway 连接透传/代理模型

Client -> AccessGateway -> GameServer gateway/ws
```

- `1` 个玩家通常对应 `1` 条 `Client -> AccessGateway` 连接和 `1` 条 `AccessGateway -> GameServer` 后端连接。
- GameServer 业务层基本不变，主要改登录返回地址、节点路由、真实 IP 传递、监控与运维。
- 适合需要统一入口、隐藏 GameServer 地址、入口安全防护或源站保护时引入。

```text
方案 3：AccessGateway 连接复用/多路复用模型

Client -> AccessGateway ==少量内网复用连接==> GameServer
```

- 性能上限更高，但复杂度最高。
- GameServer 需要处理虚拟连接、conn_id/uid 路由、断线通知、背压传播和消息顺序。
- 不适合 MVP，也不作为当前 `2 万` 在线目标的默认方案。

方案演进规则：

1. MVP 固定使用方案 1。
2. 方案 1 切换到方案 2 时，GameServer 业务模块原则上不改；只调整接入层、登录返回地址、节点路由和运维监控。
3. 方案 3 只有在总在线规模、统一入口复杂度或内网连接管理压力明显超过方案 2 能力后再评估。

说明：
1. 第一张图看层次与边界，第二张图看请求流向。
2. LoginServer 与 GameServer 分开组装进程资源，共用稳定票据和 Redis 节点契约。
3. 主读写链路保持 `Service -> Repository -> DB`；热点优化由对应业务模块按实测结果增加专用内存结构。

## 5. 核心模块职责
### 5.1 account 与 login（独立 LoginServer）
- `platform/account` 负责自建账号、设备游客、游客绑定用户名密码、稳定 UID、账号状态及会话签发/闲置续期/退出。外部平台认证及解绑后续接入，当前不暴露对应接口。
- `platform/login` 只接收账号域验证后的 UID，读取 Redis 节点/最近归属，复用分配器和签票器。
- LoginServer 独立持有账号 MySQL 与 Redis 连接，HTTP 协议见 19.1；不创建游戏玩家或写玩家归属。
- GameServer 仅验入场票，成功后按原流程初始化玩家、绑定会话和认领归属；不访问账号表。

### 5.1.1 HTTP 边界
- GameServer 不通过 HTTP 承载玩家玩法请求。
- LoginServer HTTP 负责账号注册/认证/退出、进入签票和基础健康检查；`login` 返回账号会话，`enter` 验证会话后分配并签票。GameServer 管理 HTTP 负责健康、指标、drain 和管理接口，不暴露账号 API。
- 玩家玩法主链路统一走 `gateway/ws`，后续如切 TCP Socket，也应复用同一套业务分发入口。
- 禁止新增 `/api/player/*` 这类玩家直连 HTTP 玩法接口；需要调试时优先走 WS debug op_code 或受控 GM/管理接口。

### 5.2 gateway/ws
- WebSocket 连接管理
- 协议编解码
- 心跳保活
- 限流、背压、慢客户端治理
- 连接生命周期事件上报

### 5.3 auth
- 校验登录模块签发 `enter_ticket`
- 校验项：签名、过期时间、目标 server_id、nonce 一次性
- 验票通过后允许创建会话

### 5.4 session
- `uid -> conn/session` 绑定
- 单点登录踢旧连接
- 重连恢复会话上下文
- 断线回收

### 5.5 domain 与 gameplay（本地业务模块）

`domain` 是可被多个玩法复用的基础业务能力：

- 当前子域：`player`、`asset`、`inventory`。
- 负责玩家资料、统一资产变更、背包道具等稳定业务规则。
- 可以被 Handler、`gameplay` 和同进程 `globalserver` 调用，但不能反向依赖具体玩法。

`gameplay` 是具体玩法或系统编排：

- 当前子域：`card`、`battle`、`workshop`；后续活动按需增加子目录。
- 负责玩法状态、规则判定和跨领域调用编排，可以调用一个或多个 `domain` Service。
- 简单资料、资产或背包协议可以由 Handler 直接调用 `domain`，不强制增加空的玩法层。

共同约束：

- 通过领域 `Repository` 访问持久化数据；只有存在多实现、跨模块复用或测试替换需求时才抽接口。
- 不直接触碰 Redis/SQL 细节。
- 不承载好友、聊天、公会、邮件、排行榜等跨玩家公共域完整逻辑。

### 5.5.1 globalcore 与 globalserver
- 目标：收敛跨玩家公共域逻辑，避免散落在各业务模块。
- 子域：`Friend`、`Chat`、`Guild`、`Mail`、`Rank`、`Notice`。

公共能力在代码目录上拆成两类：

| 类型 | 说明 | 当前是否做 |
|---|---|---|
| `globalcore` 公共领域核心 | 跨玩家公共领域的接口、DTO、核心规则、Local 实现和 RemoteClient；可被 GameServer 与 GlobalServer 复用 | MVP 使用 |
| `globalserver` 公共服编排模块 | 周期结算、批处理、跨服聚合、独立公共服进程入口与 Job 编排 | MVP 写代码边界，同进程直调 |

`globalcore` 规则：

- 定位：公共领域核心，不等同于 GameServer 专用 client。
- 内容：接口、DTO、幂等键规则、公共领域纯规则、Local 实现、RemoteClient。
- 适合：请求期公共数据读写，例如提交排行榜分数、查询公会信息、发送频道消息。
- 也适合：可被本地和远端共同复用的公共规则，例如排行奖励分段、奖励生成、聊天消息校验、公会权限规则。
- 当前部署：MVP 与 GameServer 同进程；未来可被独立 GlobalServer 进程复用。
- 演进：GameServer 侧可把 `LocalService` 替换为 `RemoteClient`，但 `globalcore` 中的接口、DTO 和核心规则保持稳定。

`globalserver` 规则：

- 当前部署：MVP 不独立启动，不提供 RPC/HTTP 等数据传输层。
- 当前用途：从 MVP 开始建立代码边界，承载未来独立公共服进程或全局 job 的编排逻辑。
- 适合：排行榜赛季结算、公会赛季结算、批量邮件、跨服聚合、全局定时任务。
- 调用方式：初版由 GameServer、管理入口或测试脚本同进程直接调用。
- 实现方式：调用 `globalcore` 完成公共领域计算，自己负责 job 状态、幂等、重试、落库和批处理流程。
- 演进：后续可增加 `cmd/globalserver` 或独立 job 入口，并补数据传输层。

示例：

```text
gameplay/battle
  -> rank.UpdateScore()

MVP:
  rank = globalcore/rank.LocalRankModule(redis/db)

未来:
  rank = globalcore/rank.RemoteRankClient(rpc/http)

排行榜赛季结算:
  globalserver/rank.SettleSeason()
    -> globalcore/rank.CalcSeasonRewards()
    -> domain/asset.Service.ApplyRewardInTx()
```

请求型公共域从本地调用迁移为远端调用时，统一采用以下边界：

```text
MVP 同进程：
GameServer Handler
  -> globalcore.GuildService（稳定接口）
  -> globalcore.LocalGuildService（唯一业务规则实现）
  -> repo.DBGuildRepository
  -> MySQL / Redis

拆为独立公共服后：
GameServer Handler
  -> globalcore.GuildService（接口不变）
  -> globalcore.RemoteGuildClient（只负责 DTO 编解码、RPC 和错误转换）
  -> RPC
  -> GlobalServer transport adapter（只负责接入和鉴权）
  -> globalcore.LocalGuildService（继续复用同一套业务规则）
  -> repo.DBGuildRepository
  -> MySQL / Redis
```

跨服模块划分规则：

1. `globalcore/<domain>` 保存稳定 Service 接口、请求/返回 DTO、领域错误、核心规则和 LocalService；这些代码不是 GameServer 私有实现，可同时被 GameServer 和未来 GlobalServer 进程复用。
2. `RemoteClient` 只替代调用路径，不实现权限、奖励、状态流转等业务规则；GameServer 的 Handler 仍依赖同一个 Service 接口，因此迁移时不修改协议和 Handler 主流程。
3. 独立公共服的 `transport adapter` 只把 RPC/HTTP/MQ 请求转换为 `globalcore` DTO，再调用 LocalService；不能在 adapter 中复制业务判断。
4. `globalserver/<domain>` 只放周期任务、批量扫描、跨服聚合、失败重试等进程级编排。仅把请求型 Guild/Chat/Rank Service 迁到远端，不代表必须把领域规则移动或复制到 `globalserver/<domain>`。
5. `cmd/globalserver` 和 `internal/app/globalserver` 只负责独立进程入口、配置加载、依赖组装、transport 与生命周期；MVP 阶段没有独立进程时不提前创建。
6. `repo`、`infra`、`gamedata` 是同仓库可复用基础代码。独立进程按自身配置创建 DB/Redis 连接和 Repository 实例，不复制数据访问实现，也不共享进程内对象。
7. `globalcore` 的模块数量不等于进程数量。Guild、Chat、Rank 等可以先共同部署在一个 GlobalServer 进程中，只有出现独立扩容、故障隔离或 SLA 要求时才继续拆成单独服务。

当前公会实现遵循上述规则：`LocalGuildService` 持有创建、申请、审批、退出、会长转让和解散规则，`DBGuildRepository` 只持久化。未来远端化时新增 RemoteClient、公共服接入 adapter 和进程组装，不重写这套公会规则。

判断规则：

1. 公共领域接口、DTO、Local/Remote 适配和可复用公共规则，放 `globalcore`。
2. 周期结算、批处理、跨服聚合、公共服进程入口逻辑，放 `globalserver`。
3. 需要跨多个 GameServer 实时统一状态时，`globalcore` 可替换为 remote client。
4. domain/gameplay 模块不直接操作 globalcore 的内部 DB 表、Redis key、ZSET 或内存结构。
5. GameServer 主链路不依赖独立 `globalserver` 进程启动；MVP 可同进程调用其代码。
6. 发奖执行仍通过 `domain/asset` 的接口完成，`globalcore/globalserver` 不直接改玩家资产表和在线内存。

### 5.5.2 可迁移代码边界与反过度拆分原则
不是所有业务都需要按远程服务形态设计。MVP 的目标是快速形成可运行 Demo，同时保留未来必要的拆分空间。

需要或未来可能迁移到 `globalserver` 的代码，应按接口化、DTO 化、无 GameServer 私有运行时依赖的方式实现。

明确只适合在 GameServer 本地运行的业务，不强行抽象成 remote client，不额外制造 handler、adapter、transport、DTO 套娃。

执行规则：

- 只有“可迁移模块列表”中的模块，才必须按可远程化边界实现。
- 不在列表中的模块，默认按 GameServer 本地模块简单实现。
- 后续如果某个模块确认要迁移，先更新本文档列表，再调整代码边界。
- 禁止为了统一风格，把所有业务都包装成 `interface + client + adapter + handler`。

可迁移模块列表：

| 模块 | 当前位置 | 未来可能位置 | 实现要求 | MVP 要求 |
|---|---|---|---|---|
| `login` | `internal/platform/login`，由 `app/loginserver` 组装 | 独立单实例 LoginServer | 接口化，ticket/allocator DTO 稳定 | 独立入口已落地，多个 GameServer 共用 |
| `globalcore/rank` | GameServer 同进程 | 独立 RankService 或 GlobalServer 复用 | `RankService` 接口，支持 `LocalRankService` 与 `RemoteRankClient`；排行奖励规则也放这里复用 | 可先本地实现 |
| `globalcore/mail` | GameServer 同进程 | 独立 MailService 或 GlobalServer 复用 | 接口化，发放/领取幂等，附件持久化，批量邮件规则可复用 | 可先占位或简化 |
| `globalcore/chat` | GameServer 同进程 LocalService | 独立 ChatService 或 GlobalServer 复用 | 接口化，不依赖本机连接对象，消息持久化 | 世界/公会发送和历史已实现 |
| `globalcore/guild` | GameServer 同进程 LocalService | 独立 GuildService 或 GlobalServer 复用 | 接口化，公会数据以 DB 为权威，公会权限规则可复用 | 创建、搜索、申请、审批、退出、详情已实现 |
| `globalcore/friend` | GameServer 同进程 LocalService | 独立 FriendService 或 GlobalServer 复用 | 接口化，关系链持久化 | 申请、同意、删除、列表已实现 |
| `globalcore/notice` | GameServer 同进程 | 独立 NoticeService 或 GlobalServer 复用 | 接口化，公告配置/有效期持久化 | MVP 可只占位 |
| `globalserver/rank` | 同进程 job 代码 | 独立 GlobalServer job | 无 GameServer 私有状态依赖，结算幂等 | 写代码边界 |
| `globalserver/mail` | 同进程 job 代码 | 独立 GlobalServer job | 批量发放幂等，可失败重试 | 写代码边界 |
| `globalserver/activity` | 同进程 job 代码 | 独立 GlobalServer job | 活动结算输入显式化，输出持久化 | 按需骨架 |
| `event/outbox` | 同进程重试队列 | MQ/Outbox 消费服务 | 事件契约稳定，消费者幂等 | 可先本地队列 |
| `battle/worker` | GameServer 内函数调用 | 独立 BattleWorker | 仅纯计算可迁移，输入快照、输出结果 | 暂不强制拆 |

说明：

- `battle/worker` 只代表“无状态战斗计算”候选，不包含局内连接、回合状态、推送逻辑。
- `globalcore/*` 的接口、DTO 和核心规则必须按本地/远端复用约束编写，不能拿 `session`、`conn` 或 GameServer 私有运行态。
- `RemoteClient` 不需要在 MVP 立即实现，但接口、DTO、幂等规则要从一开始稳定。
- `LocalService` 和 `RemoteClient` 只能代表调用方式差异，不能各自复制一份业务规则。
- 排行发奖、邮件附件生成、公会赛季奖励等公共规则应沉到 `globalcore/*`，由 `globalserver/*` 编排调用。
- 列表外模块如果只有一个本地调用方、一个本地实现，先不抽远程接口。

所有模块列表：

| 模块 | 归属 | 迁移状态 |
|---|---|---|
| `cmd/gameserver` | 进程入口 | 本地 |
| `cmd/loginserver` | 独立登录进程入口 | 已拆分 |
| `cmd/globalserver` | 未来进程入口 | 迁移白名单 |
| `app` | 启动编排 | 本地 |
| `login` | 登录/分配/发票 | 迁移白名单 |
| `gateway/ws` | WebSocket 接入 | 本地 |
| `auth` | 游戏服验票 | 本地 |
| `session` | 会话管理 | 本地 |
| `dispatcher` | 玩家分片执行 | 本地 |
| `state` | 玩家归属周期核对 | 本地 |
| `domain/player` | 玩家资料 | 本地 |
| `domain/asset` | 资产与资源流水 | 本地 |
| `domain/inventory` | 背包道具 | 本地 |
| `gameplay/card` | 卡牌库存与升级 | 本地 |
| `gameplay/deck` | 卡组编辑 | 本地 |
| `gameplay/order` | 订单玩法 | 本地 |
| `gameplay/battle` | 局内战斗运行时 | 本地 |
| `battle/worker` | 无状态战斗计算 | 迁移白名单 |
| `gameplay/workshop` | 工坊系统 | 本地 |
| `gameplay/economy` | 经济配置与公式 | 本地 |
| `globalcore/rank` | 排行榜接口、Local/Remote 适配、排行核心规则 | 迁移白名单 |
| `globalcore/mail` | 邮件接口、Local/Remote 适配、附件/领取核心规则 | 迁移白名单 |
| `globalcore/chat` | 聊天接口、Local/Remote 适配、消息核心规则 | 迁移白名单 |
| `globalcore/guild` | 公会接口、Local/Remote 适配、公会核心规则 | 迁移白名单 |
| `globalcore/friend` | 好友接口、Local/Remote 适配、关系链核心规则 | 迁移白名单 |
| `globalcore/notice` | 公告接口、Local/Remote 适配、公告核心规则 | 迁移白名单 |
| `globalserver/rank` | 排行榜结算/Job | 迁移白名单 |
| `globalserver/mail` | 批量邮件/补偿 | 迁移白名单 |
| `globalserver/activity` | 活动结算/Job | 迁移白名单 |
| `event/outbox` | 事件可靠性 | 迁移白名单 |
| `repo` | 数据访问 | 本地复用基础代码 |
| `gamedata` | 静态配置 | 本地复用基础代码 |
| `infra` | DB/Redis/日志/配置 | 本地复用基础代码 |

迁移判断维度：

| 类型 | 示例 | 实现要求 |
|---|---|---|
| 跨玩家公共数据 | 排行榜、邮件、公会、好友、聊天、公告 | 通过 `globalcore` 接口访问，内部可先本地实现 |
| 公共领域核心规则 | 排行奖励分段、邮件附件标准化、公会权限规则 | 放 `globalcore`，本地和未来远端共同复用 |
| 周期结算/批处理 | 排行榜赛季结算、批量邮件、活动结算 | 放 `globalserver` 编排，MVP 同进程调用 |
| 需要独立扩容 | 高频聊天、热点排行榜、大规模公会活动 | 预留 remote client 替换点 |
| 需要独立 SLA | 邮件补偿、排行榜发奖、全局活动结算 | 必须有幂等键、任务状态、失败重试 |
| 多 GameServer 共享状态 | 跨服榜、世界频道、全局公告 | 不能依赖本机内存，必须以 DB/Redis 为权威或共享介质 |

不建议迁移：

| 类型 | 示例 | 原因 |
|---|---|---|
| 强依赖连接 | WS 收发、心跳、踢线、慢客户端处理 | 只能在持有连接的 GameServer 内执行 |
| 强依赖在线热状态 | 当前手牌、当前回合、局内订单进度 | 跨进程远程化会增加延迟与一致性成本 |
| 单玩家高频轻逻辑 | 普通背包查询、卡组编辑、本地配置校验 | 远程化收益低，反而增加代码和调用成本 |
| 纯工具/配置逻辑 | 奖励解析、消耗校验、数值公式 | 保持普通包或函数即可，不必服务化 |
| MVP 临时调试能力 | add_gold、consume_gold debug 接口 | 只在测试入口保留，不进入正式拆分边界 |

说明：

- “本地”不代表永远不能调整，而是当前实现不要预先做远程化结构。
- `domain/asset` 可暴露接口给 `globalserver` 发奖使用，但它本身仍是 GameServer 主业务模块。
- `repo/cache/infra/gamedata` 属于可复用基础代码，不归类为可迁移业务模块。
- `globalcore` 可以被 `domain/*`、`gameplay/*`、`globalserver/*` 和未来独立公共服共同引用；但不能反向依赖 `handler`、`gateway/ws`、`session` 或 GameServer 私有运行态。

实现原则：

- 对迁移候选模块，业务方只依赖接口，不直接创建具体实现。
- 对非迁移模块，允许同模块内直接调用清晰的 service/repo，不强制套 remote client 结构。
- 接口边界服务于未来拆分和测试，不作为所有业务代码的默认模板。
- 先用简单结构实现 MVP，只有出现明确边界、共享状态、扩容或 SLA 诉求时再升级抽象。
- 如果一个抽象目前只有一个调用方、一个实现、没有迁移计划，可以先不抽。
- 可复用公共规则优先放 `globalcore/<domain>`；运行时调度、定时任务、批量扫描、失败重试放 `globalserver/<domain>`。

示例：

```text
推荐抽接口:
  gameplay/battle -> globalcore/rank.RankService
  原因: 排行榜未来可能迁移到 globalserver。

不强制抽远程接口:
  gameplay/card -> card.ConfigValidator
  原因: 纯本地配置校验，不需要独立服务。

保持本地内聚:
  gameplay/battle -> battle.Session
  原因: 局内状态依赖本机内存和连接时序。
```

### 5.5.3 globalserver 独立部署约束
`globalserver` 从 MVP 起就按“未来可独立部署”的代码边界设计，但 MVP 阶段不要求真的启动独立进程。

当前阶段：

- `globalserver` 是同仓库、同进程、同部署包内的公共服逻辑模块。
- GameServer、GM/Admin 入口、测试脚本可以通过 Go 接口同进程调用它。
- 不引入 RPC、HTTP、MQ 等传输层，避免 Demo 阶段复杂度过高。
- 不要求 `globalserver` 独立保活、独立扩容、独立告警，但代码要保留这些演进空间。

未来独立部署时：

- 增加 `cmd/globalserver` 启动入口。
- 增加独立配置、日志、监控、健康检查。
- 增加 transport adapter，例如 HTTP/gRPC/MQ/Scheduler。
- GameServer 侧把本地调用替换为 remote client。
- 原有领域接口、请求 DTO、幂等规则保持不变。

允许依赖：

| 依赖 | 说明 |
|---|---|
| `gamedata` | 静态配置、奖励配置、排行榜配置、活动配置 |
| `repo` | 公共域数据库访问，例如 mail、rank、guild、job record |
| `infra/db` | 事务与连接管理 |
| `infra/redis` | 排行榜 ZSET、分布式锁、短期 job 状态 |
| `infra/log` / `infra/metrics` | 日志、指标、告警 |
| `globalcore` 接口 | 可复用公共领域接口与 DTO |
| `domain/asset` 接口 | 仅允许通过接口发奖或生成奖励记录，不能直接改玩家内存态 |

禁止依赖：

| 禁止依赖 | 原因 |
|---|---|
| `gateway/ws` | 独立公共服不应该持有客户端连接 |
| `session.Manager` | 公共服不能依赖玩家当前是否在线 |
| `dispatcher` | 公共服 job 不走玩家分片执行器 |
| GameServer 私有运行态 | 局内状态和连接相关状态不能进入公共服 |
| `gameplay/battle` 局内内存态 | 战斗临时态不能成为公共服结算前置条件 |
| `BizRouter` / `BizHandler` | 协议分发层不能反向进入公共服逻辑 |
| 具体 `conn` / `client` 对象 | 公共服只产出结果，不直接推送连接 |

设计原则：

- `globalserver` 的输入必须是显式参数或 DB/Redis 中可查询的数据，不能读取 GameServer 私有内存。
- `globalserver` 的输出必须是可持久化结果，例如奖励记录、邮件、排行榜快照、结算状态。
- 需要通知在线玩家时，先写持久化结果，再由 GameServer 通过 `globalcore/mail`、push 或登录拉取完成通知。
- 所有可重复触发的结算、批处理、补偿任务必须具备幂等键。
- 任何 globalserver 任务都应支持失败重试，不依赖“只执行一次”的进程假设。

典型例子：

```text
玩家完成活动战斗:
  gameplay/battle.Settle()
    -> globalcore/rank.UpdateScore(board_id, uid, score, req_id)

排行榜赛季结束:
  globalserver/rank.SettleSeason(board_id, season_id, settlement_id)
    -> 读取 Redis ZSET / rank_snapshot
    -> 生成 rank_reward
    -> 写 mail 或 reward record
    -> 标记 rank_settlement done

未来拆分后:
  GameServer
    -> RankClient.UpdateScore()
  GlobalServer
    -> RankService.UpdateScore()
    -> RankSettlementJob.SettleSeason()
```

### 5.5.4 公共域开发检查清单
新增涉及公共域的功能时，先按下面规则归类：

| 问题 | 放置位置 |
|---|---|
| 这是某个玩法自己的规则吗，例如摇骰子如何得分、关卡如何结算？ | `gameplay/<feature>` |
| 这是公共领域接口、DTO、Local/Remote 适配或可复用规则吗？ | `globalcore/<domain>` |
| 这是周期任务、批量扫描、赛季结算、失败重试或跨服聚合编排吗？ | `globalserver/<domain>` |
| 这是统一发奖、扣费和资产流水吗？ | `domain/asset` 接口 |
| 这是 DB 表读写、唯一键、事务内 CRUD 吗？ | `repo` |

强制要求：

1. `globalcore` 不能 import `handler`、`gateway/ws`、`session` 或 GameServer 私有运行态模块。
2. `globalserver` 不能读取 GameServer 私有内存，输入必须来自显式参数、DB 或 Redis。
3. `LocalService` 与 `RemoteClient` 不允许复制两套业务规则；公共规则必须沉到 `globalcore`。
4. 排行榜发奖这类公共规则放 `globalcore/rank`；排行榜赛季扫描、任务状态、重试和落库编排放 `globalserver/rank`。
5. 发奖执行统一走 `domain/asset` 接口，公共域模块不得直接修改玩家资产表或 GameServer 私有运行态。
6. 可迁移接口的请求参数必须是 DTO 或基础类型，不能传 ORM 对象、连接对象、在线内存对象、事务外游离对象或模块内部结构体。
7. DTO 字段必须显式表达业务含义、幂等键和版本信息，不能依赖调用方上下文隐式补齐。
8. 如果某模块不在迁移白名单，默认按本地简单实现，不额外制造 remote/client/adapter。

### 5.5.5 MVP 业务子模块
| 模块 | 类型 | 职责 | 数据写入要求 |
|---|---|---|---|
| `domain/player` | 基础领域 | 建号、基础资料、等级、章节进度 | A 类数据，事务写 |
| `domain/asset` | 基础领域 | 金币、钻石、体力、声望、材料、碎片、发奖扣费、流水 | A 类数据，事务写；入口防重复 |
| `domain/inventory` | 基础领域 | 普通道具、材料、宝箱、消耗券 | A 类数据，事务写；入口防重复 |
| `gameplay/card` | 具体玩法 | 卡牌库存、卡牌升级、卡组编辑与校验 | A 类数据，事务写；入口防重复 |
| `gameplay/battle` | 具体玩法 | 单局状态、出牌、回合推进、局内订单进度 | B 类在线状态，结算转 A 类 |
| `gameplay/workshop` | 具体玩法 | 工坊设施、升级、离线收益、装饰槽位 | A 类数据，事务写；入口防重复 |
| 后续 `gameplay/*` | 具体玩法 | 订单、活动及其他玩法规则 | 按玩法事务边界确定 |

说明：

- `gameplay/battle` 的局内状态优先放内存，局结束后只写结算结果。
- `domain/asset` 是所有资源变化的统一入口，具体玩法不直接改金币、材料、碎片。
- 具体玩法之间可以同进程内直接调用，但接口上保持清晰，便于后续按真实压力拆分计算模块。

### 5.6 state
- 定时触发 Redis 玩家归属核对
- 清理已经迁移或离线归属过期玩家的局内状态和近期请求结果
- Redis 查询失败时保留本机运行态，等待下一周期重试

### 5.7 repository
- `Repository` 是 MySQL 持久化访问层，负责 GORM 查询、事务内 CRUD、批量写、唯一键冲突和数据库模型转换。
- `Repository` 按业务聚合或事务边界组织，不按数据库表机械拆分。一个 `CardRepository` 可以同时访问卡牌和卡组表，一个 `AssetRepository` 可以同时访问玩家基础货币、背包和资产流水表。
- GORM 已经提供通用 CRUD，不再额外实现按表名、字段名动态访问的万能 `GenericRepository`。
- 普通本地模块只有一个数据库实现时可以依赖具体 Repository；存在内存/数据库多实现、Local/Remote 替换或单元测试隔离需求时，再由调用方依赖窄接口。
- `Repository` 只处理持久化语义，不计算玩法奖励、不判断公会权限、不编排发奖，也不生成面向客户端的响应。
- `Repository` 不包含进程内缓存、Redis 缓存或在线玩家生命周期逻辑，不能感知玩家是否在线。
- 数据库具体实现统一使用 `DB<Domain>Repository` 命名，例如 `DBPlayerRepository`、`DBAssetRepository`、`DBCardRepository`；禁止让一个 Repository 实现无关业务域的全部方法。
- 当前实现按聚合拆为玩家资料、资产、卡牌/卡组、关卡进度、工坊、好友、公会和聊天仓储；共享同一个 GORM 连接池不代表共享同一个 Repository 类型。
- `DBAssetRepository` 可以同时访问玩家表中的基础货币、背包表和资产流水表，因为它们共同属于一次资产变更事务；`DBPlayerRepository` 只负责玩家基础资料，不再承载其他领域方法。
- 资产数量合法性、当前余额计算和余额不足判断由 `domain/asset.Service` 负责；`DBAssetRepository` 只在 Service 建立的事务中读取当前资产、保存计算后的余额并写资产流水。
- 初始卡牌等级与数量、默认卡组激活规则和卡牌等级上限由 `gameplay/card.Service` 决定；`DBCardRepository` 只幂等创建或保存 Service 已经计算完成的卡牌与卡组数据。
- 工坊默认等级、默认主题、离线收益计算及是否推进领取时间由 `gameplay/workshop.Service` 决定；`DBWorkshopRepository` 只查询、幂等创建和保存 Service 已经计算完成的工坊数据。
- 公会创建、申请、审批、退出、会长转让和解散规则由 `globalcore.LocalGuildService` 判断并通过 `TxManager` 统一事务；玩家行锁和申请人资料由 Service 调用 `DBPlayerRepository`，解散时由 Service 协调 `DBGuildRepository` 与 `DBChatRepository`，任何 Repository 都不能跨领域直接操作其他模块的数据表。未来拆为远程公会服时，GameServer 只把 `GuildService` 的本地实现替换为 `RemoteGuildClient`，远端继续复用同一套公会规则。
- 好友申请、申请方向、重复关系和状态流转由 `globalcore.LocalFriendService` 判断；目标玩家校验和列表资料补全由 Service 调用 `DBPlayerRepository` 完成，`DBFriendRepository` 只访问好友关系表并提供关系查询、锁行和 CRUD，审批事务由 Service 通过 `TxManager` 管理。
- 开发阶段代码、Model 和建表 SQL 按最终设计保持一致；废弃结构直接移除，不保留旧数据兼容、双读双写、运行时迁移分支或中间模型。
- GameServer 和 LoginServer 启动时都不得创建或修改表结构。开发与测试可显式调用包级 `repo.Migrate` 准备隔离数据库；完整建表 SQL 在首次上线前统一整理并独立执行。

### 5.8 模块专用内存结构
- 当前不提供通用 L1/L2 业务读缓存，也不设置 `CachedRepository` 中间层。
- 在线玩家聚合、排行榜 TopN、匹配池等确有热点时，由对应模块实现有界的专用 Store、Snapshot 或 Index。
- 专用内存结构必须明确权威来源、容量、生命周期和重建方式，不能作为无上限通用 `map` 使用。
- `Store` 统一表示进程内存或 Redis 中的运行状态，不用来命名 MySQL Repository；例如 `OnlinePlayerStore`、`BattleSessionStore`、`PlayerOwnerStore`。
- `Store` 需要持久化数据时可以调用 Repository 加载或写入；Repository 不反向依赖 Store。

### 5.9 infra
- 配置、日志、监控、告警
- 健康检查、优雅关服、运行开关

### 5.10 service ports（拆分预留）
- `LoginPort`：独立 LoginServer 的 HTTP 登录请求入口
- `RealtimePort`：WS 接入入口
- `StatePort`：本机状态恢复与清理入口
- 要求：只有明确可能外部化的边界才强制 `interface + local adapter`
- 说明：普通本地业务模块不为了形式统一而强制增加 adapter
- 演进：未来拆分时在边界外增加 `rpc/http/mq adapter`，不改变业务接口语义

## 6. 关键协议
### 6.0 账号登录态与 GameServer 入场票

支持自建账号与设备游客。账号名去除首尾空格并转为小写，允许 3~64 个 ASCII 字母、数字、下划线和连字符；密码原样处理，长度 12~72 字节，bcrypt cost=10。密码登录不自动注册；不存在、密码错误和非 active 账号统一认证失败。内部 UID 使用服务端 UUID v4，与账号名及设备标识无关。外部平台后续接入，身份表目前只写入 `local`；不实现空验证器或兼容 Demo。

设备与游客规则：

1. 客户端可在注册、登录、进入时提交 `device_id`，标识为 1~128 字节可打印 ASCII，区分大小写、不去空格；客户端应使用带平台/类型前缀的稳定标识。密码/session 认证允许省略，游客注册和设备登录必须提供。
2. `/api/login` 优先验证 Bearer session，其次非空的用户名或密码，最后才使用设备标识。选中的凭证失败直接拒绝，不尝试较弱方式；有效 session 登录复用原 token 并续期，密码/设备登录签发新 token。
3. 所有建号统一由 `/api/register` 完成。仅传设备时，用该值查询 `accounts.guest_device_id`：存在 active 且未绑定的游客则返回原 UID；不存在则创建游客，同时写入 `device_id` 和 `guest_device_id`。非 active 游客拒绝注册，不另建账号。非空 `guest_device_id` 唯一，保证重复及并发注册只产生一个未绑定游客。`/api/login` 不建号；设备登录只查询 `guest_device_id`，找不到或账号非 active/已有正式身份时返回 AUTH_INVALID。
4. `accounts.device_id` 仅记录最近一次成功注册/认证的设备，可重复，不参与身份查找；`guest_device_id` 是游客注册时固定的恢复键，登录和进入不修改它。密码/session 决定 UID，有传设备就更新该账号的 `device_id`，不影响其他账号的游客恢复键。未提供或认证失败不更新设备；不保存设备列表或设备历史。
5. 用户名密码注册不带 session 时创建正式账号，`guest_device_id=NULL`；游客绑定用户名密码仍使用 `/api/register`，必须携带当前有效游客 session。绑定在同一事务写身份、清空原账号的 `guest_device_id` 并记录可选设备，保留 UID、session 哈希和期限，不要求重新登录、不影响当前 WS；已绑定账号不重复绑定。释放恢复键后，同设备可注册下一个游客，新游客未绑定前一直复用它。带 session 却没有用户名密码的注册请求不合法。用户名冲突或写入失败全部回滚。未来任何正式身份绑定都须遵守相同的恢复键释放规则。
6. 设备标识是客户端提供的标识，不是硬件证明；本方案按用户约定允许未绑定游客通过它恢复，不能阻止未绑定游客的设备标识被冒用。它不能绕过正式账号认证，也不使现有 Bearer token 变成硬件绑定凭证。

每个账号只接受一个当前登录会话。正式账号换设备需重新验证账号密码；密码或设备登录成功都会切换当前会话，使原 session_token 失效，包括在同设备再次登录。正常启动和断线重连使用已有 session_token。客户端凭证应保存在本机安全存储，不随账号云同步或设备备份迁移；当前 Bearer 协议不识别硬件身份，复制有效令牌不能被当作换设备识别。两种凭证分工：

- `session_token`：不透明随机令牌，格式 `s.<内部 UID UUID>.<32 随机字节的无填充 base64url>`。客户端持久保存，accounts 只存当前完整令牌的 SHA-256 哈希和到期时间；UID 仅用于查找账号，必须校验完整令牌哈希，不能信任令牌中的 UID；每次进入都查询 MySQL 账号状态。默认闲置 30 天（2592000 秒）过期，无从首次登录起算的绝对期限。
- `enter_ticket`：沿用 6.2 的签名、目标服和一次性消费，默认 60 秒；不透明账号 Token 不能用于 GameServer 鉴权。账号 Token 无签名密钥，不复用票据密钥。

已有有效 session 时，启动或断线重连调用 `/api/enter`。会话续期只由携 session 的 `/api/login` 或 `/api/enter` 触发：在一个 MySQL 事务中锁定账号行，验证当前令牌哈希、到期时间和 active 状态，取得锁后读取当前时间；到达 `expires_at` 即过期，不能自行续期。验证成功将到期时间顺延至当前时间加 30 天（不缩短已有期限）；写入失败整体回滚，不签票。enter 后续分配节点失败不回滚已完成的续期。密码/设备登录签发新会话；register（包括游客绑定）不签发或续期会话。游戏 WS 心跳和业务消息不访问账号库，不续期账号会话。

续期不更换 `session_token`，并发进入和响应丢失后重试均可复用同一令牌。进入成功同时返回新的 `session_expire_at`（Unix 秒）；客户端本地期限仅作提示，以服务端验证为准，不能因网络故障或本地旧期限直接清除令牌。杀端、关闭游戏和设备重启只要本地令牌仍在且未失效，就直接进入；清除数据、主动退出或收到认证失效响应后重新验证身份。

退出通过 Bearer `session_token` 校验当前哈希后，清空 accounts 的 token_hash 与 expires_at；旧令牌退出不会清除新令牌，客户端删除本地令牌。重复退出、未知令牌返回成功，伪造令牌不能撤销他人会话。会话撤销成功后的请求，以及 banned/deleted 账号，不能续期或取得新票；错误、已过期或已撤销令牌不会延长期限。账号状态在 MySQL 维护，不在公开 HTTP 暴露封禁接口。新登录只切换账号会话；新设备连接 GameServer 后按现有规则顶掉旧连接。已签入场票在原 TTL 内仍可使用，存量 WS 不因账号会话变更即时关闭。

账号表只维护当前认证状态，不保存登录历史；过期后直接拒绝会话认证，下次密码或获准的设备登录覆盖当前凭证，无历史会话积累或清理任务。登录历史应通过日志或独立审计表记录，不参与认证；本期不增加历史记录功能。外部平台后续仅接入身份验证入口，验证通过后复用内部 UID 和本节会话规则。

### 6.1 登录接入协议
1. 客户端先通过账号登录取得登录态，再调用进入 API；账号校验成功后调用 `NodeAllocator` 分配目标 GameServer。
2. 进入 API 返回：`uid + session_expire_at + GameServer ws_addr + server_id + enter_ticket + expire_at`。
3. 客户端使用返回的 `ws_addr` 直连目标 GameServer 的 `gateway/ws`。
4. 客户端连接游戏服后首帧必须 `auth(ticket)`。
5. GameServer 校验 `ticket.server_id` 必须等于自身 `server_id`。
6. GameServer 验票成功后调用 `domain/player.Service.EnsureCreated`，显式、幂等地初始化新玩家并读取基础同步数据；初始化失败时拒绝接入，不创建会话或 Redis 玩家归属。
7. 玩家准备完成后，GameServer 才绑定本机会话、认领 Redis 玩家归属并返回包含 `resync` 的 `auth_ok`。
8. 目标 GameServer 达到硬上限时返回 `SERVER_FULL`；客户端携已有 session 重试 `/api/enter`，由节点分配器选择其他可用节点。

当前 MVP 不存在：

- 登录服转发游戏消息。
- AccessGateway 代理游戏长连接。
- GameServer 自己决定玩家应该连接哪个节点。

未来如果引入 AccessGateway，协议语义不变，但登录 API 返回的 `ws_addr` 会从 `GameServer ws_addr` 变成 `AccessGateway ws_addr`，AccessGateway 再根据 `ticket.server_id` 路由到目标 GameServer。

### 6.2 enter_ticket 签名契约
- `uid`
- `server_id`
- `exp`
- `nonce`
- `issuer`
- `sig`

MVP 固定使用 HMAC-SHA256：

1. 票据格式为 `base64url(JSON claims).base64url(HMAC-SHA256)`，签名覆盖完整 claims 编码结果。
2. LoginService 负责签发，GameServer 负责验签；两端从 `GAME_TICKET_SECRET` 读取同一密钥，密钥不得进入客户端或提交到配置文件。
3. 密钥为空、算法不受支持时服务启动失败，禁止退化为无签名票据。
4. GameServer 必须先验证签名和 `issuer`，再检查 `exp`、`server_id`，最后一次性消费 `nonce`。
5. 修改 `uid/server_id/exp/nonce/issuer` 中任一字段都会导致签名验证失败。
6. 正向 auth smoke 不能替代安全验收；至少覆盖错误密钥、字段篡改和 nonce 重放三个失败用例。

### 6.3 错误码建议
- `AUTH_INVALID`
- `AUTH_EXPIRED`
- `AUTH_REPLAY`
- `SERVER_FULL`
- `RATE_LIMITED`
- `INTERNAL_ERROR`

## 7. 核心流程
### 7.1 登录接入流程
1. 新账号先调用 register（用户名密码或仅设备），再调用 login 取得会话；已有账号优先复用 session，其次正式身份登录，最后仅允许设备恢复未绑定游客。游客携有效 session 注册用户名密码即绑定原 UID，原会话继续使用。
2. 客户端调用进入 API，账号域查询会话/账号状态后将可信 UID 交给 login。
3. login 使用现有 Redis `NodeRegistry` 与 `PlayerOwnerStore` 分配目标服并签发票据，不写玩家归属。
4. 客户端直连目标 WS、提交入场票；GameServer 验票后初始化玩家，再绑定会话和归属。
5. 断线后重用进入 API；复用 session_token；会话闲置过期或撤销后重新验证身份。

无可用节点、Redis 故障只影响进入；MySQL 可用且凭证正确时账号登录仍成功。分配继续使用原服优先、负载选择和 GameServer 硬上限兜底，不引入静态节点旁路。

### 7.2 读流程
1. `Service -> Repository.GetX`
2. `Repository` 使用 GORM/Model 查询 DB，并返回业务所需的数据结构。
3. `GetX` 是纯读操作，数据不存在时返回明确错误；禁止用查询方法隐式创建玩家或玩法数据。
4. Repository 可以是具体实现或窄接口，但不能为了单次简单查询机械增加一套接口与适配器。
5. 未来实现 `OnlinePlayerStore` 后，Service 对允许在线驻留的数据先读取 Store；模块未加载时由 Store 的 Loader 调用对应 Repository，加载成功后放入当前玩家聚合。
6. Repository 不读取或更新 `OnlinePlayerStore`，不在线对象仍由业务模块按需查询 DB。
7. 排行榜等公共热点由所属模块直接使用 Redis，并在监控确认瓶颈后增加专用短期快照。

### 7.3 写流程
1. `Service` 完成业务判断，决定本次消耗、奖励和玩法状态变更。
2. 涉及资产、领奖状态、购买次数、成长结果的 A 类写入，必须进入同一事务。
3. 事务内由 `Service` 编排 `Cost/Reward` 写入器与领域 `Repository`；`Repository` 只负责表读写，不反向编排发奖或跨玩法业务。
4. 事务提交成功后返回最新业务结果。
5. 返回客户端。

在线资产写入约束：

- 一个 UID 同时只允许归属一个 GameServer，同一 UID 的普通业务请求由 Dispatcher 串行执行。
- 在线玩家资产必须由归属 GameServer 写入；GlobalServer、GM 和其他节点不能绕过归属节点并发修改在线玩家资产。
- GlobalServer 的奖励通过邮件、待领取记录或明确的交付任务进入玩家主链路，不直接并发更新在线玩家余额。
- 数据库事务用于保证资产、玩法状态和流水共同提交。
- 归属切换时旧节点可能仍有已开始的写事务在执行，新旧节点会对同一 UID 产生短暂重叠。玩家个人数据写事务统一通过 `repo.PlayerTxRunner.Do(ctx, uid, fn)` 进入：事务第一条语句对 `players` 行执行 `SELECT ... FOR UPDATE`，所有遵守该入口的同一 UID 写事务在数据库层串行，不同 UID 不争用这把玩家行锁。
- `fn` 内用于业务判断的数据（领取时间、领奖标记、等级、余额等）必须使用同一个 `tx` 在加锁后读取，不能复用事务外读到的旧值；持锁期间不得调用 Redis、RPC 等外部服务。
- 好友、公会等公共域事务不使用该入口，继续使用通用 `TxManager` 和各自锁策略；需要锁多个玩家时按 UID 排序后逐个 `LockByUID`，保持固定顺序。账号库事务不涉及玩家行，同样使用通用 `TxManager`。
- 行锁防止并发覆盖，不提供请求幂等：已领取标记、首通标记等必须锁后读取并判断；离线收益通过锁后读取、推进领取时间，防止同一时段重复计奖。升级、购买等可重复操作即使串行仍可能执行两次。客户端按 19.3.2 处理重连，不自动重放跨节点的未确认写请求；这不是服务端跨节点幂等保证，业务订单类操作仍需自己的唯一标识和去重规则。

### 7.4 断线流程
1. 连接断开
2. Session 标记离线
3. 原 GameServer 通过 Redis 离线归属 TTL 保留短时重连窗口；这段时间内不主动删除该玩家的 `BattleSession` 和近期请求结果
4. 关键 A 类数据在业务请求事务中已经写入正式表，断线时不再额外刷玩家快照
5. 玩家重连时由 `Login/NodeAllocator` 决定分配到哪个 GameServer
6. GameServer 验票并成功绑定会话后，原子更新 Redis 玩家归属 `uid -> server_id + conn_id`
7. 鉴权基础资料始终从正式玩家表加载；如果 Redis 中的前一归属仍是本节点，可继续使用尚未清理的 `BattleSession` 和近期请求结果
8. 如果前一归属不是本节点或不存在，先删除本机残留的局内状态和近期请求结果，再从 DB 加载长期状态
9. 如果前一归属是其他节点且带有旧 `conn_id`，新节点通过 Redis Pub/Sub 向旧节点发送定向顶号通知；旧节点只关闭 `uid + conn_id` 同时匹配的旧连接。GM 等主动踢人通知使用 UID 目标，不携带也不校验 `conn_id`；全服广播踢人使用 `all` 目标，由所有 GameServer 关闭各自节点的全部当前连接
10. 原 GameServer 仍由 `StateMaintainer` 按 `state.owner_check_interval_sec`（当前默认 `5` 秒）批量核对 Redis 归属；发现玩家已迁移后清理 `BattleSession` 和近期请求结果，并为通知丢失提供兜底
11. Redis 离线归属使用 `120` 秒 TTL 兜底；归属过期后维护循环清理对应局内状态，Redis 查询失败时只记日志，不删除任何本机状态

### 7.4.1 重连分配规则
分配规则属于 `Login/NodeAllocator`，不写死在 GameServer。

推荐规则：

1. 查询 Redis `player_owner:{uid}.server_id`。
2. 如果原 server 健康、未满载、非 drain，优先分配回原 server。
3. 如果原 server 不健康、满载、drain 或策略要求迁移，则分配到新 server。
4. ticket 中写入最终 `server_id`。
5. GameServer 只验证 ticket 是否属于自己，不决定玩家该去哪个服。

当前实现说明：

1. GameServer 节点发现已经使用共享 Redis，不存在静态单节点分配旁路。
2. 多 GameServer 形态只部署一个独立 LoginServer，不设计多个 Login 实例的扩容场景。
3. `PlayerOwnerStore` 使用共享 Redis；Login 只读取最近有效归属，不在签发 ticket 时写入归属。
4. GameServer 首帧鉴权成功并绑定本地会话后才调用 `Claim`，记录“最近成功进入节点”，避免发票成功但连接失败造成假归属。
5. 在线玩家由当前节点按 `5` 秒周期刷新归属 TTL；断线后仅在 `server_id + conn_id` 仍匹配时缩短为 `120` 秒，旧连接回调不能覆盖新连接。
6. 跨节点重复登录使用 Redis Pub/Sub 发送少量控制通知，不通过 Redis 转发玩家业务请求；通知按旧 `conn_id` 精确关闭连接，归属扫描继续承担可靠性兜底。

跨服重连规则：

1. 新 GameServer 从 DB 读取需要恢复的玩家长期数据。
2. 不读取旧 GameServer 内存中的 `BattleSession`。
3. 未结算局内状态视为中断，MVP 可按放弃或失败补偿处理。
4. 新 GameServer 通过 Redis Pub/Sub 通知原节点立即关闭指定旧连接；原节点在下一轮 Redis 归属扫描中清理旧 `BattleSession` 和近期请求结果，TTL 作为最终异常兜底。

### 7.4.2 session_id 与 conn_id 口径
MVP 阶段不强制拆分 `session_id` 和 `conn_id`。

当前定义：

```text
session_id = 本次成功鉴权后创建的连接会话 ID
```

含义：

1. 每次客户端连接 GameServer 并通过 `auth_req(enter_ticket)` 后，GameServer 生成一个新的 UUID。
2. 这个 UUID 对外返回为 `auth_ack.payload.session_id`。
3. 这个 UUID 在 GameServer 内部也可作为当前连接 ID 使用，用于踢旧连接、断线清理和日志追踪。
4. 断线后重新走 LoginService 拿新的 `enter_ticket`，再连接 GameServer，会产生新的 `session_id`。
5. 因此 MVP 中“重连”可以视为“重新创建连接会话”，不是恢复同一个长期 session。

未来如果要支持“短线恢复仍算同一次连续会话”，再拆成：

```text
session_id = 连续游戏会话 ID，短线重连可保持不变
conn_id    = 单条网络连接 ID，每次 WS 连接都会变化
```

在当前阶段，文档和代码都按简化口径处理：

```text
MVP: session_id == 当前连接 ID
```

### 7.5 当前数据持久化原则
1. 鉴权基础资料和普通业务查询读取正式业务表。
2. `BattleSession` 只保存在当前 GameServer 内存；同节点短时重连可继续使用，跨节点重连或进程重启不恢复旧局内状态。
3. 玩家资产、成长和玩法结算必须在对应业务请求事务中直接写入正式表，不能依赖断线刷盘保证正确性。
4. 未结算局内状态属于可丢失临时态；未来确有跨节点恢复需求时，单独评估 Redis 房间态或完整 Actor 快照，不增加不完整的数据库副本。

### 7.6 未来优化：在线玩家聚合（DEFERRED）

项目已进入 Demo 后的线上化优化阶段；`OnlinePlayerStore` 仍只在监控确认重复 DB 查询成为实际瓶颈，并且玩家模块边界基本稳定后启动。

目标不是把 GORM Model 或数据库 Session 直接放进缓存，而是建立独立领域对象：

```text
OnlinePlayerStore
  uid -> OnlinePlayer
           +-- Core        登录时加载
           +-- Inventory   首次使用时加载
           +-- Cards       首次使用时加载
           +-- Workshop    首次使用时加载
           +-- Progress    首次使用时加载
```

加载范围按领域模块在代码中显式登记，不按数据库表自动加载。一个领域模块可以聚合多张表，例如 `Cards` 同时包含玩家卡牌和卡组；新玩法只有明确需要在线驻留时才加入模块清单。

初始模块清单：

| 模块 | 加载时机 | 数据范围 |
|---|---|---|
| `Core` | 登录加载 | 玩家 UID、等级、金币等核心字段 |
| `Inventory` | 首次访问 | 通用可堆叠道具 |
| `Cards` | 首次访问 | 玩家卡牌与卡组 |
| `Workshop` | 首次访问 | 工坊主体、设施和离线奖励状态 |
| `Progress` | 首次访问 | 玩家关卡进度 |

资产流水、聊天记录、好友、公会、排行榜、静态策划配置和 `BattleSession` 不属于玩家聚合；它们继续由各自模块管理。

多节点下的本机内存边界：

1. 多 GameServer 不要求节点完全无状态。GameServer 可以保持“业务有状态”，利用本机内存承载当前归属玩家的运行数据，但节点必须能够被替换，跨节点或重启后可从正式存储重建。
2. 每个节点只保存当前归属且在线或处于短时断线 TTL 内的玩家聚合，不能预加载全部玩家，也不能把公会、全服排行榜、世界活动等跨节点公共数据作为某个节点的私有权威状态。
3. `Core` 登录时加载；背包、卡牌、工坊、活动等较大模块按首次使用懒加载。玩家迁移、离线超过 TTL 或归属校验失败后释放对应聚合，所有内存容器必须有容量或生命周期边界。
4. 正式资产、成长、领奖和订单等数据必须在业务请求内同步写 DB；本机内存用于减少重复读取和承载运行态，不能依赖延迟刷盘保证正确性。可丢失的战斗或房间临时态应明确标注；确需跨节点恢复时使用专用 Redis 状态或完整快照方案。
5. 同一份当前玩家数据只由 `OnlinePlayerStore` 持有，不再同时放入通用 L1 读缓存。其他玩家展示、排行榜等热点查询如确有需要，由对应模块建立有界的专用快照或索引，不预设万能缓存层。
6. 按“单玩家内存 × `max_connections`”核算节点容量，并监控在线聚合数量、单玩家平均内存、节点堆内存和 GC 延迟；当前单节点上限为 2000，不能依赖无上限 `map` 承载历史玩家。

读取规则：

1. 玩家登录时从正式业务表加载 `Core`，放入本节点 `OnlinePlayerStore`。
2. 背包、卡牌、工坊等较大模块按首次访问懒加载；加载后在玩家在线期间直接读内存，不重复查询 DB。
3. 同节点短时重连复用该聚合；跨节点、进程重启或内存失效时重新从正式业务表加载。
4. 玩家离线超过 TTL 后释放整个聚合；再次登录时从正式业务表加载。
5. 每个模块 Loader 通过对应领域 Repository 加载数据；没有独立 Repository 的单表不能通过万能表接口读取，应归入现有业务聚合或增加模块内具体 Repository 方法。

关键写规则：

```text
Dispatcher 按 uid 串行
  -> 从 OnlinePlayer 读取并计算变更
  -> DB 事务执行条件 UPDATE / INSERT + asset_log
  -> DB 提交成功
  -> 更新 OnlinePlayer 内存
  -> 返回 biz_ack
```

1. 金币、重要道具、卡牌升级、领奖状态等 A 类数据仍然每次同步写正式 DB；优化只消除写入前的重复 `SELECT`，不改成内存后刷盘。
2. 数据库提交前不直接修改正式内存对象；先计算变更计划，提交成功后再应用到内存。
3. 数据库提交成功但内存更新异常时，立即删除该玩家聚合，下一次请求从正式表重建。
4. 余额扣减等操作使用条件更新，例如 `UPDATE ... SET gold = gold - ? WHERE uid = ? AND gold >= ?`，并检查影响行数。
5. 多表资产与玩法状态继续处于同一事务，不能因为已有内存态而弱化事务边界。
6. 默认不使用统一异步刷盘；排行榜统计等允许最终一致的数据，由所属模块单独设计异步写入。

实施前必须补齐的安全边界：

1. 同一 UID 同时只能有一个有效写节点；仅靠旧节点每 `5` 秒扫描 Redis 不足以保护内存权威写。
2. 多 GameServer 阶段需要引入可提交校验的 `owner_epoch/fencing token` 或等价机制，阻止旧节点事务在玩家迁移后继续提交。
3. GM、GlobalServer 或其他外部入口修改在线玩家数据时，必须通知所属 GameServer 更新/失效对应内存模块，或统一通过所属节点执行。
4. 所有玩家运行态修改继续由 UID Dispatcher 串行执行；异步回调不得绕过 Dispatcher 直接修改对象。
5. 运行态使用领域结构，不长期持有 GORM Model、`*gorm.DB` 或事务对象。

该优化完成后的预期效果：在线玩家的纯查询和未变化数据只在首次加载时访问 DB；关键资产请求仍有一次同步事务写，但不再为了计算变更额外查询整行数据。

## 8. 并发与执行模型
1. 网络层：每连接独立读写协程
2. 逻辑层：按路由键分片串行（建议 `N=64`）
- 玩家域：`player_id % N`
- 公会域：`guild_id % N`
- 聊天房间域：`channel_id % N`
3. 领域运行态的全局锁只保护索引容器，不能跨数据库事务或外部调用持有；可变局内状态使用玩家级或会话级锁，避免一个玩家阻塞其他分片。
4. 跨域操作（如公会审批后发系统邮件）必须走事件编排，避免直接跨分片锁。
5. 持久化：A 类数据在业务请求事务中直接写入 DB
6. 广播：按房间/频道，避免高频全服广播
7. 队列策略：每连接一个有界 FIFO 队列，队列满即关闭该慢客户端
8. 资源隔离：LoginServer 与 GameServer 分进程部署，HTTP 登录与 WS 业务不共享应用实例或进程内运行态。

### 8.1 BattleSession 索引与生命周期
1. `BattleService` 是应用级共享实例，公共依赖只初始化一次；玩家之间不共享具体局内状态。
2. 当前短关卡规则限定一个 UID 同时最多存在一局，运行态索引固定为 `map[uid]*runtimeSession`。
3. `session_id` 保存在 `runtimeSession` 内，用于确认出牌和结算请求仍属于当前这一局；它不是内存索引 key，也不替代网络重试使用的 `req_id`。
4. 玩家已有未结算关卡时，再次开始关卡返回前置条件错误；相同 `req_id` 的网络重试由 Dispatcher 直接返回首次结果。
5. 玩家结算成功后暂时保留该局结果；开始下一局时以新运行态替换，旧 `session_id` 随即失效，保证每个 UID 最多占用一条记录。
6. 玩家迁移、离线过期或归属失效时，按 UID 直接删除运行态。
7. `BattleService.mu` 的 `RWMutex` 只保护 `uid -> runtimeSession` 索引；`runtimeSession.mu` 只保护单个玩家的局内状态，任何数据库事务或外部调用都不得持有索引锁。

### 8.2 未来事件可靠性机制（DEFERRED）
当前 Demo 没有需要异步跨领域编排的运行链路，因此不创建空 EventBus。出现真实调用方后再按以下契约实现：

1. 事件字段统一：`event_id`、`event_type`、`occur_at`、`trace_id`、`version`
2. 发布顺序：业务事务提交成功后再发布事件，避免事务回滚后脏事件
3. 消费幂等：按 `event_id` 去重，重复投递必须可重放
4. 失败处理：失败进入重试队列；超过阈值进入死信队列（DLQ）并告警
5. 迁移策略：后续拆分服务时切换为 `Outbox + MQ`，不改事件契约

## 9. 运行态与数据分层
### 9.1 GameServer 运行态
- 当前运行态不是玩家业务读缓存，而是连接、战斗、房间等正在执行的临时状态。
- 生命周期通常覆盖玩家在线期间或战斗/房间生命周期，不是单次请求局部变量。
- 当前包括：`SessionManager`、`BattleSession`、`CommandCache` 和静态 `GameData`。
- 权威玩家数据由业务事务直接写 DB。

### 9.2 GameServer 专用内存结构
- 当前不实现通用 L1 读缓存，单个玩家或展示对象按需查询 DB。
- `BattleSession`、`CommandCache` 和 `GameData` 各自维护明确的运行态，不共用万能缓存容器。
- 未来 `OnlinePlayerStore` 只保存当前节点归属玩家的有界工作集，不能与通用读缓存重复保存同一份当前玩家数据。
- 排行榜 TopN 等公共热点只有在监控确认访问瓶颈后，才由所属模块增加短 TTL 快照；完整榜单仍使用 Redis 共享数据。

### 9.3 Redis 共享状态
- 当前保存 GameServer 节点注册和玩家节点归属，不是 DB 业务数据的 L2 缓存。
- 未来排行榜实时分数使用 Redis ZSET；赛季结算、发奖和历史记录写 DB。
- 当前 ticket nonce 和 GameServer 会话仍为进程内实现，后续独立部署需要跨进程共享时再迁移。

### 9.4 DB 持久化数据
- 玩家资产
- 背包
- 成长数据
- 操作日志

### 9.5 使用原则
- 不预设 `L1 -> L2 -> DB` 通用链路，具体模块按数据语义选择本机内存、Redis 或 DB。
- 单对象主键查询默认直接访问 DB；列表查询优先批量 SQL，避免循环逐条查询。
- Redis 共享状态和模块专用快照必须使用业务名称，不能笼统混称为缓存层。
- 专用内存优化必须由指标证明收益，并具备容量上限、TTL 或明确生命周期。

### 9.6 数据一致性分级（必须执行）
- A类（强一致）：玩家资料、资产、背包核心道具、卡牌库存、卡组、工坊设施、关卡结算
- B类（最终一致）：排行榜快照、统计计数
- C类（临时态）：在线状态、心跳、局内战斗上下文、推送游标、临时手牌状态

规则：
1. A类只能走 DB 事务权威写，不允许“仅内存后刷盘”。
2. B类允许异步持久化，但必须带版本号或时间戳做覆盖保护。
3. C类仅保留在内存或 Redis，进程重启可丢弃。

### 9.7 普通写请求的近期防重复

- 所有会修改 A 类数据的 WS 接口必须携带 `req_id`；新请求生成新值，重试复用原值。
- `handler.Dispatcher` 在玩家分片内先按 `uid + req_id` 查询 GameServer 进程内近期结果缓存，命中时直接返回首次成功结果，不再进入 Handler、Service 或 Repository。
- 缓存同时记录 `op_code` 和请求 payload 摘要；同一 `req_id` 被用于不同协议或参数时返回 `REQUEST_ID_CONFLICT`。
- 每个玩家最多保存最近 `10` 条成功结果，单条结果最大 `16KB`，TTL 与 `state.offline_ttl_sec` 一致；失败结果不缓存。
- 同节点重连可继续命中；玩家迁移到其他节点、GameServer 重启或超过 TTL 后允许 miss，MVP 不为普通请求增加 Redis 或永久 DB 幂等记录。
- `req_id` 仍写入资产流水用于审计，但资产 Repository 不负责普通网络重试去重。
- 支付、充值、全局结算、跨服批量发奖等不可接受重复执行的业务，必须使用业务订单号/结算号和数据库唯一约束实现强幂等，不能依赖本机近期缓存。


### 9.8 资源与道具存储路由规则
资源和道具的“业务入口”与“存储位置”分开设计。

核心规则：

1. 玩法 `Service` 决定“能不能执行、扣什么、发什么、更新什么玩法状态”。
2. `AssetService` 只负责按 `cost_list/reward_list` 扣除或发放资产，并在同一事务中写资产流水。
3. `AssetService` 负责对同一批 `cost_list/reward_list` 做通用标准化，例如合并相同 `item_id`；这不属于玩法规则，不应散落在各玩法 `Service` 中。
4. 事务边界由玩法 `Service` 或事务管理器建立；`Repository` 不调用发奖逻辑，不编排跨领域业务。
5. `AssetService` 必须提供事务内入口，例如 `ApplyCostInTx`、`ApplyRewardInTx`，用于和玩法状态更新放进同一事务。
6. 独立补偿、GM 补发、邮件附件等不需要绑定玩法状态的场景，可以使用自带事务的 `Grant/Consume` 便捷入口。
7. `RewardItem` / `CostItem` 统一使用 `item_id + count`，不让业务方直接关心落库位置。
8. `ItemConfig` 是策划静态配置，策划源使用 Excel，程序运行配置使用导出的 JSON，服务端启动时加载到内存。
9. `ItemConfig.storage_type` 决定资源或道具实际写入哪个表。
10. 无论最终写入哪个表，都必须有统一流水，方便按 `item_id` 查询来源和消耗。

存储分类：

| 类型 | 存储位置 | 示例 | 说明 |
|---|---|---|---|
| 高频基础货币 | `players` 或同类玩家基础表字段 | 金币、钻石、体力、声望 | 读取频繁，首页常展示，可以直接放玩家表 |
| 跨系统可堆叠道具 | `player_item(uid, item_id, count)` | 材料、碎片、消耗券、宝箱钥匙 | 通用背包表只存可堆叠道具 |
| 系统专属资源 | 所属系统表字段 | 竞技币、公会贡献、活动币 | 如果只在单一系统内产消，放该系统表 |
| 不可堆叠实例 | 所属系统实例表 | 卡牌、装饰、宠物、装备 | 不进入通用背包表，按系统单独建表 |

`ItemConfig` 示例：

```json
[
  {
    "item_id": 1,
    "key": "gold",
    "name": "金币",
    "item_type": "currency",
    "storage_type": "player_field",
    "storage_key": "gold",
    "system": "base",
    "stackable": true,
    "visible_in_bag": false
  },
  {
    "item_id": 10001,
    "key": "basic_material",
    "name": "基础材料",
    "item_type": "material",
    "storage_type": "inventory_stack",
    "storage_key": "",
    "system": "common",
    "stackable": true,
    "visible_in_bag": true
  },
  {
    "item_id": 20001,
    "key": "bread_maker_card",
    "name": "面包师卡",
    "item_type": "card",
    "storage_type": "card_instance",
    "storage_key": "",
    "system": "card",
    "stackable": false,
    "visible_in_bag": false
  },
  {
    "item_id": 30001,
    "key": "arena_coin",
    "name": "竞技币",
    "item_type": "currency",
    "storage_type": "arena_field",
    "storage_key": "arena_coin",
    "system": "arena",
    "stackable": true,
    "visible_in_bag": false
  }
]
```

路由规则：

```text
RewardItem(item_id=1, count=100)
  -> ItemConfig.storage_type = player_field
  -> 更新 players.gold

RewardItem(item_id=10001, count=5)
  -> ItemConfig.storage_type = inventory_stack
  -> 更新 player_item.count

RewardItem(item_id=20001, count=1)
  -> ItemConfig.storage_type = card_instance
  -> 创建 player_card 实例或增加卡牌系统拥有记录

RewardItem(item_id=30001, count=20)
  -> ItemConfig.storage_type = arena_field
  -> 更新 player_arena.arena_coin
```

不可堆叠道具规则：

- 通用 `player_item` 不存不可堆叠道具。
- 不可堆叠道具由所属系统单独建表，表内 `id` 为玩家拥有的实例流水号。
- 表内配置 ID 使用 `card_id`、`decoration_id`、`pet_id` 等系统语义字段，对应策划 `item_id`。
- 实例表按实际玩法保存 `level`、`exp`、`star`、`status`、`extra_json` 等字段。
- 统一日志中同时记录 `item_id`，必要时记录 `instance_id`，方便追踪来源。

示例：

```text
player_card
- id              # 玩家拥有的卡牌实例或拥有记录 ID
- uid
- card_id         # 策划配置 ID，可与 item_id 建映射
- level
- exp
- star
- created_at
- updated_at

player_decoration
- id
- uid
- decoration_id   # 策划配置 ID，可与 item_id 建映射
- level
- status
- slot_type
- created_at
- updated_at
```

MVP 执行建议：

- 高频基础货币可以继续存玩家表，MVP 不新增独立资产表。
- 通用背包表只实现可堆叠道具。
- 卡牌和工坊装饰由各自系统表管理。
- B1 阶段 `AssetService` 先支持 `player_field`（金币等玩家基础表字段）。
- B2 阶段接入 `inventory_stack`（通用可堆叠背包表）。
- 其他 `storage_type` 可先保留配置和接口边界。

### 9.9 Demo 后续基础设施表结构（暂不启用）

当前 ticket nonce 与连接 Session 都保存在 GameServer 进程内存，玩家跨节点归属保存在 Redis；Demo 不创建 `auth_nonce` 和 `session_index` 数据库表。只有未来明确需要持久化防重放记录或完整 SessionIndex 时，才评审并启用下列结构，不能把它们当作当前运行依赖。

```sql
-- 未来可选：nonce 一次性消费记录
CREATE TABLE IF NOT EXISTS auth_nonce (
  nonce VARCHAR(128) PRIMARY KEY,
  expire_at TIMESTAMP NOT NULL,
  created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- 未来可选：持久化会话索引
CREATE TABLE IF NOT EXISTS session_index (
  uid VARCHAR(64) PRIMARY KEY,
  server_id VARCHAR(64) NOT NULL,
  session_id VARCHAR(128) NOT NULL,
  conn_id VARCHAR(128),
  status TINYINT NOT NULL,
  last_seen_at TIMESTAMP NOT NULL,
  updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
);

-- 事件外发表：后续拆分 MQ 时可直接启用
CREATE TABLE IF NOT EXISTS event_outbox (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  event_id VARCHAR(128) NOT NULL,
  event_type VARCHAR(64) NOT NULL,
  payload_json JSON NOT NULL,
  status TINYINT NOT NULL DEFAULT 0,
  retry_count INT NOT NULL DEFAULT 0,
  created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
  UNIQUE KEY uk_event_id (event_id),
  KEY idx_status_created (status, created_at)
);
```

### 9.10 MVP 玩家数据表清单
MVP 至少需要以下业务表：

| 表 | 模块 | 说明 | 一致性 |
|---|---|---|---|
| `players` | domain/player、domain/asset | `uid`、`nickname`、`avatar_id`、`level`、`gold`、`created_at`、`updated_at`；关卡进度不混入主表 | A |
| `player_item` | inventory | 可堆叠通用道具：材料、碎片、消耗券、宝箱钥匙等 | A |
| `player_card` | card | 卡牌拥有记录或实例：等级、经验、星级、数量等由卡牌系统定义 | A |
| `player_deck` | deck | 卡组方案、卡牌列表 | A |
| `player_level_progress` | order/level | 主线关卡进度、首通状态 | A |
| `player_workshop` | workshop | 工坊基础数据、离线收益结算时间 | A |
| `player_facility` | workshop | 设施等级、解锁状态 | A |
| `player_decoration` | workshop | 装饰拥有记录或实例，不进入通用背包 | A |
| `asset_log` | asset | 资源变动流水 | A |
| `economy_log` | economy | 经济场景流水，可与 asset_log 合并起步 | A |
| `friend_relations` | globalcore/friend | 好友申请和已接受关系，同一玩家对只保存一行 | A |
| `guilds` | globalcore/guild | 公会主体、名称和会长 | A |
| `guild_members` | globalcore/guild | 公会成员和职位，UID 唯一保证一人一会 | A |
| `guild_applications` | globalcore/guild | 待审批入会申请 | A |
| `chat_messages` | globalcore/chat | 世界和公会频道历史消息 | B |

后续占位表：

| 表 | 模块 | MVP 状态 |
|---|---|---|
| `mail` / `mail_attachment` | globalcore/mail | 奖励补发后续实现 |
| `rank_snapshot` | globalcore/rank | 无尽订单排行后续实现 |
| `global_job_record` | globalserver | 全局 job 幂等、状态、重试记录 |
| `rank_settlement` | globalserver/rank | 排行榜赛季结算状态 |
| `rank_reward` | globalserver/rank | 排行榜奖励生成与领取状态 |

### 9.11 globalserver 任务数据表约束
`globalserver` 的任务可能被手动触发、定时触发、失败重试或未来多实例抢占执行，因此必须从 MVP 起就设计幂等表。

建议表：

| 表 | 唯一键 | 说明 |
|---|---|---|
| `global_job_record` | `job_id` | 全局任务执行记录，例如排行榜结算、批量邮件、补偿脚本 |
| `rank_settlement` | `board_id + season_id` | 某排行榜某赛季只能完成一次结算 |
| `rank_reward` | `board_id + season_id + uid` | 某玩家某榜单赛季只能生成一份奖励 |

状态字段建议：

| 字段 | 说明 |
|---|---|
| `status` | `pending/running/done/failed/canceled` |
| `version` | 乐观锁或重试版本 |
| `retry_count` | 失败重试次数 |
| `started_at` | 开始时间 |
| `finished_at` | 完成时间 |
| `error_msg` | 最近一次失败原因，限制长度 |

幂等规则：

1. `settlement_id` 或 `job_id` 由调用方生成，重复请求返回已有执行结果。
2. `rank_reward` 写入必须带唯一键，重复发奖不能产生双倍奖励。
3. 任务执行分为“生成奖励记录”和“玩家领取/邮件发放”两步，避免结算过程直接强依赖在线状态。
4. 玩家登录触发领取时，只读取 `rank_reward` 或 `mail_attachment`，不重新执行排行榜结算。
5. 未来多 `globalserver` 实例时，用 DB 乐观锁或 Redis 短锁抢占任务，但最终正确性依赖 DB 唯一键。

### 9.12 账号域数据（LoginServer）

账号表可与游戏表位于同一 MySQL 实例，连接与权限独立配置。账号 Repository 只读写账号表，GameServer 只访问原有游戏表，不在两进程之间建立事务或外键。

| 表 | 字段与约束 |
|---|---|
| `accounts` | `uid varchar(64)` 主键；`status varchar(16)` 非空，active/banned/deleted；`token_hash char(64)` 非空，未登录/退出为空字符串；`expires_at` 可空；`device_id varbinary(128)` 非空，未记录时为空字符串，可重复；`guest_device_id varbinary(128)` 可空唯一索引，正式账号为 NULL；created_at、updated_at |
| `account_identities` | `provider varchar(32)` 与 `subject varchar(64)` 联合主键；当前 local + 规范化账号名；`uid varchar(64)` 非空索引；`password_hash varchar(128)` 非空；created_at。游客没有正式身份行，任意正式身份都阻止该 UID 的设备登录 |

只保留这两张账号表，不使用独立设备表。注册原子创建账号及身份，唯一键冲突整体回滚。游客查找在事务外读取恢复键，再在事务内按 UID 锁定账号并复核恢复键、状态及身份；找不到时直接插入，由唯一约束处理并发，不对不存在的恢复键执行锁定查询。唯一键冲突或等待期间恢复键被绑定释放时，最多重新读取并重试一次。

密码登录、游客登录、绑定、免密续期、退出共用账号行锁及 TransactionRunner。身份存在性检查使用账号锁取得后的首次普通一致性读，不额外锁身份索引间隙；该事务此前不得建立旧的读取快照，所有身份写入必须先锁定对应账号或在同事务创建账号。设备记录、恢复键释放和会话写入随业务事务提交或回滚。绑定及重复游客注册保留会话；密码/设备登录覆盖当前凭证，并发登录以最后提交为准；续期必须匹配当前哈希，旧令牌不能恢复已覆盖或已清空的状态。

账号两表初始化 SQL 见 [account_schema.sql](scripts/sql/account_schema.sql)，包含可空的 `guest_device_id` 及其唯一索引；非空恢复键不能重复，多个正式账号可同时为 NULL。该脚本仅用于新建两表，已有表须按实际结构独立迁移。

业务启动只连接并探测所需账号表，不执行 DDL。`repo.MigrateAccount` 仅供显式开发/测试入口使用，不加入 GameServer 的 `repo.Migrate`。部署前显式准备账号新增字段及唯一索引；不自动迁移旧设备表数据。真实测试使用独立数据库；其他模块的完整建表 SQL 仍按首次上线前统一整理的约定执行。

## 10. 2000 在线容量设计
1. 硬限制：`max_connections = 2000`
2. 认证前后都检查连接上限
3. 每连接一个独立有界 FIFO 发送队列，玩家之间互不阻塞
4. 当前消息均属于必要响应，队列满说明客户端无法跟上服务端发送速度，直接关闭该连接并由客户端重连
5. MVP 不实现高/中/低多级队列；未来出现允许丢弃的广播或非关键 Push 后，再按真实需求增加独立低优先级队列
6. 单个 GameServer 满载时返回 `SERVER_FULL`；客户端重新请求 LoginService，节点分配器避开已上报满载的节点。
7. 准入控制建议：
- 新连接速率限制（防连接风暴）
- 登录接口限流与接入限流分开配置

## 11. SLO 与监控指标
### 11.1 SLO（建议）
- 认证成功率 > `99.9%`
- 消息处理延迟 P95 < `50ms`
- 掉线重连成功率 > `99%`

### 11.2 指标
- 在线连接数
- 认证失败率
- 发送队列积压
- 慢客户端数量
- 消息处理 P95/P99
- Redis RT/错误率
- DB RT/错误率

## 12. 安全与风控
1. ticket 使用 JWT/HMAC，TTL 建议 `30~120s`
2. 拆分后 nonce 仍在目标 GameServer 进程内一次性消费；票据绑定 server_id，错服验票不会消费正确节点的 nonce，本次不迁移 Redis nonce store
3. 全链路 WSS
4. 统一风控：IP/UID 限流、消息体大小限制、异常行为拦截
5. WebSocket Origin：无 `Origin` 的原生客户端允许连接；浏览器请求必须命中 `ws.allowed_origins`，`*` 只允许本地开发使用
6. 管理接口保护：
- `/admin/*` 和 `/metricsz` 统一使用 `Authorization: Bearer <token>` 校验
- 本地 Demo 可通过配置关闭；staging/prod 必须开启，且 Token 只从环境变量读取
- 开启校验但环境变量为空时，GameServer 必须启动失败，不能退化为公开接口
- 两个进程的 `/healthz` 和 LoginServer 的账号/进入 API 不受管理 Token 影响；账号凭证要求按 19.1 执行
7. Redis 故障策略：
- 启动时 Redis 连接失败，两个进程均启动失败；GameServer 首次节点注册失败也拒绝启动
- 运行中节点列表读取失败时 LoginService 返回错误，不使用静态节点旁路
- 新连接写入玩家归属失败时拒绝建立游戏会话，避免多个节点同时持有有效状态
- 已在线玩家继续服务；归属查询失败时保留连接、局内状态和近期请求结果，不因“查不到”误清理
- 节点心跳失败只记录错误，下一周期继续上报；Redis 恢复后自动重新注册，无需重启 GameServer
- 当前 nonce/session 未使用 Redis，不为尚不存在的远端实现增加熔断或降级代码

## 13. 高可用与扩展准备
1. 支持 `drain` 模式：维护时拒绝新连接，保留存量会话
2. Redis 建议主从或哨兵
3. DB 可逐步演进到主从读写分离
4. 代码层预留接口边界，后续按瓶颈拆服务
5. `Application` 是进程资源所有者：Bootstrap 或 Start 失败必须释放已创建的 MySQL/Redis；正常停服先停止节点注册、网络监听和后台任务，再关闭数据库与 Redis 连接池
6. LoginServer 的 Start 同步绑定 HTTP 端口，失败释放账号 MySQL 与 Redis；Stop 等待 HTTP 请求结束（最多 5 秒），超时关闭连接，再释放账号 MySQL 与 Redis。它不持有 WS，停服不主动断开已进入 GameServer 的玩家

## 14. 里程碑建议
1. M1（1周）：
- 定稿协议、配置项、错误码
- 完成 ticket 验证链路
2. M2（1~2周）：
- 完成 Repository、会话、热状态管理
- 打通断线重连
3. M3（1周）：
- 压测到 2000 在线
- 完成背压、慢客户端策略
4. M4（1周）：
- 监控告警
- 灰度发布
- 故障预案演练

### 14.1 Demo 与生产增强分层
- Demo 必做：
  - 登录发票 + 首帧验票
  - 会话管理 + 单点踢线
  - A 类数据事务写与普通请求近期结果缓存
  - 连接上限、背压、基础监控
- 生产增强（后置）：
  - 更细粒度风控（设备指纹、异常行为模型）
  - 多节点路由与候选节点分配策略
  - 跨机房容灾与更复杂的发布治理

## 15. 验收标准
1. 功能验收
- 登录接入成功率达标
- 断线重连流程可用
- 写路径一致性正确
2. 性能验收
- 2000 在线稳定运行
- 核心延迟指标达标
3. 稳定性验收
- 过载时可控降级
- 节点维护时支持 drain

## 16. 目录结构（落地建议）
本文档中的 `cmd/`、`configs/`、`internal/`、`scripts/`、`docs/` 是当前后端 MVP 的权威目录口径。

重复的根目录 `main.go` 以及早期原型目录 `ws/`、`session/`、`db/`、`redis/`、`config/`、`example/`、`test/`、`gm_backend/` 已于 2026-08-11 清理；历史源码迁移到同级项目 `../go_orm_1_history`，不再属于当前项目代码。

当前项目新增功能必须遵守以下入口：

- 新的 GameServer 入口只放在 `cmd/gameserver`。
- 独立登录入口放在 `cmd/loginserver`，配置与资源组装放在 `internal/app/loginserver`。
- 新的 WS/TCP/KCP 接入只放在 `internal/framework/gateway/*`。
- 新的登录、验票、会话、在线状态只放在 `internal/platform/*`。
- 新的 DB、Redis、日志、监控封装只放在 `internal/infra/*`；业务专用 Store、Snapshot 或 Index 放在所属模块。
- 新的玩家请求协议只放在 `internal/handler` 和 `internal/contract/protocol`。
- 新的基础业务能力放在 `internal/domain/*`，具体玩法放在 `internal/gameplay/*`，跨玩家公共域放在 `internal/globalcore/*` 或 `internal/globalserver/*`。

历史项目只用于查看架构演进，不作为新功能依赖，也不得通过相对路径重新引用回当前项目。

```text
go_game_server/
├── cmd/
│   ├── gameserver/
│   │   └── main.go
│   └── loginserver/
│       └── main.go
├── configs/
│   ├── gameserver.local.yaml
│   ├── gameserver.staging.yaml
│   ├── gameserver.prod.yaml
│   ├── loginserver.local.yaml
│   ├── loginserver.staging.yaml
│   └── loginserver.prod.yaml
├── internal/
│   ├── app/
│   │   ├── loginserver/
│   │   │   ├── bootstrap.go
│   │   │   ├── lifecycle.go
│   │   │   ├── config.go
│   │   │   ├── http.go
│   │   │   └── http_security.go
│   │   └── gameserver/
│   │       ├── bootstrap.go
│   │       ├── lifecycle.go
│   │       ├── config.go
│   │       ├── admin_http.go
│   │       ├── metrics_hooks.go
│   │       └── state_restore.go
│   ├── handler/                    # 游戏业务协议入口，不绑定 WS/TCP
│   │   ├── dispatcher.go           # 业务入口：接收 op_code、分片串行、调用路由
│   │   ├── router.go               # 纯路由表：op_code -> handler
│   │   ├── routes.go               # 统一协议绑定表：集中查看所有协议号对应函数
│   │   ├── player_handler.go       # 玩家协议处理函数
│   │   ├── asset_handler.go        # 资产/背包协议处理函数
│   │   ├── card_handler.go         # 卡牌/卡组协议处理函数
│   │   ├── level_handler.go        # 关卡协议处理函数
│   │   ├── workshop_handler.go     # 工坊协议处理函数
│   │   └── social_handler.go       # 好友、公会、聊天协议处理函数
│   ├── contract/                   # 协议契约，不放框架实现，也不放玩法规则
│   │   └── protocol/
│   │       ├── opcode.go           # 全量 op_code 常量，禁止业务代码写裸数字
│   │       └── request.go          # WS payload 请求 DTO，当前 JSON tag，未来可替换 protobuf DTO
│   ├── framework/                  # 可复用框架代码，禁止 import domain/* 和 gameplay/*
│   │   ├── gateway/
│   │   │   └── ws/
│   │   │       ├── server.go
│   │   │       ├── client.go
│   │   │       ├── codec.go        # EnvelopeCodec，当前 JSON，未来可替换 protobuf/binary
│   │   │       ├── limiter.go
│   │   │       └── heartbeat.go
│   │   ├── dispatcher/
│   │   │   ├── shard_executor.go
│   │   │   └── key_router.go
│   │   └── transport/
│   │       ├── dto/
│   │       └── errors/
│   ├── platform/                   # account/login 由 LoginServer 组装，其余由 GameServer 组装
│   │   ├── account/                 # 自建身份、UID 和设备会话
│   │   │   ├── password.go
│   │   │   ├── service.go
│   │   │   └── session.go
│   │   ├── login/
│   │   │   ├── handler.go
│   │   │   ├── allocator.go
│   │   │   └── ticket_issuer.go
│   │   ├── auth/
│   │   │   ├── ticket_verifier.go
│   │   │   └── nonce_store.go
│   │   ├── session/
│   │   │   └── manager.go
│   │   ├── state/
│   │   │   └── maintainer.go
│   ├── domain/                     # 可复用基础业务能力
│   │   ├── player/
│   │   ├── asset/
│   │   └── inventory/
│   ├── gameplay/                   # 具体玩法与系统编排
│   │   ├── card/                   # 卡牌库存、卡组编辑、卡牌升级
│   │   ├── battle/
│   │   └── workshop/
│   ├── globalcore/
│   │   ├── core.go
│   │   ├── friend_service.go
│   │   ├── chat_service.go
│   │   ├── guild_service.go
│   │   ├── mail_service.go
│   │   ├── rank_service.go
│   │   └── notice_service.go
│   ├── globalserver/
│   │   └── contracts.go            # MVP 先落地公共服接口/DTO，不预创建空实现目录
│   ├── repo/
│   │   ├── model/
│   │   │   ├── account.go
│   │   │   ├── player.go
│   │   │   ├── inventory.go
│   │   │   ├── card.go
│   │   │   ├── level.go
│   │   │   ├── workshop.go
│   │   │   ├── social.go
│   │   │   └── asset_log.go
│   │   ├── account_repo.go
│   │   ├── repository.go
│   │   ├── migration.go
│   │   ├── player_repo.go
│   │   ├── asset_repo.go
│   │   ├── card_repo.go
│   │   ├── level_repo.go
│   │   ├── workshop_repo.go
│   │   ├── friend_repo.go
│   │   ├── guild_repo.go
│   │   ├── chat_repo.go
│   ├── gamedata/
│   │   ├── loader.go
│   │   ├── card_config.go
│   │   ├── order_config.go
│   │   ├── level_config.go
│   │   ├── reward_config.go
│   │   ├── cost_config.go
│   │   └── workshop_config.go
│   ├── infra/
│   │   ├── db/
│   │   ├── redis/
│   │   ├── log/
│   │   └── metrics/
│   ├── pkg/                       # 预留：项目内纯通用工具，有复用需求时再创建
├── scripts/
│   └── loadtest/
│       ├── k6_smoke.js
│       └── k6_2k_online.js
├── docs/
│   ├── README.md
│   ├── design/
│   │   ├── card_casual_game_design.md
│   │   └── mvp_scope.md
│   └── ops/
│       └── runbook.md
├── architecture_v2.md
├── architecture_v2_task_breakdown.md
├── backend_technical_architecture.md
└── Makefile
```

`globalcore` 当前落地规则：

- Friend/Chat/Guild 已在 `internal/globalcore/*_service.go` 中同时承载稳定接口、DTO、公共规则和 LocalService；启动时通过接口注入 Handler。
- Mail/Rank/Notice 当前仍只保留接口与 DTO。
- 不预创建 `friend/chat/guild/mail/rank/notice` 空目录；当某个公共领域真正实现 LocalService、RemoteClient 或可复用规则时，再按领域拆子目录。
- 公告统一使用 `NoticeService`，不再保留旧 `WorldService` 命名。

`globalserver` 当前落地规则：

- MVP 只保留 `internal/globalserver/contracts.go`，承载排行榜结算、批量邮件、通用 Job 等公共服接口契约。
- 不预创建 `rank/mail/activity` 空目录；当对应任务真正实现时，再按领域拆出 `globalserver/rank`、`globalserver/mail`、`globalserver/activity`。
- 不创建 `cmd/globalserver`；只有需要独立公共服进程时，再新增启动入口和 transport adapter。

目录分层规则：

| 层 | 目录 | 允许依赖 | 禁止依赖 |
|---|---|---|---|
| 框架层 | `internal/framework` | 标准库、少量基础第三方库、必要的平台抽象接口 | `internal/domain`、`internal/gameplay`、`internal/globalcore`、具体业务 Service |
| 协议契约层 | `internal/contract` | 标准库 | 具体 Handler、Service、Repo |
| 平台层 | `internal/platform` | `internal/framework`、`internal/infra`；account 可依赖账号 Repository | 具体玩法规则 |
| 应用组装层 | `internal/app/gameserver` | `framework/platform/contract/domain/gameplay/globalcore/globalserver/repo/infra` | 不写核心业务规则 |
| 登录组装层 | `internal/app/loginserver` | `platform/account`、`platform/login`、账号 Repository、MySQL、Redis、日志、标准库 | GameServer、玩法、WS Server |
| 业务层 | `internal/domain`、`internal/gameplay`、`internal/globalcore`、`internal/globalserver` | `contract`、`repo`、`gamedata`、必要的 `platform` 接口 | `framework/gateway/ws` 这类网络接入实现 |
| 数据与基础设施 | `internal/repo`、`internal/gamedata`、`internal/infra` | 标准库、数据库/Redis 驱动 | 具体 WS Handler、Gateway |
| 项目内通用工具 | `internal/pkg` | 标准库、同层更底层 `internal/pkg/*` | `app`、`domain`、`gameplay`、`repo`、`infra`、`platform`、`framework` |

核心原则：

1. `framework` 是可复用框架代码，不能 import `domain/*` 或 `gameplay/*`。
2. `domain` 是可复用基础业务能力，不能反向依赖 `gameplay`；`gameplay` 可以调用 `domain` 完成具体玩法编排。
3. `domain` 和 `gameplay` 都不能直接依赖 WS 连接、客户端连接对象或网络包。
4. `app` 是胶水层，负责把框架入口、协议 Handler、Service、Repo 组装起来。
5. `contract/protocol` 只放协议号和请求 DTO，不放业务规则，也不放框架编解码实现。
6. `internal/pkg` 是预留目录，不预创建空包；只在同类纯工具被两个以上模块复用时再抽出，例如字符串拆解、时间转换、通用权重随机算法。它只能被其他模块引用，不能反向引用业务、框架、平台、仓储或基础设施。

`internal/pkg` 使用规则：

| 可以放 | 不应该放 |
|---|---|
| `randutil.WeightedPick` 这类纯权重算法 | 卡牌抽卡池、关卡订单池、活动掉落池等带业务语义的规则 |
| `timeutil.ParseLocalTime`、`timeutil.IsDST` 这类通用时间工具 | 活动开放时间、赛季结算时间、体力恢复规则 |
| `strutil.SplitAndTrim` 这类字符串工具 | 协议参数校验、配置字段业务含义解析 |

命名规则：

1. 不建 `utils` 大包，按能力拆成 `randutil`、`timeutil`、`strutil` 等小包。
2. 不提前创建空目录；默认先放在实际使用的模块内，出现跨模块复用后再抽到 `internal/pkg`。
3. 工具函数参数和返回值应使用基础类型或泛型，不暴露 `Player`、`Card`、`Order` 等业务类型。
4. 一旦函数需要理解业务含义，就移到对应的 `domain/*`、`gameplay/*` 或 `gamedata/*` 模块。

## 17. 配置契约（双进程）

配置文件为 `configs/gameserver.{local,staging,prod}.yaml` 与 `configs/loginserver.{local,staging,prod}.yaml`。两个进程分别读取进程级 `GAME_CONFIG`，默认使用各自的 local 文件。旧配置文件名和 `api_host/api_port` 不提供兼容入口。

两端必须使用相同的 ticket issuer、算法、密钥，以及同一 Redis 实例、DB、节点和玩家归属 key 前缀。密钥只从环境变量读取。LoginServer 与 GameServer 均严格解析 YAML 并校验运行所需配置；未知字段、关键字段缺失或参数关系无效时启动失败，禁止由进程静默补默认值或自动修正错误配置。

GameServer 本地配置（管理 HTTP 8082，WS 8081）：

```yaml
server:
  node_id: "node-a"
  admin_host: "0.0.0.0"
  admin_port: 8082
  ws_host: "0.0.0.0"
  ws_port: 8081
  advertised_ws_addr: "ws://127.0.0.1:8081/ws"
  max_connections: 2000
  drain_mode: false
  dispatcher_shards: 64

auth:
  issuer: "login-module"
  algorithm: "hmac-sha256"
  secret_env_key: "GAME_TICKET_SECRET"

admin:
  require_auth: false
  token_env_key: "GAME_ADMIN_TOKEN"

ws:
  heartbeat_interval_sec: 30
  pong_wait_sec: 60
  write_wait_sec: 10
  send_queue_size: 256
  biz_min_gap_ms: 5
  max_message_bytes: 65536
  allowed_origins: ["*"]

db:
  dsn_env_key: "GAME_DB_DSN"
  max_open_conns: 20
  max_idle_conns: 10
  conn_max_lifetime_sec: 1800
  conn_max_idle_time_sec: 300

redis:
  addr: "127.0.0.1:6379"
  password_env_key: "GAME_REDIS_PASSWORD"
  db: 0
  node_key_prefix: "game:gameserver"
  player_owner_key_prefix: "game:player_owner"
  node_heartbeat_sec: 5
  node_ttl_sec: 15

state:
  offline_ttl_sec: 120
  owner_check_interval_sec: 5
  owner_ttl_sec: 120

debug:
  enable_ws_debug_ops: true

web_search:
  base_url: "https://zh.wikipedia.org/w/api.php"
  timeout_ms: 2000

gamedata:
  item_config_path: "configs/gamedata/items.json"
  card_config_path: "configs/gamedata/cards.json"
  order_config_path: "configs/gamedata/orders.json"
  level_config_path: "configs/gamedata/levels.json"
  facility_config_path: "configs/gamedata/facilities.json"
```

LoginServer 配置保留原 HTTP、auth（仅入场票）和 Redis 字段，增加：

```yaml
account:
  session_idle_ttl_sec: 2592000
http_security:
  trusted_proxies: []
  requests_per_minute: 120
  max_body_bytes: 4096
db:
  dsn_env_key: "ACCOUNT_DB_DSN"
  max_open_conns: 20
  max_idle_conns: 10
  conn_max_lifetime_sec: 1800
  conn_max_idle_time_sec: 300
```

local/staging/prod 均严格校验；数据库 DSN 必须设置，超时参数追加到驱动配置用于连接/读写超时。未知字段、无效时长、非法代理 CIDR、无效连接池配置拒绝启动。Access TTL 不大于会话 TTL。

公开账号与进入 API 共用按来源 IP 的每分钟固定窗口计数，超限返回 429；单实例内存限流表有容量上限，满载时拒绝新来源，窗口到期清理。客户端正文不接受 `client_ip`；默认使用 RemoteAddr，只有直连对端属于 trusted_proxies 时从右向左剥离可信代理后取 X-Forwarded-For 中的来源。无效代理链拒绝请求。请求体限制适用于全部 API；HTTP 设置读写超时、请求处理超时，响应带 Cache-Control: no-store。

正式入口必须由受信任反向代理提供 HTTPS，客户端 WS 使用 WSS；不将外网直接接入配置为受信任代理。访问日志不记录请求正文、Authorization 或完整 Token。账号数据库使用参数化 SQL 日志，不输出凭证值；公开错误不透传内部错误。

staging/prod 的 Redis、对外 WS 地址、管理鉴权和 Origin 按环境配置。新增 GameServer 使用唯一 node_id、端口与对外地址，LoginServer 无需重启。GameServer 的 nonce TTL 沿用票据 exp，不另设 TTL。

### 17.1 玩法配置边界
MVP 阶段至少需要以下配置：

| 配置 | 说明 | 来源文档 |
|---|---|---|
| `CardConfig` | 卡牌类型、费用、效果、稀有度、升级参数 | `card_system_design.md` |
| `DeckRuleConfig` | 卡组大小、同名卡限制、初始手牌 | `card_system_design.md` |
| `OrderConfig` | 订单需求、奖励、类型、标签 | `order_level_design.md` |
| `LevelConfig` | 关卡目标、回合数、订单池、首通奖励 | `order_level_design.md` |
| `RewardConfig` | 固定奖励、随机奖励、首通奖励 | `inventory_asset_design.md` / `economy_design.md` |
| `CostConfig` | 卡牌升级、工坊升级、订单刷新消耗 | `economy_design.md` |
| `FacilityConfig` | 工坊设施、解锁条件、等级效果 | `workshop_system_design.md` |
| `OfflineRewardConfig` | 离线收益基础产出和上限 | `workshop_system_design.md` |

配置层原则：

1. 业务代码只读取配置，不硬编码卡牌、订单、关卡数值。
2. 配置加载失败时，服务启动失败，禁止带错误配置进入运行。
3. 配置 ID 使用整型或稳定字符串均可，但对外协议中的 `op_code` 使用数字。
4. MVP 可以先使用本地文件，后续再接配置中心。

## 18. 接口契约（核心）
### 18.1 Login（独立进程内的可复用模块）
```go
package login

import (
    "context"
    "time"
)

type LoginResult struct {
	UID         string
	ServerID    string
	WSAddr      string
	EnterTicket string
	ExpireAt    int64
}

type Provider interface {
	Enter(ctx context.Context, uid string, clientIP string) (LoginResult, error)
}

type NodeAllocator interface {
	Allocate(ctx context.Context, uid string, clientIP string) (serverID string, wsAddr string, err error)
}

type NodeInfo struct {
	ServerID  string
	WSAddr    string
	Online    int
	MaxOnline int
	Healthy   bool
	Drain     bool
	Region    string
}

type NodeRegistry interface {
	ListNodes(ctx context.Context) ([]NodeInfo, error)
}

type NodeRegistrar interface {
    UpsertNode(ctx context.Context, node NodeInfo, ttl time.Duration) error
    RemoveNode(ctx context.Context, serverID string) error
}

type PlayerOwnerStore interface {
	Claim(ctx context.Context, uid string, serverID string, connID string, ttl time.Duration) (previousServerID string, err error)
	MarkOffline(ctx context.Context, uid string, serverID string, connID string, ttl time.Duration) error
	GetLastServerID(ctx context.Context, uid string) (serverID string, ok bool, err error)
	GetOwners(ctx context.Context, uids []string) (map[string]PlayerOwner, error)
	RefreshOwned(ctx context.Context, serverID string, uids []string, ttl time.Duration) error
}

type TicketIssuer interface {
	Issue(ctx context.Context, uid string, serverID string) (token string, expireAt int64, err error)
}
```

实现约束：

1. `NodeAllocator` 是登录服务进程内模块，不是独立服务进程。
2. 当前运行链路固定使用 Redis `NodeRegistry`；每个 GameServer 启动后注册自己，按周期上报连接数、容量、健康和 drain 状态，停止时主动注销，异常退出时由 TTL 自动剔除。
3. 本地环境只是 Redis 中只有 `node-a` 一条存活记录，不允许为本地环境切回静态分配器。
4. `node_id` 和 `advertised_ws_addr` 必须在节点间唯一且可被客户端访问；监听地址 `ws_host/ws_port` 与对外地址不能混为一项配置。
5. `PlayerOwnerStore` 使用共享 Redis：`login.Service.Enter` 只调用 `GetLastServerID` 做原节点优先；GameServer 负责 `Claim/MarkOffline/RefreshOwned` 和批量归属核对。
6. 分配策略不能在等负载时固定选择同一个 server_id，必须避免节点心跳间隔内的突发登录惊群。
7. `login.Service.Enter` 只负责已验证 UID 的分配与发票。`account.Service` 提供 Register、Login、Logout、Authenticate，依赖账号 Repository 和 TransactionRunner；携 session 的 Login 和进入前的 Authenticate 共用会话验证与续期，不提供独立 Refresh，不转发游戏消息。

### 18.2 Auth
```go
package auth

import (
	"context"
	"time"
)

type TicketClaims struct {
	UID      string
	ServerID string
	ExpUnix  int64
	Nonce    string
	Issuer   string
}

type TicketVerifier interface {
	Verify(ctx context.Context, token string, expectedServerID string, nowUnix int64) (*TicketClaims, error)
	ConsumeNonceOnce(ctx context.Context, nonce string, ttl time.Duration) error
}
```

### 18.3 Session
```go
package session

import (
	"context"
	"time"
)

type Session struct {
	UID      string
	ConnID   string
	LoginAt  time.Time
	LastSeen time.Time
	ClientIP string
}

type Manager interface {
	Bind(ctx context.Context, s Session) (oldConnID string, err error)
	GetByUID(ctx context.Context, uid string) (Session, bool, error)
	Unbind(ctx context.Context, uid, connID string) error
	Kick(ctx context.Context, uid, reason string) error
}
```

### 18.4 Repository
```go
package repo

import (
	"context"
	"gorm.io/gorm"
)

type Player struct {
	UID      string
	Nickname string
	AvatarID int64
	Level    int
	Gold     int64
}

type PlayerRepository interface {
	GetByUID(ctx context.Context, uid string) (Player, error)
	CreateIfAbsent(ctx context.Context, player Player) (Player, error)
}

type PlayerAssetRepository interface {
	GetPlayerAssetInTx(ctx context.Context, tx *gorm.DB, uid string) (Player, error)
	SaveGoldInTx(ctx context.Context, tx *gorm.DB, uid string, balance int64, itemID int64, delta int64, reason string, reqID string) error
}
```

### 18.5 Domain Service
```go
package service

import (
	"context"
	"github.com/bigfish/go_orm_1/internal/repo"
)

type PlayerService interface {
	EnsureCreated(ctx context.Context, uid string) (repo.Player, error)
	QueryProfile(ctx context.Context, uid string) (repo.Player, error)
	AddGold(ctx context.Context, uid string, delta int64, reqID string) (repo.Player, error)
	ConsumeGold(ctx context.Context, uid string, amount int64, reqID string) (repo.Player, error)
}
```

### 18.5.1 Domain 与 Gameplay Service
```go
package service

import "context"

type AssetService interface {
	Grant(ctx context.Context, uid string, rewards []RewardItem, reason string, reqID string) ([]AssetChangeResult, error)
	Consume(ctx context.Context, uid string, costs []CostItem, reason string, reqID string) ([]AssetChangeResult, error)
	GetAssets(ctx context.Context, uid string) (PlayerAssets, error)
}

type CardService interface {
	GetCards(ctx context.Context, uid string) (PlayerCards, error)
	SaveDeck(ctx context.Context, uid string, deckID int32, name string, cardIDs []int64, reqID string) (PlayerDeck, error)
	UpgradeCard(ctx context.Context, uid string, cardID int64, reqID string) (CardUpgradeResult, error)
}

type LevelService interface {
	StartLevel(ctx context.Context, uid string, levelID int32, reqID string) (LevelSession, error)
	PlayCard(ctx context.Context, uid string, sessionID string, cardID int32, target string, reqID string) (BattleState, error)
	EndTurn(ctx context.Context, uid string, sessionID string, reqID string) (LevelSession, error)
	SettleLevel(ctx context.Context, uid string, sessionID string, reqID string) (LevelSettleResult, error)
}

type WorkshopService interface {
	GetOverview(ctx context.Context, uid string) (WorkshopOverview, error)
	UpgradeFacility(ctx context.Context, uid string, facilityID string, reqID string) (FacilityUpgradeResult, error)
	ClaimOfflineReward(ctx context.Context, uid string, reqID string) (OfflineRewardResult, error)
}

type RewardItem struct {
	ItemID int64
	Count  int64
}

type CostItem struct {
	ItemID int64
	Count  int64
}
```

说明：

1. `PlayerService`、`AssetService` 属于 `domain`，提供可被多个玩法复用的基础业务能力。
2. `CardService`、`LevelService`、`WorkshopService` 属于 `gameplay`，负责具体玩法规则和调用编排。
3. `AssetService` 是资源扣除和发放的统一执行入口。
4. `LevelService.SettleLevel` 生成 `RewardItem`，在结算事务内调用 `AssetService.ApplyRewardInTx`，并同时写关卡进度。
5. `WorkshopService.UpgradeFacility` 生成 `CostItem`，在升级事务内调用 `AssetService.ApplyCostInTx`，并同时写设施等级。
6. 所有写接口必须携带 `reqID`。
7. 上述结构体是接口契约示意，代码实现时可放入各模块自己的 DTO。

### 18.6 可迁移接口 DTO 约束
适用于 `globalcore`、`globalserver`、`RemoteClient`、未来独立服务 adapter 和 `battle/worker` 等可迁移边界。

1. 请求参数必须使用 DTO 或基础类型，DTO 可放在当前领域包、`internal/contract` 或未来公共契约包。
2. DTO 只描述数据，不携带方法依赖、连接句柄、ORM session、事务对象、锁、channel、context 外的运行时引用。
3. DTO 不直接复用 GORM Model；Model 是 DB 映射，DTO 是接口契约，两者职责不同。
4. DTO 必须包含远端执行所需的完整字段，例如 `uid`、`board_id`、`season_id`、`req_id`、`version`、`score`、`reward_items`。
5. DTO 中的 `req_id`、`job_id`、`settlement_id` 等幂等字段必须由调用方显式传入，不能由被调方临时猜测。
6. `LocalService` 和 `RemoteClient` 使用同一套 DTO，迁移时只替换实现，不改调用方参数语义。
7. Handler 层的 WS `payload` DTO 可以和 Service DTO 分开；如果直接复用，必须确保不泄露传输层字段，例如 `op_code`、`session_id`、连接信息。

### 18.7 globalcore（公共领域核心契约）
```go
package globalcore

import "context"

type FriendService interface {
	Apply(ctx context.Context, uid string, targetUID string, reqID string) error
	Approve(ctx context.Context, uid string, targetUID string, reqID string) error
	Remove(ctx context.Context, uid string, targetUID string, reqID string) error
	List(ctx context.Context, uid string, cursor string, limit int) ([]FriendItem, string, error)
}

type GuildService interface {
	Create(ctx context.Context, uid string, name string, reqID string) (GuildInfo, error)
	Search(ctx context.Context, uid string, keyword string, cursor string, limit int) ([]GuildInfo, string, error)
	Get(ctx context.Context, uid string, guildID string) (GuildInfo, error)
	ListApplications(ctx context.Context, operatorUID string, guildID string, cursor string, limit int) ([]GuildApplication, string, error)
	ApplyJoin(ctx context.Context, uid string, guildID string, reqID string) error
	ApproveJoin(ctx context.Context, operatorUID string, guildID string, targetUID string, reqID string) error
	Leave(ctx context.Context, uid string, reqID string) error
}

type ChatService interface {
	SendChannelMsg(ctx context.Context, channel string, uid string, content string, reqID string) (ChatMessage, error)
	PullHistory(ctx context.Context, channel string, uid string, cursor string, limit int) ([]ChatMessage, string, error)
}

type RankService interface {
	UpdateScore(ctx context.Context, boardID string, uid string, score int64, reqID string) error
	GetTopN(ctx context.Context, boardID string, n int) ([]RankItem, error)
}

type MailService interface {
	SendSystemMail(ctx context.Context, uid string, title string, content string, rewards []RewardItem, reqID string) error
	List(ctx context.Context, uid string, cursor string, limit int) ([]MailItem, string, error)
	Claim(ctx context.Context, uid string, mailID string, reqID string) error
}

type NoticeService interface {
	Publish(ctx context.Context, operatorUID string, content string, reqID string) error
	ListActive(ctx context.Context) ([]NoticeItem, error)
}

type FriendItem struct {
	UID      string
	Level    int
	Nickname string
	Status   string
}

type ChatMessage struct {
	MsgID     string
	ChannelID string
	UID       string
	Content   string
	TS        int64
}

type RankItem struct {
	UID   string
	Score int64
	Rank  int
}

type MailItem struct {
	MailID  string
	Title   string
	Content string
	TS      int64
}

type NoticeItem struct {
	NoticeID string
	Content  string
	StartAt  int64
	EndAt    int64
}
```

### 18.8 globalserver（公共服逻辑接口契约）
`globalserver` 接口用于周期结算、批处理、补偿任务与未来独立公共服入口。MVP 阶段可以同进程调用这些接口，未来独立部署时在接口外层增加 transport adapter。

```go
package globalserver

import "context"

// 实际落地时 RewardItem 可抽到 internal/contract 或 internal/common/dto，
// 避免 globalserver 直接依赖 game 具体实现包。
type RewardItem struct {
	Type  string
	ID    string
	Count int64
}

type RankSettlementService interface {
	SettleSeason(ctx context.Context, req SettleRankSeasonRequest) (SettleRankSeasonResult, error)
	GetSettlement(ctx context.Context, boardID string, seasonID string) (RankSettlement, error)
}

type BatchMailService interface {
	SendBatchMail(ctx context.Context, req SendBatchMailRequest) (SendBatchMailResult, error)
}

type GlobalJobService interface {
	StartJob(ctx context.Context, req StartJobRequest) (GlobalJobResult, error)
	GetJob(ctx context.Context, jobID string) (GlobalJobResult, error)
}

type SettleRankSeasonRequest struct {
	BoardID      string
	SeasonID     string
	SettlementID string
	Operator     string
	Reason       string
}

type SettleRankSeasonResult struct {
	SettlementID string
	BoardID      string
	SeasonID     string
	Status       string
	RewardCount  int64
}

type RankSettlement struct {
	BoardID      string
	SeasonID     string
	SettlementID string
	Status       string
	StartedAt    int64
	FinishedAt   int64
}

type SendBatchMailRequest struct {
	JobID   string
	UIDs    []string
	Title   string
	Content string
	Rewards []RewardItem
}

type SendBatchMailResult struct {
	JobID     string
	Status    string
	SentCount int64
}

type StartJobRequest struct {
	JobID   string
	JobType string
	Payload []byte
}

type GlobalJobResult struct {
	JobID      string
	JobType    string
	Status     string
	RetryCount int
	ErrorMsg   string
}
```

约束：

1. 所有写入型接口必须携带 `JobID`、`SettlementID` 或同等幂等键。
2. 接口参数不能包含 `session`、`conn`、`BattleSession` 等 GameServer 私有运行时对象。
3. 返回值只描述任务结果，不直接承诺已推送到客户端。
4. 需要客户端感知时，通过邮件、奖励记录、登录同步、普通业务推送等方式完成。
5. 未来独立部署时，transport 层只做协议转换，不改变接口语义。

## 19. 协议定义（Login API + WebSocket）
### 19.1 Account / Enter API（独立 LoginServer）

所有接口仅支持 POST，JSON 请求严格拒绝未知字段与多份 JSON；错误响应 `{code:"错误码",msg:"公开说明"}`，成功 `{code:0,msg:"ok",data:...}`。session_token 只放在 Authorization，不放 URL 或请求体。GameServer 不暴露这些 API。

| API | 请求 | 成功 data |
|---|---|---|
| `/api/register` | 新账号：`{account,password,device_id?}` 或仅 `{device_id}`；绑定游客：用户名密码 + Bearer session | `{uid}`，不自动登录或创建游戏玩家；已有同设备未绑定游客时复用 UID，否则新建；绑定保留原 UID 和 session 并释放游客恢复键 |
| `/api/login` | `{account?,password?,device_id?}`；可带 Bearer session，优先级见 6.0 | `{uid,session_token,session_expire_at}` |
| `/api/logout` | `{}` + `Authorization: Bearer <session_token>` | `{}`；幂等撤销当前设备 |
| `/api/enter` | `{device_id?}` + `Authorization: Bearer <session_token>` | `{uid,session_expire_at,server_id,ws_addr,enter_ticket,expire_at}`，expire_at 为入场票期限；不降级到设备登录 |

本地调用示例（演示凭证只用于本地测试，不把真实 Token 写入 shell 历史）：

```bash
curl -X POST http://127.0.0.1:8080/api/register -H 'Content-Type: application/json' -d '{"account":"demo_user","password":"local-example-password"}'
curl -X POST http://127.0.0.1:8080/api/login -H 'Content-Type: application/json' -d '{"account":"demo_user","password":"local-example-password"}'
# 客户端保存响应中的登录态；以下环境变量由客户端或当前 shell 临时持有。
curl -X POST http://127.0.0.1:8080/api/enter -H 'Content-Type: application/json' -H "Authorization: Bearer ${SESSION_TOKEN}" -d '{}'
```

`/api/refresh`、`/api/reconnect`、第三方平台登录和解绑接口不存在（404）。重连调用 enter；登录不选服、不查 Redis 节点、不建号。游客流程为 register `{device_id}` → login `{device_id}` → enter；找不到对应 guest_device_id 时，仅设备 login 返回 AUTH_INVALID。客户端可选择登录原账号，或通过 register `{device_id}` 开始新游客；原账号仍需正式凭证恢复，不把错误密码或失效 session 自动降级为游客注册。

| HTTP / code | 场景与客户端动作 |
|---|---|
| 400 BAD_REQUEST | 非法 JSON、字段或账号/密码格式；修正请求 |
| 401 AUTH_INVALID | 账号不存在、密码错误、非 active 登录、令牌非法、撤销或已被新登录替换；清除本地旧令牌并重新登录 |
| 401 AUTH_EXPIRED | 会话已到闲置期限，期间未通过携 session 的 login/enter 续期；重新验证身份，绑定不延长期限 |
| 409 ACCOUNT_UNAVAILABLE | 注册名不可用；另选账号名，不披露其他账号信息 |
| 413 REQUEST_TOO_LARGE | 请求体超限 |
| 429 RATE_LIMITED | 来源限流或限流表满；按 Retry-After 退避 |
| 503 NO_AVAILABLE_NODE | 进入时无可用节点；保留账号登录态，稍后重试进入 |
| 503 SERVICE_UNAVAILABLE | 账号数据库、Redis 或依赖异常；不签票、不返回内部错误，保留 session_token，稍后重试 |

登录失败响应不区分账号存在与否，缺失身份也执行一次等成本密码比较。所有账号 API 的敏感输入不记录日志。

### 19.2 WebSocket 通用包结构
```json
{
  "seq": 1,
  "type": "auth_req",
  "ts": 1710000000,
  "trace_id": "8f9f91ec94cc4d4e",
  "payload": {}
}
```

### 19.3 消息类型
| type | direction | 说明 |
|---|---|---|
| `auth_req` | C -> S | 首帧鉴权 |
| `auth_ack` | S -> C | 鉴权结果 |
| `heartbeat_req` | C -> S | 心跳 |
| `heartbeat_ack` | S -> C | 心跳应答 |
| `biz_req` | C -> S | 业务请求 |
| `biz_ack` | S -> C | 业务响应 |
| `push` | S -> C | 服务端推送 |
| `error` | S -> C | 错误消息 |
| `kick` | S -> C | 踢线 |
| `server_full` | S -> C | 超限重定向 |

### 19.3.1 业务心跳与连接超时

MVP 只使用协议 Envelope 中的业务心跳，不再额外维护一套 WebSocket Ping/Pong 存活机制：

1. 客户端按约定周期发送 `heartbeat_req`，服务端返回相同 `seq` 的 `heartbeat_ack`。
2. GameServer 在认证成功后设置连接读期限；后续每次成功解析任意合法 Envelope 后重新设置读期限。
3. `heartbeat_req`、`biz_req` 等合法消息都代表连接仍然活跃；玩家持续操作时不依赖额外心跳续期。
4. JSON/Envelope 解析失败、缺少必要字段等非法消息不刷新读期限，避免攻击者用垃圾流量长期占用连接。
5. 连续 `pong_wait_sec` 未收到合法消息时关闭连接，客户端重新向 LoginService 获取 `enter_ticket` 后建立新连接。
6. Gorilla WebSocket 仍按协议自动回复收到的 Ping 控制帧，但底层 Ping/Pong 不刷新业务读期限，也不作为 MVP 存活判断依据。
7. 客户端心跳周期必须明显小于服务端超时，推荐 `20s/60s` 或 `30s/90s`，避免单次心跳丢失触发重连。

心跳验收必须覆盖：

- 持续业务消息超过两倍超时时间，连接保持。
- 无业务但持续业务心跳超过两倍超时时间，连接保持。
- 无合法消息超过超时时间，连接关闭。
- 持续发送非法消息不能阻止连接超时。

### 19.3.2 客户端请求超时、重试与重连策略

本节是客户端接入 GameServer 时必须遵守的建议策略。客户端请求超时与服务端 `pong_wait_sec` 是两套边界：前者负责及时结束 Loading 和恢复连接，后者是 GameServer 清理无效连接的最终兜底。

#### 请求状态与 Loading

1. 客户端发送需要响应的业务请求后立即记录请求标识、发送时间和重试次数，并开始 Loading。
2. `0~3s` 未返回时保持正常 Loading；超过 `3s` 可以提示“网络较慢”。
3. 请求发出后 `10s` 仍未收到对应响应时，结束普通 Loading，并根据这段时间内是否收到过其他合法服务端消息判断后续动作。
4. `heartbeat_ack`、`push`、其他业务响应和合法 `error` 都可以证明连接仍能接收服务端消息；WebSocket 底层控制帧不参与本判断。

#### 单接口超时

请求等待 `10s` 期间收到过其他合法服务端消息时，说明 WebSocket 仍然可用：

1. 只把当前接口判定为超时，不重建连接。
2. 自动重试时必须复用原请求标识，最多自动重试一次。
3. 第二次仍超时则停止自动重试，提示“服务暂时不可用”，避免坏接口触发无限请求。
4. 明确需要较长处理时间的接口应单独配置超时，不得直接套用普通业务的 `10s`。

#### 连接不可确认

请求等待 `10s` 期间没有收到任何合法服务端消息时，客户端进入全局重连流程：

1. 同一客户端同一时刻只能存在一个重连流程，多个请求超时不得分别创建 WebSocket。
2. 关闭或废弃旧 WebSocket，重新向 LoginService 获取 `enter_ticket`，再连接登录服分配的目标 GameServer。
3. 首次重连在 `0~1s` 随机抖动后执行，降低大量客户端同时重连对 LoginService 的冲击。
4. 重连成功后，若仍连到原 GameServer，可对未确认请求按原发送顺序重试一次，并复用原请求标识；原节点 `CommandCache` 命中时返回已处理结果。缓存过期、淘汰或进程重启后可能重新执行，同一 `server_id` 不代表缓存仍在；当前接受这类有限缓存的残余风险，不承诺持久幂等。
5. 重连到其他 GameServer 时，不自动重放未确认的写请求（包括购买、升级、领奖），只重新查询相关状态并刷新界面；纯查询请求可重新发起。旧节点已经开始的事务可能仍会完成，因此“查到状态未变化”不能证明旧请求未执行，“状态已变化”也不能证明特定请求成功。结果仍不确定时按未知结果处理，不根据一次查询自动补发原写请求；玩家后续主动操作是新请求，不视为原请求重试。
6. 同一请求在重连后再次超时，不再触发循环重连，直接结束请求并提示服务暂时不可用。

客户端收到服务端 `kick` 时，停止自动重连，提示被顶号或踢下线，等待玩家主动操作。顶号后旧 session_token 在新密码登录已提交时失效；再次进入收到 `AUTH_INVALID` 后清除旧令牌，重新验证密码。普通 Socket 错误或关闭、设备网络切换、App 回到前台后确认旧连接不可用时，不等待业务请求的 `10s`，进入全局重连流程；连接关闭不能覆盖已经收到的 kick 状态。

#### 重连退避

首次重连可以立即执行；连接建立失败后的重试间隔依次为 `1s`、`2s`、`5s`、`10s`，之后保持最大 `10s`，每次加入少量随机抖动。连接和鉴权成功后重置退避次数。

#### 请求标识与迟到响应

1. 新业务请求必须使用新的请求标识，重试必须复用原请求标识。
2. 当前协议统一使用业务 DTO 中的 `req_id` 作为写请求重试标识，不再增加第二套 `cmd_cache_id`。
3. 客户端只处理同一请求标识的第一次有效结果，重复结果直接忽略。
4. 新连接建立后，旧连接迟到的响应不得改变新会话状态。
5. 支付、充值、跨服批量发奖等强幂等业务仍使用各自业务流水号和数据库唯一约束，不依赖客户端重连策略。

#### 客户端决策简图

```text
发送请求并开始 Loading
        |
        +-- 10s 内收到对应响应 ------> 完成请求
        |
        +-- 10s 超时，但收到过其他消息 -> 接口超时，不重连，最多重试一次
        |
        +-- 10s 超时且没有任何消息 ----> 全局重连
                                             |
                                             +-- 成功，同一节点 -> 原请求标识重试一次
                                             |
                                             +-- 成功，换了节点 -> 查询刷新，不自动重放写请求
                                             |
                                             +-- 失败 -> 1s/2s/5s/10s 退避
```

### 19.4 关键消息样例
#### auth_req
```json
{
  "seq": 1,
  "type": "auth_req",
  "ts": 1710000000,
  "payload": {
    "ticket": "<enter_ticket>"
  }
}
```

#### auth_ack
```json
{
  "seq": 1,
  "type": "auth_ack",
  "ts": 1710000001,
  "payload": {
    "ok": true,
    "uid": "u10001",
    "session_id": "s_abc123"
  }
}
```

#### server_full
```json
{
  "seq": 1,
  "type": "server_full",
  "ts": 1710000001,
  "payload": {
    "code": "SERVER_FULL",
    "retry_after_sec": 3,
    "candidates": []
  }
}
```

#### biz_req（消耗金币）
```json
{
  "seq": 12,
  "type": "biz_req",
  "op_code": 1003,
  "ts": 1710000100,
  "payload": {
    "amount": 50,
    "req_id": "r_3e7312f9"
  }
}
```

#### biz_ack（成功返回）
```json
{
  "seq": 12,
  "type": "biz_ack",
  "op_code": 1003,
  "ts": 1710000101,
  "payload": {
    "ok": true,
    "data": {
      "player": {
        "uid": "u10001",
        "level": 1,
        "gold": 950
      }
    }
  }
}
```

`op_code` 约定（本期）：
| op_code | op_name | 阶段 | 说明 |
|---:|---|---|---|
| 1001 | `player.get_profile` | M1 | 查询玩家资料 |
| 1002 | `player.add_gold` | Debug | 调试加金币，正式业务不直接暴露 |
| 1003 | `player.consume_gold` | Debug | 调试扣金币，正式业务不直接暴露 |
| 1101 | `asset.grant_item` | Debug | 调试发放资产/可堆叠道具，返回 `changes`，正式业务不直接暴露 |
| 1102 | `asset.get_inventory` | M2 | 查询背包 |
| 1103 | `asset.consume_item` | Debug | 调试扣除资产/可堆叠道具，返回 `changes`，正式业务不直接暴露 |
| 1201 | `card.get_cards` | M2 | 查询卡牌库存 |
| 1202 | `card.save_deck` | M2 | 保存卡组 |
| 1203 | `card.upgrade` | M3 | 卡牌升级 |
| 1301 | `level.start` | M1 | 开始关卡 |
| 1302 | `level.play_card` | M1/M2 | 局内出牌 |
| 1303 | `level.settle` | M1 | 结算关卡 |
| 1304 | `level.end_turn` | M1 | 结束当前回合 |
| 1401 | `workshop.get_overview` | M3 | 查询工坊总览 |
| 1402 | `workshop.upgrade_facility` | M3 | 升级设施 |
| 1403 | `workshop.claim_offline_reward` | M3 | 领取离线收益 |
| 1601 | `friend.apply` | Social | 发送好友申请 |
| 1602 | `friend.approve` | Social | 同意好友申请 |
| 1603 | `friend.remove` | Social | 删除好友或申请 |
| 1604 | `friend.list` | Social | 查询好友和申请 |
| 1701 | `guild.create` | Social | 创建公会 |
| 1702 | `guild.search` | Social | 搜索公会 |
| 1703 | `guild.apply_join` | Social | 申请加入公会 |
| 1704 | `guild.approve_join` | Social | 会长审批入会 |
| 1705 | `guild.leave` | Social | 退出公会 |
| 1706 | `guild.get` | Social | 查询公会详情 |
| 1707 | `guild.list_applications` | Social | 会长查询待审批申请 |
| 1801 | `chat.send` | Social | 发送世界或公会消息 |
| 1802 | `chat.history` | Social | 拉取世界或公会历史 |
| 1901 | `debug.reset_player` | Debug | 重置测试玩家 |

协议原则：

1. 客户端只传 Envelope 外层 `op_code`，不再依赖字符串 `op_name`。
2. 服务端内部可以用常量名映射数字，避免业务代码中出现裸数字。
3. Debug 接口只能在本地或测试环境开启，由 `debug.enable_ws_debug_ops` 控制，生产环境默认关闭。
4. 所有 A 类写请求必须携带 `req_id`。
5. `payload` 只放具体业务参数，不再携带 `op_code`；这样 JSON 结构与未来 protobuf/binary 包头一致。
6. 成功返回由 `gateway/ws` 统一包装 `payload.ok=true` 与 `payload.data`；模块 Handler 只返回业务数据，不拼接 `ok/op_code`。

### 19.4.1 服务端协议分发实现规则
协议分发按实际游戏项目的可维护性设计，目标是同时满足两点：

- 能在一个统一位置看到所有协议号和绑定函数。
- 具体协议实现按模块拆分，避免一个 `biz_handler.go` 随玩法增长无限膨胀。

运行时调用链：

```text
gateway/ws.Server
  -> BizHandler.Handle(ctx, uid, op_code, payload)
  -> handler.Dispatcher.Handle
      - 接收 Envelope.op_code
      - 确定 target_uid
      - 按 uid 投递到 ShardExecutor
  -> handler.Router.Handle(op_code, target_uid, payload)
      - handlers[op_code]
  -> module Handler method
      - PlayerHandler / AssetHandler / LevelHandler / ...
  -> Service
```

文件职责：

| 文件 | 职责 |
|---|---|
| `internal/contract/protocol/opcode.go` | 维护全量 `op_code` 常量，是协议号统一索引表 |
| `internal/contract/protocol/request.go` | 维护 WS `payload` 请求 DTO；当前使用 JSON tag，未来切 protobuf 时优先替换协议 DTO/编解码层 |
| `internal/framework/gateway/ws/codec.go` | 维护 `EnvelopeCodec`；当前 `JSONEnvelopeCodec`，未来可替换 protobuf/binary codec |
| `internal/handler/dispatcher.go` | 业务协议入口，接收 Envelope `op_code`、选择路由键、分片串行执行 |
| `internal/handler/router.go` | 纯路由表，只维护 `map[op_code]handler`，不持有业务 Service |
| `internal/handler/routes.go` | 统一注册所有协议绑定关系，例如 `1003 -> PlayerHandler.ConsumeGold` |
| `internal/handler/player_handler.go` | 玩家协议处理函数，持有 `PlayerService` 与在线状态依赖 |
| `internal/handler/asset_handler.go` | 资产/背包协议处理函数，持有 `AssetService/InventoryService` |
| `internal/handler/card_handler.go` | 卡牌协议处理函数，持有 `CardService` |
| `internal/handler/level_handler.go` | 关卡协议处理函数，持有 `BattleService` |
| `internal/handler/workshop_handler.go` | 工坊协议处理函数，持有 `WorkshopService` |
| `internal/handler/social_handler.go` | 好友、公会和聊天协议处理函数，只依赖 `globalcore` 接口 |

注册规则：

```go
router.Register(protocol.OpPlayerGetProfile, playerHandler.GetProfile)
router.RegisterCached(protocol.OpPlayerAddGold, playerHandler.AddGold)
router.RegisterCached(protocol.OpPlayerConsumeGold, playerHandler.ConsumeGold)

router.RegisterCached(protocol.OpAssetGrantItem, assetHandler.GrantItem)
router.Register(protocol.OpAssetGetInventory, assetHandler.GetInventory)
router.RegisterCached(protocol.OpAssetConsumeItem, assetHandler.ConsumeItem)

router.Register(protocol.OpCardGetCards, cardHandler.GetCards)
router.RegisterCached(protocol.OpCardSaveDeck, cardHandler.SaveDeck)
router.RegisterCached(protocol.OpCardUpgrade, cardHandler.Upgrade)

router.RegisterCached(protocol.OpLevelStart, levelHandler.Start)
router.RegisterCached(protocol.OpLevelPlayCard, levelHandler.PlayCard)
router.RegisterCached(protocol.OpLevelEndTurn, levelHandler.EndTurn)
router.RegisterCached(protocol.OpLevelSettle, levelHandler.Settle)
```

约束：

1. `gateway/ws` 只依赖 `BizHandler` 接口，不 import 具体业务模块。
2. `bizRouter` 只能保存路由表，不保存 `playerService/assetService/battleService` 等业务依赖。
3. 业务依赖只放在对应模块 Handler 内，例如 `PlayerHandler` 只持有玩家协议需要的依赖。
4. 新增协议时必须按三步提交：`opcode.go` 加常量、模块 Handler 加函数、`biz_routes.go` 绑定。
5. 主业务入口不使用匿名函数闭包承载分发逻辑，避免 IDE 跳转和调用链阅读困难。
6. Handler 内禁止定义临时请求结构体；所有可复用请求结构统一放到 `internal/contract/protocol/request.go`。
7. Handler 只负责把 `payload` 解码成 protocol DTO，再调用 Service，并返回业务 data；Service 不依赖 JSON tag 或传输格式。
8. `gateway/ws` 不能直接写死 `json.Unmarshal(data)` 或 `WriteJSON` 作为主链路，必须通过 `EnvelopeCodec` 编解码。
9. 状态变更协议使用 `RegisterCached` 注册，由 Dispatcher 统一校验 `req_id`、读取/写入近期成功结果；具体 Handler 和 Service 不重复实现网络重试缓存。

### 19.5 错误码
| code | 含义 | 客户端动作 |
|---|---|---|
| `AUTH_INVALID` | ticket 非法 | 断开并重新登录 |
| `AUTH_EXPIRED` | ticket 过期 | 重新请求 ticket |
| `AUTH_REPLAY` | nonce 重放 | 断开并告警 |
| `SERVER_FULL` | 服务满载 | 单节点重试；多节点可切换候选服 |
| `RATE_LIMITED` | 限流 | 退避重试 |
| `BAD_REQUEST` | 参数错误 | 修复请求 |
| `REQUEST_ID_CONFLICT` | 同一 `req_id` 被用于不同协议或参数 | 停止重试并生成新的请求 |
| `INTERNAL_ERROR` | 服务异常 | 复用原 `req_id` 重试一次 |

## 20. 时序图（关键链路）
### 20.1 连接创建请求-返回（完整链路）

```mermaid
sequenceDiagram
    participant C as Client
    participant A as LoginServer Account
    participant DB as Account MySQL
    participant L as Login / Allocator
    participant R as Redis
    participant G as GameServer
    C->>A: POST /api/login(account,password)
    A->>DB: 验证身份、状态并创建会话
    A-->>C: session_token + session_expire_at
    C->>A: POST /api/enter + Bearer session_token
    A->>DB: 校验当前会话哈希、期限与账号状态，并续期
    A->>L: Enter(verified UID, trusted IP)
    L->>R: 读取节点与最近归属
    L-->>A: server_id + ws_addr + enter_ticket + expire_at
    A-->>C: uid + session_expire_at + server_id + ws_addr + enter_ticket + expire_at
    C->>G: WS + auth_req(enter_ticket)
    G->>G: 原有验签、nonce、玩家初始化、会话与归属认领
    G-->>C: auth_ack + resync
```

入场票错误密钥、字段篡改、重放和错服继续按原协议拒绝；错服不能消费正确目标的 nonce。GameServer WS 硬上限与失败响应保持不变。停止 LoginServer 不影响已有 GameServer WS 连接。

### 20.2 读流程（当前直接读 DB）
```mermaid
sequenceDiagram
    participant S as Service
    participant R as Repo
    participant D as DB

    S->>R: GetByUID(uid)
    R->>D: select
    D-->>R: row
    R-->>S: player DTO
```

### 20.3 写流程（`biz_req -> biz_ack` 成功路径）
```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant GW as GatewayWS
    participant BD as BizDispatcher
    participant DIS as Dispatcher(player shard)
    participant RC as RecentResultCache
    participant BR as BizRouter
    participant H as PlayerHandler
    participant SVC as PlayerService
    participant REPO as Repository
    participant DB as DB
    participant MT as Metrics
    participant AS as AssetService
	participant TX as PlayerTxManager

    C->>GW: biz_req(envelope.op_code=1002, payload={uid?,delta,req_id})
    GW->>GW: decode + basic validate + inbound rate limit
    GW->>BD: Handle(uid,op_code,payload)
    BD->>BD: resolve target_uid
    BD->>DIS: Submit(domain=player,key=uid)
    DIS->>RC: Get(uid, req_id)
    RC-->>DIS: miss
    DIS->>BR: Handle(op_code,target_uid,payload)
    BR->>H: handlers[op_code]
    H->>SVC: AddGold(uid, delta, req_id)
    SVC->>AS: Grant(uid, RewardItem{item_id=1,count=delta}, reason, req_id)
	AS->>TX: Do(ctx, uid)
	TX->>DB: BEGIN
	TX->>DB: SELECT players FOR UPDATE
	AS->>REPO: GetPlayerAssetInTx(tx, uid)
	REPO->>DB: SELECT player
	DB-->>AS: current player
	AS->>AS: calculate balance and validate
	AS->>REPO: SaveGoldInTx(tx, balance, delta, reason, req_id)
	REPO->>DB: UPDATE player.gold + INSERT asset_log
	TX->>DB: COMMIT
	AS-->>SVC: player with latest balance
    SVC-->>H: biz result
    H-->>BR: biz result
    BR-->>DIS: biz result
    DIS->>RC: Put(uid, req_id, op_code, payload_hash, result)
    DIS-->>BD: biz result
    BD-->>GW: biz result
    GW->>MT: observe biz latency / counters
    GW-->>C: biz_ack(ok, player)
```

### 20.3.1 幂等重试（同 `req_id`）
```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant GW as GatewayWS
    participant DIS as Dispatcher(player shard)
    participant RC as RecentResultCache
    participant H as ModuleHandler

    C->>GW: biz_req(envelope.op_code=1002, payload.req_id=R1)
    GW->>DIS: Handle(uid, op_code, payload)
    DIS->>RC: Get(uid, R1)
    RC-->>DIS: miss
    DIS->>H: execute handler/service/repository
    H-->>DIS: player_after_write
    DIS->>RC: Put(uid, R1, op_code, payload_hash, result)
    DIS-->>GW: player_after_write
    GW-->>C: biz_ack(ok, player_after_write)

    C->>GW: retry biz_req(envelope.op_code=1002, payload.req_id=R1)
    GW->>DIS: Handle(uid, op_code, payload)
    DIS->>RC: Get(uid, R1)
    RC-->>DIS: hit(first result)
    Note over DIS,H: 不再执行 Handler、Service 或 DB
    DIS-->>GW: same player_after_write
    GW-->>C: biz_ack(ok, same_result)
```

本流程只覆盖普通 WS 请求在同一 GameServer、近期缓存窗口内的重试。关键订单和全局任务必须另行使用持久化业务唯一键。

### 20.3.2 失败分支与返回码（写路径）
| 阶段 | 模块 | 触发条件 | 返回给客户端 |
|---|---|---|---|
| 协议解析 | `gateway/ws` | `payload` 非法、字段缺失 | `error(BAD_REQUEST)` |
| 限流 | `gateway/ws` | 请求频率超过 `biz_min_gap_ms` | `error(RATE_LIMITED)` |
| 业务路由 | `BizRouter` | `op_code` 不支持 | `error(BAD_REQUEST)` |
| 参数校验 | `handler.Dispatcher` | 缓存型写协议的 `req_id` 为空或非法 | `error(BAD_REQUEST)` |
| 重试校验 | `handler.Dispatcher` | 同一 `req_id` 的协议号或参数摘要不一致 | `error(REQUEST_ID_CONFLICT)` |
| 数据写入 | `repository/db` | 事务失败、连接错误 | `error(INTERNAL_ERROR)` |
| 会话中断 | `gateway/ws` | 发送队列不可恢复 | 连接关闭（客户端重连） |

补充规则：
1. A 类数据写失败时，禁止返回“部分成功”；必须显式失败。
2. `error` 与 `biz_ack` 互斥：同一 `seq` 只返回一种结果。

### 20.3.3 模块经过顺序（实现对照）
1. `Client -> gateway/ws`：接收 `biz_req`、限流和协议校验。
2. `gateway/ws -> bizDispatcher`：调用统一业务入口，传入 Envelope `op_code` 并解析 `target_uid`。
3. `bizDispatcher -> dispatcher`：按 `uid` 路由到固定分片串行执行。
4. `dispatcher -> bizRouter -> module Handler`：按 `op_code` 找到具体模块协议处理函数。
5. `module Handler -> service -> repository -> db`：完成业务规则和事务写入。
6. `dispatcher -> bizDispatcher -> gateway/ws -> Client`：返回 `biz_ack` 或 `error`。

### 20.4 断线重连
```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant L as Login/Allocator
    participant OG as Old GameServer
    participant NG as New GameServer
    participant R as Redis PlayerOwner
    participant S as Session
    participant RT as BattleSession/CommandCache
    participant DB as DB

    C-xOG: disconnect
    OG->>S: mark offline_pending
    OG->>R: shorten owner TTL if server_id+conn_id match
    Note over OG,RT: owner TTL 有效期间不主动删除局内状态和近期请求结果

    C->>L: POST /api/enter(Bearer session_token，闲置过期需重新认证)
    L->>R: read last server_id
    L->>L: choose server by health/load/last_server_id

    alt 分配回原 GameServer
        L-->>C: ticket(server_id=old)
        C->>OG: auth_req(ticket)
        OG->>S: rebind uid->new conn
        OG->>R: claim owner after auth
        OG->>DB: load player core
        DB-->>OG: uid/level/gold
        OG-->>C: auth_ack + basic resync(from DB)
        Note over C,RT: 客户端保留原 level_session_id 时可继续旧 BattleSession
    else 分配到新 GameServer
        L-->>C: ticket(server_id=new)
        C->>NG: auth_req(ticket)
        NG->>S: bind uid->new conn
        NG->>R: claim owner after auth
        NG->>R: publish kick(uid, old_conn_id) to old server
        R-->>OG: kick old connection notice
        OG-->>C: close old connection
        NG->>DB: load player core
        DB-->>NG: uid/level/gold
        NG-->>C: auth_ack + basic resync(from DB, no old battle)
        OG->>R: batch check owner on existing state loop
        OG->>RT: owner changed, clear old BattleSession/CommandCache
    end
```

说明：

1. 重连是否回原服由 `Login/Allocator` 决定。
2. GameServer 不参与选服，只验证 ticket 中的 `server_id` 是否等于自己。
3. 回原服时可以恢复本机内存中的局内状态。
4. 到新服时不恢复旧服局内内存态，只从 DB 重建长期权威状态。
5. MVP 使用 Redis Pub/Sub 发送跨节点顶号控制通知，不承载玩家业务流量；旧服仍由 `StateMaintainer` 每 `5` 秒批量核对 Redis 归属，TTL 作为最终异常兜底。
6. Redis 查询失败时旧服保留本机状态，下一周期重试，避免基础设施抖动导致误删。

### 20.5 MVP 关卡主链路
```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant GW as GatewayWS
    participant DIS as Dispatcher(uid shard)
    participant LS as LevelService
    participant CS as CardService
    participant OS as OrderService
    participant BS as BattleState(L1)
    participant AS as AssetService
    participant REPO as Repository
    participant DB as DB

    C->>GW: biz_req(envelope.op_code=1301 level.start, payload={level_id,req_id})
    GW->>DIS: route by uid
    DIS->>LS: StartLevel(uid, level_id, req_id)
    LS->>CS: LoadDeck(uid)
    LS->>OS: LoadLevelOrders(level_id)
    LS->>BS: CreateSession(uid, level_id, deck, orders)
    LS-->>GW: LevelSession
    GW-->>C: biz_ack(session_id, hand_cards, orders)

    C->>GW: biz_req(envelope.op_code=1302 level.play_card, payload={session_id,card_id,req_id})
    GW->>DIS: route by uid
    DIS->>LS: PlayCard(uid, session_id, card_id, target, req_id)
    LS->>BS: ApplyCardEffect
    LS-->>GW: BattleState
    GW-->>C: biz_ack(battle_state)

	C->>GW: biz_req(envelope.op_code=1304 level.end_turn, payload={session_id,req_id})
	GW->>DIS: route by uid
	DIS->>LS: EndTurn(uid, session_id, req_id)
	LS->>BS: AdvanceTurnOrFail
	LS-->>GW: LevelSession
	GW-->>C: biz_ack(session)

    C->>GW: biz_req(envelope.op_code=1303 level.settle, payload={session_id,req_id})
    GW->>DIS: route by uid
    DIS->>LS: SettleLevel(uid, session_id, req_id)
    LS->>BS: ReadFinalState
    LS->>OS: CalculateRewards
    LS->>DB: begin tx
    LS->>AS: ApplyRewardInTx(tx, uid, rewards, "level_settle", req_id)
    AS->>REPO: asset updates + economy logs
    LS->>REPO: update level progress
    LS->>DB: commit
    DB-->>LS: ok
    LS->>BS: MarkSettled(result)
    LS-->>GW: LevelSettleResult
    GW-->>C: biz_ack(rewards, assets, progress)
```

关键规则：

1. 局内状态在 `BattleState(L1)`，不每步写 DB。
2. 结算是 A 类写，奖励和关卡进度必须处于同一事务；普通网络重试由 Dispatcher 近期结果缓存保护。
3. 结算奖励由 `LevelService` 在事务内调用 `AssetService.ApplyRewardInTx`。
4. 开始关卡、出牌和结算都使用 Dispatcher 的统一近期结果缓存，不在 BattleService 内再维护一套 `req_id` 映射。
5. 出牌效果先作用于状态副本，全部成功后才替换正式状态；失败结果不进入近期结果缓存。
6. `BattleService` 自身仍以 `settleResult` 保证同一局内会话只结算一次，这是局内状态约束，不是通用网络重试缓存。
7. 如果结算已成功，客户端在近期窗口内重复请求由 Dispatcher 直接返回首次结果，不得再次发奖。
8. BattleSession 的 UID 索引、单局限制和替换规则统一遵循 8.1 节，不在本流程重复定义。
9. 出牌先校验并扣除卡牌 `cost`；卡牌效果执行失败时，行动点与其他局内状态均不变。
10. 结束普通回合时回合数加一并按关卡配置恢复行动点；结束最后一回合且目标未完成时进入失败终态。
11. 失败局不能继续出牌或成功结算，但可以被下一次 `level.start` 替换。

### 20.6 MVP 工坊升级链路
```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant GW as GatewayWS
    participant DIS as Dispatcher(uid shard)
    participant WS as WorkshopService
    participant AS as AssetService
    participant REPO as Repository
    participant DB as DB

    C->>GW: biz_req(envelope.op_code=1402 workshop.upgrade_facility, payload={facility_id,req_id})
    GW->>DIS: route by uid
    DIS->>WS: UpgradeFacility(uid, facility_id, req_id)
    WS->>WS: Validate config/current level/unlock condition
    WS->>DB: begin tx
    WS->>AS: ApplyCostInTx(tx, uid, costs, "facility_upgrade", req_id)
    AS->>REPO: deduct asset + asset log
    WS->>REPO: update facility level + idempotency
    WS->>DB: commit
    DB-->>WS: ok
    WS-->>GW: FacilityUpgradeResult
    GW-->>C: biz_ack(new_level, effects, asset_changes)
```

关键规则：

1. 扣资源和设施升级必须在同一事务中。
2. 工坊升级由 `WorkshopService` 编排事务，事务内通过 `AssetService.ApplyCostInTx` 扣资源。
3. 升级成功后返回最新设施和资产结果，当前不维护额外读缓存。
4. `req_id` 重试不得重复扣费。

## 21. 压测方案与验收标准
### 21.1 压测环境基线
- 压测节点：8C16G，1Gbps
- 游戏服节点：8C16G
- Redis：单实例 4C8G（压测阶段）
- DB：8C16G，SSD

### 21.2 场景
| ID | 场景 | 负载模型 | 时长 |
|---|---|---|---|
| S1 | 冒烟 | 200 在线，低频消息 | 10 分钟 |
| S2 | 稳态 | 2000 在线，固定业务QPS | 30 分钟 |
| S3 | 冲击 | 0->2200 爬坡，验证进入/WS 满载拒绝；验收结合节点状态与连接数，见 runbook | 10 分钟 |
| S4 | 慢客户端 | 5% 限速客户端 | 20 分钟 |
| S5 | 重连风暴 | 30% 客户端同时重连 | 15 分钟 |

### 21.3 验收阈值
| 指标 | 阈值 |
|---|---|
| 认证成功率 | `>= 99.9%` |
| 建连成功率 | `>= 99.5%` |
| 消息处理 P95 | `< 50ms` |
| 消息处理 P99 | `< 120ms` |
| 心跳超时率 | `<= 0.3%` |
| 发送队列溢出率 | `<= 1%` |
| Redis P95 | `< 5ms` |
| DB P95 | `< 20ms` |
| 进程 OOM/崩溃 | `0` |

### 21.4 失败判定
1. 任一硬阈值不满足即不通过。
2. 出现崩溃、持续雪崩、不可恢复阻塞即不通过。

### 21.5 压测产物
1. 压测脚本版本（k6/gatling）
2. 原始指标与汇总报告
3. 瓶颈分析与优化建议
4. 复现实验参数记录
