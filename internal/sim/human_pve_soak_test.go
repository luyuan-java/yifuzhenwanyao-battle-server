package sim

import (
	"testing"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/tactics"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
)

func TestFeintDashMissVulnerableCritAndCustomPveClamping(t *testing.T) {
	room := NewBattleRoom(protocol.CreateSessionRequest{
		MatchID:    "m_pve_tpl",
		RoomID:     "r_pve_tpl",
		Mode:       ModeCoop,
		MaxPlayers: 4,
		PveConfig: &protocol.PveTemplateConfig{
			TemplateID:       "tpl_1",
			ShareCode:        "YIFU88",
			Name:             "虚晃炼狱模板",
			AIPersonality:    "feint",
			MonsterHpMult:    0.1,  // below floor -> must clamp to 0.6 and reduce rewardMult
			MonsterSpeedMult: 9.9,  // above ceiling -> must clamp to 1.5
			SpawnRateMult:    0.2,  // below floor -> must clamp to 0.6
			FeintFreqMult:    5.0,  // above ceiling -> must clamp to 2.0
			EnableSlowBrain:  true,
			EnableEasterEggs: true,
		},
	}, "sec", nil)
	defer room.Stop()

	if room.monsterHpMult < 0.59 || room.monsterHpMult > 0.61 {
		t.Fatalf("expected monsterHpMult clamped to 0.6, got %.2f", room.monsterHpMult)
	}
	if room.monsterSpeedMult < 1.49 || room.monsterSpeedMult > 1.51 {
		t.Fatalf("expected monsterSpeedMult clamped to 1.5, got %.2f", room.monsterSpeedMult)
	}
	if room.spawnRateMult < 0.59 || room.spawnRateMult > 0.61 {
		t.Fatalf("expected spawnRateMult clamped to 0.6, got %.2f", room.spawnRateMult)
	}
	if room.feintFreqMult < 1.99 || room.feintFreqMult > 2.01 {
		t.Fatalf("expected feintFreqMult clamped to 2.0, got %.2f", room.feintFreqMult)
	}
	if room.rewardMult > 0.55 {
		t.Fatalf("expected anti-farm reward reduction for easy custom template, got %.2f", room.rewardMult)
	}

	// Join one player & test boss dash miss -> 1.2s vulnerable break -> +35% crit damage
	room.handleJoin(ticket.BattleClaims{
		MatchID: "m_pve_tpl", RoomID: "r_pve_tpl", PlayerID: "p1", Nickname: "道童", HeroID: "hero_daotong",
	}, nil)
	boss := room.newMonster(BossThunderDrakeSpec, 1.0, 5, 0, 0)
	boss.dashSec = tickDeltaSec
	boss.dashVx = 5
	boss.dashVy = 0
	boss.bossAI.dashLandedHit = false
	room.monsters = append(room.monsters, boss)

	// Step boss to finish missed dash
	room.stepBoss(boss, room.players["p1"], false, 0, 0)
	if boss.vulnerableSec < 1.15 || boss.vulnerableSec > 1.25 {
		t.Fatalf("expected 1.2s vulnerable window after missed dash, got %.2f", boss.vulnerableSec)
	}

	// Snapshot should expose vulnerable=true and custom PVE template fields
	snap := room.buildSnapshot()
	if snap.PveShareCode != "YIFU88" || snap.PveTemplateName != "虚晃炼狱模板" {
		t.Fatalf("expected PVE template metadata in snapshot, got name=%q code=%q", snap.PveTemplateName, snap.PveShareCode)
	}
	foundVuln := false
	for _, mv := range snap.Monsters {
		if mv.EntityID == boss.entityID && mv.Vulnerable {
			foundVuln = true
		}
	}
	if !foundVuln {
		t.Fatalf("expected boss MonsterView.Vulnerable=true in snapshot")
	}

	// Damage during vulnerable window must deal +35% crit counter-damage
	beforeHp := boss.hp
	dealt := room.damageMonster(boss, 100, "p1")
	if dealt != 135 || beforeHp-boss.hp != 135 {
		t.Fatalf("expected +35%% vulnerable counter crit (135 dmg), got dealt=%d lost=%d", dealt, beforeHp-boss.hp)
	}
}

