package sim

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ws"
)

const (
	tickRateHz     = 20
	tickInterval   = time.Second / tickRateHz
	tickDeltaSec   = float32(1.0 / tickRateHz)
	arenaHalfBound = float32(28.0)
	maxWaveNormal  = 8
	reviveRadius   = float32(2.4)
	reviveSeconds  = float32(2.5)
	shrineInterval = float32(35.0)
)

// ClientSink 封装单个已连接客户端的串行发送队列（Actor 边界：禁止房间循环直接阻塞写 socket）。
type ClientSink struct {
	playerID string
	conn     *ws.Conn
	sendCh   chan []byte
	doneOnce sync.Once
	done     chan struct{}
}

func newClientSink(playerID string, conn *ws.Conn) *ClientSink {
	s := &ClientSink{
		playerID: playerID,
		conn:     conn,
		sendCh:   make(chan []byte, 64),
		done:     make(chan struct{}),
	}
	go s.writePump()
	return s
}

func (s *ClientSink) Enqueue(frame []byte) {
	select {
	case <-s.done:
		return
	case s.sendCh <- frame:
	default:
		// 慢连接丢弃旧快照帧而非阻塞房间主循环
	}
}

func (s *ClientSink) writePump() {
	defer s.Close()
	for {
		select {
		case <-s.done:
			return
		case msg := <-s.sendCh:
			if err := s.conn.WriteText(msg); err != nil {
				return
			}
		}
	}
}

func (s *ClientSink) Close() {
	s.doneOnce.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

type roomCmdKind int

const (
	cmdJoin roomCmdKind = iota
	cmdDisconnect
	cmdClientMsg
	cmdQueryStatus
	cmdShutdown
)

type roomCommand struct {
	kind     roomCmdKind
	playerID string
	claims   ticket.BattleClaims
	sink     *ClientSink
	msg      protocol.ClientMessage
	replyCh  chan protocol.SessionStatusResponse
}

type playerState struct {
	playerID          string
	nickname          string
	heroID            string
	skinID            string
	equippedVfxID     string
	x                 float32
	y                 float32
	inputX            float32
	inputY            float32
	facingLeft        bool
	moving            bool
	hp                int
	maxHp             int
	moveSpeed         float32
	downed            bool
	reviveProgress    float32
	connected         bool
	kills             int
	revivesAssisted   int
	shrinesCompleted  int
	coinsCollected    int
	rerollsRemaining  int
	pendingOffer      *protocol.UpgradeOfferView
	offerCounter      int64
	upgradeLevels       map[string]int
	attackCooldownSec   float32
	ultimateCooldownSec float32
	damageMult          float32
	cooldownMult        float32
	extraProjectiles    int
	aoeRadiusBonus      float32
	lifestealPerKill    int
	sink                *ClientSink
}

type monsterState struct {
	entityID   int64
	spec       MonsterSpec
	x          float32
	y          float32
	facingLeft bool
	hp         int
	maxHp      int
	touchCd    float32
}

type projectileState struct {
	entityID  int64
	ownerID   string
	spriteID  string
	vfxSkinID string
	x         float32
	y         float32
	vx        float32
	vy        float32
	damage    int
	radius    float32
	ttlSec    float32
}

type pickupState struct {
	entityID int64
	kind     string
	spriteID string
	x        float32
	y        float32
	value    int
}

type shrineState struct {
	shrineID  string
	kind      string
	title     string
	x         float32
	y         float32
	radius    float32
	progress  float32
	completed bool
}

// BattleRoom 是单场多人联机战斗的权威模拟 Actor（单 goroutine 私有拥有全部状态）。
type BattleRoom struct {
	matchID          string
	roomID           string
	mode             string
	maxPlayers       int
	affixes          []string
	roomThemeID      string
	sharedByPlayerID string
	platformCallback string
	sharedSecret     string
	onSettled        func(roomID string)

	cmdCh    chan roomCommand
	stopOnce sync.Once
	stopped  chan struct{}

	// 以下字段严格仅由 run() goroutine 独占访问，零锁竞争
	tick              int64
	elapsedSec        float32
	wave              int
	phase             string
	endlessMode       bool
	settled           bool
	teamLevel         int
	teamXp            int
	nextLevelXp       int
	totalKills        int
	nextEntityID      int64
	spawnAccumSec     float32
	nextShrineAtSec   float32
	shrineCount       int
	bossSpawnedWaves  map[int]bool
	rewardMult        float32
	playerSpeedMult   float32
	monsterHpMult     float32
	earlyBoss         bool
	players           map[string]*playerState
	playerOrder       []string
	monsters          []*monsterState
	projectiles       []*projectileState
	pickups           []*pickupState
	shrines           []*shrineState
	rngState          uint64
	idleEmptySec      float32
}

func NewBattleRoom(req protocol.CreateSessionRequest, sharedSecret string, onSettled func(roomID string)) *BattleRoom {
	maxP := req.MaxPlayers
	if maxP <= 0 || maxP > 5 {
		maxP = 5
	}
	mode := req.Mode
	if mode == "" {
		mode = "coop"
	}
	theme := req.RoomThemeID
	if theme == "" {
		theme = "theme_daoist_courtyard_default"
	}
	affixes := append([]string(nil), req.Affixes...)
	r := &BattleRoom{
		matchID:          req.MatchID,
		roomID:           req.RoomID,
		mode:             mode,
		maxPlayers:       maxP,
		affixes:          affixes,
		roomThemeID:      theme,
		sharedByPlayerID: req.SharedByPlayerID,
		platformCallback: req.PlatformCallback,
		sharedSecret:     sharedSecret,
		onSettled:        onSettled,
		cmdCh:            make(chan roomCommand, 256),
		stopped:          make(chan struct{}),
		wave:             1,
		phase:            "running",
		teamLevel:        1,
		nextLevelXp:      60,
		nextEntityID:     1000,
		nextShrineAtSec:  18.0,
		bossSpawnedWaves: make(map[int]bool),
		rewardMult:       1.0,
		playerSpeedMult:  1.0,
		monsterHpMult:    1.0,
		players:          make(map[string]*playerState),
		rngState:         uint64(time.Now().UnixNano()) | 1,
	}
	for _, afID := range affixes {
		if spec, ok := AffixCatalog[afID]; ok {
			r.rewardMult *= spec.RewardMult
			r.playerSpeedMult *= spec.PlayerSpeedMult
			r.monsterHpMult *= spec.MonsterHpMult
			if spec.EarlyBoss {
				r.earlyBoss = true
			}
		}
	}
	if mode == "endless" {
		r.endlessMode = true
	}
	go r.run()
	return r
}

func (r *BattleRoom) nextRandFloat() float32 {
	r.rngState ^= r.rngState << 13
	r.rngState ^= r.rngState >> 7
	r.rngState ^= r.rngState << 17
	return float32(r.rngState%10000) / 10000.0
}

// AttachClient 将通过票据鉴权的 WebSocket 连接挂入房间 Actor，并启动该连接的只读循环。
func (r *BattleRoom) AttachClient(claims ticket.BattleClaims, conn *ws.Conn) {
	sink := newClientSink(claims.PlayerID, conn)
	select {
	case r.cmdCh <- roomCommand{kind: cmdJoin, playerID: claims.PlayerID, claims: claims, sink: sink}:
	case <-r.stopped:
		sink.Close()
		return
	}

	go func() {
		defer func() {
			sink.Close()
			select {
			case r.cmdCh <- roomCommand{kind: cmdDisconnect, playerID: claims.PlayerID, sink: sink}:
			case <-r.stopped:
			}
		}()
		for {
			raw, err := conn.ReadText()
			if err != nil {
				return
			}
			var msg protocol.ClientMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				continue
			}
			select {
			case r.cmdCh <- roomCommand{kind: cmdClientMsg, playerID: claims.PlayerID, msg: msg}:
			case <-r.stopped:
				return
			}
		}
	}()
}

