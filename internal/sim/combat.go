package sim

import (
	"fmt"
	"math"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
)

func heroUltimateMeta(heroID string) (title, iconID, spriteID string) {
	switch heroID {
	case "hero_lingyi":
		return "回春甘露阵", "abilities__icon_gourd", "abilities__icon_gourd"
	case "hero_leixiu":
		return "九霄天雷诀", "abilities__icon_thunder", "abilities__icon_thunder"
	case "hero_huofu":
		return "赤焰招财阵", "abilities__ability_molotov", "abilities__ability_molotov"
	case "hero_jianxia":
		return "玉衡万刃阵", "abilities__ability_shuriken", "abilities__ability_shuriken"
	default:
		return "万剑镇妖符", "abilities__icon_sword", "combat__weapon_sword"
	}
}

// applyProjectileVfxSkin 纯视觉皮肤映射（严守 0 伤害/0 冷却/0 范围变化）。
func applyProjectileVfxSkin(baseSprite, vfxSkinID string) string {
	switch vfxSkinID {
	case "vfx_talisman_golden_ingot":
		return "vfx_proj_golden_ingot"
	case "vfx_sword_peach_blossom":
		return "vfx_proj_peach_sword"
	default:
		return baseSprite
	}
}

// damageMonster 统一结算妖魔受击：若处于假动作/突进骗空后的 1.2s 破绽易伤窗，承受 +35% 暴击反打伤害。
func (r *BattleRoom) damageMonster(m *monsterState, dmg int, ownerID string) int {
	return r.damageMonsterFrom(m, dmg, ownerID, "weapon_basic")
}

// damageMonsterFrom 带来源标识的伤害结算，精准累计逐武器/连携/机关伤害占比统计。
func (r *BattleRoom) damageMonsterFrom(m *monsterState, dmg int, ownerID, sourceID string) int {
	if m == nil || m.hp <= 0 || dmg <= 0 {
		return 0
	}
	finalDmg := dmg
	if m.vulnerableSec > 0 {
		finalDmg = int(math.Round(float64(dmg) * 1.35))
		if finalDmg <= dmg {
			finalDmg = dmg + 1
		}
	}
	dealt := minInt(m.hp, finalDmg)
	if ownerID != "" && dealt > 0 {
		if owner, ok := r.players[ownerID]; ok {
			if owner.damageBySource == nil {
				owner.damageBySource = make(map[string]int)
			}
			src := sourceID
			if src == "" {
				src = "weapon_basic"
			}
			owner.damageBySource[src] += dealt
		}
	}
	m.hp -= finalDmg
	if m.hp <= 0 {
		r.onMonsterKilled(m, ownerID)
	}
	return finalDmg
}

// damagePlayer 统一结算玩家受伤（妖魔碰撞/妖弹/Boss 红圈/演武敌方符法），含阵法减伤、道心叠层减伤（守 60% 上限）与太极替身符免死。
func (r *BattleRoom) damagePlayer(target *playerState, dmg int, attacker *playerState) {
	if target == nil || target.downed || r.settled || dmg <= 0 {
		return
	}
	takenMult := r.formation.DamageTaken
	if takenMult <= 0 {
		takenMult = 1.0
	}
	dr := float32(target.daoxinStacks) * 0.03
	if lvl := target.upgradeLevels["passive_daoxin_stack"]; lvl > 1 {
		dr *= float32(lvl) * 0.75
	}
	if dr > 0.60 {
		dr = 0.60 // 守住 60% 减伤红线（对齐五行奇谈叠层规则）
	}
	finalDmg := int(math.Round(float64(dmg) * float64(takenMult) * float64(1-dr)))
	if finalDmg < 1 {
		finalDmg = 1
	}
	target.hp -= finalDmg
	if target.hp > 0 {
		return
	}
	if target.hasRelic("relic_taiji_charm") && target.cheatDeathCd <= 0 {
		tier := target.relicTier("relic_taiji_charm")
		target.hp = maxInt(1, target.maxHp*3/10)
		target.cheatDeathCd = float32(maxInt(14, 30-(tier-1)*4))
		return
	}
	target.hp = 0
	target.downed = true
	target.reviveProgress = 0
	if attacker != nil && attacker.team != target.team {
		attacker.kills++
		r.teamScores[attacker.team] += 5
	}
}

func (r *BattleRoom) effectiveDamageMult(p *playerState) float32 {
	m := p.damageMult
	if p.daoxinStacks > 0 {
		per := float32(0.04)
		if lvl := p.upgradeLevels["passive_daoxin_stack"]; lvl > 1 {
			per += float32(lvl-1) * 0.02
		}
		m *= 1 + float32(p.daoxinStacks)*per
	}
	if p.upgradeLevels["hex_still_turret"] > 0 && p.stillSec >= 0.8 {
		m *= 1.25
	}
	if p.upgradeLevels["hex_vamp_frenzy"] > 0 && p.maxHp > 0 && p.hp*2 <= p.maxHp {
		m *= 1.35
	}
	return m
}