func TestSlowBrainInterceptorAndMeleeArcFlanking(t *testing.T) {
	room := NewBattleRoom(protocol.CreateSessionRequest{
		MatchID:    "m_sb",
		RoomID:     "r_sb",
		Mode:       ModeCoop,
		MaxPlayers: 4,
	}, "sec", nil)
	defer room.Stop()

	room.handleJoin(ticket.BattleClaims{
		MatchID: "m_sb", RoomID: "r_sb", PlayerID: "p1", Nickname: "道友1", HeroID: "hero_daotong",
	}, nil)
	boss := room.newMonster(StageBossSpec, 1.0, 6, 0, 0)
	room.monsters = append(room.monsters, boss)

	// 1. Stale/mutated directive (hunt_rescuer when nobody is reviving) must be intercepted
	room.handleSlowBrainReply(tactics.MacroDirective{
		Directive:     tactics.DirectiveHuntRescuer,
		FocusPlayerID: "p1",
		TTLSec:        16,
		Source:        "free_llm:mock/test",
		IssuedAt:      time.Now(),
		ExpiresAt:     time.Now().Add(16 * time.Second),
	})
	if room.activeMacro != nil || room.slowBrainIntercepts != 1 {
		t.Fatalf("expected hunt_rescuer intercepted when no revive active, intercepts=%d active=%+v", room.slowBrainIntercepts, room.activeMacro)
	}

	// 2. Valid directive accepted & exposed in snapshot
	room.handleSlowBrainReply(tactics.MacroDirective{
		Directive:     tactics.DirectiveFlankSurround,
		FocusPlayerID: "p1",
		Callout:       "左右包抄，锁死走位！",
		TTLSec:        16,
		Source:        "free_llm:groq/llama-4-scout",
		IssuedAt:      time.Now(),
		ExpiresAt:     time.Now().Add(16 * time.Second),
	})
	if room.activeMacro == nil || room.currentBossTacticLabel() != "弧线包抄" {
		t.Fatalf("expected accepted flank_surround directive, got label=%q", room.currentBossTacticLabel())
	}

	// 3. Melee mob has non-zero flankOffsetRad and arcs laterally instead of pure straight line
	mob := room.newMonster(NormalMonsters[0], 1.0, 6, 0, 0)
	if mob.flankOffsetRad == 0 {
		t.Fatalf("expected melee monster to have non-zero flankOffsetRad")
	}
	room.players["p1"].x, room.players["p1"].y = 0, 0
	room.monsters = []*monsterState{mob}
	room.stepMonsters()
	if mob.y == 0 {
		t.Fatalf("expected melee arc flanking to move off y=0 axis, got pos=(%.3f, %.3f)", mob.x, mob.y)
	}
}

func TestSoakMultiRoomStability(t *testing.T) {
	mgr := NewRoomManager("soak-secret")
	defer mgr.ShutdownAll()

	const roomCount = 12
	rooms := make([]*BattleRoom, 0, roomCount)
	for i := 0; i < roomCount; i++ {
		r, _ := mgr.CreateSession(protocol.CreateSessionRequest{
			MatchID:    "soak_m_" + string(rune('a'+i)),
			RoomID:     "soak_r_" + string(rune('a'+i)),
			Mode:       ModeCoop,
			MaxPlayers: 4,
		})
		r.handleJoin(ticket.BattleClaims{
			MatchID: r.matchID, RoomID: r.roomID, PlayerID: "p1", HeroID: "hero_daotong",
		}, nil)
		rooms = append(rooms, r)
	}
	for _, r := range rooms {
		for tick := 0; tick < 80; tick++ {
			r.stepSimulation()
		}
		if len(r.pickups) > maxPickupsInArena {
			t.Fatalf("pickup cap violated in soak test: %d", len(r.pickups))
		}
		r.settleMatch("extracted")
		r.Stop()
	}
}
