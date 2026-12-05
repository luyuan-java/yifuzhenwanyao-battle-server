package sim

import "github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"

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
		BaseMaxHp:      120,
		MoveSpeed:      4.6,
		StarterUpgrade: "weapon_sword",
		StarterSprite:  "combat__weapon_sword",
	},
	"hero_lingyi": {
		ActorID:        "hero_lingyi",
		Name:           "清荷灵医",
		BaseMaxHp:      135,
		MoveSpeed:      4.3,
		StarterUpgrade: "weapon_gourd",
		StarterSprite:  "abilities__icon_gourd",
	},
	"hero_leixiu": {
		ActorID:        "hero_leixiu",
		Name:           "玄霆道人",
		BaseMaxHp:      110,
		MoveSpeed:      4.5,
		StarterUpgrade: "weapon_thunder",
		StarterSprite:  "abilities__icon_thunder",
	},
	"hero_huofu": {
		ActorID:        "hero_huofu",
		Name:           "赤焰符师",
		BaseMaxHp:      118,
		MoveSpeed:      4.55,
		StarterUpgrade: "weapon_molotov",
		StarterSprite:  "abilities__ability_molotov",
	},
	"hero_jianxia": {
		ActorID:        "hero_jianxia",
		Name:           "玉衡剑侠",
		BaseMaxHp:      125,
		MoveSpeed:      4.75,
		StarterUpgrade: "weapon_shuriken",
		StarterSprite:  "abilities__ability_shuriken",
	},
}

var NormalMonsters = []MonsterSpec{
	{ActorID: "orig_mob01", Name: "青符灵", BaseHp: 24, MoveSpeed: 1.9, TouchDmg: 8, XpValue: 12, CoinValue: 2},
	{ActorID: "orig_mob02", Name: "苔玉小魁", BaseHp: 34, MoveSpeed: 1.65, TouchDmg: 10, XpValue: 15, CoinValue: 3},
	{ActorID: "orig_mob03", Name: "灯芯小魅", BaseHp: 22, MoveSpeed: 2.35, TouchDmg: 9, XpValue: 14, CoinValue: 3},
	{ActorID: "orig_mob04", Name: "竹甲小妖", BaseHp: 44, MoveSpeed: 1.75, TouchDmg: 12, XpValue: 18, CoinValue: 4},
	{ActorID: "orig_mob05", Name: "桃木小傀", BaseHp: 52, MoveSpeed: 1.85, TouchDmg: 13, XpValue: 20, CoinValue: 4},
	{ActorID: "orig_mob06", Name: "玄甲山魈", BaseHp: 68, MoveSpeed: 1.55, TouchDmg: 16, XpValue: 24, CoinValue: 5},
}

var MiniBossSpec = MonsterSpec{
	ActorID: "orig_boss_minor", Name: "铜铃卫", IsBoss: true, BaseHp: 360, MoveSpeed: 1.75, TouchDmg: 22, XpValue: 120, CoinValue: 35,
}

var StageBossSpec = MonsterSpec{
	ActorID: "orig_boss01", Name: "玄坛石尊", IsBoss: true, BaseHp: 900, MoveSpeed: 1.6, TouchDmg: 28, XpValue: 260, CoinValue: 80,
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
	var eligible []UpgradeSpec
	for _, u := range UpgradePool {
		if levels[u.ID] < u.MaxLevel {
			eligible = append(eligible, u)
		}
	}
	if len(eligible) == 0 {
		eligible = append(eligible, UpgradePool[:3]...)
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