// Status 同步向房间 Actor 查询只读状态快照。
func (r *BattleRoom) Status() protocol.SessionStatusResponse {
	reply := make(chan protocol.SessionStatusResponse, 1)
	select {
	case r.cmdCh <- roomCommand{kind: cmdQueryStatus, replyCh: reply}:
		return <-reply
	case <-r.stopped:
		return protocol.SessionStatusResponse{Ok: true, MatchID: r.matchID, RoomID: r.roomID, Phase: "settled", Settled: true}
	}
}

func (r *BattleRoom) Stop() {
	r.stopOnce.Do(func() {
		select {
		case r.cmdCh <- roomCommand{kind: cmdShutdown}:
		default:
		}
	})
}

func (r *BattleRoom) run() {
	defer close(r.stopped)
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()

	for {
		select {
		case cmd := <-r.cmdCh:
			if cmd.kind == cmdShutdown {
				r.closeAllSinks()
				return
			}
			r.handleCommand(cmd)
		case <-ticker.C:
			r.stepSimulation()
			if r.settled && r.connectedCount() == 0 {
				r.idleEmptySec += tickDeltaSec
				if r.idleEmptySec >= 3.0 {
					r.closeAllSinks()
					return
				}
			}
		}
	}
}

func (r *BattleRoom) handleCommand(cmd roomCommand) {
	switch cmd.kind {
	case cmdJoin:
		r.handleJoin(cmd.claims, cmd.sink)
	case cmdDisconnect:
		if p, ok := r.players[cmd.playerID]; ok && p.sink == cmd.sink {
			p.connected = false
			p.sink = nil
			p.inputX = 0
			p.inputY = 0
		}
	case cmdClientMsg:
		r.handleClientMsg(cmd.playerID, cmd.msg)
	case cmdQueryStatus:
		cmd.replyCh <- protocol.SessionStatusResponse{
			Ok:               true,
			MatchID:          r.matchID,
			RoomID:           r.roomID,
			Phase:            r.phase,
			Wave:             r.wave,
			ConnectedPlayers: r.connectedCount(),
			TotalPlayers:     len(r.players),
			Affixes:          append([]string(nil), r.affixes...),
			RoomThemeID:      r.roomThemeID,
			Settled:          r.settled,
		}
	}
}

