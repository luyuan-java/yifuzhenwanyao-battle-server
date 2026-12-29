package sim

import (
	"math"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/tactics"
)

// bossAIState 轻量类玩家首领状态（零堆分配、随 monsterState 存活）：
// 通过独立 Q/W/E 技能冷却、情境效用打分、人类反应延迟避阵、预判截路与两段封走位连招消除“秒表机器感”。
type bossAIState struct {
	thinkCd        float32    // 模拟人脑读局节奏 (0.35~0.55s)
	skillCds       [3]float32 // Q/W/E 三招独立冷却
	focusPlayerID  string     // 当前集火目标（带黏性防抖）
	focusLockSec   float32
	intent         string // "press" | "intercept" | "kite" | "dodge" | "punish_revive" | "bait_coin" | "recover"
	strafeSign     float32
	lastTargetAng  float64
	hasTargetAng   bool
	kiteCircleSec  float32 // 玩家持续绕圈风筝计时，超时触发假动作反切
	feintSec       float32 // 短暂虚晃停顿
	recoverSec     float32 // 高威胁连招/突进后的喘息窗口，给玩家反打机会
	dodgeDelaySec  float32 // 发现脚下玩家火场/雷圈/八卦阵后的人类反应延迟 (0.25~0.40s)
	dodgeActiveSec float32
	dodgeDirX      float32
	dodgeDirY      float32
	dashLockAng    float64
	dashLockSet    bool
	comboKind      string // "" | "fan_then_pin" | "double_slam"
	comboDelaySec  float32
	comboTargetX   float32
	comboTargetY   float32
	comboDirAng    float64
	phase          int // 血量阶段：0(>65%) / 1(30%~65%) / 2(<=30%)
	calloutCd      float32
	baitCoinX      float32 // 招财蟾王掉元宝后的钓鱼诱饵点
	baitCoinY      float32
	baitCoinSec    float32
	lastSkill      int
	dashLandedHit  bool // 假动作/突进是否命中玩家；若扑空则进入 1.2s 破绽易伤窗 (+35% 暴击反打)
	feintDashCd    float32
}

// bossProfile 为 5 大首领赋予不同“玩家打法性格”。
type bossProfile struct {
	preferredMinDist   float32
	preferredMaxDist   float32
	interceptWeight    float32
	kiteBehindMinions  bool
	lowHpFocusBonus    float32
	isolatedFocusBonus float32
	centerBias         float32
	leadSec            float32
	leadError          float32
	baseActionCd       float32
	skillBaseCds       [3]float32
}

func resolveBossProfile(actorID string) bossProfile {
	switch actorID {
	case BossGoldToadSpec.ActorID: // 金甲招财蟾王：莽夫+贪财钓鱼流
		return bossProfile{
			preferredMinDist: 2.2, preferredMaxDist: 5.4,
			interceptWeight: 0.78, lowHpFocusBonus: 1.1, isolatedFocusBonus: 0.7,
			leadSec: 0.55, leadError: 0.50, baseActionCd: 3.2,
			skillBaseCds: [3]float32{6.4, 5.8, 9.2},
		}
	case BossLanternSpiritSpec.ActorID: // 红莲灯魅娘：风筝拉扯法师流
		return bossProfile{
			preferredMinDist: 6.2, preferredMaxDist: 9.6,
			interceptWeight: 0.35, kiteBehindMinions: true, lowHpFocusBonus: 1.2, isolatedFocusBonus: 0.8,
			leadSec: 0.65, leadError: 0.45, baseActionCd: 3.1,
			skillBaseCds: [3]float32{6.0, 5.6, 8.8},
		}
	case BossThunderDrakeSpec.ActorID: // 九霄玄雷蛟：侧翼游走刺客收割流
		return bossProfile{
			preferredMinDist: 4.5, preferredMaxDist: 8.4,
			interceptWeight: 0.85, lowHpFocusBonus: 2.4, isolatedFocusBonus: 1.6,
			leadSec: 0.70, leadError: 0.40, baseActionCd: 3.0,
			skillBaseCds: [3]float32{6.8, 5.8, 7.2},
		}
	case MiniBossSpec.ActorID: // 铜铃卫：重装占中压迫流（主招砸地优先 + 次要铜铃震波与召唤）
		return bossProfile{
			preferredMinDist: 1.8, preferredMaxDist: 4.4,
			interceptWeight: 0.60, lowHpFocusBonus: 1.0, centerBias: 0.45,
			leadSec: 0.48, leadError: 0.55, baseActionCd: 2.8,
			skillBaseCds: [3]float32{4.2, 5.2, 8.5},
		}
	default: // 玄坛石尊：阵地指挥官节奏流
		return bossProfile{
			preferredMinDist: 3.6, preferredMaxDist: 7.0,
			interceptWeight: 0.68, lowHpFocusBonus: 1.3, isolatedFocusBonus: 1.0, centerBias: 0.25,
			leadSec: 0.60, leadError: 0.45, baseActionCd: 3.2,
			skillBaseCds: [3]float32{6.2, 5.8, 9.0},
		}
	}
}

type bossSituation struct {
	target          *playerState
	dist            float32
	ang             float64
	punishingRevive bool
	reviveX         float32
	reviveY         float32
	inShrineOrHeal  bool
	nearBaitCoin    bool
	targetLowHp     bool
	targetIsolated  bool
	targetJustUlted bool
	clusterCount    int
	meleeCrowding   int
	allyMinions     int
}

func (r *BattleRoom) initBossAI(m *monsterState) {
	sign := float32(1.0)
	if r.nextRandFloat() < 0.5 {
		sign = -1.0
	}
	m.bossAI = bossAIState{
		thinkCd:    0.25,
		strafeSign: sign,
		lastSkill:  -1,
	}
}

func playerVelocity(p *playerState) (float32, float32) {
	if p == nil {
		return 0, 0
	}
	if p.velX != 0 || p.velY != 0 {
		return p.velX, p.velY
	}
	if p.inputX != 0 || p.inputY != 0 {
		return p.inputX * p.moveSpeed, p.inputY * p.moveSpeed
	}
	return 0, 0
}

