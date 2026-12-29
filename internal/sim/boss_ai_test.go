package sim

import (
	"testing"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
)

func TestBossTargetSelectionPunishesReviveAndLowHpAssassin(t *testing.T) {
	// 1. 有人正在拉倒地队友时，Boss 不应只盯最近的满血坦克，应转火打断拉人并朝拉人点砸圈
	r := newTestRoom(t, ModeCoop, 5, "tank", "healer", "downed")
	r.players["tank"].x, r.players["tank"].y = 3, 0
	r.players["healer"].x, r.players["healer"].y = -5.5, 0
	r.players["downed"].x, r.players["downed"].y = -6.0, 0
	r.players["downed"].downed = true
	r.players["downed"].reviveProgress = 0.45

	boss := r.newMonster(StageBossSpec, 1, 0, 0, 0)
	boss.actionCd = 0
	boss.bossAI.thinkCd = 0
	r.monsters = append(r.monsters, boss)

	r.stepMonsters()
	if boss.bossAI.focusPlayerID != "healer" {
		t.Fatalf("boss should prioritize player actively reviving downed teammate, focused %q", boss.bossAI.focusPlayerID)
	}
	if len(r.zones) == 0 {
		t.Fatalf("boss should cast slam zone when punishing revive")
	}
	if r.zones[0].x > -2.5 {
		t.Fatalf("revive-punish slam should target near revive spot (-5.75,0), got x=%.2f", r.zones[0].x)
	}

	// 2. 九霄玄雷蛟（刺客收割性格）：面对近处满血与稍远残血落单目标，优先转火残血并倾向奔雷突进
	r2 := newTestRoom(t, ModeCoop, 5, "full", "low")
	r2.players["full"].x, r2.players["full"].y = 4.0, 0
	r2.players["low"].x, r2.players["low"].y = -5.5, 0
	r2.players["low"].hp = r2.players["low"].maxHp / 4

	drake := r2.newMonster(BossThunderDrakeSpec, 1, 0, 0, 0)
	drake.actionCd = 0
	drake.bossAI.thinkCd = 0
	r2.monsters = append(r2.monsters, drake)

	r2.stepMonsters()
	if drake.bossAI.focusPlayerID != "low" {
		t.Fatalf("thunder drake should switch focus to low-HP isolated player, got %q", drake.bossAI.focusPlayerID)
	}
}

func TestBossHazardAvoidanceHasHumanReactionDelayThenSidesteps(t *testing.T) {
	r := newTestRoom(t, ModeCoop, 5, "p1")
	r.players["p1"].x, r.players["p1"].y = 14, 0 // 较远避免近战干扰
	boss := r.newMonster(StageBossSpec, 1, 0, 0, 0)
	boss.actionCd = 99
	r.monsters = append(r.monsters, boss)

	// 在 Boss 脚下放玩家三昧火符
	r.spawnZone("fire", r.players["p1"], 0, false, 0, 0, 2.2, 0, 4.0, 0.5, 5, 0)

	// 第 1 帧（0.05s）：应处于人类反应延迟期内，不能 0 帧瞬间切进躲避态
	r.stepMonsters()
	if boss.bossAI.dodgeActiveSec > 0 || boss.bossAI.dodgeDelaySec <= 0 {
		t.Fatalf("boss must wait human reaction delay before dodging fire, delay=%.2f active=%.2f",
			boss.bossAI.dodgeDelaySec, boss.bossAI.dodgeActiveSec)
	}

	// 经过 1.2 秒（24 帧）后，Boss 应主动侧滑走出火场
	for i := 0; i < 24; i++ {
		r.stepMonsters()
	}
	if d := dist2D(boss.x, boss.y, 0, 0); d < 1.8 {
		t.Fatalf("boss should sidestep out of player fire zone after reaction delay, dist=%.2f pos=(%.2f,%.2f)", d, boss.x, boss.y)
	}
}

func TestLanternSpiritKitesWhenCrowdedAndPredictsMovingPlayer(t *testing.T) {
	// 红莲灯魅娘被贴脸时应斜向拉扯后撤（距离拉开），而非傻站或往玩家脸上贴
	r := newTestRoom(t, ModeCoop, 5, "p1")
	r.players["p1"].x, r.players["p1"].y = 0, 0
	lantern := r.newMonster(BossLanternSpiritSpec, 1, 2.2, 0, 0)
	lantern.actionCd = 99
	r.monsters = append(r.monsters, lantern)

	d0 := dist2D(lantern.x, lantern.y, 0, 0)
	for i := 0; i < 16; i++ { // 0.8s
		r.stepMonsters()
	}
	d1 := dist2D(lantern.x, lantern.y, 0, 0)
	if d1 <= d0+0.6 {
		t.Fatalf("lantern spirit should kite away when player closes in, d0=%.2f d1=%.2f intent=%s", d0, d1, lantern.bossAI.intent)
	}

	// 玩家高速向右移动时，Boss 预判砸圈落点应落在玩家当前 x 坐标前方
	r2 := newTestRoom(t, ModeCoop, 5, "runner")
	p := r2.players["runner"]
	p.x, p.y = 0, 0
	p.velX, p.velY = 5.0, 0
	mini := r2.newMonster(MiniBossSpec, 1, 0, 5.0, 0)
	mini.actionCd = 0
	r2.monsters = append(r2.monsters, mini)
	r2.stepMonsters()
	if len(r2.zones) == 0 {
		t.Fatalf("expected mini boss slam zone")
	}
	if r2.zones[0].x <= p.x+0.8 {
		t.Fatalf("predicted slam should lead moving player (vx=5.0), player.x=%.2f zone.x=%.2f", p.x, r2.zones[0].x)
	}
}

