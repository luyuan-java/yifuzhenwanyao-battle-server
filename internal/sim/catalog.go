package sim

import (
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
)

// HeroSpec 定义三名道家 Q 版正式可玩角色（严格对齐 DaoArtCatalog.json，0 付费属性差异）。
type HeroSpec struct {
	ActorID        string
	Name           string
	BaseMaxHp      int
	MoveSpeed      float32
	StarterUpgrade string
	StarterSprite  string
}

// MonsterSpec 定义 6 种小妖与 2 种首领（严格对齐 DaoArtCatalog.json）。
type MonsterSpec struct {
	ActorID    string
	Name       string
	IsBoss     bool
	BaseHp     int
	MoveSpeed  float32
	TouchDmg   int
	XpValue    int
	CoinValue  int
	// Behavior 行为原型：""(近战蜂拥) | "ranged"(保持距离吐慢速法球) | "dasher"(蓄力冲锋) | "buffer"(治疗周围妖魔) | "splitter"(死后分裂)
	Behavior string
}

// RelicSpec 局内法宝（4 槽：头冠/道袍/佩玉/法器），仅局内生效、局局可换，严禁局外数值养成。
type RelicSpec struct {
	ID          string
	Slot        string // "crown" | "robe" | "jade" | "artifact"
	Title       string
	Description string
	IconID      string
}

var RelicSlots = []string{"crown", "robe", "jade", "artifact"}

var RelicCatalog = []RelicSpec{
	{ID: "relic_zijin_crown", Slot: "crown", Title: "紫金冠", Description: "符法伤害 +15%", IconID: "preserved-ui__badge_lotus"},
	{ID: "relic_wuxing_bag", Slot: "crown", Title: "五行乾坤袋", Description: "队内每种不同英雄使施法冷却 -4%", IconID: "preserved-ui__icon_gourd"},
	{ID: "relic_bagua_robe", Slot: "robe", Title: "八卦道袍", Description: "最大气血 +30", IconID: "preserved-ui__icon_pavilion"},
	{ID: "relic_red_mirror", Slot: "robe", Title: "红绸护心镜", Description: "拉起倒地队友速度翻倍", IconID: "preserved-ui__badge_compass"},
	{ID: "relic_gold_toad", Slot: "jade", Title: "聚宝金蟾佩", Description: "拾取范围 +1.5", IconID: "preserved-ui__reward_coin_tile"},
	{ID: "relic_yuheng_jade", Slot: "jade", Title: "玉衡佩", Description: "移动速度 +10%", IconID: "preserved-ui__icon_boots"},
	{ID: "relic_taiji_charm", Slot: "artifact", Title: "太极替身符", Description: "致命伤时免死并回复 30% 气血（30 秒冷却）", IconID: "preserved-ui__badge_taiji"},
	{ID: "relic_bronze_mirror", Slot: "artifact", Title: "镇妖铜镜", Description: "受到近身攻击时反震 12 点伤害", IconID: "preserved-ui__icon_talisman"},
}

func FindRelic(id string) (RelicSpec, bool) {
	for _, r := range RelicCatalog {
		if r.ID == id {
			return r, true
		}
	}
	return RelicSpec{}, false
}

var relicTierNames = [5]string{"凡", "灵", "宝", "仙", "鸿蒙"}

func RelicTierName(tier int) string {
	if tier < 1 {
		return ""
	}
	if tier > 5 {
		tier = 5
	}
	return relicTierNames[tier-1]
}

// RelicUpgradeCost 返回局内云游道商升品所需临时灵币（100% 不掉级，满阶 5 返回 0）。
func RelicUpgradeCost(tier int) int {
	if tier <= 0 {
		return 30 // 空槽直购一件凡品法宝
	}
	if tier >= 5 {
		return 0
	}
	return tier * 25
}

// EvolutionSpec 满级超武：武器 Lv.5 + 对应心法 ≥1 级自动飞升。
type EvolutionSpec struct {
	WeaponID  string
	PassiveID string
	Title     string
}