func (r *BattleRoom) castPlayerUltimate(p *playerState) {
	if r.settled || p.downed || p.ultimateCooldownSec > 0 {
		return
	}
	cd := float32(8.0) - r.formation.UltCdBonus
	if cd < 3.0 {
		cd = 3.0
	}
	p.ultimateCooldownSec = cd
	_, _, baseSprite := heroUltimateMeta(p.heroID)
	sprite := applyProjectileVfxSkin(baseSprite, p.equippedVfxID)
	dmg := int(float32(28+r.teamLevel[p.team]*6) * r.effectiveDamageMult(p))
	const burstCount = 8
	const speed = float32(11.5)
	for i := 0; i < burstCount; i++ {
		ang := float64(i) * (2.0 * math.Pi / float64(burstCount))
		r.nextEntityID++
		r.projectiles = append(r.projectiles, &projectileState{
			entityID:     r.nextEntityID,
			ownerID:      p.playerID,
			spriteID:     sprite,
			vfxSkinID:    p.equippedVfxID,
			x:            p.x,
			y:            p.y,
			vx:           float32(math.Cos(ang)) * speed,
			vy:           float32(math.Sin(ang)) * speed,
			damage:       dmg,
			radius:       1.05 + p.aoeRadiusBonus,
			ttlSec:       1.35,
			team:         p.team,
			sourceWeapon: "ultimate",
		})
	}
	if p.heroID == "hero_lingyi" {
		p.hp = minInt(p.maxHp, p.hp+12)
		for _, ally := range r.players {
			if !ally.downed && ally.playerID != p.playerID && ally.team == p.team {
				ally.hp = minInt(ally.maxHp, ally.hp+18)
			}
		}
	} else {
		p.hp = minInt(p.maxHp, p.hp+18)
	}
	fusionAdd := 40
	for _, ally := range r.players {
		if ally.playerID != p.playerID && !ally.downed && ally.team == p.team && dist2D(p.x, p.y, ally.x, ally.y) <= 10.0 {
			fusionAdd = 50
			break
		}
	}
	r.addFusionGauge(p.team, fusionAdd)
}

func (r *BattleRoom) addFusionGauge(team, delta int) {
	if delta <= 0 || r.settled || team < 0 || team > 1 {
		return
	}
	prev := r.fusionGauge[team]
	next := minInt(100, prev+delta)
	r.fusionGauge[team] = next
	if prev < 100 && next >= 100 {
		r.broadcastBattleEvent(team, "event:fusion_ready", "合击就绪", "【天罡合击·一符镇万妖】灵契已满！点击合击阵印或按 F 引爆满屏镇妖大阵！")
	}
}

// castCoopFusion 杀手锏 ①：多人协同（单人局与免费伴随灵宠/AI道伴对等共鸣）触发满屏「天罡合击·一符镇万妖」。
func (r *BattleRoom) castCoopFusion(p *playerState) bool {
	if r.settled || p == nil || p.downed {
		return false
	}
	team := maxInt(0, minInt(1, p.team))
	if r.fusionGauge[team] < 100 {
		return false
	}
	r.fusionGauge[team] = 0
	r.fusionActiveSec[team] = 2.4

	var cx, cy float32
	linked := 0
	for _, pid := range r.playerOrder {
		ally := r.players[pid]
		if ally.team != team || ally.downed {
			continue
		}
		linked++
		cx += ally.x
		cy += ally.y
		heal := maxInt(25, ally.maxHp*35/100)
		ally.hp = minInt(ally.maxHp, ally.hp+heal)
		if ally.hasteBoostSec < 3.5 {
			ally.hasteBoostSec = 3.5
		}
	}
	if linked > 0 {
		cx /= float32(linked)
		cy /= float32(linked)
	} else {
		cx, cy = p.x, p.y
		linked = 1
	}

	r.spawnZone("coop_fusion", p, team, false, cx, cy, 12.5, 0, 1.8, 0, 0, 0)
	fusionDmg := int(float32(95+r.teamLevel[team]*16+maxInt(0, linked-1)*24) * r.effectiveDamageMult(p))
	targets := append([]*monsterState(nil), r.monsters...)
	for _, m := range targets {
		if m.hp <= 0 || (IsDoufaMode(r.mode) && m.team != team) {
			continue
		}
		if m.spec.IsBoss || m.elite {
			if m.vulnerableSec < 1.8 {
				m.vulnerableSec = 1.8 // 震碎首领护体，打出 1.8s 黄金破绽易伤窗
			}
		}
		r.damageMonsterFrom(m, fusionDmg, p.playerID, "coop_fusion")
	}
	partnerTag := "道友同心"
	if linked <= 1 {
		partnerTag = "灵宠共鸣"
	}
	r.broadcastBattleEvent(team, "event:fusion", p.nickname,
		fmt.Sprintf("发动【天罡合击·一符镇万妖】（%s）！震碎首领护体 1.8s 黄金破绽，全队护体回春！", partnerTag))
	return true
}