func TestBossTwoStepComboPhaseShiftCoinBaitAndDoufaBounds(t *testing.T) {
	// 1. 两段封走位连招：玄坛石尊半血（phase 1）放完扇形弹幕后，0.65s 后自动补一段封路红圈并进入喘息窗口
	r := newTestRoom(t, ModeCoop, 5, "p1")
	r.players["p1"].x, r.players["p1"].y = 7, 0
	r.players["p1"].velX, r.players["p1"].velY = 0, 4.0
	boss := r.newMonster(StageBossSpec, 1, 0, 0, 0)
	boss.hp = boss.maxHp / 2 // 触发 phase 1
	boss.bossAI.skillCds = [3]float32{8, 0, 8} // 强制本轮走扇形弹幕
	boss.actionCd = 0
	r.monsters = append(r.monsters, boss)

	r.stepMonsters()
	if boss.bossAI.phase != 1 {
		t.Fatalf("expected boss to enter phase 1 at 50%% HP, got %d", boss.bossAI.phase)
	}
	if boss.bossAI.comboKind != "fan_then_pin" {
		t.Fatalf("expected fan_then_pin combo queued in phase 1, got %q", boss.bossAI.comboKind)
	}
	zonesBefore := len(r.zones)
	for i := 0; i < 16; i++ { // 0.8s > 0.65s comboDelay
		r.stepMonsters()
	}
	if len(r.zones) <= zonesBefore || boss.bossAI.recoverSec <= 0 {
		t.Fatalf("expected follow-up pin zone and recover window, zones %d->%d recover=%.2f",
			zonesBefore, len(r.zones), boss.bossAI.recoverSec)
	}

	// 2. 金甲招财蟾王掉元宝后记录钓鱼点，玩家靠近元宝时触发 bait_coin 高优反砸
	rt := newTestRoom(t, ModeCoop, 5, "greed")
	rt.players["greed"].x, rt.players["greed"].y = 3, 0
	toad := rt.newMonster(BossGoldToadSpec, 1, 0, 0, 0)
	toad.bossAI.skillCds = [3]float32{0, 8, 8}
	toad.actionCd = 0
	rt.monsters = append(rt.monsters, toad)
	rt.stepMonsters()
	if toad.bossAI.baitCoinSec <= 0 {
		t.Fatalf("gold toad triple-hop should arm baitCoinSec")
	}
	rt.players["greed"].x, rt.players["greed"].y = toad.bossAI.baitCoinX+0.5, toad.bossAI.baitCoinY
	sit := rt.evaluateBossSituation(toad, resolveBossProfile(toad.spec.ActorID))
	if !sit.nearBaitCoin {
		t.Fatalf("expected gold toad to detect player approaching bait coin")
	}

	// 3. 斗法模式边界与阵营隔离：Team 1 墙角风筝首领绝不越界也不跨阵营锁定 Team 0
	rd := NewBattleRoom(protocol.CreateSessionRequest{
		MatchID: "m_doufa_ai", RoomID: "r_doufa_ai", Mode: ModeDoufa, MaxPlayers: 4,
		ExpectedPlayerIDs: []string{"t0", "t1"},
	}, "s", nil)
	rd.Stop()
	<-rd.stopped
	rd.handleJoin(ticket.BattleClaims{RoomID: rd.roomID, PlayerID: "t0", Nickname: "t0", HeroID: "hero_daotong"}, nil)
	rd.handleJoin(ticket.BattleClaims{RoomID: rd.roomID, PlayerID: "t1", Nickname: "t1", HeroID: "hero_daotong"}, nil)
	rd.players["t0"].x, rd.players["t0"].y = -70, 0
	rd.players["t0"].hp = 1 // 故意把对面阵营设成残血
	rd.players["t1"].x, rd.players["t1"].y = 70+arenaHalfBound-2, arenaHalfBound-2

	elite := rd.newMonster(BossLanternSpiritSpec, 1, 70+arenaHalfBound-0.5, arenaHalfBound-0.5, 1)
	elite.actionCd = 0
	rd.monsters = append(rd.monsters, elite)
	for i := 0; i < 30; i++ {
		rd.stepMonsters()
	}
	if elite.bossAI.focusPlayerID == "t0" {
		t.Fatalf("team 1 boss must never focus team 0 player")
	}
	if elite.x < 70-arenaHalfBound || elite.x > 70+arenaHalfBound || elite.y < -arenaHalfBound || elite.y > arenaHalfBound {
		t.Fatalf("team 1 kiting boss escaped arena bounds: (%.2f,%.2f)", elite.x, elite.y)
	}
}
