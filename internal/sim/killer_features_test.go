package sim

import (
	"testing"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
)

func TestCoopFusionUltimateShattersBossGuardAndHealsSquad(t *testing.T) {
	r := NewBattleRoom(protocol.CreateSessionRequest{
		MatchID:    "m_fusion_1",
		RoomID:     "r_fusion_1",
		Mode:       ModeCoop,
		MaxPlayers: 2,
	}, "secret", nil)
	r.Stop()
	<-r.stopped

	r.handleJoin(ticket.BattleClaims{RoomID: "r_fusion_1", PlayerID: "p1", Nickname: "道友甲", HeroID: "hero_daotong"}, nil)
	r.handleJoin(ticket.BattleClaims{RoomID: "r_fusion_1", PlayerID: "p2", Nickname: "道友乙", HeroID: "hero_lingyi"}, nil)

	p1 := r.players["p1"]
	p2 := r.players["p2"]
	p2.hp = p2.maxHp / 2

	r.spawnMonster(BossGoldToadSpec, 2.0)
	var boss *monsterState
	for _, m := range r.monsters {
		if m.spec.IsBoss {
			boss = m
			break
		}
	}
	if boss == nil {
		t.Fatal("expected boss spawned")
	}
	initialBossHp := boss.hp

	// 积攒天罡合击灵契至 100
	r.castPlayerUltimate(p1)
	p2.ultimateCooldownSec = 0
	r.castPlayerUltimate(p2)
	if r.fusionGauge[0] < 100 {
		t.Fatalf("expected two co-op ultimates in proximity to fill fusionGauge=100, got %d", r.fusionGauge[0])
	}

	r.handleClientMsg("p1", protocol.ClientMessage{Type: "cast_coop_fusion"})
	if r.fusionGauge[0] != 0 {
		t.Fatalf("expected fusionGauge consumed to 0, got %d", r.fusionGauge[0])
	}
	if r.fusionActiveSec[0] <= 0 {
		t.Fatalf("expected fusionActiveSec > 0")
	}
	if boss.hp >= initialBossHp {
		t.Fatalf("expected boss damaged by coop_fusion (%d -> %d)", initialBossHp, boss.hp)
	}
	if boss.vulnerableSec < 1.7 {
		t.Fatalf("expected boss guard shattered into 1.8s vulnerability window, got %.2f", boss.vulnerableSec)
	}
	if p2.hp <= p2.maxHp/2 {
		t.Fatalf("expected teammate healed by coop_fusion")
	}
	if p1.damageBySource["coop_fusion"] <= 0 {
		t.Fatalf("expected coop_fusion attributed in damage breakdown")
	}
}

func TestBlitzClimax90sStarterEvolutionAndDeterministicChallengeCode(t *testing.T) {
	const fixedSeed = uint64(0x20261229BEEF)
	codeA := DeriveChallengeCode(fixedSeed, ModeBlitzClimax)
	codeB := DeriveChallengeCode(fixedSeed, ModeBlitzClimax)
	if len(codeA) != 6 || codeA != codeB {
		t.Fatalf("expected deterministic 6-char challengeCode, got %q vs %q", codeA, codeB)
	}

	r := NewBattleRoom(protocol.CreateSessionRequest{
		MatchID:       "m_blitz_1",
		RoomID:        "r_blitz_1",
		Mode:          ModeBlitzClimax,
		MaxPlayers:    2,
		ChallengeSeed: fixedSeed,
	}, "secret", nil)
	r.Stop()
	<-r.stopped

	if r.timeLimitSec != 90.0 || r.wave != 5 || r.challengeCode != codeA {
		t.Fatalf("unexpected blitz room init: limit=%.1f wave=%d code=%s", r.timeLimitSec, r.wave, r.challengeCode)
	}

	r.handleJoin(ticket.BattleClaims{
		RoomID:   "r_blitz_1",
		PlayerID: "p1",
		Nickname: "极速修士",
		HeroID:   "hero_daotong",
		IssuedAtUnix: time.Now().Unix(),
	}, nil)

	p1 := r.players["p1"]
	if EvolvedTitle("weapon_sword", p1.upgradeLevels) == "" {
		t.Fatalf("expected instant super-weapon evolution on blitz_climax start, levels=%v", p1.upgradeLevels)
	}
	if p1.pendingOffer == nil || !p1.pendingOffer.IsHexOffer {
		t.Fatalf("expected starter Hex milestone offer on blitz_climax join")
	}
	// 选择开局天命道果后推进 3 秒，确认高潮首领直接登场
	r.applyUpgradeChoice(p1, p1.pendingOffer.Choices[0].UpgradeID)
	for i := 0; i < 65; i++ {
		r.stepSimulationOnce()
	}
	hasBoss := false
	for _, m := range r.monsters {
		if m.spec.IsBoss {
			hasBoss = true
			break
		}
	}
	if !hasBoss {
		t.Fatalf("expected climax boss spawned within first 3s of blitz_climax")
	}
}
