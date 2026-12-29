package sim

import (
	"math"
	"testing"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
)

// newTestRoom 创建房间后立刻停掉其 Actor 循环，测试 goroutine 独占驱动模拟，避免数据竞争。
func newTestRoom(t *testing.T, mode string, maxPlayers int, ids ...string) *BattleRoom {
	t.Helper()
	r := NewBattleRoom(protocol.CreateSessionRequest{MatchID: "m_" + mode, RoomID: "r_" + mode, Mode: mode, MaxPlayers: maxPlayers}, "s", nil)
	r.Stop()
	<-r.stopped
	for _, id := range ids {
		r.handleJoin(ticket.BattleClaims{RoomID: r.roomID, PlayerID: id, Nickname: id, HeroID: "hero_daotong"}, nil)
	}
	return r
}

func clearOffers(r *BattleRoom) {
	for _, p := range r.players {
		p.pendingOffer = nil
		p.offerWaitSec = 0
	}
}

func TestDuelPvpSettlesWithWinnerAndWaveStaysZero(t *testing.T) {
	r := newTestRoom(t, ModeDuel, 5, "a", "b", "c")
	if len(r.players) != 2 || r.maxPlayers != 2 {
		t.Fatalf("duel must cap at 2 players, got %d/%d", len(r.players), r.maxPlayers)
	}
	a, b := r.players["a"], r.players["b"]
	if a.team == b.team {
		t.Fatalf("duel players must be on opposite teams")
	}
	a.damageMult = 6
	for i := 0; i < 4000 && !r.settled; i++ {
		clearOffers(r)
		r.stepSimulation()
		if len(r.monsters) > 0 {
			t.Fatalf("duel must not spawn monsters")
		}
	}
	if !r.settled || r.winnerTeam != a.team {
		t.Fatalf("expected duel settled with winner team %d, settled=%v winner=%d hpA=%d hpB=%d", a.team, r.settled, r.winnerTeam, a.hp, b.hp)
	}
	if r.wave != 0 {
		t.Fatalf("duel must keep wave=0 to avoid polluting PvE BestWave, got %d", r.wave)
	}
}

func TestDuelWaitsForOpponentAndPausesFairlyDuringUpgrade(t *testing.T) {
	r := newTestRoom(t, ModeDuel, 2, "a")
	for i := 0; i < 50; i++ {
		r.stepSimulation()
	}
	if r.phase != "waiting_opponent" || r.elapsedSec != 0 || r.settled {
		t.Fatalf("duel must wait for opponent, phase=%s elapsed=%v", r.phase, r.elapsedSec)
	}
	// 等待期撤离平局不判单方胜
	r.handleClientMsg("a", protocol.ClientMessage{Type: "extract_now"})
	if !r.settled || r.winnerTeam != -1 {
		t.Fatalf("extract during waiting_opponent must end draw, settled=%v winner=%d", r.settled, r.winnerTeam)
	}

	// 1v1 仅一方在选卡时也必须暂停（杜绝快手偷杀），超时 8 秒自动选首卡恢复
	r2 := newTestRoom(t, ModeDuel, 2, "a", "b")
	r2.stepSimulation() // waiting -> running
	r2.triggerTeamUpgradeOffers(1)
	if r2.players["a"].pendingOffer != nil || r2.players["b"].pendingOffer == nil {
		t.Fatalf("expected only player b picking upgrade")
	}
	elBefore := r2.elapsedSec
	for i := 0; i < 40; i++ { // 2s < 8s
		r2.stepSimulation()
	}
	if r2.elapsedSec != elBefore {
		t.Fatalf("duel must pause while b is picking, elapsed moved %v -> %v", elBefore, r2.elapsedSec)
	}
	for i := 0; i < 140; i++ { // 超过 8s 自动选卡
		r2.stepSimulation()
	}
	if r2.players["b"].pendingOffer != nil || r2.elapsedSec <= elBefore {
		t.Fatalf("duel offer should auto-pick after 8s and resume")
	}
}

