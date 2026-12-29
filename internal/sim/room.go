package sim

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/tactics"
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
	duelOfferLimit = float32(8.0) // 1v1 选卡最长暂停 8 秒，超时自动选首张防挂机拖平
	pvpWaitLimit          = float32(5.0) // 斗法等齐预期队员最多 5 秒，避免掉线一人卡死开局
	defaultAbandonedEmpty = float32(90.0)
	maxPickupsInArena     = 160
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
	playerID            string
	nickname            string
	heroID              string
	skinID              string
	equippedVfxID       string
	equippedPetID       string
	equippedTauntID     string
	x                   float32
	y                   float32
	velX                float32 // 平滑估算的玩家实际移速，供首领预判截路（自然带人脑跟随滞后）
	velY                float32
	inputX              float32
	inputY              float32
	facingLeft          bool
	moving              bool
	hp                  int
	maxHp               int
	moveSpeed           float32
	downed              bool
	extracted           bool // 斗法模式主动撤离后不再被复活
	reviveProgress      float32
	connected           bool
	kills               int
	revivesAssisted     int
	shrinesCompleted    int
	coinsCollected      int
	rerollsRemaining    int
	banishesRemaining   int
	banishedIDs         map[string]bool
	damageBySource      map[string]int
	isBot               bool
	pendingOffer        *protocol.UpgradeOfferView
	offerWaitSec        float32
	offerCounter        int64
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
	relicTiers          [4]int    // 每槽 1..5 阶（凡/灵/宝/仙/鸿蒙）
	pickupRadius        float32
	reviveSpeedMult     float32
	thorns              int
	cheatDeathCd        float32
	daoxinStacks        int     // 道心叠浪层数（0..5，复活保留）
	daoxinKills         int
	pveForgeLevel       int     // 仅 PvE 生效的免费炼器总阶数（公平局归零）
	regenAccum          float32
	volley              int
	stillSec            float32         // 不动如山海克斯：站定计时
	xpNovaCd            float32         // 灵珠爆煞海克斯冷却
	synergyCd           float32         // 跨武器元素连携冷却
	hasteBoostSec       float32         // 3+ 英雄五行合鸣施法加速剩余时长
	knownSynergies      map[string]bool // 已播报觉醒的连携 ID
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

func (p *playerState) relicTier(id string) int {
	for i, r := range p.relics {
		if r == id {
			if p.relicTiers[i] < 1 {
				return 1
			}
			return p.relicTiers[i]
		}
	}
	return 0
}

type monsterState struct {
	entityID   int64
	spec       MonsterSpec
	team       int // 斗法模式标记所属场地阵营（0 或 1），合作模式恒为 0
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
	elite          bool
	greedBounty    bool    // 贪财聚妖坛召出的风险精英：击破必掉双倍法宝宝箱 + 80 灵币
	chillSec       float32 // 寒露冰刃连携附带的寒霜减速剩余秒数
	regenAccum     float32
	flankOffsetRad float64 // 个体偏转角：近战小妖按弧线包抄而非直线堆叠
	vulnerableSec  float32 // 假动作/突进被骗空后的 1.2s 破绽易伤窗（受反击 +35% 暴击）
	bossAI         bossAIState
}