func (r *BattleRoom) handleJoin(claims ticket.BattleClaims, sink *ClientSink) {
	p, exists := r.players[claims.PlayerID]
	if exists {
		if p.sink != nil && p.sink != sink {
			p.sink.Close()
		}
		p.sink = sink
		p.connected = true
	} else {
		spec := ResolveHero(claims.HeroID)
		idx := len(r.playerOrder)
		spawnAngle := float64(idx) * (2.0 * math.Pi / float64(maxInt(1, r.maxPlayers)))
		p = &playerState{
			playerID:         claims.PlayerID,
			nickname:         claims.Nickname,
			heroID:           spec.ActorID,
			skinID:           claims.SkinID,
			equippedVfxID:    claims.EquippedVfxID,
			x:                float32(math.Cos(spawnAngle) * 1.6),
			y:                float32(math.Sin(spawnAngle) * 1.6),
			hp:               spec.BaseMaxHp,
			maxHp:            spec.BaseMaxHp,
			moveSpeed:        spec.MoveSpeed * r.playerSpeedMult,
			connected:        true,
			rerollsRemaining: 2,
			upgradeLevels:    map[string]int{spec.StarterUpgrade: 1},
			damageMult:       1.0,
			cooldownMult:     1.0,
			sink:             sink,
		}
		if p.nickname == "" {
			p.nickname = claims.PlayerID
		}
		r.players[claims.PlayerID] = p
		r.playerOrder = append(r.playerOrder, claims.PlayerID)
	}

	// 若票据带有房主共享主题皮肤，且当前房尚未覆盖，采用该零数值主题
	if claims.RoomThemeID != "" && r.roomThemeID == "theme_daoist_courtyard_default" {
		r.roomThemeID = claims.RoomThemeID
		r.sharedByPlayerID = claims.SharedByPlayerID
	}

	reconnectClaims := claims
	reconnectClaims.IsReconnect = true
	reconnectClaims.CombatBonus = 0
	reconnectClaims.IssuedAtUnix = time.Now().Unix()
	reconnectClaims.ExpiresAtUnix = time.Now().Add(2 * time.Hour).Unix()
	reconnectTok, _ := ticket.Sign(reconnectClaims, r.sharedSecret)

	snap := r.buildSnapshot()
	welcome := protocol.ServerEnvelope{
		Type:           "welcome",
		ServerTimeMs:   time.Now().UnixMilli(),
		MatchID:        r.matchID,
		RoomID:         r.roomID,
		PlayerID:       p.playerID,
		ReconnectToken: reconnectTok,
		Snapshot:       &snap,
		UpgradeOffer:   p.pendingOffer,
	}
	r.sendToPlayer(p, welcome)
}

func (r *BattleRoom) handleClientMsg(playerID string, msg protocol.ClientMessage) {
	p, ok := r.players[playerID]
	if !ok {
		return
	}
	switch msg.Type {
	case "ping":
		r.sendToPlayer(p, protocol.ServerEnvelope{
			Type:         "pong",
			ServerTimeMs: time.Now().UnixMilli(),
			MatchID:      r.matchID,
			RoomID:       r.roomID,
			PlayerID:     playerID,
		})
	case "input":
		mag := float32(math.Hypot(float64(msg.MoveX), float64(msg.MoveY)))
		if mag > 1.0 {
			p.inputX = msg.MoveX / mag
			p.inputY = msg.MoveY / mag
		} else {
			p.inputX = msg.MoveX
			p.inputY = msg.MoveY
		}
	case "choose_upgrade":
		r.applyUpgradeChoice(p, msg.UpgradeID)
	case "reroll_upgrade":
		if p.pendingOffer != nil && p.rerollsRemaining > 0 {
			p.rerollsRemaining--
			p.offerCounter++
			cards := BuildUpgradeCards(p.upgradeLevels, int64(r.tick)+p.offerCounter*31)
			p.pendingOffer.RerollsRemaining = p.rerollsRemaining
			p.pendingOffer.Choices = cards
			r.sendToPlayer(p, protocol.ServerEnvelope{
				Type:         "upgrade_offer",
				ServerTimeMs: time.Now().UnixMilli(),
				MatchID:      r.matchID,
				RoomID:       r.roomID,
				PlayerID:     p.playerID,
				UpgradeOffer: p.pendingOffer,
			})
		}
	case "skip_upgrade":
		if p.pendingOffer != nil {
			// 跳过选卡：立刻回复 15% 气血并给予小额经验加速，零挫败感
			heal := int(math.Ceil(float64(p.maxHp) * 0.15))
			p.hp = minInt(p.maxHp, p.hp+heal)
			r.teamXp += 15
			p.pendingOffer = nil
		}
	case "choose_endless":
		if r.phase == "boss_clear_choice" {
			if msg.EnterEndless {
				r.endlessMode = true
				r.phase = "endless"
				r.wave++
			} else {
				r.settleMatch("victory")
			}
		}
	case "extract_now":
		// 随时停原则：允许单人或联机队伍随时主动收官结算并带走已有战令经验与金币
		if !r.settled {
			r.settleMatch("extracted")
		}
	case "cast_ultimate":
		r.castPlayerUltimate(p)
	case "emote":
		if msg.EmoteID != "" {
			r.broadcast(protocol.ServerEnvelope{
				Type:         "emote_broadcast",
				ServerTimeMs: time.Now().UnixMilli(),
				MatchID:      r.matchID,
				RoomID:       r.roomID,
				EmoteEvent: &protocol.EmoteBroadcastView{
					PlayerID: p.playerID,
					Nickname: p.nickname,
					EmoteID:  msg.EmoteID,
				},
			})
		}
	}
}

func (r *BattleRoom) applyUpgradeChoice(p *playerState, upgradeID string) {
	if p.pendingOffer == nil {
		return
	}
	valid := false
	for _, c := range p.pendingOffer.Choices {
		if c.UpgradeID == upgradeID {
			valid = true
			break
		}
	}
	if !valid {
		return
	}
	p.upgradeLevels[upgradeID]++
	switch upgradeID {
	case "passive_damage":
		p.damageMult += 0.20
	case "passive_cooldown":
		p.cooldownMult = float32(math.Max(0.45, float64(p.cooldownMult)*0.88))
	case "passive_proj_count":
		p.extraProjectiles++
	case "passive_aoe":
		p.aoeRadiusBonus += 0.22
	case "passive_lifesteal":
		p.lifestealPerKill += 2
	case "passive_speed":
		p.moveSpeed *= 1.12
	case "passive_protection":
		p.maxHp += 25
		p.hp += 25
	}
	p.pendingOffer = nil
}