// predictBossAim 按目标平滑移动趋势做提前量预判，并强制叠加 ±7° 人类手感角抖动与半径误差，避免“机器人锁头感”。
func (r *BattleRoom) predictBossAim(m *monsterState, target *playerState, leadSec, errRadius float32) (float32, float32) {
	if target == nil {
		return m.x, m.y
	}
	vx, vy := playerVelocity(target)
	lx, ly := vx*leadSec, vy*leadSec
	lMag := float32(math.Hypot(float64(lx), float64(ly)))
	const maxLeadDist = float32(3.2)
	if lMag > maxLeadDist && lMag > 0.001 {
		lx = lx / lMag * maxLeadDist
		ly = ly / lMag * maxLeadDist
	}
	rawX, rawY := target.x+lx, target.y+ly
	// ±7° 人类提前量角抖动（约 ±0.122 rad）
	const humanJitterMaxRad = 7.0 * math.Pi / 180.0
	dx, dy := rawX-m.x, rawY-m.y
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if dist > 0.1 {
		ang := math.Atan2(float64(dy), float64(dx)) + float64(r.nextRandFloat()*2.0-1.0)*humanJitterMaxRad
		rawX = m.x + float32(math.Cos(ang))*dist
		rawY = m.y + float32(math.Sin(ang))*dist
	}
	jx := (r.nextRandFloat() - 0.5) * 2.0 * errRadius * 0.5
	jy := (r.nextRandFloat() - 0.5) * 2.0 * errRadius * 0.5
	return r.clampToTeamArena(m.team, rawX+jx, rawY+jy)
}

func (r *BattleRoom) emitBossCallout(m *monsterState, line string) {
	if line == "" || m.bossAI.calloutCd > 0 {
		return
	}
	m.bossAI.calloutCd = 8.5 + r.nextRandFloat()*3.5
	r.broadcastToTeam(m.team, protocol.ServerEnvelope{
		Type:         "emote_broadcast",
		ServerTimeMs: time.Now().UnixMilli(),
		MatchID:      r.matchID,
		RoomID:       r.roomID,
		EmoteEvent: &protocol.EmoteBroadcastView{
			PlayerID: "boss:" + m.spec.ActorID,
			Nickname: "【" + m.spec.Name + "】",
			EmoteID:  line,
		},
	})
}

func (r *BattleRoom) evaluateBossSituation(m *monsterState, prof bossProfile) bossSituation {
	var alive []*playerState
	var revivingDowned []*playerState
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if IsDoufaMode(r.mode) && p.team != m.team {
			continue
		}
		if p.downed {
			if !p.extracted && p.reviveProgress > 0.05 {
				revivingDowned = append(revivingDowned, p)
			}
			continue
		}
		alive = append(alive, p)
	}
	if len(alive) == 0 {
		return bossSituation{}
	}

	var best *playerState
	bestScore := float32(-1e9)
	var bestRevive bool
	var bestRevX, bestRevY float32
	var bestInShrine, bestBait, bestLowHp, bestIsolated, bestJustUlted bool

	for _, p := range alive {
		d := dist2D(m.x, m.y, p.x, p.y)
		score := 12.0 - d*0.55 // 距离越近基础仇恨越高，前排依然能拉住主仇恨

		// 1. 抓拉人（守尸/打断救队友）
		reviving := false
		var rx, ry float32
		for _, dn := range revivingDowned {
			if dist2D(p.x, p.y, dn.x, dn.y) <= reviveRadius+0.7 {
				reviving = true
				rx, ry = (p.x+dn.x)*0.5, (p.y+dn.y)*0.5
				score += 4.6
				break
			}
		}

		// 2. 盯残血收割
		lowHp := p.maxHp > 0 && float32(p.hp)/float32(p.maxHp) < 0.45
		if lowHp {
			score += 1.6 * prof.lowHpFocusBonus
		}

		// 3. 盯落单目标（多人局）
		isolated := false
		if len(alive) >= 2 && prof.isolatedFocusBonus > 0 {
			minAlly := float32(math.MaxFloat32)
			for _, other := range alive {
				if other == p {
					continue
				}
				if ad := dist2D(p.x, p.y, other.x, other.y); ad < minAlly {
					minAlly = ad
				}
			}
			if minAlly > 6.5 {
				isolated = true
				score += 1.1 * prof.isolatedFocusBonus
			}
		}

		// 4. 干扰踩奇遇坛 / 灵露奶圈
		inShrine := false
		for _, sh := range r.shrines {
			if !sh.completed && dist2D(p.x, p.y, sh.x, sh.y) <= sh.radius+0.6 {
				inShrine = true
				score += 1.8
				break
			}
		}
		if !inShrine {
			for _, z := range r.zones {
				if !z.hostile && z.kind == "heal" && dist2D(p.x, p.y, z.x, z.y) <= z.radius+0.5 {
					inShrine = true
					score += 1.4
					break
				}
			}
		}

		// 5. 招财蟾王元宝钓鱼
		nearBait := false
		if m.spec.ActorID == BossGoldToadSpec.ActorID && m.bossAI.baitCoinSec > 0 {
			if dist2D(p.x, p.y, m.bossAI.baitCoinX, m.bossAI.baitCoinY) <= 3.8 {
				nearBait = true
				score += 3.6
			}
		}

		// 6. 趁刚交完大招压一波
		justUlted := p.ultimateCooldownSec > 5.0
		if justUlted {
			score += 0.85
		}

		// 7. 目标黏性（~1~2.2s 选靶惯性，避免像机器一样每帧左右横跳换仇恨）
		if m.bossAI.focusPlayerID == p.playerID && m.bossAI.focusLockSec > 0 {
			score += 1.25
		}
		// 8. 玩家自定义 AI 性格与异步慢脑宏观指令协同加权
		if r.aiPersonality == "hunt_rescuer" && reviving {
			score += 2.6
		}
		if r.activeMacro != nil && !time.Now().After(r.activeMacro.ExpiresAt) {
			if r.activeMacro.FocusPlayerID == p.playerID {
				score += 2.2
			}
			if r.activeMacro.Directive == tactics.DirectiveHuntRescuer && reviving {
				score += 3.0
			}
			if r.activeMacro.Directive == tactics.DirectiveAllInBurst && lowHp {
				score += 2.2
			}
		}

		if score > bestScore {
			bestScore = score
			best = p
			bestRevive = reviving
			bestRevX, bestRevY = rx, ry
			bestInShrine = inShrine
			bestBait = nearBait
			bestLowHp = lowHp
			bestIsolated = isolated
			bestJustUlted = justUlted
		}
	}

	sit := bossSituation{
		target:          best,
		dist:            dist2D(m.x, m.y, best.x, best.y),
		ang:             math.Atan2(float64(best.y-m.y), float64(best.x-m.x)),
		punishingRevive: bestRevive,
		reviveX:         bestRevX,
		reviveY:         bestRevY,
		inShrineOrHeal:  bestInShrine,
		nearBaitCoin:    bestBait,
		targetLowHp:     bestLowHp,
		targetIsolated:  bestIsolated,
		targetJustUlted: bestJustUlted,
	}
	for _, p := range alive {
		if dist2D(best.x, best.y, p.x, p.y) <= 4.6 {
			sit.clusterCount++
		}
		if dist2D(m.x, m.y, p.x, p.y) <= 3.5 {
			sit.meleeCrowding++
		}
	}
	for _, o := range r.monsters {
		if o != m && o.hp > 0 && !o.spec.IsBoss && o.team == m.team && dist2D(m.x, m.y, o.x, o.y) <= 10.5 {
			sit.allyMinions++
		}
	}
	return sit
}