// nearestTargetPos 返回某阵营在 (x,y) 附近最近的可攻击目标：妖魔；PvP 模式下还包括敌方存活玩家。
func (r *BattleRoom) nearestTargetPos(x, y float32, team int) (float32, float32, bool) {
	bestD := float32(math.MaxFloat32)
	var bx, by float32
	found := false
	for _, m := range r.monsters {
		if m.hp <= 0 {
			continue
		}
		if IsDoufaMode(r.mode) && m.team != team {
			continue
		}
		if d := dist2D(x, y, m.x, m.y); d < bestD {
			bestD, bx, by, found = d, m.x, m.y, true
		}
	}
	if r.mode == ModeDuel {
		for _, e := range r.players {
			if e.team == team || e.downed {
				continue
			}
			if d := dist2D(x, y, e.x, e.y); d < bestD {
				bestD, bx, by, found = d, e.x, e.y, true
			}
		}
	}
	if found && bestD > 16 {
		return 0, 0, false
	}
	return bx, by, found
}

func (r *BattleRoom) newProjectile(p *playerState, sprite string, ang float64, speed float32, dmg int, radius, ttl float32) *projectileState {
	r.nextEntityID++
	pr := &projectileState{
		entityID:  r.nextEntityID,
		ownerID:   p.playerID,
		spriteID:  sprite,
		vfxSkinID: p.equippedVfxID,
		x:         p.x,
		y:         p.y,
		vx:        float32(math.Cos(ang)) * speed,
		vy:        float32(math.Sin(ang)) * speed,
		damage:    dmg,
		radius:    radius + p.aoeRadiusBonus,
		ttlSec:    ttl,
		team:      p.team,
	}
	r.projectiles = append(r.projectiles, pr)
	return pr
}

func (r *BattleRoom) spawnZone(kind string, p *playerState, team int, hostile bool, x, y, radius, warn, ttl, pulse float32, damage, heal int) *zoneState {
	r.nextEntityID++
	z := &zoneState{
		entityID: r.nextEntityID,
		kind:     kind,
		team:     team,
		hostile:  hostile,
		x:        x,
		y:        y,
		radius:   radius,
		warnSec:  warn,
		ttlSec:   ttl,
		pulseSec: pulse,
		damage:   damage,
		heal:     heal,
	}
	if p != nil {
		z.ownerID = p.playerID
	}
	r.zones = append(r.zones, z)
	if warn <= 0 && pulse <= 0 {
		r.applyZone(z)
	}
	return z
}

func (r *BattleRoom) hasActiveZone(ownerID, kind string) bool {
	for _, z := range r.zones {
		if z.ownerID == ownerID && z.kind == kind && z.ttlSec > 0 {
			return true
		}
	}
	return false
}

func (r *BattleRoom) hasOrbiters(ownerID string) bool {
	for _, pr := range r.projectiles {
		if pr.orbit && pr.ownerID == ownerID {
			return true
		}
	}
	return false
}