func TestDoufaDeterministicTeamsSingleExtractAndArenaClamp(t *testing.T) {
	req := protocol.CreateSessionRequest{
		MatchID: "m_doufa", RoomID: "r_doufa", Mode: ModeDoufa, MaxPlayers: 10,
		ExpectedPlayerIDs: []string{"p1", "p2", "p3", "p4"},
	}
	r := NewBattleRoom(req, "s", nil)
	r.Stop()
	<-r.stopped

	// 故意乱序入场：p1, p3, p4, p2，仍应按 ExpectedPlayerIDs 交替分队 (p1,p3)=0 vs (p2,p4)=1
	for _, id := range []string{"p1", "p3", "p4", "p2"} {
		r.handleJoin(ticket.BattleClaims{RoomID: r.roomID, PlayerID: id, Nickname: id, HeroID: "hero_daotong"}, nil)
	}
	if r.players["p1"].team != 0 || r.players["p3"].team != 0 || r.players["p2"].team != 1 || r.players["p4"].team != 1 {
		t.Fatalf("expected deterministic teams (p1,p3)=0 (p2,p4)=1, got p1=%d p2=%d p3=%d p4=%d",
			r.players["p1"].team, r.players["p2"].team, r.players["p3"].team, r.players["p4"].team)
	}
	r.stepSimulation() // waiting -> running

	// 单名队员撤离不应直接结束 4 人斗法，只离场本人
	r.handleClientMsg("p1", protocol.ClientMessage{Type: "extract_now"})
	if r.settled || !r.players["p1"].downed || !r.players["p1"].extracted {
		t.Fatalf("single extract in doufa must not settle whole match, settled=%v", r.settled)
	}

	// 空投精英即使目标靠右墙也能严格裁剪在目标队场地内 [42, 98]
	r.players["p2"].x = 97
	for i := 0; i < 25 && len(r.pendingMonsters) == 0; i++ {
		m := r.newMonster(NormalMonsters[0], 1, -70, 0, 0)
		m.hp = 0
		r.onMonsterKilled(m, "p3")
	}
	if r.teamScores[0] <= 0 || len(r.pendingMonsters) != 1 {
		t.Fatalf("expected team 0 score > 0 and 1 airdropped elite, got score=%d pending=%d", r.teamScores[0], len(r.pendingMonsters))
	}
	elite := r.pendingMonsters[0]
	if !elite.elite || elite.team != 1 || elite.x < 70-arenaHalfBound || elite.x > 70+arenaHalfBound {
		t.Fatalf("elite must stay inside team 1 arena [42,98], got %+v", elite)
	}

	// 第二名队友也撤离时，Team 0 全灭才判 Team 1 胜
	r.handleClientMsg("p3", protocol.ClientMessage{Type: "extract_now"})
	if !r.settled || r.winnerTeam != 1 {
		t.Fatalf("expected team 1 win when all team 0 extracted, settled=%v winner=%d", r.settled, r.winnerTeam)
	}
}

func TestWeaponDifferentiationEvolutionShurikenMultiHitAndFourWeaponCap(t *testing.T) {
	// 验证 4 把武器上限：持有 4 把武器后 BuildUpgradeCards 不再刷出第 5 把新武器
	lvls := map[string]int{"weapon_sword": 1, "weapon_dagger": 1, "weapon_shuriken": 1, "weapon_thunder": 1}
	for seed := int64(0); seed < 20; seed++ {
		for _, c := range BuildUpgradeCards(lvls, seed) {
			if c.Category == "weapon" && lvls[c.UpgradeID] == 0 {
				t.Fatalf("BuildUpgradeCards must not offer a 5th new weapon, got %s", c.UpgradeID)
			}
		}
	}

	r := newTestRoom(t, ModeCoop, 5, "a")
	p := r.players["a"]
	for _, u := range UpgradePool {
		p.upgradeLevels[u.ID] = u.MaxLevel
	}
	boss := r.newMonster(StageBossSpec, 50, 2.1, 0, 0)
	r.monsters = append(r.monsters, boss)
	for i := 0; i < 6; i++ {
		r.firePlayerWeapons(p)
	}
	var homing, pierce, orbit bool
	for _, pr := range r.projectiles {
		homing = homing || pr.homing
		pierce = pierce || pr.pierce > 0 && !pr.orbit
		orbit = orbit || pr.orbit
	}
	kinds := map[string]bool{}
	for _, z := range r.zones {
		kinds[z.kind] = true
	}
	if !homing || !pierce || !orbit || !kinds["thunder"] || !kinds["fire"] || !kinds["heal"] || !kinds["bagua"] {
		t.Fatalf("weapons not differentiated: homing=%v pierce=%v orbit=%v zones=%v", homing, pierce, orbit, kinds)
	}
	if EvolvedTitle("weapon_sword", p.upgradeLevels) != "万剑归宗" {
		t.Fatalf("expected sword evolution")
	}

	// 验证八卦旋镖在 1v1 命中对手不会消失且 0.5 秒冷却后能再次命中
	rDuel := newTestRoom(t, ModeDuel, 2, "a", "b")
	rDuel.players["a"].upgradeLevels = map[string]int{"weapon_shuriken": 2}
	rDuel.players["a"].x, rDuel.players["a"].y = 0, 0
	rDuel.players["b"].x, rDuel.players["b"].y = 2.1, 0
	rDuel.firePlayerWeapons(rDuel.players["a"])
	hp0 := rDuel.players["b"].hp
	for i := 0; i < 16; i++ { // 0.8s，足够命中并经过冷却
		rDuel.stepProjectiles()
	}
	if !rDuel.hasOrbiters("a") {
		t.Fatalf("orbiting shuriken must not disappear on first PvP hit")
	}
	if rDuel.players["b"].hp >= hp0 {
		t.Fatalf("orbiting shuriken should damage duel opponent, hp stayed %d", hp0)
	}
}

