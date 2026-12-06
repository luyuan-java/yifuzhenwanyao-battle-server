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
	}
}

func TestDuelPvpSettlesWithWinnerAndNoMonsters(t *testing.T) {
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
}

func TestDuelWaitsForOpponent(t *testing.T) {
	r := newTestRoom(t, ModeDuel, 2, "a")
	for i := 0; i < 50; i++ {
		r.stepSimulation()
	}
	if r.phase != "waiting_opponent" || r.elapsedSec != 0 || r.settled {
		t.Fatalf("duel must wait for opponent, phase=%s elapsed=%v", r.phase, r.elapsedSec)
	}
}

func TestDoufaTeamsMirroredAndGaugeSendsElite(t *testing.T) {
	r := newTestRoom(t, ModeDoufa, 10, "a", "b", "c", "d")
	if r.players["a"].team != 0 || r.players["b"].team != 1 || r.players["a"].x > -60 || r.players["b"].x < 60 {
		t.Fatalf("doufa teams must spawn in mirrored arenas: a=%+v b=%+v", r.players["a"].x, r.players["b"].x)
	}
	for i := 0; i < 25 && len(r.pendingMonsters) == 0; i++ {
		m := r.newMonster(NormalMonsters[0], 1, -70, 0)
		m.hp = 0
		r.onMonsterKilled(m, "a")
	}
	if r.teamScores[0] <= 0 {
		t.Fatalf("expected team 0 score to grow")
	}
	if len(r.pendingMonsters) != 1 || !r.pendingMonsters[0].elite || r.pendingMonsters[0].x < 60 {
		t.Fatalf("expected one elite airdropped into team 1 arena, got %+v", r.pendingMonsters)
	}
}

func TestWeaponMechanicsDifferentiatedAndEvolution(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "a")
	p := r.players["a"]
	for _, u := range UpgradePool {
		p.upgradeLevels[u.ID] = u.MaxLevel
	}
	r.monsters = append(r.monsters, r.newMonster(StageBossSpec, 50, 3, 0))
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
	snap := r.buildSnapshot()
	evolved := false
	for _, ab := range snap.Players[0].ActiveAbilities {
		evolved = evolved || ab.Evolved
	}
	if !evolved || len(snap.Zones) == 0 {
		t.Fatalf("snapshot must expose evolved abilities and zones")
	}
}

func TestRelicsMonsterBehaviorsAndBossTelegraph(t *testing.T) {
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
	if len(r.buildSnapshot().Players[0].Relics) != 4 {
		t.Fatalf("snapshot must expose 4 relics")
	}

	// 太极替身符免死
	q := newTestRoom(t, ModeCoop, 5, "q").players["q"]
	q.relics[3] = "relic_taiji_charm"
	r2 := newTestRoom(t, ModeCoop, 5)
	r2.players["q"] = q
	r2.damagePlayer(q, 9999, nil)
	if q.downed || q.hp <= 0 {
		t.Fatalf("taiji charm should prevent death once")
	}
	r2.damagePlayer(q, 9999, nil)
	if !q.downed {
		t.Fatalf("taiji charm must be on cooldown")
	}

	// 远程小妖发射妖弹、铜铃卫红圈预警、山魈分裂
	r3 := newTestRoom(t, ModeCoop, 5, "a")
	ranged := r3.newMonster(NormalMonsters[2], 1, 9, 0)
	boss := r3.newMonster(MiniBossSpec, 1, 6, 0)
	ranged.actionCd, boss.actionCd = 0, 0
	r3.monsters = append(r3.monsters, ranged, boss)
	r3.stepMonsters()
	hostileProj, slam := false, false
	for _, pr := range r3.projectiles {
		hostileProj = hostileProj || pr.hostile
	}
	for _, z := range r3.zones {
		slam = slam || (z.hostile && z.warnSec > 0)
	}
	if !hostileProj || !slam {
		t.Fatalf("expected ranged orb and boss telegraph, proj=%v slam=%v", hostileProj, slam)
	}
	split := r3.newMonster(NormalMonsters[5], 1, 0, 5)
	split.hp = 0
	r3.onMonsterKilled(split, "a")
	if len(r3.pendingMonsters) != 2 {
		t.Fatalf("splitter must spawn 2 children, got %d", len(r3.pendingMonsters))
	}
}