// firePlayerWeapons 7 种武器机制彻底分化：追踪飞剑 / 穿透飞刀 / 环绕旋镖 / 落雷 / 火场 / 灵露圈 / 八卦阵；
// 武器 Lv.5 + 对应心法自动飞升超武（伤害 ×1.6、额外弹体/范围）。无可攻击目标时返回 false。
func (r *BattleRoom) firePlayerWeapons(p *playerState) bool {
	tx, ty, ok := r.nearestTargetPos(p.x, p.y, p.team)
	if !ok {
		return false
	}
	p.volley++
	baseAngle := math.Atan2(float64(ty-p.y), float64(tx-p.x))
	for _, spec := range UpgradePool {
		if spec.Category != "weapon" {
			continue
		}
		lvl := p.upgradeLevels[spec.ID]
		if lvl <= 0 {
			continue
		}
		evolved := EvolvedTitle(spec.ID, p.upgradeLevels) != ""
		dmgF := float32(14+lvl*6) * r.effectiveDamageMult(p)
		if r.mode == ModePolarityDoufa && r.polarity != "" && WeaponPolarity(spec.ID) == r.polarity {
			dmgF *= 1.40 // 阴阳易势：顺应当前极性伤害 +40%
		}
		if r.weeklyAffix.ID == "wuxing_huo" && !IsPvpMode(r.mode) && (spec.ID == "weapon_molotov" || spec.ID == "weapon_thunder") {
			dmgF *= 1.25 // 火·烈焰连携周
		}
		extra := p.extraProjectiles
		if evolved {
			dmgF *= 1.6
			extra += 2
		}
		dmg := int(dmgF)
		sprite := spec.SpriteID
		if sprite == "" {
			sprite = "combat__weapon_sword"
		}
		sprite = applyProjectileVfxSkin(sprite, p.equippedVfxID)
		aoe := 1 + p.aoeRadiusBonus
		switch spec.ID {
		case "weapon_sword": // 追踪锁敌（万剑八卦连携：齐射附加分裂追踪剑气并回复气血）
			n := 1 + extra
			for i := 0; i < n; i++ {
				ang := baseAngle + (float64(i)-float64(n-1)/2.0)*0.32
				pr := r.newProjectile(p, sprite, ang, 9.5, dmg, 0.8, 1.9)
				pr.homing = true
				pr.sourceWeapon = spec.ID
			}
			if HasSynergy(p.upgradeLevels, "syn_sword_bagua") && p.synergyCd <= 0 {
				p.synergyCd = 0.8
				pr := r.newProjectile(p, sprite, baseAngle+0.42, 10.5, maxInt(1, dmg*9/10), 0.9, 2.0)
				pr.homing = true
				pr.sourceWeapon = spec.ID
				p.hp = minInt(p.maxHp, p.hp+2)
			}
		case "weapon_dagger": // 高速多穿透（寒露冰刃连携：附带寒霜减速与破冰增伤）
			n := 1 + extra
			for i := 0; i < n; i++ {
				ang := baseAngle + (float64(i)-float64(n-1)/2.0)*0.12
				pr := r.newProjectile(p, sprite, ang, 16, dmg*8/10, 0.6, 1.0)
				pr.pierce = 2 + lvl/2
				pr.sourceWeapon = spec.ID
			}
		case "weapon_shuriken": // 环绕周身护体清场（每 0.5 秒可重复命中同一目标，旧一轮转完才补新一轮）
			if r.hasOrbiters(p.playerID) {
				continue
			}
			n := 2 + lvl/2 + extra
			for i := 0; i < n; i++ {
				pr := r.newProjectile(p, sprite, 0, 0, dmg*7/10, 0.85, 3.0)
				pr.orbit = true
				pr.orbitRad = 1.85
				pr.orbitAng = float64(i) * 2 * math.Pi / float64(n)
				pr.pierce = 999
				pr.sourceWeapon = spec.ID
			}
		case "weapon_thunder": // 天雷落点 AOE（短预警后爆发）
			strikes := 1 + extra/2
			if evolved {
				strikes += 2
				aoe *= 1.5
			}
			for i := 0; i < strikes; i++ {
				jx := (r.nextRandFloat() - 0.5) * 3 * float32(minInt(i, 1))
				jy := (r.nextRandFloat() - 0.5) * 3 * float32(minInt(i, 1))
				r.spawnZone("thunder", p, p.team, false, tx+jx, ty+jy, 1.5*aoe, 0.35, 0.3, 0, dmg*150/100, 0)
			}
		case "weapon_molotov": // 落地持续灼烧火场
			if p.volley%2 != 0 {
				continue
			}
			r.spawnZone("fire", p, p.team, false, tx, ty, 1.8*aoe, 0, 3.0, 0.5, maxInt(1, dmg*58/100), 0)
		case "weapon_gourd": // 回春灵露圈：同角色同时仅保留 1 圈（杜绝多圈叠加无限站桩回血退化策略），每秒脉冲兼顾辅助与伤怪
			if p.volley%3 != 0 || r.hasActiveZone(p.playerID, "heal") {
				continue
			}
			heal := maxInt(1, 1+lvl/2)
			if evolved {
				heal *= 2
			}
			r.spawnZone("heal", p, p.team, false, p.x, p.y, 2.6*aoe, 0, 3.0, 1.0, maxInt(1, dmg*58/100), heal)
		case "weapon_book": // 八卦镇妖阵：脚下周期脉冲压制
			if p.volley%3 != 1 {
				continue
			}
			r.spawnZone("bagua", p, p.team, false, p.x, p.y, 2.8*aoe, 0, 2.4, 0.6, maxInt(1, dmg*45/100), 0)
		}
	}
	return true
}