func TestRelicsMonsterBehaviorsBoundsAndStageBossRotation(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "a")
	p := r.players["a"]
	for i := 0; i < 4; i++ {
		r.grantRandomRelic(p)
	}
	for si, id := range p.relics {
		rs, ok := FindRelic(id)
		if !ok || rs.Slot != RelicSlots[si] {
			t.Fatalf("slot %d not filled correctly: %q", si, id)
		}
	}
	// 4 槽装满凡品后，再开宝箱应为随机法宝升阶（凡→灵→宝→仙→鸿蒙）；全部满 5 阶才折算 +50 灵币
	r.grantRandomRelic(p)
	totalTiers := p.relicTiers[0] + p.relicTiers[1] + p.relicTiers[2] + p.relicTiers[3]
	if totalTiers != 5 {
		t.Fatalf("expected 5th chest to enhance one relic to tier 2 (total=5), got %d", totalTiers)
	}
	for si := 0; si < 4; si++ {
		p.relicTiers[si] = 5
	}
	coins := p.coinsCollected
	r.grantRandomRelic(p)
	if p.coinsCollected != coins+50 {
		t.Fatalf("all tier-5 relics must convert to +50 coins, got delta=%d", p.coinsCollected-coins)
	}
	// 局内云游道商灵币升品（100% 不掉级）
	rForge := newTestRoom(t, ModeCoop, 5, "f")
	fp := rForge.players["f"]
	fp.coinsCollected = 200
	if !rForge.upgradeRelicWithCoins(fp, "crown") || fp.relicTiers[0] != 1 {
		t.Fatalf("expected empty crown slot purchase to tier 1")
	}
	if !rForge.upgradeRelicWithCoins(fp, "crown") || fp.relicTiers[0] != 2 {
		t.Fatalf("expected crown slot coin upgrade to tier 2, got %d", fp.relicTiers[0])
	}

	// 太极替身符免死
	r2 := newTestRoom(t, ModeCoop, 5, "q")
	q := r2.players["q"]
	q.relics[3] = "relic_taiji_charm"
	r2.damagePlayer(q, 9999, nil)
	if q.downed || q.hp <= 0 {
		t.Fatalf("taiji charm should prevent death once")
	}
	r2.damagePlayer(q, 9999, nil)
	if !q.downed {
		t.Fatalf("taiji charm must be on cooldown")
	}

	// 靠右墙刷怪、远程后撤、冲锋、治疗怪、分裂怪、玄坛石尊 3 招轮换全部裁剪在 [-28, 28] 内
	r3 := newTestRoom(t, ModeCoop, 5, "a")
	r3.players["a"].x = arenaHalfBound
	for i := 0; i < 20; i++ {
		r3.spawnMonster(NormalMonsters[2], 1)
	}
	for _, m := range r3.monsters {
		if m.x < -arenaHalfBound || m.x > arenaHalfBound || m.y < -arenaHalfBound || m.y > arenaHalfBound {
			t.Fatalf("spawned monster out of arena bounds: %+v", m)
		}
	}

	r4 := newTestRoom(t, ModeCoop, 5, "a")
	ranged := r4.newMonster(NormalMonsters[2], 1, 9, 0, 0)
	dasher := r4.newMonster(NormalMonsters[3], 1, 4, 0, 0)
	buffer := r4.newMonster(NormalMonsters[4], 1, 5, 2, 0)
	wounded := r4.newMonster(NormalMonsters[0], 1, 6, 2, 0)
	wounded.hp = 10
	stageBoss := r4.newMonster(StageBossSpec, 1, 7, 0, 0)
	ranged.actionCd, dasher.actionCd, buffer.actionCd, stageBoss.actionCd = 0, 0, 0, 0
	r4.monsters = append(r4.monsters, ranged, dasher, buffer, wounded, stageBoss)
	r4.stepMonsters()
	if dasher.windup <= 0 {
		t.Fatalf("dasher must enter windup before charging")
	}
	if wounded.hp <= 10 {
		t.Fatalf("buffer monster must heal nearby wounded monster")
	}
	// 玄坛石尊连放 3 招：0=红圈砸地，1=9发扇形弹幕，2=召唤3小妖
	stageBoss.actionCd = 0
	r4.bossAction(stageBoss, r4.players["a"], 0)
	stageBoss.actionCd = 0
	r4.bossAction(stageBoss, r4.players["a"], 0)
	if len(r4.zones) < 3 || len(r4.projectiles) < 9 || len(r4.pendingMonsters) < 3 {
		t.Fatalf("stage boss 3-pattern rotation incomplete: zones=%d proj=%d summons=%d", len(r4.zones), len(r4.projectiles), len(r4.pendingMonsters))
	}
}

