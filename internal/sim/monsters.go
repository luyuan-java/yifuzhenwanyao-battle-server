package sim

import (
	"fmt"
	"math"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
)

func (r *BattleRoom) clampToTeamArena(team int, x, y float32) (float32, float32) {
	cx := r.teamCenterX(team)
	return clampFloat(x, cx-arenaHalfBound, cx+arenaHalfBound), clampFloat(y, -arenaHalfBound, arenaHalfBound)
}

func (r *BattleRoom) stepSpawning() {
	if r.phase == "boss_clear_choice" || r.mode == ModeDuel {
		return // 演武纯对战，不刷妖魔
	}
	if r.mode == ModeBlitzClimax {
		if r.elapsedSec >= 2.0 && !r.bossSpawnedWaves[101] {
			r.bossSpawnedWaves[101] = true
			r.spawnMonster(BossGoldToadSpec, 1.25)
		}
		if r.elapsedSec >= 32.0 && !r.bossSpawnedWaves[102] {
			r.bossSpawnedWaves[102] = true
			stageScale := float32(1.20) + float32(maxInt(0, len(r.players)-1))*0.30
			r.spawnMonster(BossThunderDrakeSpec, stageScale)
		}
	} else if !IsDoufaMode(r.mode) {
		// 5 大首领轮番登场：Wave 3 金甲招财蟾王 / Wave 5 铜铃卫 / Wave 6 红莲灯魅娘 / Wave 8 玄坛石尊或九霄玄雷蛟；无尽模式每 2 波循环全部 5 大首领
		earlyShift := 0
		if r.earlyBoss {
			earlyShift = 1
		}
		if r.wave == 3-earlyShift && !r.bossSpawnedWaves[r.wave] {
			r.bossSpawnedWaves[r.wave] = true
			r.spawnMonster(BossGoldToadSpec, 1.0+float32(r.wave-1)*0.15)
		}
		if r.wave == 5-earlyShift && !r.bossSpawnedWaves[r.wave] {
			r.bossSpawnedWaves[r.wave] = true
			r.spawnMonster(MiniBossSpec, 1.0+float32(r.wave-1)*0.16)
		}
		if r.wave == 6-earlyShift && !r.bossSpawnedWaves[r.wave] {
			r.bossSpawnedWaves[r.wave] = true
			r.spawnMonster(BossLanternSpiritSpec, 1.0+float32(r.wave-1)*0.16)
		}
		if r.wave == maxWaveNormal && !r.bossSpawnedWaves[r.wave] {
			r.bossSpawnedWaves[r.wave] = true
			stageBoss := StageBossSpec
			if r.weeklyAffix.Index%2 == 1 {
				stageBoss = BossThunderDrakeSpec
			}
			stageScale := float32(1.0) + float32(maxInt(0, len(r.players)-1))*0.35
			r.spawnMonster(stageBoss, stageScale)
		}
		if r.wave > maxWaveNormal && r.wave%2 == 0 && !r.bossSpawnedWaves[r.wave] {
			r.bossSpawnedWaves[r.wave] = true
			bSpec := AllBossSpecs[(r.wave/2)%len(AllBossSpecs)]
			r.spawnMonster(bSpec, 1.0+float32(r.wave-maxWaveNormal)*0.22)
		}
	}

	squad := len(r.players)
	capMonsters := 64
	if IsDoufaMode(r.mode) {
		squad = (squad + 1) / 2
		capMonsters = 90
	}
	maxMonsters := minInt(capMonsters, 16+len(r.players)*6+r.wave*2)
	r.spawnAccumSec += tickDeltaSec
	interval := float32(math.Max(0.42, 1.35-float64(r.wave)*0.08))
	if r.spawnRateMult > 0 {
		interval = float32(math.Max(0.28, float64(interval)/float64(r.spawnRateMult)))
	}
	if IsDoufaMode(r.mode) {
		interval *= 0.5 // 两队各自一半刷新
	}
	if r.spawnAccumSec >= interval && len(r.monsters) < maxMonsters {
		r.spawnAccumSec = 0
		poolLen := minInt(len(NormalMonsters), 2+r.wave/2)
		idx := int(r.nextRandFloat() * float32(poolLen))
		if idx >= poolLen {
			idx = poolLen - 1
		}
		scale := 1.0 + float32(r.wave-1)*0.12 + float32(maxInt(0, squad-1))*0.22
		r.spawnMonster(NormalMonsters[idx], scale)
	}
}

