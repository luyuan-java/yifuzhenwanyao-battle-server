package sim

import (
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
	coins := p.coinsCollected
	r.grantRandomRelic(p)
	if p.coinsCollected != coins+30 {
		t.Fatalf("full relic slots must convert to coins")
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
