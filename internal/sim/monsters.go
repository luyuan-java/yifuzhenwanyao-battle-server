package sim

import (
	"fmt"
	"math"
)

func (r *BattleRoom) clampToTeamArena(team int, x, y float32) (float32, float32) {
	cx := r.teamCenterX(team)
	return clampFloat(x, cx-arenaHalfBound, cx+arenaHalfBound), clampFloat(y, -arenaHalfBound, arenaHalfBound)
}

func (r *BattleRoom) stepSpawning() {
	if r.phase == "boss_clear_choice" || r.mode == ModeDuel {
		return // 演武纯对战，不刷妖魔
	}
	if !IsDoufaMode(r.mode) {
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
		if r.wave == 6 && !r.bossSpawnedWaves[r.wave] {
			r.bossSpawnedWaves[r.wave] = true
			r.spawnMonster(BossLanternSpiritSpec, 1.0+float32(r.wave-1)*0.16)
		}
		if r.wave == maxWaveNormal && !r.bossSpawnedWaves[r.wave] {
			r.bossSpawnedWaves[r.wave] = true
			stageBoss := StageBossSpec
			if r.weeklyAffix.Index%2 == 1 {
				stageBoss = BossThunderDrakeSpec
			}
			r.spawnMonster(stageBoss, 1.0)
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
	return &monsterState{
		entityID: r.nextEntityID,
		spec:     spec,
		team:     team,
		x:        cx,
		y:        cy,
		hp:       hp,
		maxHp:    hp,
		actionCd: 1.5 + r.nextRandFloat()*1.5,
	}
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
	if killer, ok := r.players[killerID]; ok {
		killer.kills++
		killerTeam = killer.team
		if killer.lifestealPerKill > 0 && !killer.downed {
			killer.hp = minInt(killer.maxHp, killer.hp+killer.lifestealPerKill)
		}
		if killer.upgradeLevels["passive_daoxin_stack"] > 0 && killer.daoxinStacks < 5 {
			killer.daoxinKills++
			if killer.daoxinKills >= 12 {
				killer.daoxinKills = 0
				killer.daoxinStacks++
			}
		}
	}
	// 掉落经验珠与元宝/宝箱（首领/精英按在场人数掉多个法宝宝箱，5 人开黑人人有份；坐标保证在场地内）
	px, py := r.clampToTeamArena(m.team, m.x, m.y)
	r.nextEntityID++
	r.pickups = append(r.pickups, &pickupState{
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
		for i := 0; i < chests; i++ {
			ang := float64(i) * 2 * math.Pi / float64(chests)
			cx, cy := r.clampToTeamArena(m.team, px+float32(math.Cos(ang))*0.9, py+float32(math.Sin(ang))*0.9)
			r.nextEntityID++
			r.pickups = append(r.pickups, &pickupState{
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
		r.pickups = append(r.pickups, &pickupState{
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
			r.sendEliteTo(1 - killerTeam)
		}
	}
	if IsStageBossActor(m.spec.ActorID) && !r.endlessMode && r.phase == "running" && !IsPvpMode(r.mode) && r.mode != ModeGuardFurnace {
		// 击败第 8 波终极首领（玄坛石尊或九霄玄雷蛟）后进入“胜利收官 / 无尽模式”自由选择
		r.phase = "boss_clear_choice"
	}
}

// sendEliteTo 斗法干扰：在目标队伍随机存活玩家附近交替空投精英铜铃卫 / 金甲招财蟾王（严格裁剪在目标队场地内）。
func (r *BattleRoom) sendEliteTo(team int) {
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
		team:     -1,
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
		if m.spec.IsBoss && r.weeklyAffix.ID == "wuxing_mu" && !IsPvpMode(r.mode) {
			m.regenAccum += tickDeltaSec
			if m.regenAccum >= 12.0 {
				m.regenAccum -= 12.0
				m.hp = minInt(m.maxHp, m.hp+maxInt(1, m.maxHp*4/100))
			}
		}
		ang := math.Atan2(float64(dy), float64(dx))
		move := float32(1.0) // 朝目标移动倍率；负数为后撤，0 为原地
		switch {
		case m.spec.IsBoss:
			if m.dashSec > 0 {
				m.dashSec -= tickDeltaSec
				m.x += m.dashVx * tickDeltaSec
				m.y += m.dashVy * tickDeltaSec
				move = 0
			} else if m.windup > 0 {
				m.windup -= tickDeltaSec
				move = 0
				if m.windup <= 0 {
					sp := m.spec.MoveSpeed * 4.2
					m.dashVx, m.dashVy = float32(math.Cos(ang))*sp, float32(math.Sin(ang))*sp
					m.dashSec = 0.55
					r.spawnZone("boss_slam", nil, -1, true, m.x, m.y, 2.3, 0.85, 0.35, 0, m.spec.TouchDmg*6/5, 0)
				}
			} else if m.actionCd <= 0 && d < 15 && target != nil {
				r.bossAction(m, target, ang)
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
				r.fireHostileOrb(m, ang, 4.2, m.spec.TouchDmg, "preserved-ui__icon_talisman")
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
			step := m.spec.MoveSpeed * move * tickDeltaSec
			m.x += (dx / d) * step
			m.y += (dy / d) * step
		}
		m.x, m.y = r.clampToTeamArena(m.team, m.x, m.y)
		if math.Abs(float64(dx)) > 0.01 {
			m.facingLeft = dx < 0
		}
		contactDist := float32(0.85)
		if m.spec.IsBoss {
			contactDist = 1.25
		}
		if targetIsFurnace && d <= contactDist+0.8 && m.touchCd <= 0 {
			m.touchCd = 0.85
			r.furnaceHp = maxInt(0, r.furnaceHp-m.spec.TouchDmg)
		} else if !targetIsFurnace && target != nil && d <= contactDist && m.touchCd <= 0 {
			m.touchCd = 0.75
			r.damagePlayer(target, m.spec.TouchDmg, nil)
			if target.thorns > 0 {
				m.hp -= target.thorns
				if m.hp <= 0 {
					r.onMonsterKilled(m, target.playerID)
				}
			}
		}
		kept = append(kept, m)
	}
	r.monsters = kept
}

// bossAction 5 大首领完全差异化招式：
// 铜铃卫：重砸红圈；金甲招财蟾王：连跳震地掉元宝/八方铜钱阵/召冲锋魅；
// 红莲灯魅娘：十字火灯爆/双旋灯火弹幕/召远程灵+护体回血；
// 九霄玄雷蛟：全队点名延迟天雷/11 道雷霆扇/奔雷冲锋留雷阵；玄坛石尊：三连砸地/9 球扇/召小魁。
func (r *BattleRoom) bossAction(m *monsterState, target *playerState, ang float64) {
	slamDmg := m.spec.TouchDmg * 6 / 5
	switch m.spec.ActorID {
	case MiniBossSpec.ActorID:
		m.actionCd = 4.0
		r.spawnZone("boss_slam", nil, -1, true, target.x, target.y, 2.4, 1.1, 0.35, 0, slamDmg, 0)
	case BossGoldToadSpec.ActorID:
		m.actionCd = 3.5
		switch m.pattern % 3 {
		case 0: // 金元宝连跳震地 + 溅落 1 枚招财元宝
			for i := 0; i < 3; i++ {
				frac := float32(i+1) / 3.0
				zx, zy := r.clampToTeamArena(m.team, m.x+(target.x-m.x)*frac, m.y+(target.y-m.y)*frac)
				r.spawnZone("boss_slam", nil, -1, true, zx, zy, 2.1, 0.9+float32(i)*0.25, 0.35, 0, slamDmg, 0)
			}
			cx, cy := r.clampToTeamArena(m.team, m.x+0.8, m.y)
			r.nextEntityID++
			r.pickups = append(r.pickups, &pickupState{entityID: r.nextEntityID, kind: "coin", spriteID: "original-base__item_regen", x: cx, y: cy, value: 12})
		case 1: // 八方招财铜钱弹幕环
			for i := 0; i < 8; i++ {
				r.fireHostileOrb(m, ang+float64(i)*math.Pi/4.0, 4.6, m.spec.TouchDmg/2, "vfx_proj_golden_ingot")
			}
		case 2: // 召唤 2 只灯芯冲锋小魅
			for i := 0; i < 2; i++ {
				a := ang + float64(i*2-1)*0.9
				r.pendingMonsters = append(r.pendingMonsters,
					r.newMonster(NormalMonsters[3], 1.0, m.x+float32(math.Cos(a))*1.8, m.y+float32(math.Sin(a))*1.8, m.team))
			}
		}
		m.pattern++
	case BossLanternSpiritSpec.ActorID:
		m.actionCd = 3.3
		switch m.pattern % 3 {
		case 0: // 红莲火灯十字连环爆
			offsets := [4][2]float32{{2.4, 0}, {-2.4, 0}, {0, 2.4}, {0, -2.4}}
			for _, o := range offsets {
				zx, zy := r.clampToTeamArena(m.team, target.x+o[0], target.y+o[1])
				r.spawnZone("boss_slam", nil, -1, true, zx, zy, 2.0, 1.05, 0.40, 0, slamDmg, 0)
			}
		case 1: // 双旋红莲灯火 10 球扇
			for i := -4; i <= 5; i++ {
				r.fireHostileOrb(m, ang+float64(i)*0.18, 4.8, m.spec.TouchDmg/2, "abilities__ability_molotov")
			}
		case 2: // 召唤 2 只青符灵远程护卫 + 自身小幅聚灵回血 6%
			m.hp = minInt(m.maxHp, m.hp+maxInt(1, m.maxHp*6/100))
			for i := 0; i < 2; i++ {
				a := ang + float64(i*2-1)*1.2
				r.pendingMonsters = append(r.pendingMonsters,
					r.newMonster(NormalMonsters[2], 1.0, m.x+float32(math.Cos(a))*2.0, m.y+float32(math.Sin(a))*2.0, m.team))
			}
		}
		m.pattern++
	case BossThunderDrakeSpec.ActorID:
		m.actionCd = 3.2
		switch m.pattern % 3 {
		case 0: // 九霄点名天雷：锁定当前阵营全部存活玩家，强迫走位分散
			for _, pid := range r.playerOrder {
				pl := r.players[pid]
				if pl.downed || (IsDoufaMode(r.mode) && pl.team != m.team) {
					continue
				}
				r.spawnZone("boss_slam", nil, -1, true, pl.x, pl.y, 2.5, 1.15, 0.40, 0, slamDmg, 0)
			}
		case 1: // 11 道雷霆宽扇齐射
			for i := -5; i <= 5; i++ {
				r.fireHostileOrb(m, ang+float64(i)*0.16, 5.4, m.spec.TouchDmg/2, "abilities__icon_thunder")
			}
		case 2: // 蓄力奔雷突进并留下雷阵
			m.windup = 0.65
			zx, zy := r.clampToTeamArena(m.team, target.x, target.y)
			r.spawnZone("boss_slam", nil, -1, true, zx, zy, 2.4, 1.25, 0.35, 0, slamDmg, 0)
		}
		m.pattern++
	default: // StageBossSpec 玄坛石尊
		m.actionCd = 3.4
		switch m.pattern % 3 {
		case 0:
			r.spawnZone("boss_slam", nil, -1, true, target.x, target.y, 2.6, 1.2, 0.35, 0, slamDmg, 0)
			for i := 0; i < 2; i++ {
				ox := (r.nextRandFloat() - 0.5) * 7
				oy := (r.nextRandFloat() - 0.5) * 7
				zx, zy := r.clampToTeamArena(m.team, target.x+ox, target.y+oy)
				r.spawnZone("boss_slam", nil, -1, true, zx, zy, 2.2, 1.2, 0.35, 0, slamDmg, 0)
			}
		case 1:
			for i := -4; i <= 4; i++ {
				r.fireHostileOrb(m, ang+float64(i)*0.2, 5.0, m.spec.TouchDmg/2, "preserved-ui__icon_talisman")
			}
		case 2:
			for i := 0; i < 3; i++ {
				a := float64(i) * 2 * math.Pi / 3
				r.pendingMonsters = append(r.pendingMonsters,
					r.newMonster(NormalMonsters[0], 1.0, m.x+float32(math.Cos(a))*1.8, m.y+float32(math.Sin(a))*1.8, m.team))
			}
		}
		m.pattern++
	}
}