var Evolutions = []EvolutionSpec{
	{WeaponID: "weapon_sword", PassiveID: "passive_cooldown", Title: "万剑归宗"},
	{WeaponID: "weapon_thunder", PassiveID: "passive_aoe", Title: "九霄雷海"},
	{WeaponID: "weapon_gourd", PassiveID: "passive_lifesteal", Title: "回春甘露"},
	{WeaponID: "weapon_dagger", PassiveID: "passive_proj_count", Title: "寒星万刃"},
	{WeaponID: "weapon_shuriken", PassiveID: "passive_speed", Title: "八卦天罡"},
	{WeaponID: "weapon_book", PassiveID: "passive_protection", Title: "太上镇妖箓"},
	{WeaponID: "weapon_molotov", PassiveID: "passive_damage", Title: "三昧真火"},
}

// PairedPassiveForWeapon 返回触发该武器超武飞升所需的配对心法 ID。
func PairedPassiveForWeapon(weaponID string) string {
	for _, e := range Evolutions {
		if e.WeaponID == weaponID {
			return e.PassiveID
		}
	}
	return "passive_cooldown"
}

const challengeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

// DeriveChallengeCode 由随机种子与模式确定性生成 6 位大写挑衅码（避开易混淆字符 0/O/1/I）。
func DeriveChallengeCode(seed uint64, mode string) string {
	h := seed ^ 0x9E3779B97F4A7C15
	for i := 0; i < len(mode); i++ {
		h = (h ^ uint64(mode[i])) * 1099511628211
	}
	var out [6]byte
	for i := 0; i < 6; i++ {
		out[i] = challengeAlphabet[int(h%uint64(len(challengeAlphabet)))]
		h = (h >> 5) ^ (h * 6364136223846793005)
	}
	return string(out[:])
}

// EvolvedTitle 返回已飞升的超武名称（未满足条件返回空串）。
func EvolvedTitle(weaponID string, levels map[string]int) string {
	for _, e := range Evolutions {
		if e.WeaponID == weaponID && levels[weaponID] >= 5 && levels[e.PassiveID] >= 1 {
			return e.Title
		}
	}
	return ""
}

// 对局模式
const (
	ModeCoop          = "coop"
	ModeSolo          = "solo"
	ModeDuel          = "duel_1v1"       // 1v1 好友演武（直接对战，无妖魔）
	ModeDoufa         = "doufa"          // 2v2~5v5 镇妖斗法（PvPvE 刷怪竞速 + 空投精英干扰）
	ModeSkillClone    = "skill_clone"    // 零加肝轮换：万法同源 · 全员克隆同法宝爽局
	ModeGuardFurnace  = "guard_furnace"  // 零加肝轮换：护卫招财炉 · 守护广场中央聚宝炉
	ModePolarityDoufa = "polarity_doufa" // 零加肝轮换：阴阳易势斗法 · 每 25 秒切换阳/阴极爆发
	ModeBlitzClimax   = "blitz_climax"   // 独创杀手锏：90 秒零门槛极速高潮爽局（开局飞升超武 + 天命道果 + 双首领狂潮）
)

func IsDoufaMode(mode string) bool { return mode == ModeDoufa || mode == ModePolarityDoufa }
func IsPvpMode(mode string) bool   { return mode == ModeDuel || IsDoufaMode(mode) }

// IsFairPresetMode 公平预设局（use_free_preset=true）：自动忽略局外 PvE 免费炼器阶数，保证 100% 公平竞技。
func IsFairPresetMode(mode string) bool {
	return IsPvpMode(mode) || mode == ModeSkillClone
}

// WeaponPolarity 阴阳易势斗法的武器极性：飞剑/飞刀/旋镖属阳，天雷/火符/灵葫/天书属阴。
func WeaponPolarity(weaponID string) string {
	switch weaponID {
	case "weapon_sword", "weapon_dagger", "weapon_shuriken":
		return "yang"
	case "weapon_thunder", "weapon_molotov", "weapon_gourd", "weapon_book":
		return "yin"
	default:
		return ""
	}
}