func TestThreeNewBossesFormationsWeeklyAffixAndDaoxinRevivePersistence(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "a", "b")
	r.players["a"].x, r.players["a"].y = 2, 0
	r.players["b"].x, r.players["b"].y = -2, 0
	toad := r.newMonster(BossGoldToadSpec, 1, 5, 0, 0)
	lantern := r.newMonster(BossLanternSpiritSpec, 1, 6, 0, 0)
	lantern.hp = lantern.maxHp / 2
	drake := r.newMonster(BossThunderDrakeSpec, 1, 7, 0, 0)
	for round := 0; round < 3; round++ {
		r.bossAction(toad, r.players["a"], 0)
		r.bossAction(lantern, r.players["a"], 0)
		r.bossAction(drake, r.players["a"], 0)
	}
	if len(r.zones) < 8 || len(r.projectiles) < 18 || len(r.pendingMonsters) < 4 {
		t.Fatalf("3 new bosses must produce zones/projectiles/summons, got z=%d p=%d s=%d", len(r.zones), len(r.projectiles), len(r.pendingMonsters))
	}
	if lantern.hp <= lantern.maxHp/2 {
		t.Fatalf("boss_lantern_spirit pattern 2 should self-heal")
	}
	if drake.windup <= 0 {
		t.Fatalf("boss_thunder_drake pattern 2 should enter dash windup")
	}
	toad.hp = 0
	r.onMonsterKilled(toad, "a")
	hasMerchant := false
	for _, sh := range r.shrines {
		if sh.kind == "shrine_wandering_merchant" {
			hasMerchant = true
		}
	}
	if !hasMerchant {
		t.Fatalf("killing mid-boss should spawn shrine_wandering_merchant")
	}

	reqCoop := protocol.CreateSessionRequest{MatchID: "m_form", RoomID: "r_form", Mode: ModeCoop, MaxPlayers: 5, FormationID: "formation_dizai", WeeklyAffixID: "wuxing_jin"}
	rf := NewBattleRoom(reqCoop, "s", nil)
	rf.Stop()
	<-rf.stopped
	rf.handleJoin(ticket.BattleClaims{RoomID: rf.roomID, PlayerID: "p1", Nickname: "p1", HeroID: "hero_daotong", PveForgeLevel: 10}, nil)
	rf.handleJoin(ticket.BattleClaims{RoomID: rf.roomID, PlayerID: "p2", Nickname: "p2", HeroID: "hero_lingyi"}, nil)
	p1 := rf.players["p1"]
	if p1.pveForgeLevel != 10 || p1.maxHp <= 150 {
		t.Fatalf("PvE coop must apply formation_dizai + PveForgeLevel=10, got forge=%d maxHp=%d", p1.pveForgeLevel, p1.maxHp)
	}
	p1.upgradeLevels["passive_daoxin_stack"] = 1
	p1.daoxinStacks = 3
	p1.downed = true
	p1.hp = 0
	rf.players["p2"].x, rf.players["p2"].y = p1.x, p1.y
	for i := 0; i < 60 && p1.downed; i++ {
		rf.stepPlayers()
	}
	if p1.downed || p1.daoxinStacks != 3 {
		t.Fatalf("daoxinStacks must persist through revive, downed=%v stacks=%d", p1.downed, p1.daoxinStacks)
	}
}

func TestRotationModesCloneGuardFurnaceAndPolarityDoufaFairPreset(t *testing.T) {
	rc := NewBattleRoom(protocol.CreateSessionRequest{MatchID: "m_cl", RoomID: "r_cl", Mode: ModeSkillClone, MaxPlayers: 5, CloneWeaponID: "weapon_thunder"}, "s", nil)
	rc.Stop()
	<-rc.stopped
	rc.handleJoin(ticket.BattleClaims{RoomID: rc.roomID, PlayerID: "c1", Nickname: "c1", HeroID: "hero_daotong", PveForgeLevel: 20}, nil)
	if rc.players["c1"].upgradeLevels["weapon_thunder"] != 1 || rc.players["c1"].upgradeLevels["weapon_sword"] != 0 {
		t.Fatalf("skill_clone must lock starter weapon to weapon_thunder, got %+v", rc.players["c1"].upgradeLevels)
	}
	if !rc.useFreePreset || rc.players["c1"].pveForgeLevel != 0 {
		t.Fatalf("skill_clone must force useFreePreset=true and zero pveForgeLevel")
	}
	for _, card := range BuildUpgradeCardsForMode(rc.players["c1"].upgradeLevels, 7, rc.cloneWeaponID) {
		if card.Category == "weapon" && card.UpgradeID != "weapon_thunder" {
			t.Fatalf("skill_clone must not offer other weapons, got %s", card.UpgradeID)
		}
	}

	rg := NewBattleRoom(protocol.CreateSessionRequest{MatchID: "m_gf", RoomID: "r_gf", Mode: ModeGuardFurnace, MaxPlayers: 5}, "s", nil)
	rg.Stop()
	<-rg.stopped
	rg.handleJoin(ticket.BattleClaims{RoomID: rg.roomID, PlayerID: "g1", Nickname: "g1", HeroID: "hero_daotong"}, nil)
	rg.players["g1"].x, rg.players["g1"].y = 10, 0
	m := rg.newMonster(NormalMonsters[0], 1, 0.5, 0, 0)
	m.touchCd = 0
	rg.monsters = append(rg.monsters, m)
	rg.stepMonsters()
	if rg.furnaceHp >= rg.furnaceMaxHp {
		t.Fatalf("monster near (0,0) must damage central furnace, hp=%d/%d", rg.furnaceHp, rg.furnaceMaxHp)
	}
	hpAfterHit := rg.furnaceHp
	rg.pickups = append(rg.pickups, &pickupState{entityID: 9999, kind: "coin", x: 10, y: 0, value: 5})
	rg.stepPickups()
	if rg.furnaceHp <= hpAfterHit {
		t.Fatalf("picking up coin in guard_furnace must heal furnace, before=%d after=%d", hpAfterHit, rg.furnaceHp)
	}
	rg.furnaceHp = 0
	rg.stepSimulation()
	if !rg.settled {
		t.Fatalf("guard_furnace must settle when furnaceHp reaches 0")
	}

	rp := NewBattleRoom(protocol.CreateSessionRequest{MatchID: "m_pol", RoomID: "r_pol", Mode: ModePolarityDoufa, MaxPlayers: 10, ExpectedPlayerIDs: []string{"p1", "p2"}}, "s", nil)
	rp.Stop()
	<-rp.stopped
	rp.handleJoin(ticket.BattleClaims{RoomID: rp.roomID, PlayerID: "p1", Nickname: "p1", HeroID: "hero_daotong", PveForgeLevel: 20}, nil)
	rp.handleJoin(ticket.BattleClaims{RoomID: rp.roomID, PlayerID: "p2", Nickname: "p2", HeroID: "hero_leixiu", PveForgeLevel: 20}, nil)
	if rp.polarity != "yang" || !rp.useFreePreset || rp.players["p1"].pveForgeLevel != 0 {
		t.Fatalf("polarity_doufa must start yang with fair preset, got pol=%s fair=%v forge=%d", rp.polarity, rp.useFreePreset, rp.players["p1"].pveForgeLevel)
	}
	for i := 0; i < 510 && !rp.settled; i++ {
		clearOffers(rp)
		rp.stepSimulation()
	}
	if rp.polarity != "yin" {
		t.Fatalf("polarity_doufa must flip to yin after 25s, got %s", rp.polarity)
	}
}