// updateBossHazardDodge 感知玩家火场/雷圈/八卦阵，带 0.25~0.40s 人类反应延迟后侧滑避险。
func (r *BattleRoom) updateBossHazardDodge(m *monsterState) {
	ai := &m.bossAI
	if ai.dodgeActiveSec > 0 {
		ai.dodgeActiveSec -= tickDeltaSec
		return
	}
	var pushX, pushY float32
	inDanger := false
	for _, z := range r.zones {
		if z.hostile || (z.kind != "fire" && z.kind != "thunder" && z.kind != "bagua") {
			continue
		}
		if IsDoufaMode(r.mode) && z.team != m.team {
			continue
		}
		dx := m.x - z.x
		dy := m.y - z.y
		d := float32(math.Hypot(float64(dx), float64(dy)))
		if d <= z.radius+0.75 {
			inDanger = true
			if d < 0.05 {
				pushX += ai.strafeSign
			} else {
				pushX += dx / d
				pushY += dy / d
			}
		}
	}
	if !inDanger {
		ai.dodgeDelaySec = 0
		return
	}
	if ai.dodgeDelaySec <= 0 {
		// 刚察觉到脚下起火/落雷：固定约 0.4s (0.36~0.44s) 拟人反应延迟再迈步，避免 0 帧躲技能作弊感
		ai.dodgeDelaySec = 0.36 + r.nextRandFloat()*0.08
		return
	}
	ai.dodgeDelaySec -= tickDeltaSec
	if ai.dodgeDelaySec > 0 {
		return
	}
	// 叠加垂直侧滑 + 场地中心轻拉，避免退进墙角
	if ai.strafeSign == 0 {
		ai.strafeSign = 1
	}
	centerPullX := (r.teamCenterX(m.team) - m.x) * 0.04
	centerPullY := -m.y * 0.04
	vx := pushX - pushY*0.45*ai.strafeSign + centerPullX
	vy := pushY + pushX*0.45*ai.strafeSign + centerPullY
	mag := float32(math.Hypot(float64(vx), float64(vy)))
	if mag < 0.01 {
		vx, vy = ai.strafeSign, 0
	} else {
		vx, vy = vx/mag, vy/mag
	}
	ai.dodgeDirX, ai.dodgeDirY = vx, vy
	ai.dodgeActiveSec = 0.60 + r.nextRandFloat()*0.20
	ai.intent = "dodge"
	if r.nextRandFloat() < 0.45 {
		r.emitBossCallout(m, "这法阵有点烫，先避避锋芒！")
	}
}

// stepBossCombo 执行两段封走位连招的第二段（如扇形逼走位后 0.65s 补砸安全通道）。
func (r *BattleRoom) stepBossCombo(m *monsterState) {
	ai := &m.bossAI
	if ai.comboKind == "" {
		return
	}
	ai.comboDelaySec -= tickDeltaSec
	if ai.comboDelaySec > 0 {
		return
	}
	kind := ai.comboKind
	ai.comboKind = ""
	slamDmg := m.spec.TouchDmg * 6 / 5

	var target *playerState
	if p, ok := r.players[ai.focusPlayerID]; ok && !p.downed && (!IsDoufaMode(r.mode) || p.team == m.team) {
		target = p
	}
	switch kind {
	case "fan_then_pin":
		// 扇形弹幕逼玩家侧移后，只封其当前侧移通道，另一侧保持开放确保公平可躲
		px, py := ai.comboTargetX, ai.comboTargetY
		if target != nil {
			px, py = r.predictBossAim(m, target, 0.55, 0.35)
		}
		r.spawnZone("boss_slam", nil, -1, true, px, py, 2.2, 1.05, 0.35, 0, slamDmg, 0)
		ai.recoverSec = float32(math.Max(float64(ai.recoverSec), 0.75))
	case "double_slam":
		px, py := ai.comboTargetX, ai.comboTargetY
		if target != nil {
			px, py = r.predictBossAim(m, target, 0.50, 0.40)
		}
		r.spawnZone("boss_slam", nil, -1, true, px, py, 2.2, 1.0, 0.35, 0, slamDmg, 0)
		ai.recoverSec = float32(math.Max(float64(ai.recoverSec), 0.90))
	}
}