func (r *BattleRoom) stepProjectiles() {
	duel := r.mode == ModeDuel
	kept := r.projectiles[:0]
	for _, proj := range r.projectiles {
		proj.ttlSec -= tickDeltaSec
		if proj.ttlSec <= 0 {
			continue
		}
		for id, rem := range proj.hitCooldowns {
			if rem -= tickDeltaSec; rem <= 0 {
				delete(proj.hitCooldowns, id)
			} else {
				proj.hitCooldowns[id] = rem
			}
		}
		for pid, rem := range proj.hitPlayerCds {
			if rem -= tickDeltaSec; rem <= 0 {
				delete(proj.hitPlayerCds, pid)
			} else {
				proj.hitPlayerCds[pid] = rem
			}
		}

		if proj.orbit {
			owner, ok := r.players[proj.ownerID]
			if !ok || owner.downed {
				continue
			}
			proj.orbitAng += 3.4 * float64(tickDeltaSec)
			proj.x = owner.x + float32(math.Cos(proj.orbitAng))*proj.orbitRad
			proj.y = owner.y + float32(math.Sin(proj.orbitAng))*proj.orbitRad
			proj.vx = -float32(math.Sin(proj.orbitAng)) // 切向速度仅供客户端朝向
			proj.vy = float32(math.Cos(proj.orbitAng))
		} else {
			if proj.homing {
				if tx, ty, ok := r.nearestTargetPos(proj.x, proj.y, proj.team); ok {
					speed := float32(math.Hypot(float64(proj.vx), float64(proj.vy)))
					dx, dy := tx-proj.x, ty-proj.y
					if d := float32(math.Hypot(float64(dx), float64(dy))); d > 0.01 && speed > 0 {
						proj.vx += dx / d * speed * 0.25
						proj.vy += dy / d * speed * 0.25
						n := float32(math.Hypot(float64(proj.vx), float64(proj.vy)))
						proj.vx, proj.vy = proj.vx/n*speed, proj.vy/n*speed
					}
				}
			}
			proj.x += proj.vx * tickDeltaSec
			proj.y += proj.vy * tickDeltaSec
		}

		consumed := false
		if proj.hostile {
			for _, pid := range r.playerOrder {
				p := r.players[pid]
				if !p.downed && dist2D(proj.x, proj.y, p.x, p.y) <= proj.radius+0.35 {
					r.damagePlayer(p, proj.damage, nil)
					consumed = true
					break
				}
			}
		} else {
			owner := r.players[proj.ownerID]
			for _, b := range r.barrels {
				if b.exploded || (IsDoufaMode(r.mode) && b.team != proj.team) {
					continue
				}
				if dist2D(proj.x, proj.y, b.x, b.y) <= proj.radius+0.85 {
					r.detonateBarrel(b, proj.ownerID)
					if !proj.orbit && proj.pierce <= 0 {
						consumed = true
						break
					}
				}
			}
			if !consumed {
				for _, m := range r.monsters {
					if m.hp <= 0 || proj.hitCooldowns[m.entityID] > 0 {
						continue
					}
					if IsDoufaMode(r.mode) && m.team != proj.team {
						continue
					}
					hitDist := proj.radius
					if m.spec.IsBoss {
						hitDist += 0.65
					}
					if dist2D(proj.x, proj.y, m.x, m.y) > hitDist {
						continue
					}
					hitDmg := proj.damage
					if proj.sourceWeapon == "weapon_dagger" && owner != nil && HasSynergy(owner.upgradeLevels, "syn_frost_blade") {
						if m.chillSec > 0 {
							hitDmg = maxInt(hitDmg+1, hitDmg*125/100)
						}
						m.chillSec = 2.5
					}
					r.damageMonsterFrom(m, hitDmg, proj.ownerID, proj.sourceWeapon)
					if !proj.orbit && proj.pierce <= 0 {
						consumed = true
						break
					}
					if proj.hitCooldowns == nil {
						proj.hitCooldowns = make(map[int64]float32)
					}
					if proj.orbit {
						proj.hitCooldowns[m.entityID] = 0.5 // 环绕旋镖每 0.5 秒可再次切割同一目标
					} else {
						proj.pierce--
						proj.hitCooldowns[m.entityID] = 99
					}
				}
			}
			if !consumed && duel {
				for _, pid := range r.playerOrder {
					e := r.players[pid]
					if e.team == proj.team || e.downed || proj.hitPlayerCds[e.playerID] > 0 {
						continue
					}
					if dist2D(proj.x, proj.y, e.x, e.y) <= proj.radius*0.8+0.3 {
						r.damagePlayer(e, maxInt(1, int(float32(proj.damage)*pvpDamageScale)), owner)
						if !proj.orbit && proj.pierce <= 0 {
							consumed = true
							break
						}
						if proj.hitPlayerCds == nil {
							proj.hitPlayerCds = make(map[string]float32)
						}
						if proj.orbit {
							proj.hitPlayerCds[e.playerID] = 0.5
						} else {
							proj.pierce--
							proj.hitPlayerCds[e.playerID] = 99
						}
					}
				}
			}
		}
		if !consumed {
			kept = append(kept, proj)
		}
	}
	r.projectiles = kept
}

// stepZones 地面法阵：预警结束后生效，持续型按脉冲结算。
func (r *BattleRoom) stepZones() {
	kept := r.zones[:0]
	for _, z := range r.zones {
		if z.warnSec > 0 {
			z.warnSec -= tickDeltaSec
			if z.warnSec <= 0 && z.pulseSec <= 0 {
				r.applyZone(z)
			}
			kept = append(kept, z)
			continue
		}
		z.ttlSec -= tickDeltaSec
		if z.pulseSec > 0 {
			z.pulseAccum += tickDeltaSec
			if z.pulseAccum >= z.pulseSec {
				z.pulseAccum -= z.pulseSec
				r.applyZone(z)
			}
		}
		if z.ttlSec > 0 {
			kept = append(kept, z)
		}
	}
	r.zones = kept
}