func TestInputRejectsNonFiniteVector(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "p1")
	p := r.players["p1"]

	for _, tc := range []struct{ x, y float32 }{
		{float32(math.NaN()), 0},
		{0, float32(math.Inf(1))},
		{float32(math.Inf(-1)), float32(math.Inf(1))},
		{1e38, 1e38},
	} {
		r.handleClientMsg("p1", protocol.ClientMessage{Type: "input", MoveX: tc.x, MoveY: tc.y})
		r.stepSimulation()
		if math.IsNaN(float64(p.inputX)) || math.IsInf(float64(p.inputX), 0) ||
			math.IsNaN(float64(p.inputY)) || math.IsInf(float64(p.inputY), 0) ||
			math.IsNaN(float64(p.x)) || math.IsInf(float64(p.x), 0) ||
			math.IsNaN(float64(p.y)) || math.IsInf(float64(p.y), 0) {
			t.Fatalf("non-finite input (%v,%v) poisoned player state: in=(%v,%v) pos=(%v,%v)", tc.x, tc.y, p.inputX, p.inputY, p.x, p.y)
		}
	}
}

func TestAbandonedRoomTimeoutCooldownFloorAndPickupCompaction(t *testing.T) {
	// 1. 空房（从未连入）超阈值自动回收并回调 onSettled
	settledID := ""
	rEmpty := NewBattleRoom(protocol.CreateSessionRequest{MatchID: "m_empty", RoomID: "r_empty", Mode: ModeCoop, MaxPlayers: 5}, "s", func(id string) {
		settledID = id
	})
	rEmpty.Stop()
	<-rEmpty.stopped
	rEmpty.abandonedTimeoutSec = 0.25
	stopped := false
	for i := 0; i < 10; i++ {
		if rEmpty.stepTickLocked() {
			stopped = true
			break
		}
	}
	if !stopped || settledID != "r_empty" {
		t.Fatalf("abandoned unsettled empty room must stop and invoke onSettled, stopped=%v id=%q", stopped, settledID)
	}

	// 2. passive_cooldown 不得回退低于 0.45 的既得减冷却加成 + 满级升级池不溢出 MaxLevel
	r := newTestRoom(t, ModeCoop, 5, "p1")
	p := r.players["p1"]
	p.cooldownMult = 0.40
	p.pendingOffer = &protocol.UpgradeOfferView{
		OfferID: 1,
		Choices: []protocol.UpgradeCardView{{UpgradeID: "passive_cooldown", NextLevel: 2}},
	}
	r.applyUpgradeChoice(p, "passive_cooldown")
	if p.cooldownMult > 0.401 {
		t.Fatalf("passive_cooldown regressed lower cooldownMult from 0.40 to %.3f", p.cooldownMult)
	}

	for _, u := range UpgradePool {
		p.upgradeLevels[u.ID] = u.MaxLevel
	}
	cards := BuildUpgradeCardsForMode(p.upgradeLevels, 123, "")
	if len(cards) != 1 || cards[0].UpgradeID != "bonus_recover_qi" {
		t.Fatalf("maxed upgrade pool should emit bonus_recover_qi fallback instead of exceeding MaxLevel, got %+v", cards)
	}
	p.hp = 10
	coinsBefore := p.coinsCollected
	p.pendingOffer = &protocol.UpgradeOfferView{OfferID: 2, Choices: cards}
	r.applyUpgradeChoice(p, "bonus_recover_qi")
	if p.hp <= 10 || p.coinsCollected != coinsBefore+25 {
		t.Fatalf("bonus_recover_qi should heal and grant coins cleanly, hp=%d coinsDelta=%d", p.hp, p.coinsCollected-coinsBefore)
	}
	for _, u := range UpgradePool {
		if p.upgradeLevels[u.ID] > u.MaxLevel {
			t.Fatalf("upgrade %s exceeded MaxLevel %d: got %d", u.ID, u.MaxLevel, p.upgradeLevels[u.ID])
		}
	}

	// 3. 掉落物超过上限时无损归并，总数受控且总经验/灵石守恒
	totalVal := 0
	for i := 0; i < maxPickupsInArena+45; i++ {
		val := 5 + (i % 4)
		totalVal += val
		r.appendPickup(&pickupState{entityID: int64(2000 + i), kind: "xp", spriteID: "original-base__item_magnet", x: 1, y: 1, value: val})
	}
	if len(r.pickups) > maxPickupsInArena {
		t.Fatalf("pickups exceeded arena cap %d: got %d", maxPickupsInArena, len(r.pickups))
	}
	keptVal := 0
	for _, pk := range r.pickups {
		keptVal += pk.value
	}
	if keptVal != totalVal {
		t.Fatalf("compacted pickups lost XP value: expected %d got %d", totalVal, keptVal)
	}
}