// stepBoss 运行单个首领的完整类玩家策略（阶段切换 / 反应延迟避阵 / 读局选目标 / Steering 走位 / Utility 选招）。
func (r *BattleRoom) stepBoss(m *monsterState, nearestTarget *playerState, targetIsFurnace bool, fallbackTx, fallbackTy float32) (*playerState, float32, float32) {
	ai := &m.bossAI
	if ai.strafeSign == 0 {
		ai.strafeSign = 1
		ai.lastSkill = -1
	}
	prof := resolveBossProfile(m.spec.ActorID)
	// 叠加玩家自定义 AI 性格与异步慢脑宏观方针
	switch r.aiPersonality {
	case "flank":
		prof.interceptWeight = 0.95
	case "kite":
		prof.kiteBehindMinions = true
		prof.preferredMinDist = float32(math.Max(float64(prof.preferredMinDist), 5.6))
		prof.preferredMaxDist = float32(math.Max(float64(prof.preferredMaxDist), 9.2))
	case "hunt_rescuer":
		prof.lowHpFocusBonus += 0.6
	case "feint":
		prof.baseActionCd *= 0.92
	}
	if r.activeMacro != nil && !time.Now().After(r.activeMacro.ExpiresAt) {
		switch r.activeMacro.Directive {
		case tactics.DirectiveFlankSurround:
			prof.interceptWeight = 0.96
		case tactics.DirectiveKiteAttrition:
			prof.kiteBehindMinions = true
		case tactics.DirectiveAllInBurst:
			prof.lowHpFocusBonus += 1.0
		}
	}
	r.maybeDispatchSlowBrain(m)

	// 计时器递减
	for i := 0; i < 3; i++ {
		if ai.skillCds[i] > 0 {
			ai.skillCds[i] -= tickDeltaSec
		}
	}
	if ai.thinkCd > 0 {
		ai.thinkCd -= tickDeltaSec
	}
	if ai.focusLockSec > 0 {
		ai.focusLockSec -= tickDeltaSec
	}
	if ai.feintSec > 0 {
		ai.feintSec -= tickDeltaSec
	}
	if ai.recoverSec > 0 {
		ai.recoverSec -= tickDeltaSec
	}
	if ai.calloutCd > 0 {
		ai.calloutCd -= tickDeltaSec
	}
	if ai.baitCoinSec > 0 {
		ai.baitCoinSec -= tickDeltaSec
	}
	if ai.feintDashCd > 0 {
		ai.feintDashCd -= tickDeltaSec
	}

	// 血量阶段切换（65% / 30%）：微调进攻节奏并外显态度
	hpRatio := float32(m.hp) / float32(maxInt(1, m.maxHp))
	newPhase := 0
	if hpRatio <= 0.30 {
		newPhase = 2
	} else if hpRatio <= 0.65 {
		newPhase = 1
	}
	if newPhase > ai.phase {
		ai.phase = newPhase
		ai.strafeSign = -ai.strafeSign
		if newPhase == 1 {
			r.emitBossCallout(m, "热身结束，换个套路压你们！")
		} else {
			r.emitBossCallout(m, "有点本事！这下不留手了！")
		}
	}

	// 正在执行冲锋位移或蓄力
	if m.dashSec > 0 {
		m.dashSec -= tickDeltaSec
		m.x += m.dashVx * tickDeltaSec
		m.y += m.dashVy * tickDeltaSec
		if m.dashSec <= 0 {
			ai.recoverSec = 0.90 // 突进后给玩家明确的喘息反打窗口
			ai.intent = "recover"
			if !ai.dashLandedHit {
				// 假动作突进被玩家骗空：进入 1.2s 破绽易伤态（受反击 +35% 暴击伤害）
				m.vulnerableSec = 1.2
				r.emitBossCallout(m, "糟糕，突进扑空露出破绽了！")
			}
			ai.dashLandedHit = false
		}
		return nearestTarget, fallbackTx, fallbackTy
	}

	// 周期性读局刷新目标与意图（模拟 0.35~0.55s 人脑读局节奏）；仅在读局帧、准备出招或旧焦点失效时重评
	var sit bossSituation
	if !targetIsFurnace {
		prev, prevOk := r.players[ai.focusPlayerID]
		prevValid := prevOk && !prev.downed && (!IsDoufaMode(r.mode) || prev.team == m.team)
		needEval := ai.thinkCd <= 0 || m.actionCd <= 0 || !prevValid
		if needEval {
			if ai.thinkCd <= 0 {
				ai.thinkCd = 0.35 + r.nextRandFloat()*0.20
			}
			sit = r.evaluateBossSituation(m, prof)
			if sit.target != nil {
				switched := ai.focusPlayerID != "" && ai.focusPlayerID != sit.target.playerID
				ai.focusPlayerID = sit.target.playerID
				ai.focusLockSec = 2.0 + r.nextRandFloat()*1.2
				if switched {
					if sit.punishingRevive {
						r.emitBossCallout(m, "想救人？问过我再说！")
					} else if sit.nearBaitCoin {
						r.emitBossCallout(m, "贪这枚元宝？正中下怀！")
					} else if sit.targetLowHp && m.spec.ActorID == BossThunderDrakeSpec.ActorID {
						r.emitBossCallout(m, "残血还敢乱跑？盯上你了！")
					}
				}
			}
		} else {
			sit = bossSituation{
				target: prev,
				dist:   dist2D(m.x, m.y, prev.x, prev.y),
				ang:    math.Atan2(float64(prev.y-m.y), float64(prev.x-m.x)),
			}
		}
	}

	target := nearestTarget
	tx, ty := fallbackTx, fallbackTy
	if sit.target != nil && !targetIsFurnace {
		target = sit.target
		tx, ty = target.x, target.y
	}
	dx := tx - m.x
	dy := ty - m.y
	d := float32(math.Hypot(float64(dx), float64(dy)))
	ang := math.Atan2(float64(dy), float64(dx))

	// 蓄力突进：前段持续瞄准预判位，最后 0.18s 锁定方向不读帧，保证玩家可反应躲避
	if m.windup > 0 {
		m.windup -= tickDeltaSec
		if m.windup > 0.18 && target != nil {
			px, py := r.predictBossAim(m, target, prof.leadSec*0.6, prof.leadError*0.6)
			ai.dashLockAng = math.Atan2(float64(py-m.y), float64(px-m.x))
			ai.dashLockSet = true
		}
		if m.windup <= 0 {
			launchAng := ang
			if ai.dashLockSet {
				launchAng = ai.dashLockAng
				ai.dashLockSet = false
			}
			sp := m.spec.MoveSpeed * 4.2
			if r.monsterSpeedMult > 0 {
				sp *= r.monsterSpeedMult
			}
			m.dashVx, m.dashVy = float32(math.Cos(launchAng))*sp, float32(math.Sin(launchAng))*sp
			m.dashSec = 0.55
			ai.dashLandedHit = false
			r.spawnZone("boss_slam", nil, m.team, true, m.x, m.y, 2.3, 0.85, 0.35, 0, m.spec.TouchDmg*6/5, 0)
		}
		return target, tx, ty
	}

	// 处理两段连招的后续封路打击
	r.stepBossCombo(m)

	// 感知脚下玩家法阵（带人类反应延迟）
	r.updateBossHazardDodge(m)

	// 检测玩家持续绕圈风筝，超过 3.2s 时短暂虚晃+反切
	if target != nil && d > 1.5 && d < 11.0 {
		if ai.hasTargetAng {
			diff := normalizeAngle(ang - ai.lastTargetAng)
			if math.Abs(diff) > 0.015 {
				ai.kiteCircleSec += tickDeltaSec
			} else if ai.kiteCircleSec > 0 {
				ai.kiteCircleSec -= tickDeltaSec * 0.7
			}
			if ai.kiteCircleSec >= 3.2 && ai.feintSec <= 0 {
				ai.kiteCircleSec = 0
				ai.strafeSign = -ai.strafeSign
				ai.feintSec = 0.22
			}
		}
		ai.lastTargetAng = ang
		ai.hasTargetAng = true
	}

	// 虚晃假动作突进触发（feint 性格 / baited_feint 慢脑指令 / 自定义模板假动作频率；连招二段待触发期间绝不打断）
	wantFeintDash := r.feintFreqMult > 0 && ai.comboKind == "" && ai.feintDashCd <= 0 && ai.recoverSec <= 0 && m.actionCd > 0.3 && target != nil && !targetIsFurnace && d >= 3.2 && d <= 9.5
	if wantFeintDash {
		chance := float32(0.012) * r.feintFreqMult
		if r.aiPersonality == "feint" {
			chance *= 2.4
		}
		if r.activeMacro != nil && r.activeMacro.Directive == tactics.DirectiveBaitedFeint && !time.Now().After(r.activeMacro.ExpiresAt) {
			chance *= 2.0
		}
		if r.nextRandFloat() < chance {
			ai.feintDashCd = float32(math.Max(5.5, 10.5/float64(clampFloat(r.feintFreqMult, 0.5, 2.0))))
			m.windup = 0.52
			ai.dashLockAng = ang
			ai.dashLockSet = true
			ai.dashLandedHit = false
			r.emitBossCallout(m, "看剑！虚晃突进！")
			return target, tx, ty
		}
	}

	// 释放技能（效用打分 + Q/W/E 独立冷却；护炉模式下对靠近修士照常施法而不哑火）
	skillDist := d
	skillAng := ang
	if target != nil && targetIsFurnace {
		skillDist = dist2D(m.x, m.y, target.x, target.y)
		skillAng = math.Atan2(float64(target.y-m.y), float64(target.x-m.x))
	}
	if m.actionCd <= 0 && ai.recoverSec <= 0 && skillDist < 15 && target != nil {
		r.bossActionWithSit(m, target, skillAng, sit, prof)
	}

	// 玩家式 Steering 走位
	mvX, mvY, speedMult := r.computeBossMove(m, target, targetIsFurnace, tx, ty, d, prof)
	if speedMult > 0 && (mvX != 0 || mvY != 0) {
		tplSpd := r.monsterSpeedMult
		if tplSpd <= 0 {
			tplSpd = 1.0
		}
		step := m.spec.MoveSpeed * tplSpd * speedMult * tickDeltaSec
		m.x += mvX * step
		m.y += mvY * step
	}
	return target, tx, ty
}