// spawnAnchor 选择刷怪锚点玩家与所属阵营；斗法模式两队轮流，保证镜像公平。
func (r *BattleRoom) spawnAnchor() (float32, float32, int) {
	if len(r.playerOrder) == 0 {
		return 0, 0, 0
	}
	if IsDoufaMode(r.mode) {
		r.spawnCounter++
		team := r.spawnCounter % 2
		var cands []*playerState
		for _, pid := range r.playerOrder {
			if p := r.players[pid]; p.team == team && !p.downed {
				cands = append(cands, p)
			}
		}
		if len(cands) > 0 {
			p := cands[int(r.nextRandFloat()*float32(len(cands)))%len(cands)]
			return p.x, p.y, team
		}
		return r.teamCenterX(team), 0, team
	}
	p := r.players[r.playerOrder[int(r.nextRandFloat()*float32(len(r.playerOrder)))%len(r.playerOrder)]]
	return p.x, p.y, 0
}

func (r *BattleRoom) newMonster(spec MonsterSpec, scale, x, y float32, team int) *monsterState {
	hpMult := r.monsterHpMult
	if spec.IsBoss && r.weeklyAffix.ID == "wuxing_jin" && !IsPvpMode(r.mode) {
		hpMult *= 1.15 // 金·锋芒破阵周：首领气血 +15%
	}
	hp := int(float32(spec.BaseHp) * scale * hpMult)
	if hp < 10 {
		hp = 10
	}
	cx, cy := r.clampToTeamArena(team, x, y)
	r.nextEntityID++
	flankSign := 1.0
	if r.nextRandFloat() < 0.5 {
		flankSign = -1.0
	}
	flankOff := flankSign * (0.35 + float64(r.nextRandFloat())*0.33) // 近战个体弧线偏转角 (~20°..39°)
	m := &monsterState{
		entityID:       r.nextEntityID,
		spec:           spec,
		team:           team,
		x:              cx,
		y:              cy,
		hp:             hp,
		maxHp:          hp,
		actionCd:       1.5 + r.nextRandFloat()*1.5,
		flankOffsetRad: flankOff,
	}
	if spec.IsBoss {
		r.initBossAI(m)
	}
	return m
}

func (r *BattleRoom) spawnMonster(spec MonsterSpec, scale float32) {
	anchorX, anchorY, team := r.spawnAnchor()
	angle := float64(r.nextRandFloat()) * math.Pi * 2.0
	dist := float32(9.5 + r.nextRandFloat()*4.5)
	x := anchorX + float32(math.Cos(angle))*dist
	y := anchorY + float32(math.Sin(angle))*dist
	r.monsters = append(r.monsters, r.newMonster(spec, scale, x, y, team))
}

