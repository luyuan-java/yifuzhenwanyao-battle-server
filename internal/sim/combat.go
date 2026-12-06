package sim

import "math"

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

// damagePlayer 统一结算玩家受伤（妖魔碰撞/妖弹/Boss 红圈/演武敌方符法），含太极替身符免死。
func (r *BattleRoom) damagePlayer(target *playerState, dmg int, attacker *playerState) {
	if target == nil || target.downed || r.settled || dmg <= 0 {
		return
	}
	target.hp -= dmg
	if target.hp > 0 {
		return
	}
	if target.hasRelic("relic_taiji_charm") && target.cheatDeathCd <= 0 {
		target.hp = maxInt(1, target.maxHp*3/10)
		target.cheatDeathCd = 30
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

func (r *BattleRoom) castPlayerUltimate(p *playerState) {
	if r.settled || p.downed || p.ultimateCooldownSec > 0 {
		return
	}
	p.ultimateCooldownSec = 8.0
	_, _, baseSprite := heroUltimateMeta(p.heroID)
	sprite := applyProjectileVfxSkin(baseSprite, p.equippedVfxID)
	dmg := int(float32(28+r.teamLevel[p.team]*6) * p.damageMult)
	const burstCount = 8
	const speed = float32(11.5)
	for i := 0; i < burstCount; i++ {
		ang := float64(i) * (2.0 * math.Pi / float64(burstCount))
		r.nextEntityID++
		r.projectiles = append(r.projectiles, &projectileState{
			entityID:  r.nextEntityID,
			ownerID:   p.playerID,
			spriteID:  sprite,
			vfxSkinID: p.equippedVfxID,
			x:         p.x,
			y:         p.y,
			vx:        float32(math.Cos(ang)) * speed,
			vy:        float32(math.Sin(ang)) * speed,
			damage:    dmg,
			radius:    1.05 + p.aoeRadiusBonus,
			ttlSec:    1.35,
			team:      p.team,
		})
	}
	p.hp = minInt(p.maxHp, p.hp+14)
	if p.heroID == "hero_lingyi" {
		for _, ally := range r.players {
			if !ally.downed && ally.playerID != p.playerID && ally.team == p.team {
				ally.hp = minInt(ally.maxHp, ally.hp+18)
			}
		}
	}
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
		if r.mode == ModeDoufa && m.team != team {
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

func (r *BattleRoom) spawnZone(kind string, p *playerState, team int, hostile bool, x, y, radius, warn, ttl, pulse float32, damage, heal int) {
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
		dmgF := float32(14+lvl*6) * p.damageMult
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
		case "weapon_sword": // 追踪锁敌
			n := 1 + extra
			for i := 0; i < n; i++ {
				ang := baseAngle + (float64(i)-float64(n-1)/2.0)*0.32
				r.newProjectile(p, sprite, ang, 9.5, dmg, 0.8, 1.9).homing = true
			}
		case "weapon_dagger": // 高速多穿透
			n := 1 + extra
			for i := 0; i < n; i++ {
				ang := baseAngle + (float64(i)-float64(n-1)/2.0)*0.12
				r.newProjectile(p, sprite, ang, 16, dmg*8/10, 0.6, 1.0).pierce = 2 + lvl/2
			}
		case "weapon_shuriken": // 环绕周身护体清场（每 0.5 秒可重复命中同一目标，旧一轮转完才补新一轮）
			if r.hasOrbiters(p.playerID) {
				continue
			}
			n := 2 + lvl/2 + extra
			for i := 0; i < n; i++ {
				pr := r.newProjectile(p, sprite, 0, 0, dmg*7/10, 0.7, 3.0)
				pr.orbit = true
				pr.orbitRad = 2.1
				pr.orbitAng = float64(i) * 2 * math.Pi / float64(n)
				pr.pierce = 999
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
				r.spawnZone("thunder", p, p.team, false, tx+jx, ty+jy, 1.5*aoe, 0.35, 0.3, 0, dmg*13/10, 0)
			}
		case "weapon_molotov": // 落地持续灼烧火场
			if p.volley%2 != 0 {
				continue
			}
			r.spawnZone("fire", p, p.team, false, tx, ty, 1.7*aoe, 0, 3.0, 0.5, maxInt(1, dmg*35/100), 0)
		case "weapon_gourd": // 回春灵露圈：圈内队友回血 + 伤怪
			if p.volley%3 != 0 {
				continue
			}
			heal := 3 + lvl
			if evolved {
				heal *= 2
			}
			r.spawnZone("heal", p, p.team, false, p.x, p.y, 2.6*aoe, 0, 3.0, 0.5, maxInt(1, dmg/4), heal)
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
			for _, p := range r.players {
				if !p.downed && dist2D(proj.x, proj.y, p.x, p.y) <= proj.radius+0.35 {
					r.damagePlayer(p, proj.damage, nil)
					consumed = true
					break
				}
			}
		} else {
			owner := r.players[proj.ownerID]
			for _, m := range r.monsters {
				if m.hp <= 0 || proj.hitCooldowns[m.entityID] > 0 {
					continue
				}
				if r.mode == ModeDoufa && m.team != proj.team {
					continue
				}
				hitDist := proj.radius
				if m.spec.IsBoss {
					hitDist += 0.65
				}
				if dist2D(proj.x, proj.y, m.x, m.y) > hitDist {
					continue
				}
				m.hp -= proj.damage
				if m.hp <= 0 {
					r.onMonsterKilled(m, proj.ownerID)
				}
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
			if !consumed && duel {
				for _, e := range r.players {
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
		for _, p := range r.players {
			if !p.downed && dist2D(z.x, z.y, p.x, p.y) <= z.radius {
				r.damagePlayer(p, z.damage, nil)
			}
		}
		return
	}
	owner := r.players[z.ownerID]
	if z.damage > 0 {
		for _, m := range r.monsters {
			if m.hp > 0 && (r.mode != ModeDoufa || m.team == z.team) && dist2D(z.x, z.y, m.x, m.y) <= z.radius {
				m.hp -= z.damage
				if m.hp <= 0 {
					r.onMonsterKilled(m, z.ownerID)
				}
			}
		}
	}
	for _, p := range r.players {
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

// grantRandomRelic 宝箱开出一件空槽法宝（4 槽全满则折算 30 灵币 + 回血）；效果仅本局生效。
func (r *BattleRoom) grantRandomRelic(p *playerState) {
	var cands []RelicSpec
	for _, rs := range RelicCatalog {
		for si, slot := range RelicSlots {
			if slot == rs.Slot && p.relics[si] == "" {
				cands = append(cands, rs)
			}
		}
	}
	if len(cands) == 0 {
		p.coinsCollected += 30
		p.hp = minInt(p.maxHp, p.hp+30)
		return
	}
	rs := cands[int(r.nextRandFloat()*float32(len(cands)))%len(cands)]
	for si, slot := range RelicSlots {
		if slot == rs.Slot {
			p.relics[si] = rs.ID
		}
	}
	switch rs.ID {
	case "relic_zijin_crown":
		p.damageMult += 0.15
	case "relic_wuxing_bag":
		heroes := map[string]bool{}
		for _, o := range r.players {
			if o.team == p.team {
				heroes[o.heroID] = true
			}
		}
		p.cooldownMult = float32(math.Max(0.45, float64(p.cooldownMult)*(1-0.04*float64(len(heroes)))))
	case "relic_bagua_robe":
		p.maxHp += 30
		p.hp += 30
	case "relic_red_mirror":
		p.reviveSpeedMult = 2
	case "relic_gold_toad":
		p.pickupRadius += 1.5
	case "relic_yuheng_jade":
		p.moveSpeed *= 1.10
	case "relic_bronze_mirror":
		p.thorns = 12
	}
}