func (r *BattleRoom) computeBossMove(m *monsterState, target *playerState, targetIsFurnace bool, tx, ty, d float32, prof bossProfile) (float32, float32, float32) {
	ai := &m.bossAI
	if ai.dodgeActiveSec > 0 {
		return ai.dodgeDirX, ai.dodgeDirY, 1.18
	}
	if ai.recoverSec > 0 {
		if d > 0.1 {
			return (tx - m.x) / d, (ty - m.y) / d, 0.30
		}
		return 0, 0, 0
	}
	if ai.feintSec > 0 {
		// 虚晃停顿并轻微横移，打乱玩家绕圈节奏
		if d > 0.1 {
			px, py := -(ty-m.y)/d*ai.strafeSign, (tx-m.x)/d*ai.strafeSign
			return px, py, 0.25
		}
		return 0, 0, 0
	}
	if targetIsFurnace || target == nil {
		if d > 0.05 {
			return (tx - m.x) / d, (ty - m.y) / d, 1.0
		}
		return 0, 0, 0
	}

	var dirX, dirY float32
	speedMult := float32(1.0)
	hpRatio := float32(m.hp) / float32(maxInt(1, m.maxHp))
	wantKite := prof.kiteBehindMinions && (d < prof.preferredMinDist || (hpRatio < 0.55 && d < prof.preferredMaxDist*0.85))

	switch {
	case wantKite:
		// 远程拉扯：斜向后撤，若附近有己方小怪则借小怪当肉盾
		ai.intent = "kite"
		awayX, awayY := float32(0), float32(0)
		if d > 0.05 {
			awayX, awayY = (m.x-tx)/d, (m.y-ty)/d
		}
		strafeX, strafeY := -awayY*ai.strafeSign, awayX*ai.strafeSign
		dirX = awayX*0.78 + strafeX*0.52
		dirY = awayY*0.78 + strafeY*0.52
		if cover := r.findCoverMinion(m, target); cover != nil {
			cd := dist2D(m.x, m.y, cover.x, cover.y)
			if cd > 0.5 {
				// 站到小怪身后（相对玩家更远一侧）
				bx := cover.x + awayX*1.6 - m.x
				by := cover.y + awayY*1.6 - m.y
				if bm := float32(math.Hypot(float64(bx), float64(by))); bm > 0.2 {
					dirX += (bx / bm) * 0.65
					dirY += (by / bm) * 0.65
				}
			}
		}
		speedMult = 0.96
	case d < prof.preferredMinDist:
		// 太贴脸时轻微斜退保持出手空间
		ai.intent = "kite"
		if d > 0.05 {
			awayX, awayY := (m.x-tx)/d, (m.y-ty)/d
			dirX = awayX*0.55 - awayY*0.65*ai.strafeSign
			dirY = awayY*0.55 + awayX*0.65*ai.strafeSign
		}
		speedMult = 0.82
	case d <= prof.preferredMaxDist:
		// 黄金交战距：像真人一样左右游走拉扯，而非木桩贴脸
		ai.intent = "press"
		if d > 0.05 {
			toX, toY := (tx-m.x)/d, (ty-m.y)/d
			strafeX, strafeY := -toY*ai.strafeSign, toX*ai.strafeSign
			radial := float32(0.28)
			if d < (prof.preferredMinDist+prof.preferredMaxDist)*0.5 {
				radial = -0.10
			}
			dirX = toX*radial + strafeX*0.85
			dirY = toY*radial + strafeY*0.85
		}
		speedMult = 0.80
	default:
		// 追击截路：瞄准目标前进方向提前半步切线包抄，而不是傻追屁股
		ai.intent = "intercept"
		vx, vy := playerVelocity(target)
		lead := float32(0.55) * prof.interceptWeight
		ix, iy := r.clampToTeamArena(m.team, tx+vx*lead, ty+vy*lead)
		idx, idy := ix-m.x, iy-m.y
		id := float32(math.Hypot(float64(idx), float64(idy)))
		if id > 0.05 {
			toX, toY := idx/id, idy/id
			dirX = toX - toY*0.20*ai.strafeSign
			dirY = toY + toX*0.20*ai.strafeSign
		}
		speedMult = 1.02
	}

	// 重装占中倾向 + 柔化贴墙避免风筝卡角
	cx := r.teamCenterX(m.team)
	if prof.centerBias > 0 {
		cd := dist2D(m.x, m.y, cx, 0)
		if cd > 8.0 {
			dirX += ((cx - m.x) / cd) * prof.centerBias * 0.35
			dirY += (-m.y / cd) * prof.centerBias * 0.35
		}
	}
	wallMargin := arenaHalfBound - 3.0
	if m.x-cx > wallMargin {
		dirX -= 0.75
	} else if m.x-cx < -wallMargin {
		dirX += 0.75
	}
	if m.y > wallMargin {
		dirY -= 0.75
	} else if m.y < -wallMargin {
		dirY += 0.75
	}

	mag := float32(math.Hypot(float64(dirX), float64(dirY)))
	if mag < 0.01 {
		return 0, 0, 0
	}
	return dirX / mag, dirY / mag, speedMult
}