func TestDoufaSnapshotIsolationWave8ScalingAndGuardFurnaceBossSkills(t *testing.T) {
	// 1. 斗法快照按阵营过滤怪物、弹幕、掉落、红圈
	rd := NewBattleRoom(protocol.CreateSessionRequest{
		MatchID: "m_iso", RoomID: "r_iso", Mode: ModeDoufa, MaxPlayers: 4, ExpectedPlayerIDs: []string{"t0", "t1"},
	}, "s", nil)
	rd.Stop()
	<-rd.stopped
	rd.handleJoin(ticket.BattleClaims{RoomID: rd.roomID, PlayerID: "t0", Nickname: "t0", HeroID: "hero_daotong"}, nil)
	rd.handleJoin(ticket.BattleClaims{RoomID: rd.roomID, PlayerID: "t1", Nickname: "t1", HeroID: "hero_daotong"}, nil)
	rd.monsters = append(rd.monsters, rd.newMonster(NormalMonsters[0], 1, -70, 0, 0), rd.newMonster(NormalMonsters[0], 1, 70, 0, 1))
	rd.appendPickup(&pickupState{entityID: 8001, kind: "xp", x: -70, y: 1, value: 5})
	rd.appendPickup(&pickupState{entityID: 8002, kind: "xp", x: 70, y: 1, value: 5})
	rd.spawnZone("boss_slam", nil, 0, true, -70, 2, 2.0, 0.5, 0.5, 0, 10, 0)
	rd.spawnZone("boss_slam", nil, 1, true, 70, 2, 2.0, 0.5, 0.5, 0, 10, 0)

	snap0 := rd.buildSnapshotForTeam(0)
	snap1 := rd.buildSnapshotForTeam(1)
	if len(snap0.Monsters) != 1 || snap0.Monsters[0].X > 0 || len(snap0.Pickups) != 1 || snap0.Pickups[0].X > 0 || len(snap0.Zones) != 1 || snap0.Zones[0].X > 0 {
		t.Fatalf("team 0 snapshot leaked enemy-side entities: m=%+v p=%+v z=%+v", snap0.Monsters, snap0.Pickups, snap0.Zones)
	}
	if len(snap1.Monsters) != 1 || snap1.Monsters[0].X < 0 || len(snap1.Pickups) != 1 || snap1.Pickups[0].X < 0 || len(snap1.Zones) != 1 || snap1.Zones[0].X < 0 {
		t.Fatalf("team 1 snapshot leaked enemy-side entities: m=%+v p=%+v z=%+v", snap1.Monsters, snap1.Pickups, snap1.Zones)
	}

	// 2. 第 8 波关底 Boss 按队伍人数平滑缩放（单人 1.0，四人更高）
	rSolo := newTestRoom(t, ModeCoop, 5, "s1")
	rSolo.wave = maxWaveNormal
	rSolo.stepSpawning()
	rQuad := newTestRoom(t, ModeCoop, 5, "q1", "q2", "q3", "q4")
	rQuad.wave = maxWaveNormal
	rQuad.stepSpawning()
	var soloBossHp, quadBossHp int
	for _, m := range rSolo.monsters {
		if m.spec.IsBoss {
			soloBossHp = m.maxHp
		}
	}
	for _, m := range rQuad.monsters {
		if m.spec.IsBoss {
			quadBossHp = m.maxHp
		}
	}
	if soloBossHp == 0 || quadBossHp <= soloBossHp {
		t.Fatalf("expected 4-player wave 8 boss maxHp > solo maxHp, got solo=%d quad=%d", soloBossHp, quadBossHp)
	}

	// 3. 护炉守阵中 Boss 朝灵炉推进时仍会对附近修士施法 + 铜铃卫支持次要铜铃弹幕技能
	rg := newTestRoom(t, ModeGuardFurnace, 5, "g1")
	rg.players["g1"].x, rg.players["g1"].y = 6.0, 0 // 离炉比 Boss 更远或 Boss 更贴近炉
	boss := rg.newMonster(MiniBossSpec, 1, 2.0, 0, 0)
	boss.actionCd = 0
	boss.bossAI.skillCds = [3]float32{4.0, 0, 4.0} // 主砸地在冷却，应释放 6 向铜铃弹幕
	rg.monsters = append(rg.monsters, boss)
	rg.stepMonsters()
	if len(rg.projectiles) < 6 {
		t.Fatalf("guard_furnace boss should still cast secondary multi-skill projectiles while marching on furnace, got proj=%d", len(rg.projectiles))
	}
}