// ModeMaxPlayers 返回模式人数上限。
func ModeMaxPlayers(mode string, requested int) int {
	switch mode {
	case ModeDuel:
		return 2
	case ModeDoufa, ModePolarityDoufa:
		if requested < 2 || requested > 10 {
			return 10
		}
		return requested
	case ModeSolo:
		return 1
	case ModeSkillClone, ModeGuardFurnace, ModeBlitzClimax:
		if requested <= 0 || requested > 5 {
			return 5
		}
		return requested
	}
	if requested <= 0 || requested > 5 {
		return 5
	}
	return requested
}

// FormationSpec 5 套全员免费道家阵法（源自五行奇谈，0 门槛全队生效）。
type FormationSpec struct {
	ID          string
	Title       string
	Description string
	DamageMult  float32
	MaxHpMult   float32
	DamageTaken float32
	SpeedMult   float32
	PickupBonus float32
	CooldownMul float32
	UltCdBonus  float32
	RegenPer4s  int
	ReviveMult  float32
}

var FormationCatalog = []FormationSpec{
	{ID: "formation_tianfu", Title: "天覆阵", Description: "全队符法伤害 +12%，气血 -5%", DamageMult: 1.12, MaxHpMult: 0.95, DamageTaken: 1.0, SpeedMult: 1.0, CooldownMul: 1.0, ReviveMult: 1.0},
	{ID: "formation_dizai", Title: "地载阵", Description: "全队气血 +20%，受击伤害 -10%", DamageMult: 1.0, MaxHpMult: 1.20, DamageTaken: 0.90, SpeedMult: 1.0, CooldownMul: 1.0, ReviveMult: 1.0},
	{ID: "formation_fengyang", Title: "风扬阵", Description: "全队移速 +12%，拾取范围 +1.2", DamageMult: 1.0, MaxHpMult: 1.0, DamageTaken: 1.0, SpeedMult: 1.12, PickupBonus: 1.2, CooldownMul: 1.0, ReviveMult: 1.0},
	{ID: "formation_yunchui", Title: "云垂阵", Description: "全队每 4 秒回血 +4，互救加速 +40%", DamageMult: 1.0, MaxHpMult: 1.0, DamageTaken: 1.0, SpeedMult: 1.0, CooldownMul: 1.0, RegenPer4s: 4, ReviveMult: 1.4},
	{ID: "formation_huyi", Title: "虎翼阵", Description: "全队冷却 -10%，大招冷却 -1.5 秒", DamageMult: 1.0, MaxHpMult: 1.0, DamageTaken: 1.0, SpeedMult: 1.0, CooldownMul: 0.90, UltCdBonus: 1.5, ReviveMult: 1.0},
}

func ResolveFormation(id string) FormationSpec {
	for _, f := range FormationCatalog {
		if f.ID == id {
			return f
		}
	}
	return FormationCatalog[0]
}

// WeeklyWuxingSpec 五行周常词缀（按 UTC+8 周一 05:00 零时钟 5 周确定性轮换，共享奖励池不加肝）。
type WeeklyWuxingSpec struct {
	Index       int
	ID          string
	Title       string
	Description string
}

var WeeklyWuxingCatalog = []WeeklyWuxingSpec{
	{Index: 0, ID: "wuxing_jin", Title: "金·锋芒破阵周", Description: "全员符法伤害 +15%，首领气血 +15%"},
	{Index: 1, ID: "wuxing_mu", Title: "木·灵脉涤尘周", Description: "全员每 3 秒回血 +3，首领周期小幅回血"},
	{Index: 2, ID: "wuxing_shui", Title: "水·蓄势聚灵周", Description: "全员法宝冷却 -15%，阵域范围 +0.25"},
	{Index: 3, ID: "wuxing_huo", Title: "火·烈焰连携周", Description: "火符与天雷伤害 +25%，首领提早现身"},
	{Index: 4, ID: "wuxing_tu", Title: "土·守御反震周", Description: "全员最大气血 +25，近身反震 +10"},
}