func (r *BattleRoom) findCoverMinion(m *monsterState, target *playerState) *monsterState {
	var best *monsterState
	bestD := float32(8.5)
	for _, o := range r.monsters {
		if o == m || o.hp <= 0 || o.spec.IsBoss || o.team != m.team {
			continue
		}
		dm := dist2D(m.x, m.y, o.x, o.y)
		if dm < bestD && dist2D(target.x, target.y, o.x, o.y) < dist2D(target.x, target.y, m.x, m.y)+2.5 {
			bestD = dm
			best = o
		}
	}
	return best
}

// selectBossSkill 基于当前战场局势的效用打分（Utility AI）+ Q/W/E 独立冷却，替代固定 pattern%3。
func (r *BattleRoom) selectBossSkill(m *monsterState, sit bossSituation, prof bossProfile) int {
	ai := &m.bossAI
	hpRatio := float32(m.hp) / float32(maxInt(1, m.maxHp))
	vx, vy := playerVelocity(sit.target)
	targetSpeed := float32(math.Hypot(float64(vx), float64(vy)))

	scores := [3]float32{1.0, 1.0, 0.9}

	// Skill 0（红圈/连跳/十字爆/点名天雷）：专克扎堆、拉人、踩坛、元宝钓鱼
	if sit.punishingRevive {
		scores[0] += 3.2
	}
	if sit.clusterCount >= 2 {
		scores[0] += 1.8
	}
	if sit.inShrineOrHeal {
		scores[0] += 1.6
	}
	if sit.nearBaitCoin {
		scores[0] += 3.0
	}
	if sit.dist < 6.5 {
		scores[0] += 0.5
	}

	// Skill 1（弹幕环/扇形弹幕）：中距离压走位、逼高移速目标走通道
	if sit.dist >= 4.2 && sit.dist <= 11.5 {
		scores[1] += 1.2
	}
	if targetSpeed > 2.2 {
		scores[1] += 0.9
	}
	if sit.targetJustUlted {
		scores[1] += 0.5
	}

	// Skill 2（按各首领独有机制打分）
	switch m.spec.ActorID {
	case MiniBossSpec.ActorID:
		if ai.skillCds[0] <= 0 {
			scores[0] += 5.0 // 铜铃卫起手与重锤窗口优先砸地，冷却间隙穿插震波或召卫
		}
		if sit.dist >= 3.0 && sit.dist <= 9.5 {
			scores[1] += 1.4
		}
		if sit.allyMinions < 2 {
			scores[2] += 1.2
		} else if sit.allyMinions >= 4 {
			scores[2] -= 1.5
		}
	case BossLanternSpiritSpec.ActorID: // 召远程护卫 + 6% 自疗
		if hpRatio < 0.78 {
			scores[2] += 2.6 + (0.78-hpRatio)*2.5
		}
		if sit.allyMinions < 2 {
			scores[2] += 1.3
		}
		if sit.meleeCrowding >= 1 {
			scores[2] += 0.9
		}
	case BossThunderDrakeSpec.ActorID: // 奔雷突进留雷阵
		if sit.targetLowHp {
			scores[2] += 2.5
		}
		if sit.targetIsolated || sit.targetJustUlted {
			scores[2] += 1.4
		}
		if sit.dist >= 4.5 && sit.dist <= 12.0 {
			scores[2] += 1.1
		}
	default: // 招财蟾王 / 玄坛石尊：召唤小妖包夹
		if sit.allyMinions < 2 {
			scores[2] += 1.7
		} else if sit.allyMinions >= 5 {
			scores[2] -= 1.2
		}
		if sit.meleeCrowding >= 2 {
			scores[2] += 1.1
		}
	}

	// 优先选择未进冷却的招式；全在冷却时兜底全部参与比较
	var eligible []int
	for i := 0; i < 3; i++ {
		if ai.skillCds[i] <= 0 {
			eligible = append(eligible, i)
		}
	}
	if len(eligible) == 0 {
		eligible = []int{0, 1, 2}
	}

	// 加入轻量人类随机抖动与防复读降权
	bestIdx := eligible[0]
	secondIdx := -1
	bestVal := float32(-1e9)
	secondVal := float32(-1e9)
	for _, idx := range eligible {
		val := scores[idx] + r.nextRandFloat()*0.55
		if idx == ai.lastSkill {
			val -= 0.85
		}
		if val > bestVal {
			secondIdx, secondVal = bestIdx, bestVal
			bestIdx, bestVal = idx, val
		} else if val > secondVal {
			secondIdx, secondVal = idx, val
		}
	}
	// 当冠亚军分差很小时偶尔选次优招（25%），让玩家无法靠硬规则 100% 预测
	if secondIdx >= 0 && bestVal-secondVal < 0.75 && r.nextRandFloat() < 0.25 {
		return secondIdx
	}
	return bestIdx
}