func (r *BattleRoom) stepSimulation() {
	if r.settled || len(r.players) == 0 {
		return
	}
	r.tick++

	// 当全部存活在线玩家都在升级选卡时暂缓战斗演算，避免单人/全队读卡时被妖魔围殴秒杀
	if r.allAlivePlayersPickingUpgrade() {
		if r.tick%2 == 0 {
			snap := r.buildSnapshot()
			r.broadcast(protocol.ServerEnvelope{
				Type:         "snapshot",
				ServerTimeMs: time.Now().UnixMilli(),
				MatchID:      r.matchID,
				RoomID:       r.roomID,
				Snapshot:     &snap,
			})
		}
		return
	}

	r.elapsedSec += tickDeltaSec

	// 1. 更新波次推进（正常 8 波，每波 22 秒；第 8 波击败首领弹出胜利/无尽二选一）
	targetWave := int(r.elapsedSec/22.0) + 1
	if !r.endlessMode && targetWave > maxWaveNormal {
		targetWave = maxWaveNormal
	}
	if targetWave > r.wave && r.phase != "boss_clear_choice" {
		r.wave = targetWave
	}

	// 2. 更新玩家移动、倒地队友互救与自动施放道家符法
	r.stepPlayers()

	// 3. 刷怪与首领控制
	r.stepSpawning()

	// 4. 弹体推进与命中判定
	r.stepProjectiles()

	// 5. 妖魔追击与碰撞伤害
	r.stepMonsters()

	// 6. 掉落物拾取与全队升级选卡
	r.stepPickups()

	// 7. 联机奇遇祭坛（Co-op Shrine）
	r.stepShrines()

	// 8. 胜负检测（全员倒地结算）
	aliveCount := 0
	for _, p := range r.players {
		if !p.downed {
			aliveCount++
		}
	}
	if aliveCount == 0 && len(r.players) > 0 {
		r.settleMatch("defeat")
		return
	}

	// 9. 每 2 tick（10Hz）广播一次状态快照，兼顾 WebGL/小游戏带宽与流畅度
	if r.tick%2 == 0 {
		snap := r.buildSnapshot()
		r.broadcast(protocol.ServerEnvelope{
			Type:         "snapshot",
			ServerTimeMs: time.Now().UnixMilli(),
			MatchID:      r.matchID,
			RoomID:       r.roomID,
			Snapshot:     &snap,
		})
	}
}

func (r *BattleRoom) stepPlayers() {
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if p.downed {
			// 检查是否有存活队友站在倒地复活圈内
			beingRevived := false
			var helper *playerState
			for _, otherID := range r.playerOrder {
				other := r.players[otherID]
				if other.playerID == p.playerID || other.downed {
					continue
				}
				if dist2D(p.x, p.y, other.x, other.y) <= reviveRadius {
					beingRevived = true
					helper = other
					break
				}
			}
			if beingRevived {
				p.reviveProgress += tickDeltaSec / reviveSeconds
				if p.reviveProgress >= 1.0 {
					p.downed = false
					p.reviveProgress = 0
					p.hp = maxInt(1, p.maxHp/2)
					if helper != nil {
						helper.revivesAssisted++
					}
				}
			} else if p.reviveProgress > 0 {
				p.reviveProgress = float32(math.Max(0, float64(p.reviveProgress-tickDeltaSec*0.35)))
			}
			continue
		}

		// 移动更新
		dx := p.inputX * p.moveSpeed * tickDeltaSec
		dy := p.inputY * p.moveSpeed * tickDeltaSec
		p.moving = (dx*dx + dy*dy) > 0.00001
		if math.Abs(float64(dx)) > 0.001 {
			p.facingLeft = dx < 0
		}
		p.x = clampFloat(p.x+dx, -arenaHalfBound, arenaHalfBound)
		p.y = clampFloat(p.y+dy, -arenaHalfBound, arenaHalfBound)

		// 自动施放道家武器（向最近妖魔发射符法弹体）
		if p.ultimateCooldownSec > 0 {
			p.ultimateCooldownSec = float32(math.Max(0, float64(p.ultimateCooldownSec-tickDeltaSec)))
		}
		p.attackCooldownSec -= tickDeltaSec
		if p.attackCooldownSec <= 0 && len(r.monsters) > 0 {
			r.firePlayerWeapons(p)
			p.attackCooldownSec = 0.62 * p.cooldownMult
		}
	}
}

func (r *BattleRoom) allAlivePlayersPickingUpgrade() bool {
	alive := 0
	for _, p := range r.players {
		if p.downed {
			continue
		}
		alive++
		if p.pendingOffer == nil {
			return false
		}
	}
	return alive > 0
}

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

func (r *BattleRoom) castPlayerUltimate(p *playerState) {
	if r.settled || p.downed || p.ultimateCooldownSec > 0 {
		return
	}
	p.ultimateCooldownSec = 8.0
	_, _, baseSprite := heroUltimateMeta(p.heroID)
	sprite := applyProjectileVfxSkin(baseSprite, p.equippedVfxID)
	dmg := int(float32(28+r.teamLevel*6) * p.damageMult)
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
		})
	}
	p.hp = minInt(p.maxHp, p.hp+14)
	if p.heroID == "hero_lingyi" {
		for _, ally := range r.players {
			if !ally.downed && ally.playerID != p.playerID {
				ally.hp = minInt(ally.maxHp, ally.hp+18)
			}
		}
	}
}

