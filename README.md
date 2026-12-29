# 一符镇万妖 · 独立多人实时战斗服（Go）

> 隶属 `luyuan-java/yifuzhenwanyao` 主控仓的独立多人联机战斗服子模块，完全解耦于原 `xuanming-server-mmo` MMORPG 战斗节点，专为《一符镇万妖》1~4 人实时开黑与单人秒开设计。

## 核心架构与特性

- **单房间 Actor 权威模拟（20Hz Tick / 10Hz 快照广播）**：每个 `BattleRoom` 独立单 goroutine 私有拥有状态，外部指令经不可变消息通道进入，慢连接独立写队列防阻塞。
- **跨全平台网络协议（WSS / WebSocket + HTTP 控制面）**：零裸 TCP Socket 依赖，内置标准 RFC 6455 WebSocket 服务端与全局 CORS 预检放行（`OPTIONS 204`），天然兼容浏览器 WebGL、微信/抖音/快手/QQ 小游戏、Poki/Discord 及 Unity PC/移动端。
- **Unity `JsonUtility` 扁平数组协议**：所有响应与推送快照严格使用扁平字段和强类型数组，禁止输出动态 `map[string]T`。
- **与平台服轻量解耦对接**：
  - `POST /internal/v1/sessions/create`：HMAC-SHA256 签名的建房接口（透传房间词缀与 0 数值全队共享主题皮肤）。
  - `GET /ws/battle?roomId=...&playerId=...&ticket=...`：校验平台服签发入场票据与战斗服签发断线重连票据（`combatBonus == 0` 强校验）。
  - `POST <platformCallbackUrl>`：对局胜利/战败/随时撤离结算时，向平台服发起带 `X-Yifu-Signature` 签名的幂等结算回调。
- **克制且高复玩性的联机玩法**：
  - 3 名道家可玩角色（青云道童 / 清荷灵医 / 玄霆道人）、6 种小妖 + 2 首领（铜铃卫 / 玄坛石尊）、14 项可升级符法与被动；
  - 倒地队友互救复活圈、联机奇遇祭坛（招财聚宝阵 / 镇妖雷印坛 / 清荷回春泉）；
  - 房间词缀（招财灯会 / 乘风御剑 / 万妖来朝）、升级三选一「重随（2 次）+ 跳过回血加速」、击败第 8 波首领后自由选择「圆满收官」或「无尽镇妖模式」、以及随时撤离结算（绝不扣空经验）。

## 本地运行与测试

```powershell
# 运行全套单测与 WebSocket 联机冒烟测试
go test -v ./...

# 启动独立战斗服（默认监听 :18082）
$env:YIFU_BATTLE_ADDR=":18082"
$env:YIFU_BATTLE_SHARED_SECRET="yifu-dev-shared-secret-change-in-prod"
go run ./cmd/battle-server
```