// CurrentWeeklyWuxing 与平台服共用完全一致的 UTC+8 周一 05:00 周序号算法。
func CurrentWeeklyWuxing(now time.Time) WeeklyWuxingSpec {
	const mondayFiveAmUtc8Offset = int64(3*86400 + 21*3600) // 1970-01-05 05:00 UTC+8 = 1970-01-04 21:00 UTC
	sec := now.UTC().Unix() - mondayFiveAmUtc8Offset
	week := sec / (7 * 86400)
	if week < 0 {
		week = 0
	}
	return WeeklyWuxingCatalog[int(week)%len(WeeklyWuxingCatalog)]
}

func ResolveWeeklyWuxing(id string, now time.Time) WeeklyWuxingSpec {
	for _, w := range WeeklyWuxingCatalog {
		if w.ID == id {
			return w
		}
	}
	return CurrentWeeklyWuxing(now)
}

var CloneWeaponPool = []string{"weapon_sword", "weapon_thunder", "weapon_shuriken", "weapon_molotov", "weapon_dagger"}

func ResolveCloneWeapon(id string, now time.Time) string {
	for _, w := range CloneWeaponPool {
		if w == id {
			return w
		}
	}
	w := CurrentWeeklyWuxing(now)
	return CloneWeaponPool[w.Index%len(CloneWeaponPool)]
}

// UpgradeSpec 定义 16 项真实局内可玩符法/被动（对齐 DaoArtCatalog 技能图标）。
type UpgradeSpec struct {
	ID          string
	Title       string
	Description string
	IconID      string
	Category    string // "weapon" | "passive"
	MaxLevel    int
	SpriteID    string
}

// AffixSpec 定义房间可选趣味词缀（克制扩展，只增加玩法变化与复玩乐趣）。
type AffixSpec struct {
	ID              string
	Title           string
	RewardMult      float32
	PlayerSpeedMult float32
	MonsterHpMult   float32
	EarlyBoss       bool
}

var HeroCatalog = map[string]HeroSpec{
	"hero_daotong": {
		ActorID:        "hero_daotong",
		Name:           "青云道童",
		BaseMaxHp:      132,
		MoveSpeed:      4.68,
		StarterUpgrade: "weapon_sword",
		StarterSprite:  "combat__weapon_sword",
	},
	"hero_lingyi": {
		ActorID:        "hero_lingyi",
		Name:           "清荷灵医",
		BaseMaxHp:      120,
		MoveSpeed:      4.52,
		StarterUpgrade: "weapon_gourd",
		StarterSprite:  "abilities__icon_gourd",
	},
	"hero_leixiu": {
		ActorID:        "hero_leixiu",
		Name:           "玄霆道人",
		BaseMaxHp:      136,
		MoveSpeed:      4.75,
		StarterUpgrade: "weapon_thunder",
		StarterSprite:  "abilities__icon_thunder",
	},
	"hero_huofu": {
		ActorID:        "hero_huofu",
		Name:           "赤焰符师",
		BaseMaxHp:      140,
		MoveSpeed:      4.75,
		StarterUpgrade: "weapon_molotov",
		StarterSprite:  "abilities__ability_molotov",
	},
	"hero_jianxia": {
		ActorID:        "hero_jianxia",
		Name:           "玉衡剑侠",
		BaseMaxHp:      130,
		MoveSpeed:      4.70,
		StarterUpgrade: "weapon_shuriken",
		StarterSprite:  "abilities__ability_shuriken",
	},
}