func (r *BattleRoom) firePlayerWeapons(p *playerState) {
	nearest := r.findNearestMonster(p.x, p.y)
	if nearest == nil {
		return
	}
	baseAngle := math.Atan2(float64(nearest.y-p.y), float64(nearest.x-p.x))

	// 若拥有青囊灵葫，施法时为周围队友小额回春
	if lvl := p.upgradeLevels["weapon_gourd"]; lvl > 0 {
		heal := 2 + lvl
		for _, ally := range r.players {
			if !ally.downed && dist2D(p.x, p.y, ally.x, ally.y) <= 6.5 {
				ally.hp = minInt(ally.maxHp, ally.hp+heal)
			}
		}
	}

	for _, spec := range UpgradePool {
		if spec.Category != "weapon" {
			continue
		}
		lvl := p.upgradeLevels[spec.ID]
		if lvl <= 0 {
			continue
		}
		count := 1 + p.extraProjectiles
		if spec.ID == "weapon_shuriken" {
			count++
		}
		dmg := int(float32(14+lvl*6) * p.damageMult)
		sprite := spec.SpriteID
		if sprite == "" {
			sprite = "combat__weapon_sword"
		}
		sprite = applyProjectileVfxSkin(sprite, p.equippedVfxID)
		for i := 0; i < count; i++ {
			spread := (float64(i) - float64(count-1)/2.0) * 0.22
			ang := baseAngle + spread
			speed := float32(10.5)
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
				radius:    0.85 + p.aoeRadiusBonus,
				ttlSec:    1.45,
			})
		}
	}
}

func (r *BattleRoom) stepSpawning() {
	if r.phase == "boss_clear_choice" {
		return
	}
	// 首领刷新逻辑（Wave 3/6 铜铃卫，Wave 8 玄坛石尊；若开启万妖来朝词缀则 Wave 2/5/8 提前现身）
	miniBossWave := 3
	if r.earlyBoss {
		miniBossWave = 2
	}
	if (r.wave == miniBossWave || r.wave == 6) && !r.bossSpawnedWaves[r.wave] {
		r.bossSpawnedWaves[r.wave] = true
		r.spawnMonster(MiniBossSpec, 1.0+float32(r.wave-1)*0.15)
	}
	if r.wave >= maxWaveNormal && r.wave%maxWaveNormal == 0 && !r.bossSpawnedWaves[r.wave] {
		r.bossSpawnedWaves[r.wave] = true
		r.spawnMonster(StageBossSpec, 1.0+float32(r.wave-maxWaveNormal)*0.25)
	}

	maxMonsters := 16 + len(r.players)*6 + r.wave*2
	if maxMonsters > 64 {
		maxMonsters = 64
	}
	r.spawnAccumSec += tickDeltaSec
	interval := float32(math.Max(0.42, 1.35-float64(r.wave)*0.08))
	if r.spawnAccumSec >= interval && len(r.monsters) < maxMonsters {
		r.spawnAccumSec = 0
		poolLen := minInt(len(NormalMonsters), 2+r.wave/2)
		idx := int(r.nextRandFloat() * float32(poolLen))
		if idx >= poolLen {
			idx = poolLen - 1
		}
		scale := 1.0 + float32(r.wave-1)*0.12 + float32(maxInt(0, len(r.players)-1))*0.22
		r.spawnMonster(NormalMonsters[idx], scale)
	}
}

func (r *BattleRoom) spawnMonster(spec MonsterSpec, scale float32) {
	anchorX, anchorY := float32(0), float32(0)
	if len(r.playerOrder) > 0 {
		p := r.players[r.playerOrder[int(r.nextRandFloat()*float32(len(r.playerOrder)))%len(r.playerOrder)]]
		anchorX, anchorY = p.x, p.y
	}
	angle := float64(r.nextRandFloat()) * math.Pi * 2.0
	dist := float32(9.5 + r.nextRandFloat()*4.5)
	hp := int(float32(spec.BaseHp) * scale * r.monsterHpMult)
	if hp < 10 {
		hp = 10
	}
	r.nextEntityID++
	r.monsters = append(r.monsters, &monsterState{
		entityID: r.nextEntityID,
		spec:     spec,
		x:        clampFloat(anchorX+float32(math.Cos(angle))*dist, -arenaHalfBound, arenaHalfBound),
		y:        clampFloat(anchorY+float32(math.Sin(angle))*dist, -arenaHalfBound, arenaHalfBound),
		hp:       hp,
		maxHp:    hp,
	})
}

func (r *BattleRoom) stepProjectiles() {
	kept := r.projectiles[:0]
	for _, proj := range r.projectiles {
		proj.ttlSec -= tickDeltaSec
		if proj.ttlSec <= 0 {
			continue
		}
		proj.x += proj.vx * tickDeltaSec
		proj.y += proj.vy * tickDeltaSec
		hit := false
		for _, m := range r.monsters {
			if m.hp <= 0 {
				continue
			}
			hitDist := proj.radius
			if m.spec.IsBoss {
				hitDist += 0.65
			}
			if dist2D(proj.x, proj.y, m.x, m.y) <= hitDist {
				m.hp -= proj.damage
				hit = true
				if m.hp <= 0 {
					r.onMonsterKilled(m, proj.ownerID)
				}
				break
			}
		}
		if !hit {
			kept = append(kept, proj)
		}
	}
	r.projectiles = kept
}

