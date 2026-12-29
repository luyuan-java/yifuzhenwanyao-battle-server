package protocol

// 所有客户端可见 JSON 结构严格采用扁平字段 + 强类型数组，禁止输出动态 map[string]T，
// 确保 Unity JsonUtility 在 PC / 移动 / WebGL / 小游戏 / 主机 IL2CPP 下 100% 原生反序列化。

type PveTemplateConfig struct {
	TemplateID       string  `json:"templateId"`
	ShareCode        string  `json:"shareCode"`
	Name             string  `json:"name"`
	AIPersonality    string  `json:"aiPersonality"`    // "balanced" | "flank" | "kite" | "hunt_rescuer" | "feint"
	MonsterHpMult    float32 `json:"monsterHpMult"`    // [0.6, 2.2]
	MonsterSpeedMult float32 `json:"monsterSpeedMult"` // [0.7, 1.5]
	SpawnRateMult    float32 `json:"spawnRateMult"`    // [0.6, 1.8]
	FeintFreqMult    float32 `json:"feintFreqMult"`    // [0.0, 2.0]
	EnableSlowBrain  bool    `json:"enableSlowBrain"`
	EnableEasterEggs bool    `json:"enableEasterEggs"`
}

type CreateSessionRequest struct {
	MatchID           string             `json:"matchId"`
	RoomID            string             `json:"roomId"`
	Mode              string             `json:"mode"` // "coop" | "solo" | "endless" | "duel_1v1" | "doufa" | "skill_clone" | "guard_furnace" | "polarity_doufa"
	MaxPlayers        int                `json:"maxPlayers"`
	Affixes           []string           `json:"affixes"`
	FormationID       string             `json:"formationId"`
	WeeklyAffixID     string             `json:"weeklyAffixId"`
	CloneWeaponID     string             `json:"cloneWeaponId"`
	RoomThemeID       string             `json:"roomThemeId"`
	SharedByPlayerID  string             `json:"sharedByPlayerId"`
	PlatformCallback  string             `json:"platformCallbackUrl"`
	ExpectedPlayerIDs []string           `json:"expectedPlayerIds"`
	PveConfig         *PveTemplateConfig `json:"pveConfig,omitempty"`
	ChallengeSeed     uint64             `json:"challengeSeed,omitempty"`
	ChallengeCode     string             `json:"challengeCode,omitempty"`
}

type CreateSessionResponse struct {
	Ok             bool     `json:"ok"`
	MatchID        string   `json:"matchId"`
	RoomID         string   `json:"roomId"`
	WsPath         string   `json:"wsPath"`
	Mode           string   `json:"mode"`
	Affixes        []string `json:"affixes"`
	RoomThemeID    string   `json:"roomThemeId"`
	CombatBonus    int      `json:"combatBonus"`
}

// ClientMessage 客户端通过 WebSocket 发送的扁平指令包。
type ClientMessage struct {
	Type         string  `json:"type"` // "input" | "choose_upgrade" | "reroll_upgrade" | "banish_upgrade" | "skip_upgrade" | "upgrade_relic" | "choose_endless" | "extract_now" | "emote" | "cast_ultimate" | "cast_coop_fusion" | "set_pause" | "set_speed_scale" | "spawn_ai_allies" | "ping"
	Seq          int64   `json:"seq"`
	MoveX        float32 `json:"moveX"`
	MoveY        float32 `json:"moveY"`
	UpgradeID    string  `json:"upgradeId"`
	BanishID     string  `json:"banishId,omitempty"`
	EmoteID      string  `json:"emoteId"`
	EnterEndless bool    `json:"enterEndless"`
	Paused       bool    `json:"paused,omitempty"`
	SpeedScale   float32 `json:"speedScale,omitempty"`
	AiAllyCount  int     `json:"aiAllyCount,omitempty"`
}

// ServerEnvelope 服务端下发给客户端的扁平消息外壳，兼容 Unity JsonUtility。
type ServerEnvelope struct {
	Type           string              `json:"type"` // "welcome" | "snapshot" | "upgrade_offer" | "emote_broadcast" | "settlement" | "pong" | "error"
	ServerTimeMs   int64               `json:"serverTimeMs"`
	MatchID        string              `json:"matchId"`
	RoomID         string              `json:"roomId"`
	PlayerID       string              `json:"playerId"`
	ReconnectToken string              `json:"reconnectToken"`
	ErrorMessage   string              `json:"errorMessage"`
	Snapshot       *BattleSnapshot     `json:"snapshot,omitempty"`
	UpgradeOffer   *UpgradeOfferView   `json:"upgradeOffer,omitempty"`
	EmoteEvent     *EmoteBroadcastView `json:"emoteEvent,omitempty"`
	Settlement     *SettlementSummary  `json:"settlement,omitempty"`
}