var NormalMonsters = []MonsterSpec{
	{ActorID: "orig_mob02", Name: "苔玉小魁", BaseHp: 34, MoveSpeed: 1.65, TouchDmg: 10, XpValue: 15, CoinValue: 3},
	{ActorID: "orig_mob04", Name: "竹甲小妖", BaseHp: 44, MoveSpeed: 1.75, TouchDmg: 12, XpValue: 18, CoinValue: 4},
	{ActorID: "orig_mob01", Name: "青符灵", BaseHp: 24, MoveSpeed: 1.9, TouchDmg: 8, XpValue: 12, CoinValue: 2, Behavior: "ranged"},
	{ActorID: "orig_mob03", Name: "灯芯小魅", BaseHp: 22, MoveSpeed: 2.35, TouchDmg: 9, XpValue: 14, CoinValue: 3, Behavior: "dasher"},
	{ActorID: "orig_mob05", Name: "桃木小傀", BaseHp: 52, MoveSpeed: 1.85, TouchDmg: 13, XpValue: 20, CoinValue: 4, Behavior: "buffer"},
	{ActorID: "orig_mob06", Name: "玄甲山魈", BaseHp: 68, MoveSpeed: 1.55, TouchDmg: 16, XpValue: 24, CoinValue: 5, Behavior: "splitter"},
}

var MiniBossSpec = MonsterSpec{
	ActorID: "orig_boss_minor", Name: "铜铃卫", IsBoss: true, BaseHp: 1150, MoveSpeed: 1.75, TouchDmg: 22, XpValue: 130, CoinValue: 40,
}

var BossGoldToadSpec = MonsterSpec{
	ActorID: "boss_gold_toad", Name: "金甲招财蟾王", IsBoss: true, BaseHp: 720, MoveSpeed: 1.85, TouchDmg: 24, XpValue: 150, CoinValue: 55,
}

var BossLanternSpiritSpec = MonsterSpec{
	ActorID: "boss_lantern_spirit", Name: "红莲灯魅娘", IsBoss: true, BaseHp: 1550, MoveSpeed: 1.9, TouchDmg: 26, XpValue: 200, CoinValue: 65,
}

var StageBossSpec = MonsterSpec{
	ActorID: "orig_boss01", Name: "玄坛石尊", IsBoss: true, BaseHp: 4600, MoveSpeed: 1.6, TouchDmg: 28, XpValue: 260, CoinValue: 80,
}

var BossThunderDrakeSpec = MonsterSpec{
	ActorID: "boss_thunder_drake", Name: "九霄玄雷蛟", IsBoss: true, BaseHp: 4800, MoveSpeed: 1.95, TouchDmg: 30, XpValue: 290, CoinValue: 90,
}

var AllBossSpecs = []MonsterSpec{
	BossGoldToadSpec,
	MiniBossSpec,
	BossLanternSpiritSpec,
	StageBossSpec,
	BossThunderDrakeSpec,
}

func IsStageBossActor(actorID string) bool {
	return actorID == StageBossSpec.ActorID || actorID == BossThunderDrakeSpec.ActorID
}