func (r *BattleRoom) onMonsterKilled(m *monsterState, killerID string) {
	r.totalKills++
	killerTeam := m.team
	var killer *playerState
	if k, ok := r.players[killerID]; ok {
		killer = k
		killer.kills++
		killerTeam = killer.team
		if killer.lifestealPerKill > 0 && !killer.downed {
			killer.hp = minInt(killer.maxHp, killer.hp+killer.lifestealPerKill)
		}
		if killer.upgradeLevels["hex_vamp_frenzy"] > 0 && !killer.downed && killer.maxHp > 0 && killer.hp*2 <= killer.maxHp {
			killer.hp = minInt(killer.maxHp, killer.hp+3)
		}
		if killer.upgradeLevels["passive_daoxin_stack"] > 0 && killer.daoxinStacks < 5 {
			killer.daoxinKills++
			if killer.daoxinKills >= 12 {
				killer.daoxinKills = 0
				killer.daoxinStacks++
			}
		}
	}
	fusionGain := 3
	if m.spec.IsBoss {
		fusionGain = 20
	} else if m.elite {
		fusionGain = 8
	}
	r.addFusionGauge(maxInt(0, minInt(1, killerTeam)), fusionGain)
	// 掉落经验珠与元宝/宝箱（首领/精英按在场人数掉多个法宝宝箱，5 人开黑人人有份；坐标保证在场地内）
	px, py := r.clampToTeamArena(m.team, m.x, m.y)
	r.nextEntityID++
	r.appendPickup(&pickupState{
		entityID: r.nextEntityID,
		kind:     "xp",
		spriteID: "original-base__item_magnet",
		x:        px,
		y:        py,
		value:    int(float32(m.spec.XpValue) * r.rewardMult),
	})
	if m.spec.IsBoss {
		chests := maxInt(1, len(r.players))
		if IsDoufaMode(r.mode) {
			chests = maxInt(1, r.teamMemberCount(maxInt(0, killerTeam)))
		}
		if m.greedBounty {
			chests *= 2 // 贪财精英双倍法宝宝箱 + 每人额外 80 灵币
			for _, p := range r.players {
				if p.team == m.team {
					p.coinsCollected += int(float32(80) * r.rewardMult)
				}
			}
			r.broadcastBattleEvent(m.team, "event:greed_win", "招财大捷",
				"击破贪财精英！双倍法宝宝箱 + 80 招财灵币已落袋！")
		} else if !IsPvpMode(r.mode) && r.nextRandFloat() < 0.15 {
			chests++ // 鸿运爆箱（15% 概率额外爆 1 只招财法宝宝箱）
			r.broadcastBattleEvent(m.team, "event:jackpot", "鸿运爆箱",
				"天降祥瑞！首领额外爆出 1 只招财法宝宝箱！")
		}
		for i := 0; i < chests; i++ {
			ang := float64(i) * 2 * math.Pi / float64(chests)
			cx, cy := r.clampToTeamArena(m.team, px+float32(math.Cos(ang))*0.9, py+float32(math.Sin(ang))*0.9)
			r.nextEntityID++
			r.appendPickup(&pickupState{
				entityID: r.nextEntityID,
				kind:     "chest",
				spriteID: "original-base__chest_closed",
				x:        cx,
				y:        cy,
				value:    int(float32(m.spec.CoinValue) * r.rewardMult),
			})
		}
		// 击败中盘首领后，场中现身「云游招财道商」奇遇坛，全队入阵可免费强化 1 阶法宝 + 领灵币
		if !IsPvpMode(r.mode) && !IsStageBossActor(m.spec.ActorID) && len(r.shrines) < 3 {
			r.shrineCount++
			mx, my := r.clampToTeamArena(m.team, px+1.5, py)
			r.shrines = append(r.shrines, &shrineState{
				shrineID: fmt.Sprintf("merchant_%d", r.shrineCount),
				kind:     "shrine_wandering_merchant",
				title:    "云游招财道商（免费升品）",
				x:        mx,
				y:        my,
				radius:   2.8,
			})
		}
	} else if r.nextRandFloat() < 0.35 {
		cx, cy := r.clampToTeamArena(m.team, px+0.35, py-0.25)
		r.nextEntityID++
		r.appendPickup(&pickupState{
			entityID: r.nextEntityID,
			kind:     "coin",
			spriteID: "original-base__item_regen",
			x:        cx,
			y:        cy,
			value:    int(float32(m.spec.CoinValue) * r.rewardMult),
		})
	}
	// 玄甲山魈死后分裂成两只小魁（延迟入场，避免迭代中修改切片）
	if m.spec.Behavior == "splitter" {
		for i := 0; i < 2; i++ {
			child := r.newMonster(NormalMonsters[0], 0.5, px+float32(i*2-1)*0.6, py, m.team)
			r.pendingMonsters = append(r.pendingMonsters, child)
		}
	}
	// 斗法 / 阴阳易势斗法：击杀积分 + 招财灵气，满 100 向对面空投精英首领
	if IsDoufaMode(r.mode) && killerTeam >= 0 {
		gain := 1
		gauge := 5
		if m.spec.IsBoss || m.elite {
			gain, gauge = 10, 25
		}
		r.teamScores[killerTeam] += gain
		r.teamGauge[killerTeam] += gauge
		if r.teamGauge[killerTeam] >= gaugeMax {
			r.teamGauge[killerTeam] = 0
			r.sendEliteTo(1-killerTeam, killer)
		}
	}
	if IsStageBossActor(m.spec.ActorID) && !r.endlessMode && r.phase == "running" && !IsPvpMode(r.mode) && r.mode != ModeGuardFurnace {
		// 击败第 8 波终极首领（玄坛石尊或九霄玄雷蛟）后进入“胜利收官 / 无尽模式”自由选择
		r.phase = "boss_clear_choice"
	}
}