func (r *BattleRoom) applyZone(z *zoneState) {
	if z.hostile {
		for _, pid := range r.playerOrder {
			p := r.players[pid]
			if !p.downed && dist2D(z.x, z.y, p.x, p.y) <= z.radius {
				r.damagePlayer(p, z.damage, nil)
			}
		}
		return
	}
	owner := r.players[z.ownerID]
	if z.damage > 0 {
		for _, b := range r.barrels {
			if !b.exploded && (!IsDoufaMode(r.mode) || b.team == z.team) && dist2D(z.x, z.y, b.x, b.y) <= z.radius+0.7 {
				r.detonateBarrel(b, z.ownerID)
			}
		}
		srcID := z.sourceTag
		if srcID == "" {
			switch z.kind {
			case "thunder":
				srcID = "weapon_thunder"
			case "fire":
				srcID = "weapon_molotov"
			case "heal":
				srcID = "weapon_gourd"
			case "bagua":
				srcID = "weapon_book"
			default:
				srcID = z.kind
			}
		}
		for _, m := range r.monsters {
			if m.hp > 0 && (!IsDoufaMode(r.mode) || m.team == z.team) && dist2D(z.x, z.y, m.x, m.y) <= z.radius {
				r.damageMonsterFrom(m, z.damage, z.ownerID, srcID)
			}
		}
		// 雷火交加连携：落雷命中友方火场附近直接引爆雷火天爆
		if z.kind == "thunder" && owner != nil && HasSynergy(owner.upgradeLevels, "syn_thunder_fire") && owner.synergyCd <= 0 {
			for _, fz := range r.zones {
				if fz != z && fz.kind == "fire" && !fz.hostile && fz.team == z.team && fz.ttlSec > 0 &&
					dist2D(z.x, z.y, fz.x, fz.y) <= z.radius+fz.radius+1.8 {
					owner.synergyCd = 1.2
					r.spawnZone("combo_blast", owner, z.team, false, (z.x+fz.x)*0.5, (z.y+fz.y)*0.5,
						3.4+owner.aoeRadiusBonus, 0, 0.45, 0, maxInt(1, z.damage*14/10), 0)
					break
				}
			}
		}
	}
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if p.downed || dist2D(z.x, z.y, p.x, p.y) > z.radius {
			continue
		}
		if p.team == z.team {
			if z.heal > 0 {
				p.hp = minInt(p.maxHp, p.hp+z.heal)
			}
		} else if r.mode == ModeDuel && z.damage > 0 {
			r.damagePlayer(p, maxInt(1, int(float32(z.damage)*pvpDamageScale)), owner)
		}
	}
}

// triggerWuxingResonance 每 20 秒触发全队五行共鸣波；队内拥有 >=3 种不同英雄时自动升级为「五行合鸣」（伤害 +35%、范围 +1.0、全队 3 秒冷却加速）。
func (r *BattleRoom) triggerWuxingResonance() {
	aliveTeamCount := [2]int{}
	heroSets := [2]map[string]bool{{}, {}}
	for _, p := range r.players {
		if !p.downed {
			aliveTeamCount[p.team]++
			heroSets[p.team][p.heroID] = true
		}
	}
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if p.downed {
			continue
		}
		squadBonus := float32(1.0) + float32(maxInt(0, aliveTeamCount[p.team]-1))*0.10
		radius := float32(3.6) + p.aoeRadiusBonus
		if len(heroSets[p.team]) >= 3 {
			squadBonus *= 1.35
			radius += 1.0
			p.hasteBoostSec = 3.0
		}
		dmg := int(float32(22+r.wave*5) * r.effectiveDamageMult(p) * squadBonus)
		heal := int(float32(8) * squadBonus)
		z := r.spawnZone("bagua", p, p.team, false, p.x, p.y, radius, 0, 0.7, 0, 0, 0)
		z.sourceTag = "resonance"
		z.damage = dmg
		z.heal = heal
		r.applyZone(z)
	}
}

func (r *BattleRoom) broadcastBattleEvent(team int, tag, title, text string) {
	env := protocol.ServerEnvelope{
		Type:         "emote_broadcast",
		ServerTimeMs: time.Now().UnixMilli(),
		MatchID:      r.matchID,
		RoomID:       r.roomID,
		EmoteEvent: &protocol.EmoteBroadcastView{
			PlayerID: tag,
			Nickname: title,
			EmoteID:  text,
		},
	}
	if IsDoufaMode(r.mode) && team >= 0 {
		r.broadcastToTeam(team, env)
	} else {
		r.broadcast(env)
	}
}

// maybeTriggerXpNova 天命海克斯「灵珠爆煞」：拾取经验/元宝时向周围释放冲击波清怪。
func (r *BattleRoom) maybeTriggerXpNova(p *playerState) {
	if p == nil || p.downed || p.upgradeLevels["hex_xp_nova"] <= 0 || p.xpNovaCd > 0 {
		return
	}
	p.xpNovaCd = 0.45
	dmg := int(float32(18+r.teamLevel[p.team]*5) * r.effectiveDamageMult(p))
	r.spawnZone("xp_nova", p, p.team, false, p.x, p.y, 3.2+p.aoeRadiusBonus, 0, 0.35, 0, dmg, 0)
}

// triggerReviveThunder 天命海克斯「劫雷护道」：扶起队友或完成奇遇坛时召唤 4 道神雷并全队回血 20%。
func (r *BattleRoom) triggerReviveThunder(p *playerState) {
	if p == nil || r.settled {
		return
	}
	dmg := int(float32(36+r.teamLevel[p.team]*8) * r.effectiveDamageMult(p))
	for i := 0; i < 4; i++ {
		ang := float64(i) * (math.Pi / 2.0)
		tx, ty := r.clampToTeamArena(p.team, p.x+float32(math.Cos(ang))*3.2, p.y+float32(math.Sin(ang))*3.2)
		z := r.spawnZone("thunder", p, p.team, false, tx, ty, 2.2+p.aoeRadiusBonus, 0.15, 0.35, 0, dmg, 0)
		z.sourceTag = "revive_thunder"
	}
	for _, ally := range r.players {
		if !ally.downed && ally.team == p.team {
			ally.hp = minInt(ally.maxHp, ally.hp+maxInt(10, ally.maxHp/5))
		}
	}
}