var UpgradePool = []UpgradeSpec{
	{ID: "weapon_sword", Title: "飞剑诀", Description: "自动御剑追踪最近妖魔，每次升级增加飞剑伤害", IconID: "abilities__icon_sword", Category: "weapon", MaxLevel: 5, SpriteID: "combat__weapon_sword"},
	{ID: "weapon_thunder", Title: "掌心雷", Description: "引动天雷劈落妖群，造成高额范围爆发", IconID: "abilities__icon_thunder", Category: "weapon", MaxLevel: 5, SpriteID: "abilities__icon_thunder"},
	{ID: "weapon_gourd", Title: "青囊灵葫", Description: "抛洒灵露护佑队友并击伤附近妖魔", IconID: "abilities__icon_gourd", Category: "weapon", MaxLevel: 5, SpriteID: "abilities__icon_gourd"},
	{ID: "weapon_dagger", Title: "寒芒飞刀", Description: "高速连射破甲飞刀，穿透前排小妖", IconID: "abilities__ability_dagger", Category: "weapon", MaxLevel: 5, SpriteID: "abilities__ability_dagger"},
	{ID: "weapon_shuriken", Title: "八卦旋镖", Description: "环绕周身旋转清场，适合掩护队友", IconID: "abilities__ability_shuriken", Category: "weapon", MaxLevel: 5, SpriteID: "abilities__ability_shuriken"},
	{ID: "weapon_book", Title: "符箓天书", Description: "展开镇妖符阵持续压制周围妖魔", IconID: "abilities__ability_book", Category: "weapon", MaxLevel: 5, SpriteID: "abilities__ability_book"},
	{ID: "weapon_molotov", Title: "三昧火符", Description: "投掷火符灼烧妖群并减速", IconID: "abilities__ability_molotov", Category: "weapon", MaxLevel: 5, SpriteID: "abilities__ability_molotov"},
	{ID: "passive_damage", Title: "威能强化", Description: "所有符法伤害提升 20%", IconID: "abilities__ability_damage_upgrade", Category: "passive", MaxLevel: 5},
	{ID: "passive_cooldown", Title: "灵气急转", Description: "所有符法施放冷却缩短 12%", IconID: "abilities__ability_cooldown_upgrade", Category: "passive", MaxLevel: 5},
	{ID: "passive_proj_count", Title: "多重符影", Description: "每次施放额外增加 1 道符法弹体", IconID: "abilities__ability_projectile_count_upgrade", Category: "passive", MaxLevel: 3},
	{ID: "passive_aoe", Title: "阵域扩展", Description: "法阵与弹体命中范围扩大 18%", IconID: "abilities__ability_aoe_upgrade", Category: "passive", MaxLevel: 4},
	{ID: "passive_lifesteal", Title: "汲灵回春", Description: "每次击破妖魔回复气血并强化团队续航", IconID: "abilities__ability_lifesteal", Category: "passive", MaxLevel: 4},
	{ID: "passive_speed", Title: "御风冰履", Description: "移动速度提升 12%，走位更轻盈", IconID: "abilities__ability_ice_skate", Category: "passive", MaxLevel: 4},
	{ID: "passive_protection", Title: "护身金光", Description: "最大气血 +25 并立即回满该部分气血", IconID: "abilities__icon_protection", Category: "passive", MaxLevel: 4},
	{ID: "passive_daoxin_stack", Title: "道心叠浪", Description: "每击破 12 妖魔或互救 1 次叠 1 层（上限 5 层，复活保留），每层 +4% 伤害与 +3% 减伤", IconID: "preserved-ui__badge_taiji", Category: "passive", MaxLevel: 3},
}

var AffixCatalog = map[string]AffixSpec{
	"affix_festive_bounty": {ID: "affix_festive_bounty", Title: "招财灯会", RewardMult: 1.25, PlayerSpeedMult: 1.0, MonsterHpMult: 1.0},
	"affix_swift_wind":     {ID: "affix_swift_wind", Title: "乘风御剑", RewardMult: 1.10, PlayerSpeedMult: 1.15, MonsterHpMult: 1.05},
	"affix_boss_rush":      {ID: "affix_boss_rush", Title: "万妖来朝", RewardMult: 1.50, PlayerSpeedMult: 1.0, MonsterHpMult: 1.25, EarlyBoss: true},
}

func ResolveHero(heroID string) HeroSpec {
	if spec, ok := HeroCatalog[heroID]; ok {
		return spec
	}
	return HeroCatalog["hero_daotong"]
}

func FindUpgrade(id string) (UpgradeSpec, bool) {
	for _, u := range UpgradePool {
		if u.ID == id {
			return u, true
		}
	}
	return UpgradeSpec{}, false
}

func BuildUpgradeCards(levels map[string]int, seed int64) []protocol.UpgradeCardView {
	return BuildUpgradeCardsForMode(levels, seed, "")
}

func BuildUpgradeCardsForMode(levels map[string]int, seed int64, cloneWeaponID string) []protocol.UpgradeCardView {
	return BuildUpgradeCardsFiltered(levels, nil, seed, cloneWeaponID)
}