// sendEliteTo 斗法干扰：在目标队伍随机存活玩家附近交替空投精英铜铃卫 / 金甲招财蟾王（严格裁剪在目标队场地内）。
// 仅当 sender 装备纯外观『斗法空投喜报 · 财神送福旗』时附带喜庆播报，绝不改变精英血量/伤害等任何数值。
func (r *BattleRoom) sendEliteTo(team int, sender *playerState) {
	var cands []*playerState
	for _, p := range r.players {
		if p.team == team && !p.downed {
			cands = append(cands, p)
		}
	}
	if len(cands) == 0 {
		return
	}
	t := cands[int(r.nextRandFloat()*float32(len(cands)))%len(cands)]
	offset := float32(6.0)
	if t.x > r.teamCenterX(team)+arenaHalfBound-6 {
		offset = -6.0
	}
	spec := MiniBossSpec
	if r.spawnCounter%2 == 1 {
		spec = BossGoldToadSpec
	}
	elite := r.newMonster(spec, 0.7+float32(r.wave)*0.08, t.x+offset, t.y, team)
	elite.elite = true
	r.pendingMonsters = append(r.pendingMonsters, elite)
	if sender != nil && sender.equippedTauntID == "taunt_airdrop_caishen" {
		r.broadcast(protocol.ServerEnvelope{
			Type:         "emote_broadcast",
			ServerTimeMs: time.Now().UnixMilli(),
			MatchID:      r.matchID,
			RoomID:       r.roomID,
			EmoteEvent: &protocol.EmoteBroadcastView{
				PlayerID: "taunt:" + sender.equippedTauntID,
				Nickname: sender.nickname,
				EmoteID:  fmt.Sprintf("恭喜发财！送对手一只【%s】，接好咯！", spec.Name),
			},
		})
	}
}

func (r *BattleRoom) fireHostileOrb(m *monsterState, ang float64, speed float32, dmg int, sprite string) {
	r.nextEntityID++
	r.projectiles = append(r.projectiles, &projectileState{
		entityID: r.nextEntityID,
		spriteID: sprite,
		x:        m.x,
		y:        m.y,
		vx:       float32(math.Cos(ang)) * speed,
		vy:       float32(math.Sin(ang)) * speed,
		damage:   dmg,
		radius:   0.45,
		ttlSec:   3.2,
		hostile:  true,
		team:     m.team,
	})
}