// spawnGreedElite 风险奇遇「贪财聚妖坛」：站满召唤贪财精英，击破必掉双倍法宝宝箱 + 80 灵币。
func (r *BattleRoom) spawnGreedElite(sx, sy float32) {
	spec := MiniBossSpec
	if r.shrineCount%2 == 0 {
		spec = BossGoldToadSpec
	}
	scale := 0.75 + float32(maxInt(1, r.wave))*0.08
	elite := r.newMonster(spec, scale, sx+2.2, sy, 0)
	elite.elite = true
	elite.greedBounty = true
	r.pendingMonsters = append(r.pendingMonsters, elite)
	r.broadcastBattleEvent(0, "event:greed", "贪财招财签",
		fmt.Sprintf("全队激活聚妖坛！击破贪财精英【%s】必掉双倍法宝宝箱 + 80 灵币！", spec.Name))
}

// stepBarrels 战场可交互机关「新春爆竹炸药桶」：定时刷新、贴近引燃或符法击爆，炸清小怪并打出首领破绽。
func (r *BattleRoom) stepBarrels() {
	teams := 1
	if IsDoufaMode(r.mode) {
		teams = 2
	}
	if r.elapsedSec >= r.nextBarrelAtSec {
		r.nextBarrelAtSec = r.elapsedSec + 26.0
		for t := 0; t < teams; t++ {
			cnt := 0
			for _, b := range r.barrels {
				if !b.exploded && b.team == t {
					cnt++
				}
			}
			if cnt >= 2 {
				continue
			}
			cx := r.teamCenterX(t)
			ang := float64(r.nextRandFloat()) * math.Pi * 2.0
			dist := float32(4.5 + r.nextRandFloat()*8.5)
			bx, by := r.clampToTeamArena(t, cx+float32(math.Cos(ang))*dist, float32(math.Sin(ang))*dist)
			r.nextEntityID++
			r.barrels = append(r.barrels, &barrelState{
				entityID: r.nextEntityID,
				team:     t,
				x:        bx,
				y:        by,
			})
		}
	}
	for _, b := range r.barrels {
		if b.exploded {
			continue
		}
		if b.fuseSec > 0 {
			b.fuseSec -= tickDeltaSec
			if b.fuseSec <= 0 {
				r.detonateBarrel(b, "")
			}
			continue
		}
		// 玩家贴近擦过即可引燃导火索（0.65 秒后炸开，绝不炸伤玩家）
		for _, pid := range r.playerOrder {
			p := r.players[pid]
			if !p.downed && (!IsDoufaMode(r.mode) || p.team == b.team) && dist2D(p.x, p.y, b.x, b.y) <= 1.35 {
				b.fuseSec = 0.65
				break
			}
		}
	}
	kept := r.barrels[:0]
	for _, b := range r.barrels {
		if !b.exploded {
			kept = append(kept, b)
		}
	}
	r.barrels = kept
}

func (r *BattleRoom) detonateBarrel(b *barrelState, ownerID string) {
	if b == nil || b.exploded {
		return
	}
	b.exploded = true
	const blastRadius = float32(5.2)
	dmg := 75 + r.wave*24
	if owner, ok := r.players[ownerID]; ok {
		dmg = int(float32(dmg) * r.effectiveDamageMult(owner))
	}
	r.spawnZone("firecracker", r.players[ownerID], b.team, false, b.x, b.y, blastRadius, 0, 0.55, 0, 0, 0)
	for _, m := range r.monsters {
		if m.hp <= 0 || (IsDoufaMode(r.mode) && m.team != b.team) {
			continue
		}
		if dist2D(b.x, b.y, m.x, m.y) <= blastRadius {
			r.damageMonsterFrom(m, dmg, ownerID, "firecracker")
			if m.hp > 0 && (m.spec.IsBoss || m.elite) && m.vulnerableSec < 1.2 {
				m.vulnerableSec = 1.2 // 爆竹震晕首领/精英，打出 1.2s 破绽易伤窗
			}
		}
	}
	// 溅落 3 颗招财元宝
	for i := 0; i < 3; i++ {
		ang := float64(i) * (2.0 * math.Pi / 3.0)
		cx, cy := r.clampToTeamArena(b.team, b.x+float32(math.Cos(ang))*1.1, b.y+float32(math.Sin(ang))*1.1)
		r.nextEntityID++
		r.appendPickup(&pickupState{
			entityID: r.nextEntityID,
			kind:     "coin",
			spriteID: "original-base__item_regen",
			x:        cx,
			y:        cy,
			value:    int(float32(8) * r.rewardMult),
		})
	}
	// 连锁引爆邻近爆竹桶
	for _, other := range r.barrels {
		if !other.exploded && other.team == b.team && dist2D(b.x, b.y, other.x, other.y) <= blastRadius {
			r.detonateBarrel(other, ownerID)
		}
	}
}

