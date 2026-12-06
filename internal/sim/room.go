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
	duelTimeLimit  = float32(150.0)
	doufaTimeLimit = float32(240.0)
	doufaTeamGapX  = float32(70.0) // shortcut: 斗法两队同房按 x=±70 隔开模拟，单房负载翻倍；在线量上来后拆成两个镜像房间 + 跨房事件
	gaugeMax       = 100
	pvpDamageScale = float32(0.5)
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
	team                int
	relics              [4]string // 按 RelicSlots 顺序：头冠/道袍/佩玉/法器
	pickupRadius        float32
	reviveSpeedMult     float32
	thorns              int
	cheatDeathCd        float32
	volley              int
	sink                *ClientSink
}

func (p *playerState) hasRelic(id string) bool {
	for _, r := range p.relics {
		if r == id {
			return true
		}
	}
	return false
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
	actionCd   float32
	windup     float32
	dashSec    float32
	dashVx     float32
	dashVy     float32
	pattern    int
	elite      bool
}

// zoneState 地面法阵：先预警 warnSec，再生效；pulseSec>0 为持续脉冲，否则单次爆发。
type zoneState struct {
	entityID   int64
	kind       string
	ownerID    string
	team       int
	hostile    bool
	x          float32
	y          float32
	radius     float32
	warnSec    float32
	ttlSec     float32
	pulseSec   float32
	pulseAccum float32
	damage     int
	heal       int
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
	hostile   bool
	team      int
	pierce    int
	homing    bool
	orbit     bool
	orbitAng  float64
	orbitRad  float32
	hitIDs    map[int64]bool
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
	teamLevel         [2]int
	teamXp            [2]int
	nextLevelXp       [2]int
	teamScores        [2]int
	teamGauge         [2]int
	timeLimitSec      float32
	winnerTeam        int
	spawnCounter      int
	xpTrickleAccum    float32
	zones             []*zoneState
	pendingMonsters   []*monsterState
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
	mode := req.Mode
	if mode == "" {
		mode = ModeCoop
	}
	maxP := ModeMaxPlayers(mode, req.MaxPlayers)
	phase := "running"
	var timeLimit float32
	switch mode {
	case ModeDuel:
		timeLimit = duelTimeLimit
		phase = "waiting_opponent"
	case ModeDoufa:
		timeLimit = doufaTimeLimit
		phase = "waiting_opponent"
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
		phase:            phase,
		timeLimitSec:     timeLimit,
		winnerTeam:       -1,
		teamLevel:        [2]int{1, 1},
		nextLevelXp:      [2]int{60, 60},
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
		if len(r.playerOrder) >= r.maxPlayers {
			if sink != nil {
				sink.Close() // 房间已满：拒绝超员票据
			}
			return
		}
		spec := ResolveHero(claims.HeroID)
		idx := len(r.playerOrder)
		team := 0
		if IsPvpMode(r.mode) {
			team = idx % 2
		}
		var sx, sy float32
		switch r.mode {
		case ModeDuel:
			sx = float32(team*2-1) * 6
		case ModeDoufa:
			slot := idx / 2
			ang := float64(slot) * (2.0 * math.Pi / 5.0)
			sx = r.teamCenterX(team) + float32(math.Cos(ang)*1.6)
			sy = float32(math.Sin(ang) * 1.6)
		default:
			spawnAngle := float64(idx) * (2.0 * math.Pi / float64(maxInt(1, r.maxPlayers)))
			sx = float32(math.Cos(spawnAngle) * 1.6)
			sy = float32(math.Sin(spawnAngle) * 1.6)
		}
		p = &playerState{
			playerID:         claims.PlayerID,
			nickname:         claims.Nickname,
			heroID:           spec.ActorID,
			skinID:           claims.SkinID,
			equippedVfxID:    claims.EquippedVfxID,
			x:                sx,
			y:                sy,
			team:             team,
			pickupRadius:     2.2,
			reviveSpeedMult:  1.0,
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
			r.teamXp[p.team] += 15
			p.pendingOffer = nil
		}
	case "choose_endless":
		if r.phase == "boss_clear_choice" && !IsPvpMode(r.mode) {
			if msg.EnterEndless {
				r.endlessMode = true
				r.phase = "endless"
				r.wave++
			} else {
				r.settleMatch("victory")
			}
		}
	case "extract_now":
		// 随时停原则：允许单人或联机队伍随时主动收官结算并带走已有战令经验与金币；PvP 中撤离视为认输（双方仍得战令经验）
		if !r.settled {
			if IsPvpMode(r.mode) {
				r.settlePvp(1 - p.team)
			} else {
				r.settleMatch("extracted")
			}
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

	// PvP 模式须两队均有人入场才开打，等待期间只下发低频快照
	if IsPvpMode(r.mode) && r.phase == "waiting_opponent" {
		if r.teamMemberCount(0) > 0 && r.teamMemberCount(1) > 0 {
			r.phase = "running"
		} else {
			if r.tick%10 == 0 {
				r.broadcastSnapshot()
			}
			return
		}
	}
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

	// 4. 弹体推进与命中判定 + 地面法阵/Boss 红圈
	r.stepProjectiles()
	r.stepZones()

	// 5. 妖魔行为（近战/远程/冲锋/增益/分裂 + Boss 招式）与碰撞伤害
	r.stepMonsters()
	if len(r.pendingMonsters) > 0 {
		r.monsters = append(r.monsters, r.pendingMonsters...)
		r.pendingMonsters = r.pendingMonsters[:0]
	}

	// 6. 掉落物拾取与全队升级选卡
	r.stepPickups()

	// 7. 联机奇遇祭坛（Co-op Shrine，仅合作模式）
	if !IsPvpMode(r.mode) {
		r.stepShrines()
	}

	// 8. 胜负检测
	if IsPvpMode(r.mode) {
		if r.mode == ModeDuel {
			// 演武无妖魔：修为随时间自然增长，双方同步选卡构筑
			r.xpTrickleAccum += tickDeltaSec
			if r.xpTrickleAccum >= 1.0 {
				r.xpTrickleAccum -= 1.0
				r.teamXp[0] += 8
				r.teamXp[1] += 8
				r.processTeamLevelUps()
			}
		}
		alive := [2]int{r.teamAliveCount(0), r.teamAliveCount(1)}
		switch {
		case alive[0] == 0 && alive[1] == 0:
			r.settlePvp(-1)
			return
		case alive[0] == 0:
			r.settlePvp(1)
			return
		case alive[1] == 0:
			r.settlePvp(0)
			return
		}
		if r.elapsedSec >= r.timeLimitSec {
			r.settlePvp(r.leadingTeam())
			return
		}
	} else {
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
	}

	// 9. 每 2 tick（10Hz）广播一次状态快照，兼顾 WebGL/小游戏带宽与流畅度
	if r.tick%2 == 0 {
		r.broadcastSnapshot()
	}
}

func (r *BattleRoom) broadcastSnapshot() {
	snap := r.buildSnapshot()
	r.broadcast(protocol.ServerEnvelope{
		Type:         "snapshot",
		ServerTimeMs: time.Now().UnixMilli(),
		MatchID:      r.matchID,
		RoomID:       r.roomID,
		Snapshot:     &snap,
	})
}

func (r *BattleRoom) teamCenterX(team int) float32 {
	if r.mode == ModeDoufa {
		return float32(team*2-1) * doufaTeamGapX
	}
	return 0
}

func (r *BattleRoom) teamMemberCount(team int) int {
	n := 0
	for _, p := range r.players {
		if p.team == team {
			n++
		}
	}
	return n
}

func (r *BattleRoom) teamAliveCount(team int) int {
	n := 0
	for _, p := range r.players {
		if p.team == team && !p.downed {
			n++
		}
	}
	return n
}

// leadingTeam 限时到点判定：演武比剩余气血比例，斗法比镇妖积分；相同则平局(-1)。
func (r *BattleRoom) leadingTeam() int {
	var s [2]float32
	if r.mode == ModeDuel {
		for _, p := range r.players {
			if p.maxHp > 0 {
				s[p.team] += float32(p.hp) / float32(p.maxHp)
			}
		}
	} else {
		s[0], s[1] = float32(r.teamScores[0]), float32(r.teamScores[1])
	}
	switch {
	case s[0] > s[1]:
		return 0
	case s[1] > s[0]:
		return 1
	}
	return -1
}

func (r *BattleRoom) settlePvp(winner int) {
	if r.settled {
		return
	}
	r.winnerTeam = winner
	r.settleMatch("pvp_finished")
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

func (r *BattleRoom) stepPlayers() {
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if p.downed {
			// 检查是否有存活队友站在倒地复活圈内
			beingRevived := false
			var helper *playerState
			for _, otherID := range r.playerOrder {
				other := r.players[otherID]
				if other.playerID == p.playerID || other.downed || other.team != p.team {
					continue
				}
				if dist2D(p.x, p.y, other.x, other.y) <= reviveRadius {
					beingRevived = true
					helper = other
					break
				}
			}
			if beingRevived {
				p.reviveProgress += tickDeltaSec / reviveSeconds * helper.reviveSpeedMult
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
		cx := r.teamCenterX(p.team)
		p.x = clampFloat(p.x+dx, cx-arenaHalfBound, cx+arenaHalfBound)
		p.y = clampFloat(p.y+dy, -arenaHalfBound, arenaHalfBound)
		if p.cheatDeathCd > 0 {
			p.cheatDeathCd -= tickDeltaSec
		}

		// 自动施放道家武器（按武器机制差异化发射）
		if p.ultimateCooldownSec > 0 {
			p.ultimateCooldownSec = float32(math.Max(0, float64(p.ultimateCooldownSec-tickDeltaSec)))
		}
		p.attackCooldownSec -= tickDeltaSec
		if p.attackCooldownSec <= 0 {
			if r.firePlayerWeapons(p) {
				p.attackCooldownSec = 0.62 * p.cooldownMult
			}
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
		if d := dist2D(x, y, m.x, m.y); d < bestD {
			bestD, bx, by, found = d, m.x, m.y, true
		}
	}
	if IsPvpMode(r.mode) {
		for _, e := range r.players {
			if e.team == team || e.downed {
				continue
			}
			if d := dist2D(x, y, e.x, e.y); d < bestD {
				bestD, bx, by, found = d, e.x, e.y, true
			}
		}
	}
	// 超出射程（屏幕外很远）不自动开火，避免斗法两队跨场互射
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
		case "weapon_shuriken": // 环绕周身护体清场（旧一轮转完才补新一轮）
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

func (r *BattleRoom) stepSpawning() {
	if r.phase == "boss_clear_choice" || r.mode == ModeDuel {
		return // 演武纯对战，不刷妖魔
	}
	if r.mode != ModeDoufa {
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
	}

	squad := len(r.players)
	capMonsters := 64
	if r.mode == ModeDoufa {
		squad = (squad + 1) / 2
		capMonsters = 90
	}
	maxMonsters := minInt(capMonsters, 16+len(r.players)*6+r.wave*2)
	r.spawnAccumSec += tickDeltaSec
	interval := float32(math.Max(0.42, 1.35-float64(r.wave)*0.08))
	if r.mode == ModeDoufa {
		interval *= 0.5 // 两队各自一半刷新
	}
	if r.spawnAccumSec >= interval && len(r.monsters) < maxMonsters {
		r.spawnAccumSec = 0
		poolLen := minInt(len(NormalMonsters), 2+r.wave/2)
		idx := int(r.nextRandFloat() * float32(poolLen))
		if idx >= poolLen {
			idx = poolLen - 1
		}
		scale := 1.0 + float32(r.wave-1)*0.12 + float32(maxInt(0, squad-1))*0.22
		r.spawnMonster(NormalMonsters[idx], scale)
	}
}

// spawnAnchor 选择刷怪锚点玩家；斗法模式两队轮流，保证镜像公平。
func (r *BattleRoom) spawnAnchor() (float32, float32) {
	if len(r.playerOrder) == 0 {
		return 0, 0
	}
	if r.mode == ModeDoufa {
		r.spawnCounter++
		team := r.spawnCounter % 2
		var cands []*playerState
		for _, pid := range r.playerOrder {
			if p := r.players[pid]; p.team == team {
				cands = append(cands, p)
			}
		}
		if len(cands) > 0 {
			p := cands[int(r.nextRandFloat()*float32(len(cands)))%len(cands)]
			return p.x, p.y
		}
	}
	p := r.players[r.playerOrder[int(r.nextRandFloat()*float32(len(r.playerOrder)))%len(r.playerOrder)]]
	return p.x, p.y
}

func (r *BattleRoom) newMonster(spec MonsterSpec, scale, x, y float32) *monsterState {
	hp := int(float32(spec.BaseHp) * scale * r.monsterHpMult)
	if hp < 10 {
		hp = 10
	}
	r.nextEntityID++
	return &monsterState{
		entityID: r.nextEntityID,
		spec:     spec,
		x:        x,
		y:        y,
		hp:       hp,
		maxHp:    hp,
		actionCd: 1.5 + r.nextRandFloat()*1.5,
	}
}

func (r *BattleRoom) spawnMonster(spec MonsterSpec, scale float32) {
	anchorX, anchorY := r.spawnAnchor()
	angle := float64(r.nextRandFloat()) * math.Pi * 2.0
	dist := float32(9.5 + r.nextRandFloat()*4.5)
	x := anchorX + float32(math.Cos(angle))*dist
	y := clampFloat(anchorY+float32(math.Sin(angle))*dist, -arenaHalfBound, arenaHalfBound)
	r.monsters = append(r.monsters, r.newMonster(spec, scale, x, y))
}

func (r *BattleRoom) stepProjectiles() {
	pvp := IsPvpMode(r.mode)
	kept := r.projectiles[:0]
	for _, proj := range r.projectiles {
		proj.ttlSec -= tickDeltaSec
		if proj.ttlSec <= 0 {
			continue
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
				if m.hp <= 0 || proj.hitIDs[m.entityID] {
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
				if proj.pierce <= 0 {
					consumed = true
					break
				}
				proj.pierce--
				if proj.hitIDs == nil {
					proj.hitIDs = make(map[int64]bool)
				}
				proj.hitIDs[m.entityID] = true
			}
			if !consumed && pvp {
				for _, e := range r.players {
					if e.team == proj.team || e.downed {
						continue
					}
					if dist2D(proj.x, proj.y, e.x, e.y) <= proj.radius*0.8+0.3 {
						r.damagePlayer(e, int(float32(proj.damage)*pvpDamageScale), owner)
						consumed = true
						break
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
			if m.hp > 0 && dist2D(z.x, z.y, m.x, m.y) <= z.radius {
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
		} else if IsPvpMode(r.mode) && z.damage > 0 {
			r.damagePlayer(p, maxInt(1, int(float32(z.damage)*pvpDamageScale)), owner)
		}
	}
}

func (r *BattleRoom) onMonsterKilled(m *monsterState, killerID string) {
	r.totalKills++
	killerTeam := -1
	if killer, ok := r.players[killerID]; ok {
		killer.kills++
		killerTeam = killer.team
		if killer.lifestealPerKill > 0 && !killer.downed {
			killer.hp = minInt(killer.maxHp, killer.hp+killer.lifestealPerKill)
		}
	}
	// 掉落经验珠与元宝/宝箱（首领/精英按在场人数掉多个法宝宝箱，5 人开黑人人有份）
	r.nextEntityID++
	r.pickups = append(r.pickups, &pickupState{
		entityID: r.nextEntityID,
		kind:     "xp",
		spriteID: "original-base__item_magnet",
		x:        m.x,
		y:        m.y,
		value:    int(float32(m.spec.XpValue) * r.rewardMult),
	})
	if m.spec.IsBoss {
		chests := maxInt(1, len(r.players))
		if r.mode == ModeDoufa {
			chests = maxInt(1, r.teamMemberCount(maxInt(0, killerTeam)))
		}
		for i := 0; i < chests; i++ {
			ang := float64(i) * 2 * math.Pi / float64(chests)
			r.nextEntityID++
			r.pickups = append(r.pickups, &pickupState{
				entityID: r.nextEntityID,
				kind:     "chest",
				spriteID: "original-base__chest_closed",
				x:        m.x + float32(math.Cos(ang))*0.9,
				y:        m.y + float32(math.Sin(ang))*0.9,
				value:    int(float32(m.spec.CoinValue) * r.rewardMult),
			})
		}
	} else if r.nextRandFloat() < 0.35 {
		r.nextEntityID++
		r.pickups = append(r.pickups, &pickupState{
			entityID: r.nextEntityID,
			kind:     "coin",
			spriteID: "original-base__item_regen",
			x:        m.x + 0.35,
			y:        m.y - 0.25,
			value:    int(float32(m.spec.CoinValue) * r.rewardMult),
		})
	}
	// 玄甲山魈死后分裂成两只小魁（延迟入场，避免迭代中修改切片）
	if m.spec.Behavior == "splitter" {
		for i := 0; i < 2; i++ {
			child := r.newMonster(NormalMonsters[0], 0.5, m.x+float32(i*2-1)*0.6, m.y)
			r.pendingMonsters = append(r.pendingMonsters, child)
		}
	}
	// 斗法：击杀积分 + 招财灵气，满 100 向对面空投精英妖魔
	if r.mode == ModeDoufa && killerTeam >= 0 {
		gain := 1
		gauge := 5
		if m.spec.IsBoss || m.elite {
			gain, gauge = 10, 25
		}
		r.teamScores[killerTeam] += gain
		r.teamGauge[killerTeam] += gauge
		if r.teamGauge[killerTeam] >= gaugeMax {
			r.teamGauge[killerTeam] = 0
			r.sendEliteTo(1 - killerTeam)
		}
	}
	if m.spec.ActorID == StageBossSpec.ActorID && !r.endlessMode && r.phase == "running" && !IsPvpMode(r.mode) {
		// 击败第 8 波玄坛石尊后进入“胜利收官 / 无尽模式”自由选择
		r.phase = "boss_clear_choice"
	}
}

// sendEliteTo 斗法干扰：在目标队伍随机存活玩家附近空投一只精英铜铃卫。
func (r *BattleRoom) sendEliteTo(team int) {
	var cands []*playerState
	for _, p := range r.players {
		if p.team == team && !p.downed {
			cands = append(cands, p)
		}
	}
	if len(cands) == 0 {
		return
	}
	t := cands[int(r.nextRandFloat()*float32(len(cands)))%len(cands)]
	elite := r.newMonster(MiniBossSpec, 0.7+float32(r.wave)*0.08, t.x+6, t.y)
	elite.elite = true
	r.pendingMonsters = append(r.pendingMonsters, elite)
}

func (r *BattleRoom) fireHostileOrb(m *monsterState, ang float64, speed float32, dmg int, sprite string) {
	r.nextEntityID++
	r.projectiles = append(r.projectiles, &projectileState{
		entityID: r.nextEntityID,
		spriteID: sprite,
		x:        m.x,
		y:        m.y,
		vx:       float32(math.Cos(ang)) * speed,
		vy:       float32(math.Sin(ang)) * speed,
		damage:   dmg,
		radius:   0.45,
		ttlSec:   3.2,
		hostile:  true,
		team:     -1,
	})
}

// stepMonsters 5 种小妖行为原型 + 铜铃卫/玄坛石尊预警招式。
func (r *BattleRoom) stepMonsters() {
	kept := r.monsters[:0]
	for _, m := range r.monsters {
		if m.hp <= 0 {
			continue
		}
		target := r.findNearestAlivePlayer(m.x, m.y)
		if target == nil {
			kept = append(kept, m)
			continue
		}
		dx := target.x - m.x
		dy := target.y - m.y
		d := float32(math.Hypot(float64(dx), float64(dy)))
		if m.actionCd > 0 {
			m.actionCd -= tickDeltaSec
		}
		if m.touchCd > 0 {
			m.touchCd -= tickDeltaSec
		}
		ang := math.Atan2(float64(dy), float64(dx))
		move := float32(1.0) // 朝目标移动倍率；负数为后撤，0 为原地
		switch {
		case m.spec.IsBoss:
			if m.actionCd <= 0 && d < 14 {
				r.bossAction(m, target, ang)
			}
		case m.spec.Behavior == "ranged":
			switch {
			case d < 5:
				move = -0.6
			case d < 8:
				move = 0
			}
			if m.actionCd <= 0 && d < 11 {
				m.actionCd = 2.6
				r.fireHostileOrb(m, ang, 4.2, m.spec.TouchDmg, "preserved-ui__icon_talisman")
			}
		case m.spec.Behavior == "dasher":
			switch {
			case m.dashSec > 0:
				m.dashSec -= tickDeltaSec
				m.x += m.dashVx * tickDeltaSec
				m.y += m.dashVy * tickDeltaSec
				move = 0
			case m.windup > 0:
				m.windup -= tickDeltaSec
				move = 0
				if m.windup <= 0 {
					sp := m.spec.MoveSpeed * 3.6
					m.dashVx, m.dashVy = float32(math.Cos(ang))*sp, float32(math.Sin(ang))*sp
					m.dashSec = 0.45
				}
			case d < 6 && m.actionCd <= 0:
				m.windup = 0.6 // 蓄力 0.6 秒（客户端闪红提示）后直线冲锋
				m.actionCd = 3.2
				move = 0
			}
		case m.spec.Behavior == "buffer":
			move = 0.8
			if m.actionCd <= 0 {
				m.actionCd = 4.0
				for _, o := range r.monsters {
					if o != m && o.hp > 0 && dist2D(m.x, m.y, o.x, o.y) <= 4 {
						o.hp = minInt(o.maxHp, o.hp+maxInt(1, o.maxHp*12/100))
					}
				}
			}
		}
		if move != 0 && d > 0.05 {
			step := m.spec.MoveSpeed * move * tickDeltaSec
			m.x += (dx / d) * step
			m.y += (dy / d) * step
		}
		if math.Abs(float64(dx)) > 0.01 {
			m.facingLeft = dx < 0
		}
		contactDist := float32(0.85)
		if m.spec.IsBoss {
			contactDist = 1.25
		}
		if d <= contactDist && m.touchCd <= 0 {
			m.touchCd = 0.75
			r.damagePlayer(target, m.spec.TouchDmg, nil)
			if target.thorns > 0 {
				m.hp -= target.thorns
				if m.hp <= 0 {
					r.onMonsterKilled(m, target.playerID)
				}
			}
		}
		kept = append(kept, m)
	}
	r.monsters = kept
}

// bossAction 铜铃卫：红圈震地；玄坛石尊：红圈砸地 / 扇形弹幕 / 召唤小妖 三招轮换。
func (r *BattleRoom) bossAction(m *monsterState, target *playerState, ang float64) {
	slamDmg := m.spec.TouchDmg * 6 / 5
	if m.spec.ActorID != StageBossSpec.ActorID {
		m.actionCd = 4.0
		r.spawnZone("boss_slam", nil, -1, true, target.x, target.y, 2.4, 1.1, 0.35, 0, slamDmg, 0)
		return
	}
	m.actionCd = 3.4
	switch m.pattern % 3 {
	case 0:
		r.spawnZone("boss_slam", nil, -1, true, target.x, target.y, 2.6, 1.2, 0.35, 0, slamDmg, 0)
		for i := 0; i < 2; i++ {
			ox := (r.nextRandFloat() - 0.5) * 7
			oy := (r.nextRandFloat() - 0.5) * 7
			r.spawnZone("boss_slam", nil, -1, true, target.x+ox, target.y+oy, 2.2, 1.2, 0.35, 0, slamDmg, 0)
		}
	case 1:
		for i := -4; i <= 4; i++ {
			r.fireHostileOrb(m, ang+float64(i)*0.2, 5.0, m.spec.TouchDmg/2, "preserved-ui__icon_talisman")
		}
	case 2:
		for i := 0; i < 3; i++ {
			a := float64(i) * 2 * math.Pi / 3
			r.pendingMonsters = append(r.pendingMonsters,
				r.newMonster(NormalMonsters[0], 1.0, m.x+float32(math.Cos(a))*1.8, m.y+float32(math.Sin(a))*1.8))
		}
	}
	m.pattern++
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
			if dist2D(p.x, p.y, pk.x, pk.y) <= p.pickupRadius {
				collected = true
				switch pk.kind {
				case "xp":
					r.teamXp[p.team] += pk.value
				case "coin":
					p.coinsCollected += pk.value
				case "heal":
					p.hp = minInt(p.maxHp, p.hp+25)
				case "chest":
					p.coinsCollected += pk.value
					r.teamXp[p.team] += 60
					r.grantRandomRelic(p)
				}
				break
			}
		}
		if !collected {
			kept = append(kept, pk)
		}
	}
	r.pickups = kept
	r.processTeamLevelUps()
}

func (r *BattleRoom) processTeamLevelUps() {
	for t := 0; t < 2; t++ {
		for r.teamXp[t] >= r.nextLevelXp[t] {
			r.teamXp[t] -= r.nextLevelXp[t]
			r.teamLevel[t]++
			r.nextLevelXp[t] = int(float64(r.nextLevelXp[t])*1.32) + 25
			r.triggerTeamUpgradeOffers(t)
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

func (r *BattleRoom) triggerTeamUpgradeOffers(team int) {
	for idx, pid := range r.playerOrder {
		p := r.players[pid]
		if p.team != team {
			continue
		}
		p.offerCounter++
		offer := &protocol.UpgradeOfferView{
			OfferID:          p.offerCounter,
			TeamLevel:        r.teamLevel[team],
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
				r.teamXp[0] += 45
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
		won := IsPvpMode(r.mode) && p.team == r.winnerTeam
		if won {
			basePassXp += 40 // PvP 胜者小额战令经验，负者同样稳定获得基础经验（无排位、无战力榜）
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
			Team:             p.team,
			Won:              won,
		})
	}
	if len(rows) > 0 {
		rows[mvpIdx].IsMvp = true
	}

	summary := protocol.SettlementSummary{
		MatchID:            r.matchID,
		RoomID:             r.roomID,
		Result:             result,
		Mode:               r.mode,
		WinnerTeam:         r.winnerTeam,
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
			title := spec.Title
			evolvedTitle := EvolvedTitle(spec.ID, p.upgradeLevels)
			if evolvedTitle != "" {
				title = evolvedTitle
			}
			activeDetails = append(activeDetails, protocol.PlayerAbilityView{
				AbilityID:     spec.ID,
				Title:         title,
				IconID:        spec.IconID,
				Category:      spec.Category,
				Level:         lvl,
				MaxLevel:      spec.MaxLevel,
				CooldownRatio: cdRatio,
				Evolved:       evolvedTitle != "",
			})
		}
		ultTitle, ultIcon, _ := heroUltimateMeta(p.heroID)
		relics := make([]protocol.RelicView, 0, 4)
		for si, id := range p.relics {
			if rs, ok := FindRelic(id); ok {
				relics = append(relics, protocol.RelicView{Slot: RelicSlots[si], RelicID: rs.ID, Title: rs.Title, Description: rs.Description, IconID: rs.IconID})
			}
		}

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
			Team:             p.team,
			Relics:           relics,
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
			Behavior:   m.spec.Behavior,
			WindingUp:  m.windup > 0,
			Elite:      m.elite,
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
			Hostile:   pr.hostile,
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
	zones := make([]protocol.ZoneView, 0, len(r.zones))
	for _, z := range r.zones {
		zones = append(zones, protocol.ZoneView{
			EntityID:      z.entityID,
			Kind:          z.kind,
			OwnerID:       z.ownerID,
			Team:          z.team,
			Hostile:       z.hostile,
			X:             z.x,
			Y:             z.y,
			Radius:        z.radius,
			WarnRemaining: float32(math.Max(0, float64(z.warnSec))),
			TtlRemaining:  z.ttlSec,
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
		TeamLevel:            r.teamLevel[0],
		TeamXp:               r.teamXp[0],
		NextLevelXp:          r.nextLevelXp[0],
		TotalKills:           r.totalKills,
		Players:              players,
		Monsters:             monsters,
		Projectiles:          projectiles,
		Pickups:              pickups,
		Shrines:              shrines,
		Mode:                 r.mode,
		TimeLimitSec:         r.timeLimitSec,
		TeamLevels:           append([]int(nil), r.teamLevel[:]...),
		TeamXps:              append([]int(nil), r.teamXp[:]...),
		TeamNextXps:          append([]int(nil), r.nextLevelXp[:]...),
		TeamScores:           append([]int(nil), r.teamScores[:]...),
		TeamGauges:           append([]int(nil), r.teamGauge[:]...),
		Zones:                zones,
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