type BattleSnapshot struct {
	Tick             int64            `json:"tick"`
	ElapsedSec       float32          `json:"elapsedSec"`
	Wave             int              `json:"wave"`
	Phase            string           `json:"phase"` // "running" | "boss_clear_choice" | "endless" | "settled"
	EndlessMode      bool             `json:"endlessMode"`
	RoomThemeID      string           `json:"roomThemeId"`
	SharedByPlayerID string           `json:"sharedByPlayerId"`
	TeamThemeCombatBonus int          `json:"teamThemeCombatBonus"`
	Affixes          []string         `json:"affixes"`
	TeamLevel        int              `json:"teamLevel"`
	TeamXp           int              `json:"teamXp"`
	NextLevelXp      int              `json:"nextLevelXp"`
	TotalKills       int              `json:"totalKills"`
	Players          []PlayerView     `json:"players"`
	Monsters         []MonsterView    `json:"monsters"`
	Projectiles      []ProjectileView `json:"projectiles"`
	Pickups          []PickupView     `json:"pickups"`
	Shrines          []ShrineView     `json:"shrines"`
	Barrels          []BarrelView     `json:"barrels"`
	// 模式与阵营：合作模式只用下标 0；演武/斗法按玩家 Team 取各自队伍修为/比分/灵气
	Mode         string     `json:"mode"`
	TimeLimitSec float32    `json:"timeLimitSec"`
	TeamLevels   []int      `json:"teamLevels"`
	TeamXps      []int      `json:"teamXps"`
	TeamNextXps  []int      `json:"teamNextXps"`
	TeamScores       []int      `json:"teamScores"`
	TeamGauges       []int      `json:"teamGauges"`
	Zones            []ZoneView `json:"zones"`
	// 阵法、周常五行词缀与零加肝轮换模式状态
	FormationID      string  `json:"formationId"`
	FormationTitle   string  `json:"formationTitle"`
	WeeklyAffixID    string  `json:"weeklyAffixId"`
	WeeklyAffixTitle string  `json:"weeklyAffixTitle"`
	CloneWeaponID    string  `json:"cloneWeaponId"`
	FurnaceHp        int     `json:"furnaceHp"`
	FurnaceMaxHp     int     `json:"furnaceMaxHp"`
	Polarity         string  `json:"polarity"` // "" | "yang" | "yin"
	PolarityLeftSec  float32 `json:"polarityLeftSec"`
	UseFreePreset    bool    `json:"useFreePreset"`
	// 玩家自定义 PVE 战术模板 & 异步慢脑宏观方针可见态
	PveTemplateName  string  `json:"pveTemplateName"`
	PveShareCode     string  `json:"pveShareCode"`
	BossTacticLabel  string  `json:"bossTacticLabel"`
	BossTacticSource string  `json:"bossTacticSource"`
	// 单人零负担控制态（单人 PvE 真暂停 / 1x-1.5x-2x 爽刷倍速 / 免费 AI 道友助战数）
	SoloPaused     bool    `json:"soloPaused"`
	CanSoloControl bool    `json:"canSoloControl"`
	SpeedScale     float32 `json:"speedScale"`
	AiAllyCount    int     `json:"aiAllyCount"`
	// 独创杀手锏：天罡合击满屏合体灵契 & 6 位确定性同图挑衅码
	FusionGauge     int     `json:"fusionGauge"`
	FusionActiveSec float32 `json:"fusionActiveSec"`
	ChallengeSeed   uint64  `json:"challengeSeed"`
	ChallengeCode   string  `json:"challengeCode"`
}

// ZoneView 地面法阵/火场/灵露圈/Boss 红圈预警（WarnRemaining>0 表示预警中，尚未生效）。
type ZoneView struct {
	EntityID      int64   `json:"entityId"`
	Kind          string  `json:"kind"` // "thunder" | "fire" | "heal" | "bagua" | "boss_slam"
	OwnerID       string  `json:"ownerId"`
	Team          int     `json:"team"`
	Hostile       bool    `json:"hostile"`
	X             float32 `json:"x"`
	Y             float32 `json:"y"`
	Radius        float32 `json:"radius"`
	WarnRemaining float32 `json:"warnRemaining"`
	TtlRemaining  float32 `json:"ttlRemaining"`
}