func BuildUpgradeCardsFiltered(levels map[string]int, banished map[string]bool, seed int64, cloneWeaponID string) []protocol.UpgradeCardView {
	// 与客户端 4 个道法槽对齐：已持满 4 把武器后只刷已有武器升级或心法；万法同源克隆赛仅允许强化锁定法宝与心法；已封印技能不再刷出
	ownedWeapons := 0
	for _, u := range UpgradePool {
		if u.Category == "weapon" && levels[u.ID] > 0 {
			ownedWeapons++
		}
	}
	var eligible []UpgradeSpec
	for _, u := range UpgradePool {
		if levels[u.ID] >= u.MaxLevel {
			continue
		}
		if banished != nil && banished[u.ID] {
			continue
		}
		if cloneWeaponID != "" && u.Category == "weapon" && u.ID != cloneWeaponID {
			continue
		}
		if u.Category == "weapon" && levels[u.ID] == 0 && ownedWeapons >= 4 {
			continue
		}
		eligible = append(eligible, u)
	}
	if len(eligible) == 0 {
		return []protocol.UpgradeCardView{{
			UpgradeID:   "bonus_recover_qi",
			Title:       "聚灵回元",
			Description: "功法圆满：立即恢复 25% 气血并凝聚 25 灵石",
			IconID:      "original-base__item_regen",
			Category:    "consumable",
			NextLevel:   1,
		}}
	}
	n := len(eligible)
	chosen := make([]protocol.UpgradeCardView, 0, 3)
	used := make(map[int]bool, 3)
	cursor := int(seed % int64(n))
	if cursor < 0 {
		cursor = -cursor
	}
	for i := 0; i < 3 && len(chosen) < n; i++ {
		idx := (cursor + i*5) % n
		for used[idx] {
			idx = (idx + 1) % n
		}
		used[idx] = true
		spec := eligible[idx]
		chosen = append(chosen, protocol.UpgradeCardView{
			UpgradeID:   spec.ID,
			Title:       spec.Title,
			Description: spec.Description,
			IconID:      spec.IconID,
			Category:    spec.Category,
			NextLevel:   levels[spec.ID] + 1,
		})
	}
	return chosen
}

// HexCatalog 6 大规则改写型「天命海克斯 / 道果突变」（团队 Lv.3/6/9 里程碑三选一，每局最多 3 个，0 局外付费数值）。
var HexCatalog = []UpgradeSpec{
	{ID: "hex_still_turret", Title: "不动如山", Description: "站定满 0.8 秒进入聚神态：符法冷却加快 45%、伤害 +25%（移动即退）", IconID: "preserved-ui__icon_pavilion", Category: "hex", MaxLevel: 1},
	{ID: "hex_xp_nova", Title: "灵珠爆煞", Description: "每次拾取经验珠或元宝时，向周围释放符法冲击波炸退清怪", IconID: "original-base__item_bomb", Category: "hex", MaxLevel: 1},
	{ID: "hex_glass_cannon", Title: "剑走偏锋", Description: "最大气血 -25%，换取全符法伤害 +45%、移动速度 +12%", IconID: "preserved-ui__icon_sword", Category: "hex", MaxLevel: 1},
	{ID: "hex_revive_thunder", Title: "劫雷护道", Description: "扶起队友或完成奇遇坛时劈落 4 道九霄神雷并全队回复 20% 气血", IconID: "original-base__icon_thunder", Category: "hex", MaxLevel: 1},
	{ID: "hex_giant_talisman", Title: "法相天地", Description: "所有弹体与法阵范围 +45%、伤害 +18%，移动速度 -10%", IconID: "preserved-ui__badge_taiji", Category: "hex", MaxLevel: 1},
	{ID: "hex_vamp_frenzy", Title: "血燃道心", Description: "气血低于 50% 时全符法伤害 +35%，且击破妖魔额外回复 +3 气血", IconID: "preserved-ui__badge_lotus", Category: "hex", MaxLevel: 1},
}

func FindHex(id string) (UpgradeSpec, bool) {
	for _, h := range HexCatalog {
		if h.ID == id {
			return h, true
		}
	}
	return UpgradeSpec{}, false
}