func TestPetSyncAndDoufaAirdropTauntZeroStatDiff(t *testing.T) {
	rd := NewBattleRoom(protocol.CreateSessionRequest{
		MatchID: "m_pet", RoomID: "r_pet", Mode: ModeDoufa, MaxPlayers: 4, ExpectedPlayerIDs: []string{"p0", "p1"},
	}, "s", nil)
	rd.Stop()
	<-rd.stopped

	// p0 未传灵宠默认青云小灵狐 + 装备斗法空投喜报旗；p1 携带醒狮年兽崽
	rd.handleJoin(ticket.BattleClaims{
		RoomID: rd.roomID, PlayerID: "p0", Nickname: "招财道长", HeroID: "hero_daotong",
		EquippedTauntID: "taunt_airdrop_caishen",
	}, nil)
	rd.handleJoin(ticket.BattleClaims{
		RoomID: rd.roomID, PlayerID: "p1", Nickname: "醒狮道友", HeroID: "hero_lingyi",
		EquippedPetID: "pet_nian_lion_cub",
	}, nil)

	snap := rd.buildSnapshotForTeam(0)
	if len(snap.Players) != 2 {
		t.Fatalf("expected 2 players, got %d", len(snap.Players))
	}
	if snap.Players[0].EquippedPetID != "pet_fox_free" || snap.Players[0].EquippedTauntID != "taunt_airdrop_caishen" {
		t.Fatalf("unexpected p0 pet/taunt sync: %+v", snap.Players[0])
	}
	if snap.Players[1].EquippedPetID != "pet_nian_lion_cub" || snap.Players[1].EquippedTauntID != "" {
		t.Fatalf("unexpected p1 pet/taunt sync: %+v", snap.Players[1])
	}

	// 空投精英的数值在有无嘲讽旗时必须严格一致（0 数值红线）
	rd.spawnCounter = 0
	rd.sendEliteTo(1, rd.players["p0"])
	eWithTaunt := rd.pendingMonsters[len(rd.pendingMonsters)-1]
	rd.spawnCounter = 0
	rd.sendEliteTo(0, rd.players["p1"])
	eNoTaunt := rd.pendingMonsters[len(rd.pendingMonsters)-1]
	if eWithTaunt.maxHp != eNoTaunt.maxHp || eWithTaunt.spec.TouchDmg != eNoTaunt.spec.TouchDmg {
		t.Fatalf("airdrop taunt banner must never alter elite stats: with=%+v without=%+v", eWithTaunt, eNoTaunt)
	}
}

func TestHexMilestoneOffersRerollAndRuleModifiers(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "a")
	p := r.players["a"]

	// 团队 Lv.3 里程碑应下发 3 张天命海克斯（category=="hex", IsHexOffer==true），重随保持海克斯池
	r.teamLevel[0] = 3
	r.triggerTeamUpgradeOffers(0)
	if p.pendingOffer == nil || !p.pendingOffer.IsHexOffer || len(p.pendingOffer.Choices) != 3 {
		t.Fatalf("expected 3-choice hex offer at Lv.3, got %+v", p.pendingOffer)
	}
	for _, c := range p.pendingOffer.Choices {
		if c.Category != "hex" {
			t.Fatalf("Lv.3 milestone card must be hex, got %+v", c)
		}
	}
	r.handleClientMsg("a", protocol.ClientMessage{Type: "reroll_upgrade"})
	if !p.pendingOffer.IsHexOffer || len(p.pendingOffer.Choices) != 3 || p.pendingOffer.Choices[0].Category != "hex" {
		t.Fatalf("rerolling a hex offer must stay in hex pool, got %+v", p.pendingOffer)
	}

	// 验证不动如山（站定 >=0.8s 增伤且降冷却）与血燃道心（半血以下增伤+击杀回血）
	baseDmg := r.effectiveDamageMult(p)
	p.upgradeLevels["hex_still_turret"] = 1
	p.stillSec = 1.0
	if r.effectiveDamageMult(p) <= baseDmg*1.20 {
		t.Fatalf("hex_still_turret should boost damage when standing still")
	}
	p.stillSec = 0
	p.upgradeLevels["hex_vamp_frenzy"] = 1
	p.hp = p.maxHp / 3
	if r.effectiveDamageMult(p) <= baseDmg*1.30 {
		t.Fatalf("hex_vamp_frenzy should boost damage below 50%% hp")
	}
	hpBefore := p.hp
	mob := r.newMonster(NormalMonsters[0], 1, 2, 0, 0)
	r.onMonsterKilled(mob, p.playerID)
	if p.hp != hpBefore+3 {
		t.Fatalf("hex_vamp_frenzy should heal +3 on low-hp kill, got %d -> %d", hpBefore, p.hp)
	}

	// 验证灵珠爆煞（拾取经验触发 xp_nova 冲击波）
	p.upgradeLevels["hex_xp_nova"] = 1
	r.pickups = append(r.pickups, &pickupState{entityID: 9001, kind: "xp", x: p.x, y: p.y, value: 5})
	r.zones = nil
	r.stepPickups()
	foundNova := false
	for _, z := range r.zones {
		if z.kind == "xp_nova" {
			foundNova = true
		}
	}
	if !foundNova {
		t.Fatalf("hex_xp_nova must spawn xp_nova zone on pickup")
	}

	// 验证剑走偏锋（最大气血 -25%，伤害 +45%）
	p2 := r.players["a"]
	maxHp0 := p2.maxHp
	p2.pendingOffer = &protocol.UpgradeOfferView{
		IsHexOffer: true,
		Choices:    []protocol.UpgradeCardView{{UpgradeID: "hex_glass_cannon", Category: "hex"}},
	}
	r.applyUpgradeChoice(p2, "hex_glass_cannon")
	if p2.maxHp >= maxHp0 || p2.upgradeLevels["hex_glass_cannon"] != 1 {
		t.Fatalf("hex_glass_cannon must reduce maxHp and activate, before=%d after=%d", maxHp0, p2.maxHp)
	}
}