// RelicView 局内法宝槽（5 阶凡/灵/宝/仙/鸿蒙，仅本局生效，0 付费数值）。
type RelicView struct {
	Slot        string `json:"slot"`
	RelicID     string `json:"relicId"`
	Title       string `json:"title"`
	Description string `json:"description"`
	IconID      string `json:"iconId"`
	Tier        int    `json:"tier"`
	TierName    string `json:"tierName"`
	UpgradeCost int    `json:"upgradeCost"`
}

type PlayerAbilityView struct {
	AbilityID     string  `json:"abilityId"`
	Title         string  `json:"title"`
	IconID        string  `json:"iconId"`
	Category      string  `json:"category"` // "weapon" | "passive"
	Level         int     `json:"level"`
	MaxLevel      int     `json:"maxLevel"`
	CooldownRatio float32 `json:"cooldownRatio"`
	Evolved       bool    `json:"evolved"`
}

type PlayerView struct {
	PlayerID         string              `json:"playerId"`
	Nickname         string              `json:"nickname"`
	HeroID           string              `json:"heroId"`
	SkinID           string              `json:"skinId"`
	EquippedVfxID    string              `json:"equippedVfxId"`
	EquippedPetID    string              `json:"equippedPetId"`
	EquippedTauntID  string              `json:"equippedTauntId"`
	X                float32             `json:"x"`
	Y                float32             `json:"y"`
	FacingLeft       bool                `json:"facingLeft"`
	Moving           bool                `json:"moving"`
	Hp               int                 `json:"hp"`
	MaxHp            int                 `json:"maxHp"`
	Downed           bool                `json:"downed"`
	ReviveProgress   float32             `json:"reviveProgress"`
	Connected        bool                `json:"connected"`
	Kills             int                 `json:"kills"`
	CoinsCollected    int                 `json:"coinsCollected"`
	RerollsRemaining  int                 `json:"rerollsRemaining"`
	BanishesRemaining int                 `json:"banishesRemaining"`
	PendingUpgrade    bool                `json:"pendingUpgrade"`
	IsBot             bool                `json:"isBot"`
	ActiveAbilityIDs []string            `json:"activeAbilityIds"`
	ActiveAbilities  []PlayerAbilityView `json:"activeAbilities"`
	UltimateCooldown float32             `json:"ultimateCooldown"`
	UltimateMaxCd    float32             `json:"ultimateMaxCd"`
	UltimateTitle    string              `json:"ultimateTitle"`
	UltimateIconID   string              `json:"ultimateIconId"`
	Team             int                 `json:"team"`
	Relics           []RelicView         `json:"relics"`
	DaoxinStacks     int                 `json:"daoxinStacks"`
	PveForgeLevel    int                 `json:"pveForgeLevel"`
	ActiveSynergies  []string            `json:"activeSynergies"`
}

type MonsterView struct {
	EntityID   int64   `json:"entityId"`
	ActorID    string  `json:"actorId"`
	Name       string  `json:"name"`
	IsBoss     bool    `json:"isBoss"`
	X          float32 `json:"x"`
	Y          float32 `json:"y"`
	FacingLeft bool    `json:"facingLeft"`
	Hp         int     `json:"hp"`
	MaxHp      int     `json:"maxHp"`
	Behavior   string  `json:"behavior"`
	WindingUp  bool    `json:"windingUp"`
	Elite      bool    `json:"elite"`
	Vulnerable bool    `json:"vulnerable"` // 假动作/突进被骗空后 1.2s 破绽易伤态（受反击 +35% 暴击）
}

type ProjectileView struct {
	EntityID  int64   `json:"entityId"`
	SpriteID  string  `json:"spriteId"`
	VfxSkinID string  `json:"vfxSkinId"`
	OwnerID   string  `json:"ownerId"`
	X         float32 `json:"x"`
	Y         float32 `json:"y"`
	Vx        float32 `json:"vx"`
	Vy        float32 `json:"vy"`
	Hostile   bool    `json:"hostile"`
}

type PickupView struct {
	EntityID int64   `json:"entityId"`
	Kind     string  `json:"kind"` // "xp" | "coin" | "heal" | "chest" | "magnet"
	SpriteID string  `json:"spriteId"`
	X        float32 `json:"x"`
	Y        float32 `json:"y"`
}