func (r *BattleRoom) onMonsterKilled(m *monsterState, killerID string) {
	r.totalKills++
	if killer, ok := r.players[killerID]; ok {
		killer.kills++
		if killer.lifestealPerKill > 0 && !killer.downed {
			killer.hp = minInt(killer.maxHp, killer.hp+killer.lifestealPerKill)
		}
	}
	// 掉落经验珠与元宝/宝箱
	r.nextEntityID++
	r.pickups = append(r.pickups, &pickupState{
		entityID: r.nextEntityID,
		kind:     "xp",
		spriteID: "original-base__item_magnet",
		x:        m.x,
		y:        m.y,
		value:    int(float32(m.spec.XpValue) * r.rewardMult),
	})
	if m.spec.IsBoss || r.nextRandFloat() < 0.35 {
		r.nextEntityID++
		kind := "coin"
		sprite := "original-base__item_regen"
		if m.spec.IsBoss {
			kind = "chest"
			sprite = "original-base__chest_closed"
		}
		r.pickups = append(r.pickups, &pickupState{
			entityID: r.nextEntityID,
			kind:     kind,
			spriteID: sprite,
			x:        m.x + 0.35,
			y:        m.y - 0.25,
			value:    int(float32(m.spec.CoinValue) * r.rewardMult),
		})
	}
	if m.spec.ActorID == StageBossSpec.ActorID && !r.endlessMode && r.phase == "running" {
		// 击败第 8 波玄坛石尊后进入“胜利收官 / 无尽模式”自由选择
		r.phase = "boss_clear_choice"
	}
}

func (r *BattleRoom) stepMonsters() {
	kept := r.monsters[:0]
	for _, m := range r.monsters {
		if m.hp <= 0 {
			continue
		}
		target := r.findNearestAlivePlayer(m.x, m.y)
		if target != nil {
			dx := target.x - m.x
			dy := target.y - m.y
			d := float32(math.Hypot(float64(dx), float64(dy)))
			if d > 0.05 {
				step := m.spec.MoveSpeed * tickDeltaSec
				m.x += (dx / d) * step
				m.y += (dy / d) * step
				m.facingLeft = dx < 0
			}
			if m.touchCd > 0 {
				m.touchCd -= tickDeltaSec
			}
			contactDist := float32(0.85)
			if m.spec.IsBoss {
				contactDist = 1.25
			}
			if d <= contactDist && m.touchCd <= 0 {
				m.touchCd = 0.75
				target.hp -= m.spec.TouchDmg
				if target.hp <= 0 {
					target.hp = 0
					target.downed = true
					target.reviveProgress = 0
				}
			}
		}
		kept = append(kept, m)
	}
	r.monsters = kept
}

func (r *BattleRoom) stepPickups() {
	kept := r.pickups[:0]
	for _, pk := range r.pickups {
		collected := false
		for _, pid := range r.playerOrder {
			p := r.players[pid]
			if p.downed {
				continue
			}
			if dist2D(p.x, p.y, pk.x, pk.y) <= 2.2 {
				collected = true
				switch pk.kind {
				case "xp":
					r.teamXp += pk.value
				case "coin":
					p.coinsCollected += pk.value
				case "heal":
					p.hp = minInt(p.maxHp, p.hp+25)
				case "chest":
					p.coinsCollected += pk.value
					r.teamXp += 60
				}
				break
			}
		}
		if !collected {
			kept = append(kept, pk)
		}
	}
	r.pickups = kept

	for r.teamXp >= r.nextLevelXp {
		r.teamXp -= r.nextLevelXp
		r.teamLevel++
		r.nextLevelXp = int(float64(r.nextLevelXp)*1.32) + 25
		r.triggerTeamUpgradeOffers()
	}
}

func (r *BattleRoom) triggerTeamUpgradeOffers() {
	for idx, pid := range r.playerOrder {
		p := r.players[pid]
		p.offerCounter++
		offer := &protocol.UpgradeOfferView{
			OfferID:          p.offerCounter,
			TeamLevel:        r.teamLevel,
			RerollsRemaining: p.rerollsRemaining,
			CanSkip:          true,
			SkipRewardText:   "跳过：立即回复 15% 气血并获得 15 团队经验",
			Choices:          BuildUpgradeCards(p.upgradeLevels, int64(r.tick)+int64(idx)*17+p.offerCounter*13),
		}
		p.pendingOffer = offer
		r.sendToPlayer(p, protocol.ServerEnvelope{
			Type:         "upgrade_offer",
			ServerTimeMs: time.Now().UnixMilli(),
			MatchID:      r.matchID,
			RoomID:       r.roomID,
			PlayerID:     p.playerID,
			UpgradeOffer: offer,
		})
	}
}

func (r *BattleRoom) stepShrines() {
	if r.elapsedSec >= r.nextShrineAtSec && len(r.shrines) < 2 {
		r.nextShrineAtSec = r.elapsedSec + shrineInterval
		r.shrineCount++
		kinds := []struct{ k, t string }{
			{"shrine_gold_pot", "招财聚宝阵"},
			{"shrine_thunder_seal", "镇妖雷印坛"},
			{"shrine_healing_spring", "清荷回春泉"},
		}
		pick := kinds[r.shrineCount%len(kinds)]
		ang := float64(r.nextRandFloat()) * math.Pi * 2.0
		r.shrines = append(r.shrines, &shrineState{
			shrineID: fmt.Sprintf("shrine_%d", r.shrineCount),
			kind:     pick.k,
			title:    pick.t,
			x:        float32(math.Cos(ang) * 6.5),
			y:        float32(math.Sin(ang) * 6.5),
			radius:   2.8,
		})
	}
	for _, s := range r.shrines {
		if s.completed {
			continue
		}
		inside := 0
		for _, p := range r.players {
			if !p.downed && dist2D(p.x, p.y, s.x, s.y) <= s.radius {
				inside++
			}
		}
		if inside > 0 {
			// 多人同站奇遇阵进度更快，鼓励开黑协作
			s.progress += tickDeltaSec * (0.28 + 0.14*float32(inside-1))
			if s.progress >= 1.0 {
				s.progress = 1.0
				s.completed = true
				for _, p := range r.players {
					p.shrinesCompleted++
					p.coinsCollected += int(20 * r.rewardMult)
					if !p.downed {
						p.hp = minInt(p.maxHp, p.hp+30)
					}
				}
				r.teamXp += 45
			}
		}
	}
}

