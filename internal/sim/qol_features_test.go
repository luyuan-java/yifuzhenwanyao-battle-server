package sim

import (
	"testing"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
)

func TestUpgradeBanishExcludesCardForeverAndDecrementsCounter(t *testing.T) {
	r := newTestRoom(t, "solo", 1, "p1")
	r.teamXp[0] = r.nextLevelXp[0]
	r.processTeamLevelUps()

	p := r.players["p1"]
	if p.pendingOffer == nil || len(p.pendingOffer.Choices) < 2 {
		t.Fatalf("expected upgrade offer with >=2 choices")
	}
	if p.banishesRemaining != 3 || p.pendingOffer.BanishesRemaining != 3 {
		t.Fatalf("expected 3 initial banishes, got state=%d offer=%d", p.banishesRemaining, p.pendingOffer.BanishesRemaining)
	}
	banishedID := p.pendingOffer.Choices[0].UpgradeID
	r.handleClientMsg("p1", protocol.ClientMessage{Type: "banish_upgrade", BanishID: banishedID})

	if p.banishesRemaining != 2 || p.pendingOffer.BanishesRemaining != 2 {
		t.Fatalf("expected 2 remaining banishes after banish, got state=%d offer=%d", p.banishesRemaining, p.pendingOffer.BanishesRemaining)
	}
	if !p.banishedIDs[banishedID] {
		t.Fatalf("expected %s to be marked banished", banishedID)
	}
	for _, c := range p.pendingOffer.Choices {
		if c.UpgradeID == banishedID {
			t.Fatalf("banished card %s reappeared immediately", banishedID)
		}
	}
	for seed := int64(1); seed <= 30; seed++ {
		for _, c := range BuildUpgradeCardsFiltered(p.upgradeLevels, p.banishedIDs, seed, "") {
			if c.UpgradeID == banishedID {
				t.Fatalf("banished card %s appeared on seed %d", banishedID, seed)
			}
		}
	}
}

func TestSoloTruePauseAndTurboSpeedScale(t *testing.T) {
	r := newTestRoom(t, "coop", 5, "p1")
	if !r.canSoloControl() {
		t.Fatalf("single human in PvE room must have solo control")
	}

	// 1. 单人真暂停必须完全冻结 elapsedSec
	r.handleClientMsg("p1", protocol.ClientMessage{Type: "set_pause", Paused: true})
	before := r.elapsedSec
	for i := 0; i < 20; i++ {
		r.stepSimulation()
	}
	if r.elapsedSec != before {
		t.Fatalf("expected elapsedSec frozen while paused, before=%.3f after=%.3f", before, r.elapsedSec)
	}
	snap := r.buildSnapshot()
	if !snap.SoloPaused || !snap.CanSoloControl {
		t.Fatalf("expected SoloPaused=true & CanSoloControl=true in snapshot")
	}

	// 2. 取消暂停并切 2x 爽刷倍速：10 个 tick 应推进 20 步（1.0 秒）
	r.handleClientMsg("p1", protocol.ClientMessage{Type: "set_pause", Paused: false})
	r.handleClientMsg("p1", protocol.ClientMessage{Type: "set_speed_scale", SpeedScale: 2.0})
	t0 := r.elapsedSec
	for i := 0; i < 10; i++ {
		r.stepSimulation()
	}
	delta := r.elapsedSec - t0
	if delta < 0.95 || delta > 1.05 {
		t.Fatalf("expected 2.0x speed over 10 ticks (~1.0s), got %.3fs", delta)
	}

	// 3. 第 2 名真实队友加入后必须自动解除单人暂停与倍速限制
	r.handleClientMsg("p1", protocol.ClientMessage{Type: "set_pause", Paused: true})
	r.handleJoin(ticket.BattleClaims{RoomID: r.roomID, PlayerID: "p2", Nickname: "清荷", HeroID: "hero_lingyi"}, nil)
	if r.canSoloControl() || r.soloPaused || r.speedScale != 1.0 {
		t.Fatalf("2nd human joining must reset solo control/pause/speed, got can=%v paused=%v speed=%.2f",
			r.canSoloControl(), r.soloPaused, r.speedScale)
	}
}

func TestSoloAiAlliesReviveAndThreeHeroResonance(t *testing.T) {
	r := newTestRoom(t, "solo", 1, "p1")
	r.handleClientMsg("p1", protocol.ClientMessage{Type: "spawn_ai_allies", AiAllyCount: 2})

	if r.aiAllyCount() != 2 || len(r.playerOrder) != 3 {
		t.Fatalf("expected 2 AI allies + 1 human (3 total), got allies=%d total=%d", r.aiAllyCount(), len(r.playerOrder))
	}
	heroes := map[string]bool{}
	for _, p := range r.players {
		heroes[p.heroID] = true
	}
	if len(heroes) < 3 {
		t.Fatalf("expected 3 distinct heroes for Wuxing Harmony, got %d", len(heroes))
	}

	// 升级时 AI 自动选卡，绝不卡死人类玩家
	r.teamXp[0] = r.nextLevelXp[0]
	r.processTeamLevelUps()
	for _, p := range r.players {
		if p.isBot && p.pendingOffer != nil {
			t.Fatalf("AI ally %s must auto-resolve upgrade without leaving pendingOffer", p.playerID)
		}
	}
	p1 := r.players["p1"]
	p1.pendingOffer = nil
	p1.downed = true
	p1.hp = 0
	p1.reviveProgress = 0
	for i := 0; i < 120 && p1.downed; i++ {
		r.stepPlayers()
	}
	if p1.downed {
		t.Fatalf("expected AI ally to rush and revive downed solo player within 6s, reviveProgress=%.2f", p1.reviveProgress)
	}
}

func TestSettlementDamageBreakdownBySource(t *testing.T) {
	r := newTestRoom(t, "solo", 1, "p1")
	p := r.players["p1"]
	m := r.newMonster(BossGoldToadSpec, 1.0, 4, 0, 0)
	m.hp = 1000
	m.maxHp = 1000
	r.monsters = append(r.monsters, m)

	r.damageMonsterFrom(m, 300, "p1", "weapon_sword")
	r.damageMonsterFrom(m, 150, "p1", "firecracker")
	r.damageMonsterFrom(m, 50, "p1", "ultimate")

	bd := buildDamageBreakdown(p)
	if len(bd) != 3 {
		t.Fatalf("expected 3 damage sources, got %d", len(bd))
	}
	if bd[0].SourceID != "weapon_sword" || bd[0].Damage != 300 || bd[0].Percent != 60 {
		t.Fatalf("unexpected top damage source: %+v", bd[0])
	}
	if bd[1].SourceID != "firecracker" || bd[1].Damage != 150 || bd[1].Percent != 30 {
		t.Fatalf("unexpected 2nd damage source: %+v", bd[1])
	}
	if bd[2].SourceID != "ultimate" || bd[2].Damage != 50 || bd[2].Percent != 10 {
		t.Fatalf("unexpected 3rd damage source: %+v", bd[2])
	}
}