// stepMonsters 5 种小妖行为原型 + 铜铃卫/玄坛石尊预警招式（全员严格限制在己方活动墙内）。
func (r *BattleRoom) stepMonsters() {
	kept := r.monsters[:0]
	for _, m := range r.monsters {
		if m.hp <= 0 {
			continue
		}
		target := r.findNearestAlivePlayerOnTeam(m.team, m.x, m.y)
		if target == nil && r.mode != ModeGuardFurnace {
			kept = append(kept, m)
			continue
		}
		tx, ty := float32(0), float32(0)
		targetIsFurnace := false
		if target != nil {
			tx, ty = target.x, target.y
		}
		// 护卫招财炉模式：妖魔优先扑向广场中央 (0,0) 的聚宝炉，玩家需拉仇恨/拦截清场
		if r.mode == ModeGuardFurnace && r.furnaceHp > 0 {
			df := dist2D(m.x, m.y, 0, 0)
			if target == nil || df < dist2D(m.x, m.y, tx, ty)*1.25 {
				tx, ty = 0, 0
				targetIsFurnace = true
			}
		}
		dx := tx - m.x
		dy := ty - m.y
		d := float32(math.Hypot(float64(dx), float64(dy)))
		if m.actionCd > 0 {
			m.actionCd -= tickDeltaSec
		}
		if m.touchCd > 0 {
			m.touchCd -= tickDeltaSec
		}
		if m.vulnerableSec > 0 {
			m.vulnerableSec -= tickDeltaSec
			if m.vulnerableSec < 0 {
				m.vulnerableSec = 0
			}
		}
		if m.chillSec > 0 {
			m.chillSec -= tickDeltaSec
			if m.chillSec < 0 {
				m.chillSec = 0
			}
		}
		if m.spec.IsBoss && r.weeklyAffix.ID == "wuxing_mu" && !IsPvpMode(r.mode) {
			m.regenAccum += tickDeltaSec
			if m.regenAccum >= 12.0 {
				m.regenAccum -= 12.0
				m.hp = minInt(m.maxHp, m.hp+maxInt(1, m.maxHp*4/100))
			}
		}
		ang := math.Atan2(float64(dy), float64(dx))
		move := float32(1.0) // 朝目标移动倍率；负数为后撤，0 为原地
		faceDx := dx
		contactTarget := target
		contactD := d
		switch {
		case m.spec.IsBoss:
			_, btx, _ := r.stepBoss(m, target, targetIsFurnace, tx, ty)
			faceDx = btx - m.x
			move = 0
			if contactTarget != nil && !targetIsFurnace {
				contactD = dist2D(m.x, m.y, contactTarget.x, contactTarget.y)
			} else if targetIsFurnace {
				contactD = dist2D(m.x, m.y, 0, 0)
			}
		case m.spec.Behavior == "ranged":
			switch {
			case d < 5:
				move = -0.6
			case d < 8:
				move = 0
			}
			if m.actionCd <= 0 && d < 11 {
				m.actionCd = 2.6
				// 远程提前量瞄准并保留 ±7° 人类手感抖动
				aimAng := ang
				if target != nil {
					px, py := r.predictBossAim(m, target, 0.35, 0.25)
					aimAng = math.Atan2(float64(py-m.y), float64(px-m.x))
				}
				r.fireHostileOrb(m, aimAng, 4.2, m.spec.TouchDmg, "preserved-ui__icon_talisman")
			}
		case m.spec.Behavior == "dasher":
			switch {
			case m.dashSec > 0:
				m.dashSec -= tickDeltaSec
				m.x += m.dashVx * tickDeltaSec
				m.y += m.dashVy * tickDeltaSec
				move = 0
			case m.windup > 0:
				m.windup -= tickDeltaSec
				move = 0
				if m.windup <= 0 {
					sp := m.spec.MoveSpeed * 3.6
					m.dashVx, m.dashVy = float32(math.Cos(ang))*sp, float32(math.Sin(ang))*sp
					m.dashSec = 0.45
				}
			case d < 6 && m.actionCd <= 0:
				m.windup = 0.6 // 蓄力 0.6 秒（客户端闪红提示）后直线冲锋
				m.actionCd = 3.2
				move = 0
			}
		case m.spec.Behavior == "buffer":
			move = 0.8
			if m.actionCd <= 0 {
				m.actionCd = 4.0
				for _, o := range r.monsters {
					if o != m && o.hp > 0 && o.team == m.team && dist2D(m.x, m.y, o.x, o.y) <= 4 {
						o.hp = minInt(o.maxHp, o.hp+maxInt(1, o.maxHp*12/100))
					}
				}
			}
		}
		if move != 0 && d > 0.05 {
			spdMult := r.monsterSpeedMult
			if spdMult <= 0 {
				spdMult = 1.0
			}
			if m.chillSec > 0 {
				if m.spec.IsBoss {
					spdMult *= 0.82
				} else {
					spdMult *= 0.65
				}
			}
			step := m.spec.MoveSpeed * spdMult * move * tickDeltaSec
			moveAng := ang
			// 近战普通小妖在中距保持个体弧线偏转包抄，近身 (<2.2m) 再收拢合围
			if !m.spec.IsBoss && m.spec.Behavior == "" && move > 0 && d > 2.2 && d < 12.0 && !targetIsFurnace {
				flankScale := clampFloat((d-2.2)/4.5, 0.2, 1.0)
				if r.aiPersonality == "flank" {
					flankScale *= 1.25
				}
				moveAng += m.flankOffsetRad * float64(flankScale)
			}
			m.x += float32(math.Cos(moveAng)) * step
			m.y += float32(math.Sin(moveAng)) * step
		}
		m.x, m.y = r.clampToTeamArena(m.team, m.x, m.y)
		if math.Abs(float64(faceDx)) > 0.01 {
			m.facingLeft = faceDx < 0
		}
		contactDist := float32(0.85)
		if m.spec.IsBoss {
			contactDist = 1.25
		}
		if targetIsFurnace && contactD <= contactDist+0.8 && m.touchCd <= 0 {
			m.touchCd = 0.85
			r.furnaceHp = maxInt(0, r.furnaceHp-m.spec.TouchDmg)
		} else if !targetIsFurnace && contactTarget != nil && contactD <= contactDist && m.touchCd <= 0 {
			m.touchCd = 0.75
			if m.spec.IsBoss && m.dashSec > 0 {
				m.bossAI.dashLandedHit = true
			}
			r.damagePlayer(contactTarget, m.spec.TouchDmg, nil)
			if contactTarget.thorns > 0 {
				r.damageMonsterFrom(m, contactTarget.thorns, contactTarget.playerID, "thorns")
			}
		}
		kept = append(kept, m)
	}
	r.monsters = kept
}

// bossAction 5 大首领完全差异化招式 + 类玩家情境效用选招与预判封路（委托 boss_ai.go）。
func (r *BattleRoom) bossAction(m *monsterState, target *playerState, ang float64) {
	prof := resolveBossProfile(m.spec.ActorID)
	sit := r.evaluateBossSituation(m, prof)
	if target != nil {
		sit.target = target
		sit.dist = dist2D(m.x, m.y, target.x, target.y)
		sit.ang = ang
	}
	if sit.target == nil {
		return
	}
	r.bossActionWithSit(m, sit.target, ang, sit, prof)
}