func (r *BattleRoom) settleMatch(result string) {
	if r.settled {
		return
	}
	r.settled = true
	r.phase = "settled"

	rows := make([]protocol.PlayerSettlementRow, 0, len(r.playerOrder))
	mvpIdx := 0
	bestScore := -1
	for i, pid := range r.playerOrder {
		p := r.players[pid]
		// 良心无痛成长：哪怕中途“随时停”退出或战败，也按真实表现稳定结算永不过期战令经验与元宝
		basePassXp := 35 + r.wave*14 + p.kills*2 + p.revivesAssisted*20 + p.shrinesCompleted*15
		if result == "victory" {
			basePassXp += 60
		}
		festiveCoins := 20 + p.coinsCollected + r.wave*8
		score := p.kills*3 + p.revivesAssisted*25 + p.shrinesCompleted*20
		if score > bestScore {
			bestScore = score
			mvpIdx = i
		}
		rows = append(rows, protocol.PlayerSettlementRow{
			PlayerID:         p.playerID,
			Nickname:         p.nickname,
			HeroID:           p.heroID,
			Kills:            p.kills,
			RevivesAssisted:  p.revivesAssisted,
			ShrinesCompleted: p.shrinesCompleted,
			PassXpEarned:     basePassXp,
			FestiveCoins:     festiveCoins,
		})
	}
	if len(rows) > 0 {
		rows[mvpIdx].IsMvp = true
	}

	summary := protocol.SettlementSummary{
		MatchID:            r.matchID,
		RoomID:             r.roomID,
		Result:             result,
		WavesCleared:       r.wave,
		DurationSec:        int(r.elapsedSec),
		EndlessModeReached: r.endlessMode,
		Affixes:            append([]string(nil), r.affixes...),
		RoomThemeID:        r.roomThemeID,
		TotalKills:         r.totalKills,
		Players:            rows,
	}

	// 结算前先同步最后一帧真实快照，避免客户端血条停留在战败前的旧数值
	finalSnap := r.buildSnapshot()
	r.broadcast(protocol.ServerEnvelope{
		Type:         "snapshot",
		ServerTimeMs: time.Now().UnixMilli(),
		MatchID:      r.matchID,
		RoomID:       r.roomID,
		Snapshot:     &finalSnap,
	})

	r.broadcast(protocol.ServerEnvelope{
		Type:         "settlement",
		ServerTimeMs: time.Now().UnixMilli(),
		MatchID:      r.matchID,
		RoomID:       r.roomID,
		Settlement:   &summary,
	})

	if r.platformCallback != "" {
		go r.postSettlementCallback(summary)
	}
	if r.onSettled != nil {
		r.onSettled(r.roomID)
	}
}

