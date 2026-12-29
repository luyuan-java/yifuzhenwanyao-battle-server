package ticket

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// BattleClaims 由局外平台服签发并经战斗服验签的入场/重连票据载荷。
// 严格禁止携带任何付费数值加成字段（CombatBonus 恒为 0）。
type BattleClaims struct {
	MatchID          string   `json:"matchId"`
	RoomID           string   `json:"roomId"`
	PlayerID         string   `json:"playerId"`
	Nickname         string   `json:"nickname"`
	HeroID           string   `json:"heroId"`
	SkinID           string   `json:"skinId"`
	EquippedVfxID    string   `json:"equippedVfxId"`
	EquippedPetID    string   `json:"equippedPetId"`
	EquippedTauntID  string   `json:"equippedTauntId"`
	RoomThemeID      string   `json:"roomThemeId"`
	SharedByPlayerID string   `json:"sharedByPlayerId"`
	Affixes          []string `json:"affixes"`
	IsReconnect      bool     `json:"isReconnect"`
	PveForgeLevel    int      `json:"pveForgeLevel"` // 仅免费 PvE 炼器总阶数（0..20），PvP/公平轮换局自动归零
	CombatBonus      int      `json:"combatBonus"`
	IssuedAtUnix     int64    `json:"issuedAtUnix"`
	ExpiresAtUnix    int64    `json:"expiresAtUnix"`
}

// Sign 使用 HMAC-SHA256 签发 URL 安全的轻量级票据（base64url(payload).base64url(mac)）。
func Sign(claims BattleClaims, secret string) (string, error) {
	if claims.CombatBonus != 0 {
		return "", errors.New("zero-p2w violation: battle ticket combatBonus must be 0")
	}
	if claims.RoomID == "" || claims.PlayerID == "" {
		return "", errors.New("roomId and playerId are required")
	}
	payloadBytes, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payloadPart := base64.RawURLEncoding.EncodeToString(payloadBytes)
	sigPart := computeMAC(payloadPart, secret)
	return payloadPart + "." + sigPart, nil
}

// Verify 校验签名、有效期与 0 数值红线，返回不可变票据结构。
func Verify(token string, secret string, now time.Time) (BattleClaims, error) {
	var zero BattleClaims
	parts := strings.Split(token, ".")
	if len(parts) != 2 {
		return zero, errors.New("malformed battle ticket")
	}
	expected := computeMAC(parts[0], secret)
	if !hmac.Equal([]byte(parts[1]), []byte(expected)) {
		return zero, errors.New("invalid battle ticket signature")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return zero, errors.New("invalid battle ticket encoding")
	}
	var claims BattleClaims
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return zero, errors.New("invalid battle ticket json")
	}
	if claims.ExpiresAtUnix > 0 && now.Unix() > claims.ExpiresAtUnix {
		return zero, errors.New("battle ticket expired")
	}
	if claims.CombatBonus != 0 {
		return zero, errors.New("zero-p2w violation: combatBonus must be 0")
	}
	return claims, nil
}

// SignBody 用于平台服与战斗服之间的内部 HTTP 回调签名。
func SignBody(body []byte, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyBody 校验内部 HTTP 回调 HMAC 签名。
func VerifyBody(body []byte, signature string, secret string) bool {
	expected := SignBody(body, secret)
	return hmac.Equal([]byte(signature), []byte(expected))
}

func computeMAC(payloadPart string, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payloadPart))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