func (r *BattleRoom) bossActionWithSit(m *monsterState, target *playerState, ang float64, sit bossSituation, prof bossProfile) {
	ai := &m.bossAI
	slamDmg := m.spec.TouchDmg * 6 / 5
	phaseCdMult := float32(1.0)
	if ai.phase == 1 {
		phaseCdMult = 0.92
	} else if ai.phase >= 2 {
		phaseCdMult = 0.84
	}
	jitter := 0.85 + r.nextRandFloat()*0.30

	// 预判瞄准点（拉人时直接压拉人点；否则按平滑速度做提前量）
	aimX, aimY := r.predictBossAim(m, target, prof.leadSec, prof.leadError)
	if sit.punishingRevive {
		aimX, aimY = r.clampToTeamArena(m.team, sit.reviveX, sit.reviveY)
	}
	aimAng := math.Atan2(float64(aimY-m.y), float64(aimX-m.x))

	skill := r.selectBossSkill(m, sit, prof)
	ai.skillCds[skill] = prof.skillBaseCds[skill] * phaseCdMult
	m.actionCd = prof.baseActionCd * phaseCdMult * jitter
	ai.lastSkill = skill
	if sit.punishingRevive && skill == 0 {
		r.emitBossCallout(m, "想救人？问过我再说！")
	}

	switch m.spec.ActorID {
	case MiniBossSpec.ActorID:
		switch skill {
		case 0: // 铜铃重锤砸地（半血起接二连封路砸）
			r.spawnZone("boss_slam", nil, m.team, true, aimX, aimY, 2.4, 1.05, 0.35, 0, slamDmg, 0)
			if ai.phase >= 1 && r.nextRandFloat() < 0.55 {
				ai.comboKind = "double_slam"
				ai.comboDelaySec = 0.60
				ai.comboTargetX, ai.comboTargetY = aimX, aimY
			}
		case 1: // 6 向铜铃震波弹幕
			for i := 0; i < 6; i++ {
				r.fireHostileOrb(m, aimAng+float64(i)*math.Pi/3.0, 4.4, m.spec.TouchDmg/2, "preserved-ui__icon_talisman")
			}
		case 2: // 振铃召唤 2 名铜铃小妖护卫
			for i := 0; i < 2; i++ {
				a := aimAng + float64(i*2-1)*0.85
				r.pendingMonsters = append(r.pendingMonsters,
					r.newMonster(NormalMonsters[0], 1.0, m.x+float32(math.Cos(a))*1.8, m.y+float32(math.Sin(a))*1.8, m.team))
			}
		}

	case BossGoldToadSpec.ActorID:
		switch skill {
		case 0: // 金元宝连跳震地（预判轨迹 + 溅落诱饵元宝）
			tx, ty := aimX, aimY
			if sit.nearBaitCoin {
				tx, ty = r.clampToTeamArena(m.team, (target.x+ai.baitCoinX)*0.5, (target.y+ai.baitCoinY)*0.5)
				r.emitBossCallout(m, "想捡元宝？先接这三连跳！")
			}
			for i := 0; i < 3; i++ {
				frac := float32(i+1) / 3.0
				zx, zy := r.clampToTeamArena(m.team, m.x+(tx-m.x)*frac, m.y+(ty-m.y)*frac)
				r.spawnZone("boss_slam", nil, m.team, true, zx, zy, 2.1, 0.9+float32(i)*0.25, 0.35, 0, slamDmg, 0)
			}
			// 元宝略微抛向玩家侧前方，诱惑贪刀
			cx, cy := r.clampToTeamArena(m.team, m.x+float32(math.Cos(aimAng))*1.4, m.y+float32(math.Sin(aimAng))*1.4)
			r.nextEntityID++
			r.appendPickup(&pickupState{entityID: r.nextEntityID, kind: "coin", spriteID: "original-base__item_regen", x: cx, y: cy, value: 12})
			ai.baitCoinX, ai.baitCoinY, ai.baitCoinSec = cx, cy, 6.5
		case 1: // 八方招财铜钱弹幕环（按目标移动切线旋角，封横移）
			spd := float32(4.6)
			if ai.phase >= 1 {
				spd = 5.0
			}
			for i := 0; i < 8; i++ {
				r.fireHostileOrb(m, aimAng+float64(i)*math.Pi/4.0, spd, m.spec.TouchDmg/2, "vfx_proj_golden_ingot")
			}
		case 2: // 召唤 2 只灯芯冲锋小魅从两侧包抄
			for i := 0; i < 2; i++ {
				a := aimAng + float64(i*2-1)*1.05
				r.pendingMonsters = append(r.pendingMonsters,
					r.newMonster(NormalMonsters[3], 1.0, m.x+float32(math.Cos(a))*2.0, m.y+float32(math.Sin(a))*2.0, m.team))
			}
		}

	case BossLanternSpiritSpec.ActorID:
		switch skill {
		case 0: // 红莲火灯十字连环爆（随目标移动倾角旋转十字，封主移动轴）
			rot := 0.0
			vx, vy := playerVelocity(target)
			if math.Abs(float64(vx)) > 0.5 && math.Abs(float64(vy)) > 0.5 {
				rot = math.Pi / 4.0
			}
			for i := 0; i < 4; i++ {
				a := rot + float64(i)*math.Pi/2.0
				zx, zy := r.clampToTeamArena(m.team, aimX+float32(math.Cos(a))*2.3, aimY+float32(math.Sin(a))*2.3)
				r.spawnZone("boss_slam", nil, m.team, true, zx, zy, 2.0, 1.05, 0.40, 0, slamDmg, 0)
			}
		case 1: // 双旋红莲灯火 10 球扇 + 概率接二段封走位火灯
			for i := -4; i <= 5; i++ {
				r.fireHostileOrb(m, aimAng+float64(i)*0.18, 4.8, m.spec.TouchDmg/2, "abilities__ability_molotov")
			}
			if ai.phase >= 1 || r.nextRandFloat() < 0.45 {
				ai.comboKind = "fan_then_pin"
				ai.comboDelaySec = 0.65
				ai.comboTargetX, ai.comboTargetY = aimX, aimY
				ai.comboDirAng = aimAng
			}
		case 2: // 召唤 2 只青符灵站位身前护驾 + 聚灵回血 6%
			m.hp = minInt(m.maxHp, m.hp+maxInt(1, m.maxHp*6/100))
			for i := 0; i < 2; i++ {
				a := aimAng + float64(i*2-1)*0.65
				r.pendingMonsters = append(r.pendingMonsters,
					r.newMonster(NormalMonsters[2], 1.0, m.x+float32(math.Cos(a))*2.1, m.y+float32(math.Sin(a))*2.1, m.team))
			}
			if float32(m.hp)/float32(maxInt(1, m.maxHp)) < 0.72 {
				r.emitBossCallout(m, "别贴太近，先陪青符灵玩玩！")
			}
		}

	case BossThunderDrakeSpec.ActorID:
		switch skill {
		case 0: // 九霄点名天雷：对每名存活玩家各自做轻度提前量预判，强迫分散急停
			for _, pid := range r.playerOrder {
				pl := r.players[pid]
				if pl.downed || (IsDoufaMode(r.mode) && pl.team != m.team) {
					continue
				}
				px, py := r.predictBossAim(m, pl, 0.45, 0.45)
				r.spawnZone("boss_slam", nil, m.team, true, px, py, 2.5, 1.15, 0.40, 0, slamDmg, 0)
			}
		case 1: // 11 道雷霆宽扇齐射 + 阶段 1 后补一段封路天雷
			for i := -5; i <= 5; i++ {
				r.fireHostileOrb(m, aimAng+float64(i)*0.16, 5.4, m.spec.TouchDmg/2, "abilities__icon_thunder")
			}
			if ai.phase >= 1 {
				ai.comboKind = "fan_then_pin"
				ai.comboDelaySec = 0.65
				ai.comboTargetX, ai.comboTargetY = aimX, aimY
				ai.comboDirAng = aimAng
			}
		case 2: // 蓄力奔雷突进并留下预判雷阵
			m.windup = 0.65
			ai.dashLockAng = aimAng
			ai.dashLockSet = true
			r.spawnZone("boss_slam", nil, m.team, true, aimX, aimY, 2.4, 1.25, 0.35, 0, slamDmg, 0)
		}

	default: // StageBossSpec 玄坛石尊
		switch skill {
		case 0: // 战术三连砸地：主落点压预判位，另两圈夹击左右侧翼（留出后撤/反侧生路）
			r.spawnZone("boss_slam", nil, m.team, true, aimX, aimY, 2.5, 1.15, 0.35, 0, slamDmg, 0)
			for _, side := range []float64{-0.95, 0.95} {
				a := aimAng + side
				zx, zy := r.clampToTeamArena(m.team, aimX+float32(math.Cos(a))*3.2, aimY+float32(math.Sin(a))*3.2)
				r.spawnZone("boss_slam", nil, m.team, true, zx, zy, 2.1, 1.25, 0.35, 0, slamDmg, 0)
			}
		case 1: // 9 球扇 + 概率二段封路砸
			for i := -4; i <= 4; i++ {
				r.fireHostileOrb(m, aimAng+float64(i)*0.2, 5.0, m.spec.TouchDmg/2, "preserved-ui__icon_talisman")
			}
			if ai.phase >= 1 || r.nextRandFloat() < 0.45 {
				ai.comboKind = "fan_then_pin"
				ai.comboDelaySec = 0.65
				ai.comboTargetX, ai.comboTargetY = aimX, aimY
				ai.comboDirAng = aimAng
			}
		case 2: // 召唤 3 小魁成包抄弧阵
			for i := -1; i <= 1; i++ {
				a := aimAng + float64(i)*1.15
				r.pendingMonsters = append(r.pendingMonsters,
					r.newMonster(NormalMonsters[0], 1.0, m.x+float32(math.Cos(a))*2.0, m.y+float32(math.Sin(a))*2.0, m.team))
			}
		}
	}
	m.pattern++
}

func normalizeAngle(a float64) float64 {
	for a > math.Pi {
		a -= 2 * math.Pi
	}
	for a < -math.Pi {
		a += 2 * math.Pi
	}
	return a
}