func (r *BattleRoom) postSettlementCallback(summary protocol.SettlementSummary) {
	body, err := json.Marshal(summary)
	if err != nil {
		log.Printf("settlement marshal error match=%s err=%v", r.matchID, err)
		return
	}
	sig := ticket.SignBody(body, r.sharedSecret)
	client := &http.Client{Timeout: 5 * time.Second}
	for attempt := 1; attempt <= 3; attempt++ {
		req, err := http.NewRequest(http.MethodPost, r.platformCallback, bytes.NewReader(body))
		if err != nil {
			log.Printf("settlement callback request build failed match=%s err=%v", r.matchID, err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Yifu-Signature", sig)
		resp, err := client.Do(req)
		if err == nil && resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			_ = resp.Body.Close()
			log.Printf("settlement callback accepted match=%s attempt=%d", r.matchID, attempt)
			return
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		time.Sleep(time.Duration(attempt) * 300 * time.Millisecond)
	}
	log.Printf("settlement callback failed after retries match=%s url=%s", r.matchID, r.platformCallback)
}

func (r *BattleRoom) buildSnapshot() protocol.BattleSnapshot {
	players := make([]protocol.PlayerView, 0, len(r.playerOrder))
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		abilities := make([]string, 0, len(p.upgradeLevels))
		for id := range p.upgradeLevels {
			abilities = append(abilities, id)
		}
		sort.Strings(abilities)

		maxAttackCd := float32(0.62) * p.cooldownMult
		if maxAttackCd < 0.1 {
			maxAttackCd = 0.1
		}
		atkRatio := clampFloat(p.attackCooldownSec/maxAttackCd, 0, 1)
		activeDetails := make([]protocol.PlayerAbilityView, 0, len(p.upgradeLevels))
		for _, spec := range UpgradePool {
			lvl := p.upgradeLevels[spec.ID]
			if lvl <= 0 {
				continue
			}
			cdRatio := float32(0)
			if spec.Category == "weapon" {
				cdRatio = atkRatio
			}
			activeDetails = append(activeDetails, protocol.PlayerAbilityView{
				AbilityID:     spec.ID,
				Title:         spec.Title,
				IconID:        spec.IconID,
				Category:      spec.Category,
				Level:         lvl,
				MaxLevel:      spec.MaxLevel,
				CooldownRatio: cdRatio,
			})
		}
		ultTitle, ultIcon, _ := heroUltimateMeta(p.heroID)

		players = append(players, protocol.PlayerView{
			PlayerID:         p.playerID,
			Nickname:         p.nickname,
			HeroID:           p.heroID,
			SkinID:           p.skinID,
			EquippedVfxID:    p.equippedVfxID,
			X:                p.x,
			Y:                p.y,
			FacingLeft:       p.facingLeft,
			Moving:           p.moving,
			Hp:               p.hp,
			MaxHp:            p.maxHp,
			Downed:           p.downed,
			ReviveProgress:   p.reviveProgress,
			Connected:        p.connected,
			Kills:            p.kills,
			CoinsCollected:   p.coinsCollected,
			RerollsRemaining: p.rerollsRemaining,
			PendingUpgrade:   p.pendingOffer != nil,
			ActiveAbilityIDs: abilities,
			ActiveAbilities:  activeDetails,
			UltimateCooldown: p.ultimateCooldownSec,
			UltimateMaxCd:    8.0,
			UltimateTitle:    ultTitle,
			UltimateIconID:   ultIcon,
		})
	}
	monsters := make([]protocol.MonsterView, 0, len(r.monsters))
	for _, m := range r.monsters {
		monsters = append(monsters, protocol.MonsterView{
			EntityID:   m.entityID,
			ActorID:    m.spec.ActorID,
			Name:       m.spec.Name,
			IsBoss:     m.spec.IsBoss,
			X:          m.x,
			Y:          m.y,
			FacingLeft: m.facingLeft,
			Hp:         m.hp,
			MaxHp:      m.maxHp,
		})
	}
	projectiles := make([]protocol.ProjectileView, 0, len(r.projectiles))
	for _, pr := range r.projectiles {
		projectiles = append(projectiles, protocol.ProjectileView{
			EntityID:  pr.entityID,
			SpriteID:  pr.spriteID,
			VfxSkinID: pr.vfxSkinID,
			OwnerID:   pr.ownerID,
			X:         pr.x,
			Y:         pr.y,
			Vx:        pr.vx,
			Vy:        pr.vy,
		})
	}
	pickups := make([]protocol.PickupView, 0, len(r.pickups))
	for _, pk := range r.pickups {
		pickups = append(pickups, protocol.PickupView{
			EntityID: pk.entityID,
			Kind:     pk.kind,
			SpriteID: pk.spriteID,
			X:        pk.x,
			Y:        pk.y,
		})
	}
	shrines := make([]protocol.ShrineView, 0, len(r.shrines))
	for _, s := range r.shrines {
		shrines = append(shrines, protocol.ShrineView{
			ShrineID:  s.shrineID,
			Kind:      s.kind,
			Title:     s.title,
			X:         s.x,
			Y:         s.y,
			Radius:    s.radius,
			Progress:  s.progress,
			Completed: s.completed,
		})
	}
	return protocol.BattleSnapshot{
		Tick:                 r.tick,
		ElapsedSec:           r.elapsedSec,
		Wave:                 r.wave,
		Phase:                r.phase,
		EndlessMode:          r.endlessMode,
		RoomThemeID:          r.roomThemeID,
		SharedByPlayerID:     r.sharedByPlayerID,
		TeamThemeCombatBonus: 0, // 硬约束：全队共享主题皮肤恒为 0 数值
		Affixes:              append([]string(nil), r.affixes...),
		TeamLevel:            r.teamLevel,
		TeamXp:               r.teamXp,
		NextLevelXp:          r.nextLevelXp,
		TotalKills:           r.totalKills,
		Players:              players,
		Monsters:             monsters,
		Projectiles:          projectiles,
		Pickups:              pickups,
		Shrines:              shrines,
	}
}

func (r *BattleRoom) sendToPlayer(p *playerState, env protocol.ServerEnvelope) {
	if p.sink == nil {
		return
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	p.sink.Enqueue(raw)
}

func (r *BattleRoom) broadcast(env protocol.ServerEnvelope) {
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	for _, p := range r.players {
		if p.sink != nil {
			p.sink.Enqueue(raw)
		}
	}
}

func (r *BattleRoom) connectedCount() int {
	n := 0
	for _, p := range r.players {
		if p.connected {
			n++
		}
	}
	return n
}

func (r *BattleRoom) closeAllSinks() {
	for _, p := range r.players {
		if p.sink != nil {
			p.sink.Close()
			p.sink = nil
		}
	}
}

func (r *BattleRoom) findNearestMonster(x, y float32) *monsterState {
	var best *monsterState
	bestD := float32(math.MaxFloat32)
	for _, m := range r.monsters {
		if m.hp <= 0 {
			continue
		}
		d := dist2D(x, y, m.x, m.y)
		if d < bestD {
			bestD = d
			best = m
		}
	}
	return best
}

func (r *BattleRoom) findNearestAlivePlayer(x, y float32) *playerState {
	var best *playerState
	bestD := float32(math.MaxFloat32)
	for _, p := range r.players {
		if p.downed {
			continue
		}
		d := dist2D(x, y, p.x, p.y)
		if d < bestD {
			bestD = d
			best = p
		}
	}
	return best
}

func dist2D(ax, ay, bx, by float32) float32 {
	return float32(math.Hypot(float64(ax-bx), float64(ay-by)))
}

func clampFloat(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