type ShrineView struct {
	ShrineID    string  `json:"shrineId"`
	Kind        string  `json:"kind"` // "shrine_gold_pot" | "shrine_thunder_seal" | "shrine_healing_spring" | "shrine_greed_altar" | "shrine_wandering_merchant"
	Title       string  `json:"title"`
	X           float32 `json:"x"`
	Y           float32 `json:"y"`
	Radius      float32 `json:"radius"`
	Progress    float32 `json:"progress"` // 0..1
	Completed   bool    `json:"completed"`
}

// BarrelView 战场可交互机关：新春爆竹炸药桶（击中或贴近引燃，炸开清屏并打出首领破绽）。
type BarrelView struct {
	EntityID      int64   `json:"entityId"`
	Team          int     `json:"team"`
	X             float32 `json:"x"`
	Y             float32 `json:"y"`
	FuseRemaining float32 `json:"fuseRemaining"`
}

type UpgradeCardView struct {
	UpgradeID   string `json:"upgradeId"`
	Title       string `json:"title"`
	Description string `json:"description"`
	IconID      string `json:"iconId"`
	Category    string `json:"category"` // "weapon" | "passive" | "hex" | "consumable"
	NextLevel   int    `json:"nextLevel"`
}

type UpgradeOfferView struct {
	OfferID           int64             `json:"offerId"`
	TeamLevel         int               `json:"teamLevel"`
	RerollsRemaining  int               `json:"rerollsRemaining"`
	BanishesRemaining int               `json:"banishesRemaining"`
	CanSkip           bool              `json:"canSkip"`
	SkipRewardText    string            `json:"skipRewardText"`
	IsHexOffer        bool              `json:"isHexOffer"`
	Choices           []UpgradeCardView `json:"choices"`
}

// DamageSourceStat 结算逐武器/连携/机关伤害占比明细（扁平结构体，零 map）。
type DamageSourceStat struct {
	SourceID string `json:"sourceId"`
	Title    string `json:"title"`
	Damage   int    `json:"damage"`
	Percent  int    `json:"percent"`
}

type EmoteBroadcastView struct {
	PlayerID string `json:"playerId"`
	Nickname string `json:"nickname"`
	EmoteID  string `json:"emoteId"`
}

type PlayerSettlementRow struct {
	PlayerID         string             `json:"playerId"`
	Nickname         string             `json:"nickname"`
	HeroID           string             `json:"heroId"`
	Kills            int                `json:"kills"`
	RevivesAssisted  int                `json:"revivesAssisted"`
	ShrinesCompleted int                `json:"shrinesCompleted"`
	PassXpEarned     int                `json:"passXpEarned"`
	FestiveCoins     int                `json:"festiveCoins"`
	IsMvp            bool               `json:"isMvp"`
	Team             int                `json:"team"`
	Won              bool               `json:"won"`
	IsBot            bool               `json:"isBot"`
	DamageBreakdown  []DamageSourceStat `json:"damageBreakdown,omitempty"`
}

type SettlementSummary struct {
	MatchID            string                `json:"matchId"`
	RoomID             string                `json:"roomId"`
	Result             string                `json:"result"` // "victory" | "extracted" | "defeat" | "pvp_finished"
	Mode               string                `json:"mode"`
	WinnerTeam         int                   `json:"winnerTeam"` // PvP 胜方阵营；-1 平局或非 PvP
	WavesCleared       int                   `json:"wavesCleared"`
	DurationSec        int                   `json:"durationSec"`
	EndlessModeReached bool                  `json:"endlessModeReached"`
	Affixes            []string              `json:"affixes"`
	RoomThemeID        string                `json:"roomThemeId"`
	TotalKills         int                   `json:"totalKills"`
	ChallengeSeed      uint64                `json:"challengeSeed"`
	ChallengeCode      string                `json:"challengeCode"`
	Players            []PlayerSettlementRow `json:"players"`
}

type SessionStatusResponse struct {
	Ok               bool     `json:"ok"`
	MatchID          string   `json:"matchId"`
	RoomID           string   `json:"roomId"`
	Phase            string   `json:"phase"`
	Wave             int      `json:"wave"`
	ConnectedPlayers int      `json:"connectedPlayers"`
	TotalPlayers     int      `json:"totalPlayers"`
	Affixes          []string `json:"affixes"`
	RoomThemeID      string   `json:"roomThemeId"`
	Settled          bool     `json:"settled"`
}

type HealthResponse struct {
	Ok            bool   `json:"ok"`
	Service       string `json:"service"`
	ActiveRooms   int    `json:"activeRooms"`
	ServerTimeMs  int64  `json:"serverTimeMs"`
}