func CountOwnedHexes(levels map[string]int) int {
	n := 0
	for _, h := range HexCatalog {
		if levels[h.ID] > 0 {
			n++
		}
	}
	return n
}

func BuildHexCards(levels map[string]int, seed int64) []protocol.UpgradeCardView {
	return BuildHexCardsFiltered(levels, nil, seed)
}

func BuildHexCardsFiltered(levels map[string]int, banished map[string]bool, seed int64) []protocol.UpgradeCardView {
	var eligible []UpgradeSpec
	for _, h := range HexCatalog {
		if levels[h.ID] == 0 && (banished == nil || !banished[h.ID]) {
			eligible = append(eligible, h)
		}
	}
	if len(eligible) == 0 {
		return nil
	}
	n := len(eligible)
	chosen := make([]protocol.UpgradeCardView, 0, minInt(3, n))
	used := make(map[int]bool, 3)
	cursor := int(seed % int64(n))
	if cursor < 0 {
		cursor = -cursor
	}
	for i := 0; i < 3 && len(chosen) < n; i++ {
		idx := (cursor + i*5) % n
		for used[idx] {
			idx = (idx + 1) % n
		}
		used[idx] = true
		spec := eligible[idx]
		chosen = append(chosen, protocol.UpgradeCardView{
			UpgradeID:   spec.ID,
			Title:       spec.Title,
			Description: spec.Description,
			IconID:      spec.IconID,
			Category:    spec.Category,
			NextLevel:   1,
		})
	}
	return chosen
}

// SynergySpec 跨武器「五行相生连携」：凑齐两把指定武器自动觉醒实战化学反应。
type SynergySpec struct {
	ID          string
	Title       string
	WeaponA     string
	WeaponB     string
	Description string
}

var SynergyCatalog = []SynergySpec{
	{ID: "syn_thunder_fire", Title: "雷火交加", WeaponA: "weapon_thunder", WeaponB: "weapon_molotov", Description: "落雷引爆附近火场，触发大范围雷火天爆"},
	{ID: "syn_frost_blade", Title: "寒露冰刃", WeaponA: "weapon_dagger", WeaponB: "weapon_gourd", Description: "飞刀附带寒霜减速，对减速目标伤害 +25%"},
	{ID: "syn_sword_bagua", Title: "万剑八卦", WeaponA: "weapon_sword", WeaponB: "weapon_book", Description: "飞剑齐射附带八卦分裂剑气并回复气血"},
}

func HasSynergy(levels map[string]int, synergyID string) bool {
	for _, s := range SynergyCatalog {
		if s.ID == synergyID {
			return levels[s.WeaponA] > 0 && levels[s.WeaponB] > 0
		}
	}
	return false
}

func ActivePlayerSynergies(levels map[string]int) []SynergySpec {
	var out []SynergySpec
	for _, s := range SynergyCatalog {
		if levels[s.WeaponA] > 0 && levels[s.WeaponB] > 0 {
			out = append(out, s)
		}
	}
	return out
}

// DamageSourceTitle 返回结算页伤害统计的规范中文来源名（若对应武器已飞升超武则显示超武名）。
func DamageSourceTitle(sourceID string, levels map[string]int) string {
	switch sourceID {
	case "coop_fusion":
		return "天罡合击·一符镇万妖"
	case "ultimate":
		return "本命符法大招"
	case "combo_blast":
		return "连携·雷火天爆"
	case "firecracker":
		return "新春爆竹炸药桶"
	case "xp_nova":
		return "海克斯·灵珠爆煞"
	case "revive_thunder":
		return "海克斯·劫雷护道"
	case "resonance":
		return "全队五行共鸣"
	case "thorns":
		return "镇妖铜镜反震"
	}
	if evo := EvolvedTitle(sourceID, levels); evo != "" {
		return evo + "（超武）"
	}
	if spec, ok := FindUpgrade(sourceID); ok {
		return spec.Title
	}
	return "道家符法"
}