// zoneState 地面法阵：先预警 warnSec，再生效；pulseSec>0 为持续脉冲，否则单次爆发。
type zoneState struct {
	entityID   int64
	kind       string
	sourceTag  string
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
	entityID     int64
	ownerID      string
	spriteID     string
	vfxSkinID    string
	x            float32
	y            float32
	vx           float32
	vy           float32
	damage       int
	radius       float32
	ttlSec       float32
	hostile      bool
	team         int
	sourceWeapon string
	pierce       int
	homing       bool
	orbit        bool
	orbitAng     float64
	orbitRad     float32
	hitCooldowns map[int64]float32
	hitPlayerCds map[string]float32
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

type barrelState struct {
	entityID int64
	team     int
	x        float32
	y        float32
	fuseSec  float32 // >0 表示已引燃倒计时，归零自爆
	exploded bool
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
	expectedTeam     map[string]int
	expectedTotal    int

	cmdCh       chan roomCommand
	slowBrainCh chan tactics.MacroDirective
	slowBrain   *tactics.SlowBrain
	stopOnce    sync.Once
	stopped     chan struct{}

	// 以下字段严格仅由 run() goroutine 独占访问，零锁竞争
	tick             int64
	elapsedSec       float32
	waitSec          float32
	wave             int
	phase            string
	endlessMode      bool
	settled          bool
	teamLevel        [2]int
	teamXp           [2]int
	nextLevelXp      [2]int
	teamScores       [2]int
	teamGauge        [2]int
	timeLimitSec     float32
	winnerTeam       int
	spawnCounter     int
	xpTrickleAccum   float32
	zones            []*zoneState
	pendingMonsters  []*monsterState
	totalKills       int
	nextEntityID     int64
	spawnAccumSec    float32
	nextShrineAtSec  float32
	shrineCount      int
	bossSpawnedWaves map[int]bool
	rewardMult          float32
	playerSpeedMult     float32
	monsterHpMult       float32
	monsterSpeedMult    float32
	spawnRateMult       float32
	feintFreqMult       float32
	aiPersonality       string
	enableSlowBrain     bool
	enableEasterEggs    bool
	pveTemplateName     string
	pveShareCode        string
	activeMacro         *tactics.MacroDirective
	slowBrainPending    bool
	slowBrainNextAtSec  float32
	slowBrainIntercepts int
	earlyBoss           bool
	formation        FormationSpec
	weeklyAffix      WeeklyWuxingSpec
	cloneWeaponID    string
	furnaceHp        int
	furnaceMaxHp     int
	polarity         string
	polarityAccum    float32
	resonanceAccum   float32
	useFreePreset    bool
	players          map[string]*playerState
	playerOrder      []string
	monsters         []*monsterState
	projectiles      []*projectileState
	pickups          []*pickupState
	shrines          []*shrineState
	barrels          []*barrelState
	nextBarrelAtSec  float32
	rngState            uint64
	initialSeed         uint64
	challengeCode       string
	fusionGauge         [2]int
	fusionActiveSec     [2]float32
	idleEmptySec        float32
	abandonedTimeoutSec float32
	soloPaused          bool
	speedScale          float32
	speedSubAccum       float32
}

func NewBattleRoom(req protocol.CreateSessionRequest, sharedSecret string, onSettled func(roomID string)) *BattleRoom {
	return NewBattleRoomWithSlowBrain(req, sharedSecret, nil, onSettled)
}

func sanitizePveTemplateConfig(cfg *protocol.PveTemplateConfig) protocol.PveTemplateConfig {
	out := protocol.PveTemplateConfig{
		AIPersonality:    "balanced",
		MonsterHpMult:    1.0,
		MonsterSpeedMult: 1.0,
		SpawnRateMult:    1.0,
		FeintFreqMult:    1.0,
		EnableSlowBrain:  true,
		EnableEasterEggs: true,
	}
	if cfg == nil {
		return out
	}
	out.TemplateID = cfg.TemplateID
	out.ShareCode = cfg.ShareCode
	out.Name = cfg.Name
	switch cfg.AIPersonality {
	case "flank", "kite", "hunt_rescuer", "feint", "balanced":
		out.AIPersonality = cfg.AIPersonality
	}
	if cfg.MonsterHpMult > 0 {
		out.MonsterHpMult = clampFloat(cfg.MonsterHpMult, 0.6, 2.2)
	}
	if cfg.MonsterSpeedMult > 0 {
		out.MonsterSpeedMult = clampFloat(cfg.MonsterSpeedMult, 0.7, 1.5)
	}
	if cfg.SpawnRateMult > 0 {
		out.SpawnRateMult = clampFloat(cfg.SpawnRateMult, 0.6, 1.8)
	}
	if cfg.FeintFreqMult >= 0 {
		out.FeintFreqMult = clampFloat(cfg.FeintFreqMult, 0.0, 2.0)
	}
	out.EnableSlowBrain = cfg.EnableSlowBrain
	out.EnableEasterEggs = cfg.EnableEasterEggs
	return out
}

func NewBattleRoomWithSlowBrain(req protocol.CreateSessionRequest, sharedSecret string, slowBrain *tactics.SlowBrain, onSettled func(roomID string)) *BattleRoom {
	mode := req.Mode
	if mode == "" {
		mode = ModeCoop
	}
	maxP := ModeMaxPlayers(mode, req.MaxPlayers)
	phase := "running"
	wave := 1
	var timeLimit float32
	var furnaceHp, furnaceMaxHp int
	polarity := ""
	switch mode {
	case ModeDuel:
		timeLimit = duelTimeLimit
		phase = "waiting_opponent"
		wave = 0 // 1v1 演武无波次，避免结算虚增 PvE 历史最高波次
	case ModeDoufa:
		timeLimit = doufaTimeLimit
		phase = "waiting_opponent"
	case ModePolarityDoufa:
		timeLimit = doufaTimeLimit
		phase = "waiting_opponent"
		polarity = "yang"
	case ModeGuardFurnace:
		timeLimit = 180.0
		furnaceHp = 1000
		furnaceMaxHp = 1000
	case ModeBlitzClimax:
		timeLimit = 90.0
		wave = 5
	}
	now := time.Now()
	formation := ResolveFormation(req.FormationID)
	weekly := ResolveWeeklyWuxing(req.WeeklyAffixID, now)
	cloneWeapon := ""
	if mode == ModeSkillClone {
		cloneWeapon = ResolveCloneWeapon(req.CloneWeaponID, now)
	}
	theme := req.RoomThemeID
	if theme == "" {
		theme = "theme_daoist_courtyard_default"
	}
	expTeam := make(map[string]int, len(req.ExpectedPlayerIDs))
	for i, pid := range req.ExpectedPlayerIDs {
		if pid != "" {
			expTeam[pid] = i % 2
		}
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
		expectedTeam:     expTeam,
		expectedTotal:    len(expTeam),
		cmdCh:               make(chan roomCommand, 256),
		slowBrainCh:         make(chan tactics.MacroDirective, 4),
		slowBrain:           slowBrain,
		stopped:             make(chan struct{}),
		wave:                wave,
		phase:               phase,
		timeLimitSec:        timeLimit,
		winnerTeam:          -1,
		teamLevel:           [2]int{1, 1},
		nextLevelXp:         [2]int{60, 60},
		nextEntityID:        1000,
		nextShrineAtSec:     18.0,
		nextBarrelAtSec:     14.0,
		bossSpawnedWaves:    make(map[int]bool),
		rewardMult:          1.0,
		playerSpeedMult:     1.0,
		monsterHpMult:       1.0,
		monsterSpeedMult:    1.0,
		spawnRateMult:       1.0,
		feintFreqMult:       1.0,
		aiPersonality:       "balanced",
		enableSlowBrain:     !IsPvpMode(mode),
		enableEasterEggs:    true,
		slowBrainNextAtSec:  12.0,
		formation:           formation,
		weeklyAffix:         weekly,
		cloneWeaponID:       cloneWeapon,
		furnaceHp:           furnaceHp,
		furnaceMaxHp:        furnaceMaxHp,
		polarity:            polarity,
		useFreePreset:       IsFairPresetMode(mode),
		players:             make(map[string]*playerState),
		rngState:            uint64(now.UnixNano()) | 1,
		abandonedTimeoutSec: defaultAbandonedEmpty,
		speedScale:          1.0,
	}
	if req.ChallengeSeed != 0 {
		r.rngState = req.ChallengeSeed | 1
	}
	r.initialSeed = r.rngState
	if req.ChallengeCode != "" {
		r.challengeCode = req.ChallengeCode
	} else {
		r.challengeCode = DeriveChallengeCode(r.initialSeed, mode)
	}
	if mode == ModeBlitzClimax {
		r.teamLevel = [2]int{5, 5}
		r.nextLevelXp = [2]int{180, 180}
		r.fusionGauge = [2]int{65, 65}
		r.nextBarrelAtSec = 3.0
	}
	if req.PveConfig != nil && !IsPvpMode(mode) {
		pve := sanitizePveTemplateConfig(req.PveConfig)
		r.pveTemplateName = pve.Name
		r.pveShareCode = pve.ShareCode
		r.aiPersonality = pve.AIPersonality
		r.monsterHpMult *= pve.MonsterHpMult
		r.monsterSpeedMult = pve.MonsterSpeedMult
		r.spawnRateMult = pve.SpawnRateMult
		r.feintFreqMult = pve.FeintFreqMult
		r.enableSlowBrain = pve.EnableSlowBrain
		r.enableEasterEggs = pve.EnableEasterEggs
		// 防刷收益硬守门：自定义模板下调血量或刷怪率时等比缩减收益，且封顶 <= 1.0 绝不允许刷出超高收益图
		difficultyFactor := pve.MonsterHpMult * pve.SpawnRateMult
		if difficultyFactor < 1.0 {
			r.rewardMult *= clampFloat(difficultyFactor, 0.5, 1.0)
		}
		if r.rewardMult > 1.0 {
			r.rewardMult = 1.0
		}
	}
	if !IsPvpMode(mode) && weekly.ID == "wuxing_huo" {
		r.earlyBoss = true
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
	r.AttachClientWithCleanup(claims, conn, nil)
}

// AttachClientWithCleanup 挂入连接并在断开时执行外部资源释放回调（如单 IP 并发连接计数回收）。
func (r *BattleRoom) AttachClientWithCleanup(claims ticket.BattleClaims, conn *ws.Conn, onClose func()) {
	sink := newClientSink(claims.PlayerID, conn)
	select {
	case r.cmdCh <- roomCommand{kind: cmdJoin, playerID: claims.PlayerID, claims: claims, sink: sink}:
	case <-r.stopped:
		sink.Close()
		if onClose != nil {
			onClose()
		}
		return
	}

	go func() {
		defer func() {
			sink.Close()
			if onClose != nil {
				onClose()
			}
			select {
			case r.cmdCh <- roomCommand{kind: cmdDisconnect, playerID: claims.PlayerID, sink: sink}:
			case <-r.stopped:
			}
		}()
		// 单连接消息限频令牌桶（60 msg/s, burst 120），防恶意客户端高频洪泛阻塞房间 Actor
		tokens := 120.0
		lastRefill := time.Now()
		for {
			raw, err := conn.ReadText()
			if err != nil {
				return
			}
			now := time.Now()
			tokens += now.Sub(lastRefill).Seconds() * 60.0
			if tokens > 120.0 {
				tokens = 120.0
			}
			lastRefill = now
			if tokens < 1.0 {
				continue
			}
			tokens -= 1.0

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
		case dir := <-r.slowBrainCh:
			r.handleSlowBrainReply(dir)
		case <-ticker.C:
			if r.stepTickLocked() {
				return
			}
		}
	}
}

func (r *BattleRoom) stepTickLocked() bool {
	r.stepSimulation()
	if r.connectedCount() == 0 {
		r.idleEmptySec += tickDeltaSec
		timeout := float32(3.0)
		if !r.settled {
			timeout = r.abandonedTimeoutSec
			if timeout <= 0 {
				timeout = defaultAbandonedEmpty
			}
		}
		if r.idleEmptySec >= timeout {
			if !r.settled {
				if len(r.players) > 0 {
					r.settleMatch("abandoned")
				} else if r.onSettled != nil {
					r.onSettled(r.roomID)
				}
			}
			r.closeAllSinks()
			return true
		}
	} else {
		r.idleEmptySec = 0
	}
	return false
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
		if claims.EquippedPetID != "" {
			p.equippedPetID = claims.EquippedPetID
		}
		if claims.EquippedTauntID != "" {
			p.equippedTauntID = claims.EquippedTauntID
		}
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
			if t, ok := r.expectedTeam[claims.PlayerID]; ok {
				team = t
			} else if r.teamMemberCount(1) < r.teamMemberCount(0) {
				team = 1
			}
		}
		var sx, sy float32
		switch r.mode {
		case ModeDuel:
			sx = float32(team*2-1) * 6
		case ModeDoufa, ModePolarityDoufa:
			slot := r.teamMemberCount(team)
			ang := float64(slot) * (2.0 * math.Pi / 5.0)
			sx = r.teamCenterX(team) + float32(math.Cos(ang)*1.6)
			sy = float32(math.Sin(ang) * 1.6)
		default:
			spawnAngle := float64(idx) * (2.0 * math.Pi / float64(maxInt(1, r.maxPlayers)))
			sx = float32(math.Cos(spawnAngle) * 1.6)
			sy = float32(math.Sin(spawnAngle) * 1.6)
		}
		starterWeapon := spec.StarterUpgrade
		if r.cloneWeaponID != "" {
			starterWeapon = r.cloneWeaponID // 万法同源：全员同法宝开局
		}
		baseHp := int(math.Round(float64(spec.BaseMaxHp) * float64(r.formation.MaxHpMult)))
		if baseHp < 50 {
			baseHp = 50
		}
		dmgMult := r.formation.DamageMult
		cdMult := r.formation.CooldownMul
		aoeBonus := float32(0)
		thorns := 0
		if !IsPvpMode(r.mode) {
			switch r.weeklyAffix.ID {
			case "wuxing_jin":
				dmgMult *= 1.15
			case "wuxing_shui":
				cdMult *= 0.85
				aoeBonus += 0.25
			case "wuxing_tu":
				baseHp += 25
				thorns += 10
			}
		}
		// 免费 PvE 炼器台阶数仅在非公平预设 PvE 局生效；PvP 与克隆轮换局强制归零（use_free_preset=true）
		appliedForge := 0
		if !r.useFreePreset && claims.PveForgeLevel > 0 {
			appliedForge = minInt(20, claims.PveForgeLevel)
			dmgMult += float32(appliedForge) * 0.02
			baseHp += appliedForge * 3
		}
		petID := claims.EquippedPetID
		if petID == "" {
			petID = "pet_fox_free"
		}
		p = &playerState{
			playerID:         claims.PlayerID,
			nickname:         claims.Nickname,
			heroID:           spec.ActorID,
			skinID:           claims.SkinID,
			equippedVfxID:    claims.EquippedVfxID,
			equippedPetID:    petID,
			equippedTauntID:  claims.EquippedTauntID,
			x:                sx,
			y:                sy,
			team:             team,
			pickupRadius:     2.2 + r.formation.PickupBonus,
			reviveSpeedMult:  r.formation.ReviveMult,
			hp:               baseHp,
			maxHp:            baseHp,
			moveSpeed:        spec.MoveSpeed * r.playerSpeedMult * r.formation.SpeedMult,
			connected:         true,
			rerollsRemaining:  2,
			banishesRemaining: 3,
			banishedIDs:       make(map[string]bool),
			damageBySource:    make(map[string]int),
			upgradeLevels:     map[string]int{starterWeapon: 1},
			damageMult:       dmgMult,
			cooldownMult:     float32(math.Max(0.40, float64(cdMult))),
			aoeRadiusBonus:   aoeBonus,
			thorns:           thorns,
			pveForgeLevel:    appliedForge,
			knownSynergies:   make(map[string]bool),
			sink:             sink,
		}
		if p.nickname == "" {
			p.nickname = claims.PlayerID
		}
		if r.mode == ModeBlitzClimax {
			// 90 秒极速高潮爽局：开局直接满级 Lv.5 主武 + 配对心法觉醒超武 + 赠送 1 件法宝 + 首轮天命道果选卡
			p.upgradeLevels[starterWeapon] = 5
			paired := PairedPassiveForWeapon(starterWeapon)
			p.upgradeLevels[paired] = 1
			if paired == "passive_cooldown" {
				p.cooldownMult = float32(math.Max(0.40, float64(p.cooldownMult)*0.88))
			} else if paired == "passive_damage" {
				p.damageMult += 0.20
			}
			r.grantRandomRelic(p)
			p.offerCounter++
			hexChoices := BuildHexCardsFiltered(p.upgradeLevels, p.banishedIDs, int64(r.initialSeed&0x7fffffff)+int64(idx)*29)
			if len(hexChoices) > 0 {
				p.pendingOffer = &protocol.UpgradeOfferView{
					OfferID:           p.offerCounter,
					TeamLevel:         5,
					RerollsRemaining:  p.rerollsRemaining,
					BanishesRemaining: p.banishesRemaining,
					CanSkip:           true,
					SkipRewardText:    "跳过：立即回复 15% 气血并直接迎战高潮首领",
					IsHexOffer:        true,
					Choices:           hexChoices,
				}
			}
		}
		r.players[claims.PlayerID] = p
		r.playerOrder = append(r.playerOrder, claims.PlayerID)
		if r.humanPlayerCount() > 1 {
			r.soloPaused = false
			r.speedScale = 1.0
			r.speedSubAccum = 0
			r.removeAllAiAllies()
		}
	}

	// 若票据带有房主共享主题皮肤，且当前房尚未覆盖，采用该零数值主题
	if claims.RoomThemeID != "" && r.roomThemeID == "theme_daoist_courtyard_default" {
		r.roomThemeID = claims.RoomThemeID
		r.sharedByPlayerID = claims.SharedByPlayerID
	}
	if IsPvpMode(r.mode) && r.phase == "waiting_opponent" &&
		r.teamMemberCount(0) > 0 && r.teamMemberCount(1) > 0 &&
		(r.expectedTotal == 0 || len(r.players) >= r.expectedTotal) {
		r.phase = "running"
	}

	reconnectClaims := claims
	reconnectClaims.IsReconnect = true
	reconnectClaims.CombatBonus = 0
	reconnectClaims.IssuedAtUnix = time.Now().Unix()
	reconnectClaims.ExpiresAtUnix = time.Now().Add(2 * time.Hour).Unix()
	reconnectTok, _ := ticket.Sign(reconnectClaims, r.sharedSecret)

	snap := r.buildSnapshotForTeam(p.team)
	r.sendToPlayer(p, protocol.ServerEnvelope{
		Type:           "welcome",
		ServerTimeMs:   time.Now().UnixMilli(),
		MatchID:        r.matchID,
		RoomID:         r.roomID,
		PlayerID:       p.playerID,
		ReconnectToken: reconnectTok,
		Snapshot:       &snap,
		UpgradeOffer:   p.pendingOffer,
	})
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
		mx, my := float64(msg.MoveX), float64(msg.MoveY)
		if math.IsNaN(mx) || math.IsInf(mx, 0) || math.IsNaN(my) || math.IsInf(my, 0) {
			p.inputX = 0
			p.inputY = 0
			return
		}
		mag := math.Hypot(mx, my)
		if math.IsNaN(mag) || math.IsInf(mag, 0) {
			p.inputX = 0
			p.inputY = 0
			return
		}
		if mag > 1.0 {
			p.inputX = float32(mx / mag)
			p.inputY = float32(my / mag)
		} else {
			p.inputX = float32(mx)
			p.inputY = float32(my)
		}
	case "choose_upgrade":
		r.applyUpgradeChoice(p, msg.UpgradeID)
	case "reroll_upgrade":
		if p.pendingOffer != nil && p.rerollsRemaining > 0 {
			p.rerollsRemaining--
			p.offerCounter++
			var cards []protocol.UpgradeCardView
			if p.pendingOffer.IsHexOffer {
				cards = BuildHexCardsFiltered(p.upgradeLevels, p.banishedIDs, int64(r.tick)+p.offerCounter*31)
				if len(cards) == 0 {
					p.pendingOffer.IsHexOffer = false
					cards = BuildUpgradeCardsFiltered(p.upgradeLevels, p.banishedIDs, int64(r.tick)+p.offerCounter*31, r.cloneWeaponID)
				}
			} else {
				cards = BuildUpgradeCardsFiltered(p.upgradeLevels, p.banishedIDs, int64(r.tick)+p.offerCounter*31, r.cloneWeaponID)
			}
			p.pendingOffer.RerollsRemaining = p.rerollsRemaining
			p.pendingOffer.BanishesRemaining = p.banishesRemaining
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
	case "banish_upgrade":
		if p.pendingOffer != nil && p.banishesRemaining > 0 {
			targetID := msg.BanishID
			if targetID == "" {
				targetID = msg.UpgradeID
			}
			if targetID != "" && targetID != "bonus_recover_qi" {
				found := false
				for _, c := range p.pendingOffer.Choices {
					if c.UpgradeID == targetID {
						found = true
						break
					}
				}
				if found {
					if p.banishedIDs == nil {
						p.banishedIDs = make(map[string]bool)
					}
					p.banishedIDs[targetID] = true
					p.banishesRemaining--
					p.offerCounter++
					var cards []protocol.UpgradeCardView
					if p.pendingOffer.IsHexOffer {
						cards = BuildHexCardsFiltered(p.upgradeLevels, p.banishedIDs, int64(r.tick)+p.offerCounter*37)
						if len(cards) == 0 {
							p.pendingOffer.IsHexOffer = false
							cards = BuildUpgradeCardsFiltered(p.upgradeLevels, p.banishedIDs, int64(r.tick)+p.offerCounter*37, r.cloneWeaponID)
						}
					} else {
						cards = BuildUpgradeCardsFiltered(p.upgradeLevels, p.banishedIDs, int64(r.tick)+p.offerCounter*37, r.cloneWeaponID)
					}
					p.pendingOffer.RerollsRemaining = p.rerollsRemaining
					p.pendingOffer.BanishesRemaining = p.banishesRemaining
					p.pendingOffer.Choices = cards
					r.sendToPlayer(p, protocol.ServerEnvelope{
						Type:         "upgrade_offer",
						ServerTimeMs: time.Now().UnixMilli(),
						MatchID:      r.matchID,
						RoomID:       r.roomID,
						PlayerID:     p.playerID,
						UpgradeOffer: p.pendingOffer,
					})
					r.broadcastSnapshot()
				}
			}
		}
	case "set_pause":
		if r.canSoloControl() && !r.settled {
			r.soloPaused = msg.Paused
			r.broadcastSnapshot()
		}
	case "set_speed_scale":
		if r.canSoloControl() && !r.settled {
			switch {
			case msg.SpeedScale <= 1.25:
				r.speedScale = 1.0
			case msg.SpeedScale <= 1.75:
				r.speedScale = 1.5
			default:
				r.speedScale = 2.0
			}
			r.speedSubAccum = 0
			r.broadcastSnapshot()
		}
	case "spawn_ai_allies":
		if r.canSoloControl() && !r.settled {
			r.syncAiAllies(p, msg.AiAllyCount)
			r.broadcastSnapshot()
		}
	case "upgrade_relic":
		if r.upgradeRelicWithCoins(p, msg.UpgradeID) {
			r.broadcastSnapshot()
		}
	case "skip_upgrade":
		if p.pendingOffer != nil {
			heal := int(math.Ceil(float64(p.maxHp) * 0.15))
			p.hp = minInt(p.maxHp, p.hp+heal)
			r.teamXp[p.team] += 15
			p.pendingOffer = nil
			p.offerWaitSec = 0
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
		// 随时停原则：单人/合作随时收官；1v1 演武单人认输；5v5 斗法仅本人离场不拖累其余 9 人（整队无人存活才判负）
		if !r.settled {
			switch r.mode {
			case ModeDuel:
				if r.phase == "waiting_opponent" {
					r.settlePvp(-1)
				} else {
					r.settlePvp(1 - p.team)
				}
			case ModeDoufa, ModePolarityDoufa:
				if r.phase == "waiting_opponent" {
					r.settlePvp(-1)
				} else {
					p.hp = 0
					p.downed = true
					p.extracted = true
					p.connected = false
					if r.teamAliveCount(p.team) == 0 {
						r.settlePvp(1 - p.team)
					} else {
						r.broadcastSnapshot()
					}
				}
			default:
				r.settleMatch("extracted")
			}
		}
	case "cast_ultimate":
		r.castPlayerUltimate(p)
	case "cast_coop_fusion":
		if r.castCoopFusion(p) {
			r.broadcastSnapshot()
		}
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
	if upgradeID == "bonus_recover_qi" {
		p.hp = minInt(p.maxHp, p.hp+maxInt(10, p.maxHp/4))
		p.coinsCollected += 25
		p.pendingOffer = nil
		p.offerWaitSec = 0
		return
	}
	p.upgradeLevels[upgradeID]++
	switch upgradeID {
	case "passive_damage":
		p.damageMult += 0.20
	case "passive_cooldown":
		nextCd := float32(math.Max(0.40, float64(p.cooldownMult)*0.88))
		if nextCd < p.cooldownMult {
			p.cooldownMult = nextCd
		}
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
	case "hex_glass_cannon":
		p.maxHp = maxInt(40, p.maxHp*3/4)
		if p.hp > p.maxHp {
			p.hp = p.maxHp
		}
		p.damageMult += 0.45
		p.moveSpeed *= 1.12
	case "hex_giant_talisman":
		p.aoeRadiusBonus += 0.45
		p.damageMult += 0.18
		p.moveSpeed *= 0.90
	}
	if p.knownSynergies == nil {
		p.knownSynergies = make(map[string]bool)
	}
	for _, syn := range ActivePlayerSynergies(p.upgradeLevels) {
		if !p.knownSynergies[syn.ID] {
			p.knownSynergies[syn.ID] = true
			r.broadcastBattleEvent(p.team, "synergy:"+syn.ID, p.nickname, "觉醒五行连携【"+syn.Title+"】："+syn.Description)
		}
	}
	p.pendingOffer = nil
	p.offerWaitSec = 0
}

func (r *BattleRoom) stepSimulation() {
	if r.settled || len(r.players) == 0 {
		return
	}
	// 单人 PvE 真暂停：完全冻结战斗服时钟与全部刷怪/弹幕/冷却，仅保活心跳
	if r.soloPaused && r.canSoloControl() {
		r.tick++
		if r.tick%10 == 0 {
			r.broadcastSnapshot()
		}
		return
	}
	// 单人 PvE 爽刷倍速（1x / 1.5x / 2x）：通过固定步长子步推进，零穿墙零数值漂移
	scale := float32(1.0)
	if r.canSoloControl() && r.speedScale > 1.01 {
		scale = r.speedScale
	}
	r.speedSubAccum += scale
	subSteps := int(r.speedSubAccum)
	if subSteps < 1 {
		subSteps = 1
	}
	if subSteps > 2 {
		subSteps = 2
	}
	r.speedSubAccum -= float32(subSteps)
	for s := 0; s < subSteps; s++ {
		r.stepSimulationOnce()
		if r.settled {
			return
		}
	}
}

func (r *BattleRoom) stepSimulationOnce() {
	if r.settled || len(r.players) == 0 {
		return
	}
	r.tick++

	// PvP 模式须两队均有人入场（且等齐预期开黑人数或满 5 秒上限）才开打
	if IsPvpMode(r.mode) && r.phase == "waiting_opponent" {
		if r.teamMemberCount(0) > 0 && r.teamMemberCount(1) > 0 {
			r.waitSec += tickDeltaSec
			if r.expectedTotal == 0 || len(r.players) >= r.expectedTotal || r.waitSec >= pvpWaitLimit {
				r.phase = "running"
			}
		}
		if r.phase == "waiting_opponent" {
			if r.tick%10 == 0 {
				r.broadcastSnapshot()
			}
			return
		}
	}

	// 1v1 演武：任一方选卡即双双暂停（最多 8 秒自动选首张，杜绝快手偷杀与拖平）；其余模式沿用全员选卡暂停
	if r.shouldPauseForUpgrade() {
		if r.tick%4 == 0 {
			r.broadcastSnapshot()
		}
		return
	}

	r.elapsedSec += tickDeltaSec
	for t := 0; t < 2; t++ {
		if r.fusionActiveSec[t] > 0 {
			r.fusionActiveSec[t] = float32(math.Max(0, float64(r.fusionActiveSec[t]-tickDeltaSec)))
		}
	}

	// 1. 更新波次推进（1v1 演武无波次；90s 极速高潮从第 5 波冲刺至第 8 波；合作/斗法每 22 秒推进波次）
	if r.mode == ModeBlitzClimax {
		targetWave := 5 + int(r.elapsedSec/25.0)
		if targetWave > maxWaveNormal {
			targetWave = maxWaveNormal
		}
		if targetWave > r.wave {
			r.wave = targetWave
		}
	} else if r.mode != ModeDuel {
		targetWave := int(r.elapsedSec/22.0) + 1
		if !r.endlessMode && targetWave > maxWaveNormal {
			targetWave = maxWaveNormal
		}
		if targetWave > r.wave && r.phase != "boss_clear_choice" {
			r.wave = targetWave
		}
	}

	// 1b. 全队每 20 秒触发五行共鸣波 + 阴阳易势每 25 秒切换阳/阴极
	r.resonanceAccum += tickDeltaSec
	if r.resonanceAccum >= 20.0 {
		r.resonanceAccum -= 20.0
		r.triggerWuxingResonance()
	}
	if r.mode == ModePolarityDoufa {
		r.polarityAccum += tickDeltaSec
		if r.polarityAccum >= 25.0 {
			r.polarityAccum -= 25.0
			if r.polarity == "yang" {
				r.polarity = "yin"
			} else {
				r.polarity = "yang"
			}
		}
	}

	// 2. 更新玩家移动、倒地队友互救与自动施放道家符法
	r.stepPlayers()

	// 3. 刷怪与首领控制
	r.stepSpawning()

	// 4. 弹体推进与命中判定 + 地面法阵/Boss 红圈 + 战场爆竹机关桶
	r.stepProjectiles()
	r.stepZones()
	if r.mode != ModeDuel {
		r.stepBarrels()
	}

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
		if r.mode == ModeGuardFurnace {
			if r.furnaceHp <= 0 {
				r.settleMatch("defeat")
				return
			}
			if r.timeLimitSec > 0 && r.elapsedSec >= r.timeLimitSec {
				r.settleMatch("victory")
				return
			}
		}
		if r.mode == ModeBlitzClimax && r.timeLimitSec > 0 && r.elapsedSec >= r.timeLimitSec {
			r.settleMatch("victory")
			return
		}
		aliveCount := 0
		for _, pid := range r.playerOrder {
			if !r.players[pid].downed {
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

func (r *BattleRoom) shouldPauseForUpgrade() bool {
	if r.mode == ModeDuel {
		anyPicking := false
		for _, pid := range r.playerOrder {
			p := r.players[pid]
			if p.downed || p.pendingOffer == nil {
				continue
			}
			p.offerWaitSec += tickDeltaSec
			if p.offerWaitSec >= duelOfferLimit && len(p.pendingOffer.Choices) > 0 {
				r.applyUpgradeChoice(p, p.pendingOffer.Choices[0].UpgradeID)
				continue
			}
			anyPicking = true
		}
		return anyPicking
	}
	alive := 0
	for _, p := range r.players {
		if p.downed || p.isBot {
			continue
		}
		alive++
		if p.pendingOffer == nil {
			return false
		}
	}
	return alive > 0
}

func (r *BattleRoom) broadcastSnapshot() {
	nowMs := time.Now().UnixMilli()
	if !IsDoufaMode(r.mode) {
		snap := r.buildSnapshotForTeam(-1)
		r.broadcast(protocol.ServerEnvelope{
			Type:         "snapshot",
			ServerTimeMs: nowMs,
			MatchID:      r.matchID,
			RoomID:       r.roomID,
			Snapshot:     &snap,
		})
		return
	}
	for team := 0; team < 2; team++ {
		snap := r.buildSnapshotForTeam(team)
		r.broadcastToTeam(team, protocol.ServerEnvelope{
			Type:         "snapshot",
			ServerTimeMs: nowMs,
			MatchID:      r.matchID,
			RoomID:       r.roomID,
			Snapshot:     &snap,
		})
	}
}

func (r *BattleRoom) teamCenterX(team int) float32 {
	if IsDoufaMode(r.mode) {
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

func (r *BattleRoom) stepPlayers() {
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if p.downed {
			p.velX, p.velY = 0, 0
			if p.extracted {
				continue // 主动离场者不可再被复活
			}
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
						if helper.upgradeLevels["passive_daoxin_stack"] > 0 && helper.daoxinStacks < 5 {
							helper.daoxinStacks++ // 扶起队友直接叠加 1 层道心（复活者自身层数也完整保留）
						}
						if helper.upgradeLevels["hex_revive_thunder"] > 0 {
							r.triggerReviveThunder(helper)
						}
					}
				}
			} else if p.reviveProgress > 0 {
				p.reviveProgress = float32(math.Max(0, float64(p.reviveProgress-tickDeltaSec*0.35)))
			}
			continue
		}

		// AI 陪玩道友：自动跟防、躲红圈、扶起倒地玩家、拾经验并适机放大招
		if p.isBot {
			r.stepAiAlly(p)
		}

		// 移动更新
		oldX, oldY := p.x, p.y
		dx := p.inputX * p.moveSpeed * tickDeltaSec
		dy := p.inputY * p.moveSpeed * tickDeltaSec
		p.moving = (dx*dx + dy*dy) > 0.00001
		if p.moving {
			p.stillSec = 0
		} else {
			p.stillSec += tickDeltaSec
		}
		if p.xpNovaCd > 0 {
			p.xpNovaCd -= tickDeltaSec
		}
		if p.synergyCd > 0 {
			p.synergyCd -= tickDeltaSec
		}
		if p.hasteBoostSec > 0 {
			p.hasteBoostSec -= tickDeltaSec
		}
		if math.Abs(float64(dx)) > 0.001 {
			p.facingLeft = dx < 0
		}
		p.x, p.y = r.clampToTeamArena(p.team, p.x+dx, p.y+dy)
		// 指数平滑实际位移速度（~0.3s 惯性），让 Boss 预判能被玩家急停变向骗到
		instVx := (p.x - oldX) / tickDeltaSec
		instVy := (p.y - oldY) / tickDeltaSec
		p.velX = p.velX*0.72 + instVx*0.28
		p.velY = p.velY*0.72 + instVy*0.28
		if p.cheatDeathCd > 0 {
			p.cheatDeathCd -= tickDeltaSec
		}
		// 云垂阵与木·灵脉涤尘周周期回血
		if r.formation.RegenPer4s > 0 || (!IsPvpMode(r.mode) && r.weeklyAffix.ID == "wuxing_mu") {
			p.regenAccum += tickDeltaSec
			interval := float32(4.0)
			healAmt := r.formation.RegenPer4s
			if !IsPvpMode(r.mode) && r.weeklyAffix.ID == "wuxing_mu" {
				interval = 3.0
				healAmt += 3
			}
			if p.regenAccum >= interval {
				p.regenAccum -= interval
				p.hp = minInt(p.maxHp, p.hp+healAmt)
			}
		}

		// 自动施放道家武器（按武器机制差异化发射）
		if p.ultimateCooldownSec > 0 {
			p.ultimateCooldownSec = float32(math.Max(0, float64(p.ultimateCooldownSec-tickDeltaSec)))
		}
		p.attackCooldownSec -= tickDeltaSec
		if p.attackCooldownSec <= 0 {
			if r.firePlayerWeapons(p) {
				cd := 0.62 * p.cooldownMult
				if p.upgradeLevels["hex_still_turret"] > 0 && p.stillSec >= 0.8 {
					cd *= 0.55 // 不动如山：站定满 0.8 秒冷却加快 45%
				}
				if p.hasteBoostSec > 0 {
					cd *= 0.78 // 五行合鸣加速
				}
				if cd < 0.16 {
					cd = 0.16
				}
				p.attackCooldownSec = cd
			}
		}
	}
}

func (r *BattleRoom) appendPickup(pk *pickupState) {
	if pk == nil {
		return
	}
	r.pickups = append(r.pickups, pk)
	r.compactPickups()
}

// compactPickups 将超出上限的旧灵石/经验珠无损归并到同半区邻近同类掉落中，保住总收益同时抑制长局包体膨胀。
func (r *BattleRoom) compactPickups() {
	if len(r.pickups) <= maxPickupsInArena {
		return
	}
	targetIdx := make(map[string]int, 4)
	for i := len(r.pickups) - 1; i >= 0; i-- {
		pk := r.pickups[i]
		if pk.kind != "xp" && pk.kind != "coin" {
			continue
		}
		side := "R"
		if pk.x < 0 {
			side = "L"
		}
		key := pk.kind + side
		if _, ok := targetIdx[key]; !ok {
			targetIdx[key] = i
		}
	}
	for len(r.pickups) > maxPickupsInArena {
		removed := false
		for i, pk := range r.pickups {
			if pk.kind != "xp" && pk.kind != "coin" {
				continue
			}
			side := "R"
			if pk.x < 0 {
				side = "L"
			}
			tIdx, ok := targetIdx[pk.kind+side]
			if !ok || tIdx == i || tIdx >= len(r.pickups) {
				continue
			}
			r.pickups[tIdx].value += pk.value
			r.pickups = append(r.pickups[:i], r.pickups[i+1:]...)
			// 移除了索引 i (< tIdx)，重算或偏移所有记录索引
			for k, v := range targetIdx {
				if v > i {
					targetIdx[k] = v - 1
				}
			}
			removed = true
			break
		}
		if !removed {
			break
		}
	}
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
					r.maybeTriggerXpNova(p)
				case "coin":
					p.coinsCollected += pk.value
					if r.mode == ModeGuardFurnace && r.furnaceHp > 0 {
						r.furnaceHp = minInt(r.furnaceMaxHp, r.furnaceHp+15) // 拾取元宝自动修补招财聚宝炉
					}
					r.maybeTriggerXpNova(p)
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

func (r *BattleRoom) triggerTeamUpgradeOffers(team int) {
	for idx, pid := range r.playerOrder {
		p := r.players[pid]
		if p.team != team || p.extracted {
			continue
		}
		p.offerCounter++
		seed := int64(r.tick) + int64(idx)*17 + p.offerCounter*13
		isHex := r.teamLevel[team]%3 == 0 && CountOwnedHexes(p.upgradeLevels) < 3
		var choices []protocol.UpgradeCardView
		if isHex {
			choices = BuildHexCardsFiltered(p.upgradeLevels, p.banishedIDs, seed)
			if len(choices) == 0 {
				isHex = false
			}
		}
		if !isHex {
			choices = BuildUpgradeCardsFiltered(p.upgradeLevels, p.banishedIDs, seed, r.cloneWeaponID)
		}
		offer := &protocol.UpgradeOfferView{
			OfferID:           p.offerCounter,
			TeamLevel:         r.teamLevel[team],
			RerollsRemaining:  p.rerollsRemaining,
			BanishesRemaining: p.banishesRemaining,
			CanSkip:           true,
			SkipRewardText:    "跳过：立即回复 15% 气血并获得 15 团队经验",
			IsHexOffer:        isHex,
			Choices:           choices,
		}
		p.pendingOffer = offer
		p.offerWaitSec = 0
		if p.isBot {
			if len(choices) > 0 {
				r.applyUpgradeChoice(p, choices[0].UpgradeID)
			} else {
				p.pendingOffer = nil
			}
			continue
		}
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
			{"shrine_greed_altar", "贪财聚妖坛（召精英掉双宝）"},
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
		for _, pid := range r.playerOrder {
			p := r.players[pid]
			if !p.downed && dist2D(p.x, p.y, s.x, s.y) <= s.radius {
				inside++
			}
		}
		if inside > 0 {
			s.progress += tickDeltaSec * (0.28 + 0.14*float32(inside-1))
			if s.progress >= 1.0 {
				s.progress = 1.0
				s.completed = true
				for _, pid := range r.playerOrder {
					p := r.players[pid]
					p.shrinesCompleted++
					p.coinsCollected += int(20 * r.rewardMult)
					if !p.downed {
						p.hp = minInt(p.maxHp, p.hp+30)
					}
					if s.kind == "shrine_wandering_merchant" {
						r.grantRandomRelic(p) // 云游道商免费全队赐宝 / 法宝升 1 阶
					}
					if !p.downed && p.upgradeLevels["hex_revive_thunder"] > 0 {
						r.triggerReviveThunder(p)
					}
				}
				if s.kind == "shrine_greed_altar" {
					r.spawnGreedElite(s.x, s.y)
				}
				r.teamXp[0] += 45
				r.addFusionGauge(0, 35)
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
		var basePassXp, festiveCoins int
		if r.mode == ModeDuel {
			basePassXp = 45 + p.kills*15 + int(r.elapsedSec)/6
			festiveCoins = 20 + int(r.elapsedSec)/10
		} else {
			basePassXp = 35 + r.wave*14 + p.kills*2 + p.revivesAssisted*20 + p.shrinesCompleted*15
			if result == "victory" {
				basePassXp += 60
			}
			festiveCoins = 20 + p.coinsCollected + r.wave*8
		}
		won := IsPvpMode(r.mode) && r.winnerTeam >= 0 && p.team == r.winnerTeam
		if won {
			basePassXp += 40
		}
		score := p.kills*3 + p.revivesAssisted*25 + p.shrinesCompleted*20
		if won {
			score += 10
		}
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
			IsBot:            p.isBot,
			DamageBreakdown:  buildDamageBreakdown(p),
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
		ChallengeSeed:      r.initialSeed,
		ChallengeCode:      r.challengeCode,
		Players:            rows,
	}

	// 结算前先同步最后一帧真实快照，避免客户端血条停留在战败前的旧数值
	r.broadcastSnapshot()
	r.broadcast(protocol.ServerEnvelope{
		Type:         "settlement",
		ServerTimeMs: time.Now().UnixMilli(),
		MatchID:      r.matchID,
		RoomID:       r.roomID,
		Settlement:   &summary,
	})

	if r.platformCallback != "" {
		cbSummary := summary
		humanRows := make([]protocol.PlayerSettlementRow, 0, len(rows))
		for _, row := range rows {
			if !row.IsBot {
				humanRows = append(humanRows, row)
			}
		}
		cbSummary.Players = humanRows
		go r.postSettlementCallback(cbSummary)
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

func (r *BattleRoom) entityVisibleToTeam(filterTeam, entityTeam int, x float32) bool {
	if filterTeam < 0 || !IsDoufaMode(r.mode) {
		return true
	}
	if entityTeam >= 0 {
		return entityTeam == filterTeam
	}
	if filterTeam == 0 {
		return x < 0
	}
	return x >= 0
}

func (r *BattleRoom) buildSnapshot() protocol.BattleSnapshot {
	return r.buildSnapshotForTeam(-1)
}

func (r *BattleRoom) buildSnapshotForTeam(filterTeam int) protocol.BattleSnapshot {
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
		for _, spec := range HexCatalog {
			if p.upgradeLevels[spec.ID] <= 0 {
				continue
			}
			activeDetails = append(activeDetails, protocol.PlayerAbilityView{
				AbilityID: spec.ID,
				Title:     spec.Title,
				IconID:    spec.IconID,
				Category:  "hex",
				Level:     1,
				MaxLevel:  1,
			})
		}
		activeSyns := ActivePlayerSynergies(p.upgradeLevels)
		synTitles := make([]string, 0, len(activeSyns))
		for _, syn := range activeSyns {
			synTitles = append(synTitles, syn.Title)
		}
		ultTitle, ultIcon, _ := heroUltimateMeta(p.heroID)
		ultMaxCd := float32(8.0) - r.formation.UltCdBonus
		if ultMaxCd < 3.0 {
			ultMaxCd = 3.0
		}
		relics := make([]protocol.RelicView, 0, 4)
		for si, id := range p.relics {
			if rs, ok := FindRelic(id); ok {
				tier := p.relicTiers[si]
				if tier < 1 {
					tier = 1
				}
				relics = append(relics, protocol.RelicView{
					Slot:        RelicSlots[si],
					RelicID:     rs.ID,
					Title:       rs.Title,
					Description: rs.Description,
					IconID:      rs.IconID,
					Tier:        tier,
					TierName:    RelicTierName(tier),
					UpgradeCost: RelicUpgradeCost(tier),
				})
			}
		}

		players = append(players, protocol.PlayerView{
			PlayerID:         p.playerID,
			Nickname:         p.nickname,
			HeroID:           p.heroID,
			SkinID:           p.skinID,
			EquippedVfxID:    p.equippedVfxID,
			EquippedPetID:    p.equippedPetID,
			EquippedTauntID:  p.equippedTauntID,
			X:                p.x,
			Y:                p.y,
			FacingLeft:       p.facingLeft,
			Moving:           p.moving,
			Hp:               p.hp,
			MaxHp:            p.maxHp,
			Downed:           p.downed,
			ReviveProgress:   p.reviveProgress,
			Connected:        p.connected,
			Kills:             p.kills,
			CoinsCollected:    p.coinsCollected,
			RerollsRemaining:  p.rerollsRemaining,
			BanishesRemaining: p.banishesRemaining,
			PendingUpgrade:    p.pendingOffer != nil,
			IsBot:             p.isBot,
			ActiveAbilityIDs: abilities,
			ActiveAbilities:  activeDetails,
			UltimateCooldown: p.ultimateCooldownSec,
			UltimateMaxCd:    ultMaxCd,
			UltimateTitle:    ultTitle,
			UltimateIconID:   ultIcon,
			Team:             p.team,
			Relics:           relics,
			DaoxinStacks:     p.daoxinStacks,
			PveForgeLevel:    p.pveForgeLevel,
			ActiveSynergies:  synTitles,
		})
	}
	monsters := make([]protocol.MonsterView, 0, len(r.monsters))
	for _, m := range r.monsters {
		if !r.entityVisibleToTeam(filterTeam, m.team, m.x) {
			continue
		}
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
			Vulnerable: m.vulnerableSec > 0,
		})
	}
	projectiles := make([]protocol.ProjectileView, 0, len(r.projectiles))
	for _, pr := range r.projectiles {
		if !r.entityVisibleToTeam(filterTeam, pr.team, pr.x) {
			continue
		}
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
		if !r.entityVisibleToTeam(filterTeam, -1, pk.x) {
			continue
		}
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
	barrels := make([]protocol.BarrelView, 0, len(r.barrels))
	for _, b := range r.barrels {
		if b.exploded || !r.entityVisibleToTeam(filterTeam, b.team, b.x) {
			continue
		}
		barrels = append(barrels, protocol.BarrelView{
			EntityID:      b.entityID,
			Team:          b.team,
			X:             b.x,
			Y:             b.y,
			FuseRemaining: float32(math.Max(0, float64(b.fuseSec))),
		})
	}
	zones := make([]protocol.ZoneView, 0, len(r.zones))
	for _, z := range r.zones {
		if !r.entityVisibleToTeam(filterTeam, z.team, z.x) {
			continue
		}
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
		Barrels:              barrels,
		Mode:                 r.mode,
		TimeLimitSec:         r.timeLimitSec,
		TeamLevels:           append([]int(nil), r.teamLevel[:]...),
		TeamXps:              append([]int(nil), r.teamXp[:]...),
		TeamNextXps:          append([]int(nil), r.nextLevelXp[:]...),
		TeamScores:           append([]int(nil), r.teamScores[:]...),
		TeamGauges:           append([]int(nil), r.teamGauge[:]...),
		Zones:                zones,
		FormationID:          r.formation.ID,
		FormationTitle:       r.formation.Title,
		WeeklyAffixID:        r.weeklyAffix.ID,
		WeeklyAffixTitle:     r.weeklyAffix.Title,
		CloneWeaponID:        r.cloneWeaponID,
		FurnaceHp:            r.furnaceHp,
		FurnaceMaxHp:         r.furnaceMaxHp,
		Polarity:             r.polarity,
		PolarityLeftSec:      float32(math.Max(0, float64(25.0-r.polarityAccum))),
		UseFreePreset:        r.useFreePreset,
		PveTemplateName:      r.pveTemplateName,
		PveShareCode:         r.pveShareCode,
		BossTacticLabel:      r.currentBossTacticLabel(),
		BossTacticSource:     r.currentBossTacticSource(),
		SoloPaused:           r.soloPaused && r.canSoloControl(),
		CanSoloControl:       r.canSoloControl(),
		SpeedScale:           r.effectiveSpeedScale(),
		AiAllyCount:          r.aiAllyCount(),
		FusionGauge:          r.fusionGauge[maxInt(0, filterTeam)],
		FusionActiveSec:      r.fusionActiveSec[maxInt(0, filterTeam)],
		ChallengeSeed:        r.initialSeed,
		ChallengeCode:        r.challengeCode,
	}
}

func (r *BattleRoom) currentBossTacticLabel() string {
	if r.activeMacro == nil || time.Now().After(r.activeMacro.ExpiresAt) {
		return ""
	}
	return tactics.DirectiveLabelCN(r.activeMacro.Directive)
}

func (r *BattleRoom) currentBossTacticSource() string {
	if r.activeMacro == nil || time.Now().After(r.activeMacro.ExpiresAt) {
		return ""
	}
	return r.activeMacro.Source
}

func (r *BattleRoom) captureBattleBrief(boss *monsterState) tactics.BattleBrief {
	brief := tactics.BattleBrief{
		Wave:              r.wave,
		ElapsedSec:        r.elapsedSec,
		Personality:       r.aiPersonality,
		LowestHpRatio:     1.0,
		EasterEggsEnabled: r.enableEasterEggs,
		Players:           make([]tactics.PlayerBrief, 0, len(r.playerOrder)),
	}
	if boss != nil {
		brief.BossActorID = boss.spec.ActorID
		brief.BossName = boss.spec.Name
		brief.BossHpRatio = float32(boss.hp) / float32(maxInt(1, boss.maxHp))
	}
	var downed []*playerState
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if p.downed && !p.extracted && p.reviveProgress > 0.05 {
			downed = append(downed, p)
			brief.ActiveRevive = true
		}
	}
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		ratio := float32(p.hp) / float32(maxInt(1, p.maxHp))
		reviving := false
		if !p.downed {
			brief.AlivePlayerCount++
			if brief.LowestHpPlayerID == "" || ratio < brief.LowestHpRatio {
				brief.LowestHpPlayerID = p.playerID
				brief.LowestHpRatio = ratio
			}
			for _, dn := range downed {
				if dist2D(p.x, p.y, dn.x, dn.y) <= reviveRadius+0.7 {
					reviving = true
					break
				}
			}
		}
		brief.Players = append(brief.Players, tactics.PlayerBrief{
			PlayerID:  p.playerID,
			Nickname:  p.nickname,
			HpRatio:   ratio,
			Downed:    p.downed,
			Reviving:  reviving,
			JustUlted: p.ultimateCooldownSec > 5.0,
		})
	}
	return brief
}

func (r *BattleRoom) maybeDispatchSlowBrain(boss *monsterState) {
	if !r.enableSlowBrain || r.slowBrainPending || boss == nil || r.settled || IsPvpMode(r.mode) {
		return
	}
	if r.elapsedSec < r.slowBrainNextAtSec {
		return
	}
	r.slowBrainPending = true
	r.slowBrainNextAtSec = r.elapsedSec + 16.0
	brief := r.captureBattleBrief(boss)
	sb := r.slowBrain
	ch := r.slowBrainCh
	stopped := r.stopped
	go func() {
		var dir tactics.MacroDirective
		if sb != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			dir = sb.Decide(ctx, brief)
			cancel()
		} else {
			dir = tactics.HeuristicDirective(brief, time.Now(), 15, 18)
		}
		select {
		case ch <- dir:
		case <-stopped:
		default:
		}
	}()
}

func (r *BattleRoom) handleSlowBrainReply(dir tactics.MacroDirective) {
	r.slowBrainPending = false
	if r.settled {
		return
	}
	var liveBoss *monsterState
	for _, m := range r.monsters {
		if m.hp > 0 && m.spec.IsBoss {
			liveBoss = m
			break
		}
	}
	if liveBoss == nil {
		return
	}
	live := r.captureBattleBrief(liveBoss)
	maxLatency := 4500 * time.Millisecond
	if r.slowBrain != nil {
		maxLatency = r.slowBrain.MaxStaleLatency()
	}
	sanitized, ok, _ := tactics.ValidateDirectiveAgainstLive(dir, live, time.Now(), maxLatency)
	if !ok {
		r.slowBrainIntercepts++
		return
	}
	r.activeMacro = &sanitized
	r.slowBrainNextAtSec = r.elapsedSec + sanitized.TTLSec
	if sanitized.Callout != "" {
		r.emitBossCallout(liveBoss, sanitized.Callout)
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

func (r *BattleRoom) broadcastToTeam(team int, env protocol.ServerEnvelope) {
	raw, err := json.Marshal(env)
	if err != nil {
		return
	}
	for _, p := range r.players {
		if p.sink != nil && (!IsDoufaMode(r.mode) || p.team == team) {
			p.sink.Enqueue(raw)
		}
	}
}

func (r *BattleRoom) connectedCount() int {
	n := 0
	for _, p := range r.players {
		if p.connected && !p.isBot {
			n++
		}
	}
	return n
}

func (r *BattleRoom) humanPlayerCount() int {
	n := 0
	for _, p := range r.players {
		if !p.isBot {
			n++
		}
	}
	return n
}

func (r *BattleRoom) aiAllyCount() int {
	n := 0
	for _, p := range r.players {
		if p.isBot {
			n++
		}
	}
	return n
}

func (r *BattleRoom) canSoloControl() bool {
	return !IsPvpMode(r.mode) && r.humanPlayerCount() == 1
}

func (r *BattleRoom) effectiveSpeedScale() float32 {
	if !r.canSoloControl() || r.speedScale < 1.0 {
		return 1.0
	}
	return r.speedScale
}

func (r *BattleRoom) removeAllAiAllies() {
	kept := make([]string, 0, len(r.playerOrder))
	for _, pid := range r.playerOrder {
		if p, ok := r.players[pid]; ok && p.isBot {
			delete(r.players, pid)
			continue
		}
		kept = append(kept, pid)
	}
	r.playerOrder = kept
}

// syncAiAllies 单人免费 AI 道友助战（0..2 位，严格 0 付费数值；挑选与玩家不同的英雄助其激活 3 英雄「五行合鸣」）。
func (r *BattleRoom) syncAiAllies(human *playerState, desired int) {
	if human == nil || !r.canSoloControl() {
		return
	}
	if desired < 0 {
		desired = 0
	}
	if desired > 2 {
		desired = 2
	}
	r.removeAllAiAllies()
	if desired == 0 {
		return
	}
	candidates := []struct {
		heroID string
		nick   string
	}{
		{"hero_lingyi", "[道伴] 清荷灵医"},
		{"hero_leixiu", "[道伴] 玄霆道人"},
		{"hero_daotong", "[道伴] 青云道童"},
		{"hero_huofu", "[道伴] 赤焰符师"},
		{"hero_jianxia", "[道伴] 玉衡剑侠"},
	}
	spawned := 0
	for _, cand := range candidates {
		if spawned >= desired {
			break
		}
		if cand.heroID == human.heroID {
			continue
		}
		spawned++
		botID := fmt.Sprintf("bot_ally_%d", spawned)
		spec := ResolveHero(cand.heroID)
		starterWeapon := spec.StarterUpgrade
		if r.cloneWeaponID != "" {
			starterWeapon = r.cloneWeaponID
		}
		baseHp := int(math.Round(float64(spec.BaseMaxHp) * float64(r.formation.MaxHpMult)))
		if baseHp < 50 {
			baseHp = 50
		}
		ang := float64(spawned) * (2.0 * math.Pi / 3.0)
		bx, by := r.clampToTeamArena(human.team, human.x+float32(math.Cos(ang)*2.6), human.y+float32(math.Sin(ang)*2.6))
		bot := &playerState{
			playerID:          botID,
			nickname:          cand.nick,
			heroID:            spec.ActorID,
			equippedPetID:     "pet_fox_free",
			x:                 bx,
			y:                 by,
			team:              human.team,
			pickupRadius:      2.4 + r.formation.PickupBonus,
			reviveSpeedMult:   r.formation.ReviveMult * 1.25,
			hp:                baseHp,
			maxHp:             baseHp,
			moveSpeed:         spec.MoveSpeed * r.playerSpeedMult * r.formation.SpeedMult,
			connected:         true,
			isBot:             true,
			rerollsRemaining:  0,
			banishesRemaining: 0,
			banishedIDs:       make(map[string]bool),
			damageBySource:    make(map[string]int),
			upgradeLevels:     map[string]int{starterWeapon: maxInt(1, r.teamLevel[human.team]/2)},
			damageMult:        r.formation.DamageMult * 0.85,
			cooldownMult:      float32(math.Max(0.45, float64(r.formation.CooldownMul))),
			knownSynergies:    make(map[string]bool),
		}
		r.players[botID] = bot
		r.playerOrder = append(r.playerOrder, botID)
	}
	r.broadcastBattleEvent(human.team, "event:ally", "道伴助战", fmt.Sprintf("已召来 %d 位免费 AI 道友同阵护道（可触发五行合鸣与自动互救）", spawned))
}

func (r *BattleRoom) stepAiAlly(bot *playerState) {
	if bot == nil || bot.downed {
		return
	}
	var human *playerState
	for _, pid := range r.playerOrder {
		cand := r.players[pid]
		if !cand.isBot {
			human = cand
			break
		}
	}
	// 1. 最高优先级：优先躲避脚下 Boss/敌方预警红圈
	for _, z := range r.zones {
		if !z.hostile {
			continue
		}
		d := dist2D(bot.x, bot.y, z.x, z.y)
		if d <= z.radius+1.1 {
			dx, dy := bot.x-z.x, bot.y-z.y
			if d < 0.01 {
				dx, dy = 1, 0
			} else {
				dx /= d
				dy /= d
			}
			bot.inputX, bot.inputY = dx, dy
			return
		}
	}
	// 2. 次高优先级：人类玩家或队友倒地时火速冲去拉人互救
	for _, pid := range r.playerOrder {
		ally := r.players[pid]
		if ally.playerID != bot.playerID && ally.downed && !ally.extracted && ally.team == bot.team {
			dx, dy := ally.x-bot.x, ally.y-bot.y
			if d := dist2D(bot.x, bot.y, ally.x, ally.y); d > 0.6 {
				bot.inputX, bot.inputY = dx/d, dy/d
			} else {
				bot.inputX, bot.inputY = 0, 0
			}
			return
		}
	}
	// 3. 常规行为：环绕玩家 3.8u 护卫 + 适当风筝贴脸妖魔 + 适机放大招
	var mx, my float32
	nearMobCnt := 0
	for _, m := range r.monsters {
		if m.hp <= 0 {
			continue
		}
		d := dist2D(bot.x, bot.y, m.x, m.y)
		if d < 5.5 {
			nearMobCnt++
		}
		if d < 3.2 && d > 0.01 {
			mx += (bot.x - m.x) / d
			my += (bot.y - m.y) / d
		}
	}
	if bot.ultimateCooldownSec <= 0 && (nearMobCnt >= 4 || (human != nil && human.hp*2 <= human.maxHp)) {
		r.castPlayerUltimate(bot)
	}
	if human != nil {
		slotOffset := float64(1.0)
		if bot.playerID == "bot_ally_2" {
			slotOffset = -1.0
		}
		ang := float64(r.elapsedSec)*0.75 + slotOffset*1.8
		tx := human.x + float32(math.Cos(ang)*3.8)
		ty := human.y + float32(math.Sin(ang)*3.8)
		dx, dy := tx-bot.x, ty-bot.y
		if d := dist2D(bot.x, bot.y, tx, ty); d > 0.6 {
			mx += (dx / d) * 0.85
			my += (dy / d) * 0.85
		}
	}
	if mag := float32(math.Hypot(float64(mx), float64(my))); mag > 0.1 {
		bot.inputX, bot.inputY = mx/mag, my/mag
	} else {
		bot.inputX, bot.inputY = 0, 0
	}
}

func buildDamageBreakdown(p *playerState) []protocol.DamageSourceStat {
	if p == nil || len(p.damageBySource) == 0 {
		return nil
	}
	total := 0
	list := make([]protocol.DamageSourceStat, 0, len(p.damageBySource))
	for src, dmg := range p.damageBySource {
		if dmg <= 0 {
			continue
		}
		total += dmg
		list = append(list, protocol.DamageSourceStat{
			SourceID: src,
			Title:    DamageSourceTitle(src, p.upgradeLevels),
			Damage:   dmg,
		})
	}
	if total <= 0 || len(list) == 0 {
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Damage != list[j].Damage {
			return list[i].Damage > list[j].Damage
		}
		return list[i].SourceID < list[j].SourceID
	})
	if len(list) > 6 {
		list = list[:6]
	}
	for i := range list {
		pct := int(math.Round(float64(list[i].Damage) * 100.0 / float64(total)))
		if pct < 1 {
			pct = 1
		}
		list[i].Percent = pct
	}
	return list
}

func (r *BattleRoom) closeAllSinks() {
	for _, p := range r.players {
		if p.sink != nil {
			p.sink.Close()
			p.sink = nil
		}
	}
}

func (r *BattleRoom) findNearestAlivePlayerOnTeam(team int, x, y float32) *playerState {
	var best *playerState
	bestD := float32(math.MaxFloat32)
	for _, pid := range r.playerOrder {
		p := r.players[pid]
		if p.downed {
			continue
		}
		if IsDoufaMode(r.mode) && p.team != team {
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