func TestWeaponSynergiesAndThreeHeroResonance(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "a")
	p := r.players["a"]

	// 1. 雷火交加（掌心雷 + 三昧火符）触发 combo_blast
	p.upgradeLevels["weapon_thunder"] = 2
	p.upgradeLevels["weapon_molotov"] = 2
	if !HasSynergy(p.upgradeLevels, "syn_thunder_fire") {
		t.Fatalf("expected syn_thunder_fire active")
	}
	r.zones = nil
	r.spawnZone("fire", p, 0, false, 3, 0, 2.0, 0, 3.0, 0.5, 10, 0)
	r.spawnZone("thunder", p, 0, false, 3.5, 0, 2.0, 0, 0.3, 0, 20, 0)
	hasCombo := false
	for _, z := range r.zones {
		if z.kind == "combo_blast" {
			hasCombo = true
		}
	}
	if !hasCombo {
		t.Fatalf("thunder near fire with syn_thunder_fire must trigger combo_blast")
	}

	// 2. 寒露冰刃（飞刀 + 灵葫）附带寒霜减速 + 破冰增伤
	p.upgradeLevels["weapon_dagger"] = 2
	p.upgradeLevels["weapon_gourd"] = 2
	m := r.newMonster(NormalMonsters[0], 10, p.x+1.0, p.y, 0)
	r.monsters = []*monsterState{m}
	pr := r.newProjectile(p, "abilities__ability_dagger", 0, 16, 20, 1.5, 1.0)
	pr.sourceWeapon = "weapon_dagger"
	r.stepProjectiles()
	if m.chillSec <= 0 {
		t.Fatalf("syn_frost_blade dagger hit must apply chillSec, got %v", m.chillSec)
	}

	// 3. 万剑八卦（飞剑 + 天书）额外分裂剑气 + 回血
	p.upgradeLevels["weapon_sword"] = 2
	p.upgradeLevels["weapon_book"] = 2
	p.synergyCd = 0
	p.hp = p.maxHp - 10
	r.projectiles = nil
	r.firePlayerWeapons(p)
	if p.hp <= p.maxHp-10 {
		t.Fatalf("syn_sword_bagua should heal caster on sword volley")
	}
	snap := r.buildSnapshotForTeam(-1)
	if len(snap.Players[0].ActiveSynergies) != 3 {
		t.Fatalf("expected 3 active synergies in snapshot, got %+v", snap.Players[0].ActiveSynergies)
	}

	// 4. 3 种不同英雄存活时触发五行合鸣并授予 3s 冷却加速
	rSquad := newTestRoom(t, ModeCoop, 5)
	for _, h := range []struct{ id, hero string }{{"p1", "hero_daotong"}, {"p2", "hero_lingyi"}, {"p3", "hero_leixiu"}} {
		rSquad.handleJoin(ticket.BattleClaims{RoomID: rSquad.roomID, PlayerID: h.id, Nickname: h.id, HeroID: h.hero}, nil)
	}
	rSquad.triggerWuxingResonance()
	if rSquad.players["p1"].hasteBoostSec <= 0 {
		t.Fatalf("3+ distinct heroes must grant hasteBoostSec on wuxing resonance")
	}
}

func TestFirecrackerBarrelsAndGreedAltarRiskReward(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "a")
	p := r.players["a"]

	// 1. 爆竹桶刷新、引爆清怪、打出首领 1.2s 破绽并连锁引爆邻近桶
	r.elapsedSec = 20
	r.stepBarrels()
	if len(r.barrels) != 1 {
		t.Fatalf("expected 1 firecracker barrel spawned, got %d", len(r.barrels))
	}
	b1 := r.barrels[0]
	b2 := &barrelState{entityID: 9999, team: 0, x: b1.x + 2.0, y: b1.y}
	r.barrels = append(r.barrels, b2)
	boss := r.newMonster(MiniBossSpec, 2.0, b1.x+1.5, b1.y, 0)
	r.monsters = []*monsterState{boss}
	hpBefore := boss.hp
	r.detonateBarrel(b1, p.playerID)
	if !b1.exploded || !b2.exploded {
		t.Fatalf("detonating b1 must chain-detonate neighboring b2")
	}
	if boss.hp >= hpBefore || boss.vulnerableSec < 1.0 {
		t.Fatalf("firecracker blast must damage boss and expose 1.2s vulnerability, hp=%d/%d vuln=%v", boss.hp, hpBefore, boss.vulnerableSec)
	}

	// 2. 贪财聚妖坛激活召出 greedBounty 精英，击杀掉双倍法宝宝箱 + 80 灵币
	r.shrines = []*shrineState{{
		shrineID: "greed_1",
		kind:     "shrine_greed_altar",
		title:    "贪财聚妖坛",
		x:        p.x,
		y:        p.y,
		radius:   3.0,
		progress: 0.99,
	}}
	r.pendingMonsters = nil
	r.stepShrines()
	if len(r.pendingMonsters) != 1 || !r.pendingMonsters[0].greedBounty {
		t.Fatalf("completing greed altar must spawn greedBounty elite, got %+v", r.pendingMonsters)
	}
	greedElite := r.pendingMonsters[0]
	r.pickups = nil
	coinsBefore := p.coinsCollected
	r.onMonsterKilled(greedElite, p.playerID)
	chestCount := 0
	for _, pk := range r.pickups {
		if pk.kind == "chest" {
			chestCount++
		}
	}
	if chestCount < 2 || p.coinsCollected < coinsBefore+80 {
		t.Fatalf("greed elite kill must drop >=2 chests and +80 coins, chests=%d coinDelta=%d", chestCount, p.coinsCollected-coinsBefore)
	}
}