// applyRelicTierDelta 按阶位增量施加法宝属性（1..5 阶凡/灵/宝/仙/鸿蒙），确保强化绝对精准不漂移。
func (r *BattleRoom) applyRelicTierDelta(p *playerState, relicID string, oldTier, newTier int) {
	if newTier <= oldTier {
		return
	}
	for t := oldTier + 1; t <= newTier; t++ {
		first := t == 1
		switch relicID {
		case "relic_zijin_crown":
			if first {
				p.damageMult += 0.15
			} else {
				p.damageMult += 0.05
			}
		case "relic_wuxing_bag":
			step := 0.02
			if first {
				heroes := map[string]bool{}
				for _, o := range r.players {
					if o.team == p.team {
						heroes[o.heroID] = true
					}
				}
				step = 0.04 * float64(maxInt(1, len(heroes)))
			}
			p.cooldownMult = float32(math.Max(0.40, float64(p.cooldownMult)*(1-step)))
		case "relic_bagua_robe":
			add := 15
			if first {
				add = 30
			}
			p.maxHp += add
			p.hp += add
		case "relic_red_mirror":
			if first {
				p.reviveSpeedMult += 1.0
			} else {
				p.reviveSpeedMult += 0.25
			}
		case "relic_gold_toad":
			if first {
				p.pickupRadius += 1.5
			} else {
				p.pickupRadius += 0.4
			}
		case "relic_yuheng_jade":
			if first {
				p.moveSpeed *= 1.10
			} else {
				p.moveSpeed *= 1.03
			}
		case "relic_bronze_mirror":
			if first {
				p.thorns += 12
			} else {
				p.thorns += 6
			}
		}
	}
}

// grantRandomRelic 宝箱开出空槽凡品法宝；若 4 槽已满则免费为随机未满阶法宝升 1 阶（凡→灵→宝→仙→鸿蒙）；全 5 阶折算 50 灵币 + 50 气血。
func (r *BattleRoom) grantRandomRelic(p *playerState) {
	var cands []RelicSpec
	for _, rs := range RelicCatalog {
		for si, slot := range RelicSlots {
			if slot == rs.Slot && p.relics[si] == "" {
				cands = append(cands, rs)
			}
		}
	}
	if len(cands) > 0 {
		rs := cands[int(r.nextRandFloat()*float32(len(cands)))%len(cands)]
		for si, slot := range RelicSlots {
			if slot == rs.Slot {
				p.relics[si] = rs.ID
				p.relicTiers[si] = 1
				r.applyRelicTierDelta(p, rs.ID, 0, 1)
				return
			}
		}
	}
	// 4 槽均已装备：优先为随机未达 5 阶的法宝升品
	var upgradable []int
	for si := 0; si < 4; si++ {
		if p.relics[si] != "" && p.relicTiers[si] < 5 {
			upgradable = append(upgradable, si)
		}
	}
	if len(upgradable) > 0 {
		si := upgradable[int(r.nextRandFloat()*float32(len(upgradable)))%len(upgradable)]
		oldT := p.relicTiers[si]
		p.relicTiers[si] = oldT + 1
		r.applyRelicTierDelta(p, p.relics[si], oldT, oldT+1)
		return
	}
	p.coinsCollected += 50
	p.hp = minInt(p.maxHp, p.hp+50)
}

// upgradeRelicWithCoins 局内云游道商 / 槽位点击升品：消耗本局打出的临时灵币，100% 不掉级升品（零付费数值）。
func (r *BattleRoom) upgradeRelicWithCoins(p *playerState, slotName string) bool {
	if p == nil || p.downed || r.settled {
		return false
	}
	targetIdx := -1
	if slotName != "" {
		for si, s := range RelicSlots {
			if s == slotName {
				targetIdx = si
				break
			}
		}
		if targetIdx < 0 {
			return false
		}
	} else {
		// 未指定槽位时：优先升级已装备且阶数最低的法宝，其次填补空槽
		bestTier := 6
		for si := 0; si < 4; si++ {
			if p.relics[si] != "" && p.relicTiers[si] < 5 && p.relicTiers[si] < bestTier {
				bestTier = p.relicTiers[si]
				targetIdx = si
			}
		}
		if targetIdx < 0 {
			for si := 0; si < 4; si++ {
				if p.relics[si] == "" {
					targetIdx = si
					break
				}
			}
		}
	}
	if targetIdx < 0 {
		return false
	}
	curTier := p.relicTiers[targetIdx]
	cost := RelicUpgradeCost(curTier)
	if cost <= 0 || p.coinsCollected < cost {
		return false
	}
	p.coinsCollected -= cost
	if p.relics[targetIdx] == "" {
		var slotCands []RelicSpec
		for _, rs := range RelicCatalog {
			if rs.Slot == RelicSlots[targetIdx] {
				slotCands = append(slotCands, rs)
			}
		}
		if len(slotCands) == 0 {
			return false
		}
		rs := slotCands[int(r.nextRandFloat()*float32(len(slotCands)))%len(slotCands)]
		p.relics[targetIdx] = rs.ID
		p.relicTiers[targetIdx] = 1
		r.applyRelicTierDelta(p, rs.ID, 0, 1)
		return true
	}
	p.relicTiers[targetIdx] = curTier + 1
	r.applyRelicTierDelta(p, p.relics[targetIdx], curTier, curTier+1)
	return true
}
