package httpapi_test

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/httpapi"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/sim"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
)

// 轻量级 RFC 6455 测试客户端（无第三方依赖）
type testWSClient struct {
	conn net.Conn
	br   *bufio.Reader
}

func dialTestWS(t *testing.T, httpURL string) *testWSClient {
	t.Helper()
	addr := strings.TrimPrefix(httpURL, "http://")
	slash := strings.IndexByte(addr, '/')
	host := addr[:slash]
	path := addr[slash:]

	conn, err := net.DialTimeout("tcp", host, 3*time.Second)
	if err != nil {
		t.Fatalf("dial ws failed: %v", err)
	}
	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + wsKey + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write handshake failed: %v", err)
	}
	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil || !strings.Contains(statusLine, "101") {
		t.Fatalf("expected 101 handshake, got %q err=%v", statusLine, err)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header failed: %v", err)
		}
		if line == "\r\n" {
			break
		}
	}
	return &testWSClient{conn: conn, br: br}
}

func (c *testWSClient) SendJSON(t *testing.T, v any) {
	t.Helper()
	payload, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal client msg: %v", err)
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	var hdr bytes.Buffer
	hdr.WriteByte(0x81) // FIN + Text
	n := len(payload)
	if n < 126 {
		hdr.WriteByte(0x80 | byte(n))
	} else {
		hdr.WriteByte(0x80 | 126)
		var ext [2]byte
		binary.BigEndian.PutUint16(ext[:], uint16(n))
		hdr.Write(ext[:])
	}
	hdr.Write(mask[:])
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	hdr.Write(masked)
	if _, err := c.conn.Write(hdr.Bytes()); err != nil {
		t.Fatalf("send ws frame: %v", err)
	}
}

func (c *testWSClient) ReadEnvelope(t *testing.T, timeout time.Duration) protocol.ServerEnvelope {
	t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [2]byte
	if _, err := io.ReadFull(c.br, hdr[:]); err != nil {
		t.Fatalf("read ws hdr: %v", err)
	}
	length := uint64(hdr[1] & 0x7F)
	if length == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			t.Fatalf("read ws ext16: %v", err)
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	} else if length == 127 {
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			t.Fatalf("read ws ext64: %v", err)
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(c.br, buf); err != nil {
		t.Fatalf("read ws payload: %v", err)
	}
	var env protocol.ServerEnvelope
	if err := json.Unmarshal(buf, &env); err != nil {
		t.Fatalf("unmarshal server envelope: %v raw=%s", err, string(buf))
	}
	return env
}

func (c *testWSClient) Close() { _ = c.conn.Close() }

func TestTicketRejectsNonZeroCombatBonus(t *testing.T) {
	_, err := ticket.Sign(ticket.BattleClaims{
		MatchID:     "m1",
		RoomID:      "r1",
		PlayerID:    "p1",
		CombatBonus: 5,
	}, "secret")
	if err == nil {
		t.Fatalf("expected error when combatBonus != 0")
	}
}

func TestCORSPreflightAndMultiplayerFlowWithSettlementCallback(t *testing.T) {
	secret := "test-secret"
	var settledMu sync.Mutex
	var settledSummary protocol.SettlementSummary
	settledCh := make(chan struct{}, 1)

	cbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !ticket.VerifyBody(body, r.Header.Get("X-Yifu-Signature"), secret) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		settledMu.Lock()
		_ = json.Unmarshal(body, &settledSummary)
		settledMu.Unlock()
		select {
		case settledCh <- struct{}{}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer cbServer.Close()

	mgr := sim.NewRoomManager(secret)
	defer mgr.ShutdownAll()
	api := httpapi.NewServer(mgr, secret, "*")
	ts := httptest.NewServer(api.Handler())
	defer ts.Close()

	// 1. 验证 WebGL / 小游戏 CORS OPTIONS 预检
	optReq, _ := http.NewRequest(http.MethodOptions, ts.URL+"/healthz", nil)
	optResp, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatalf("options request failed: %v", err)
	}
	_ = optResp.Body.Close()
	if optResp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for CORS preflight, got %d", optResp.StatusCode)
	}
	if optResp.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("missing CORS allow-origin header")
	}

	// 2. 平台服签名建房（带春节共享主题与房间词缀）
	createPayload, _ := json.Marshal(protocol.CreateSessionRequest{
		MatchID:          "match_coop_001",
		RoomID:           "room_coop_001",
		Mode:             "coop",
		MaxPlayers:       5,
		Affixes:          []string{"affix_festive_bounty", "affix_swift_wind"},
		RoomThemeID:      "theme_spring_golden_courtyard",
		SharedByPlayerID: "player_1",
		PlatformCallback: cbServer.URL,
	})
	createReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/internal/v1/sessions/create", bytes.NewReader(createPayload))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.Header.Set("X-Yifu-Signature", ticket.SignBody(createPayload, secret))
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil || createResp.StatusCode != http.StatusOK {
		t.Fatalf("create session failed: err=%v resp=%v", err, createResp)
	}
	_ = createResp.Body.Close()

	// 3. 两名玩家通过 HMAC 票据连入实时战斗服
	tok1, _ := ticket.Sign(ticket.BattleClaims{
		MatchID: "match_coop_001", RoomID: "room_coop_001", PlayerID: "player_1", Nickname: "赤焰符师1",
		HeroID: "hero_huofu", SkinID: "skin_huofu_caishen_robe", EquippedVfxID: "vfx_talisman_golden_ingot",
		RoomThemeID: "theme_spring_golden_courtyard",
		SharedByPlayerID: "player_1", CombatBonus: 0, IssuedAtUnix: time.Now().Unix(), ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
	}, secret)
	tok2, _ := ticket.Sign(ticket.BattleClaims{
		MatchID: "match_coop_001", RoomID: "room_coop_001", PlayerID: "player_2", Nickname: "玉衡剑侠2",
		HeroID: "hero_jianxia", EquippedVfxID: "vfx_sword_peach_blossom", RoomThemeID: "theme_spring_golden_courtyard",
		SharedByPlayerID: "player_1", CombatBonus: 0, IssuedAtUnix: time.Now().Unix(), ExpiresAtUnix: time.Now().Add(time.Hour).Unix(),
	}, secret)

	ws1 := dialTestWS(t, ts.URL+"/ws/battle?roomId=room_coop_001&playerId=player_1&ticket="+tok1)
	defer ws1.Close()
	w1 := ws1.ReadEnvelope(t, 3*time.Second)
	if w1.Type != "welcome" || w1.ReconnectToken == "" {
		t.Fatalf("expected welcome with reconnectToken, got %+v", w1)
	}
	if w1.Snapshot == nil || w1.Snapshot.TeamThemeCombatBonus != 0 || w1.Snapshot.RoomThemeID != "theme_spring_golden_courtyard" {
		t.Fatalf("unexpected shared theme snapshot: %+v", w1.Snapshot)
	}
	if len(w1.Snapshot.Players) != 1 || len(w1.Snapshot.Players[0].ActiveAbilities) == 0 || w1.Snapshot.Players[0].UltimateTitle == "" {
		t.Fatalf("expected starter activeAbilities and ultimate metadata in welcome snapshot: %+v", w1.Snapshot.Players)
	}

	ws2 := dialTestWS(t, ts.URL+"/ws/battle?roomId=room_coop_001&playerId=player_2&ticket="+tok2)
	defer ws2.Close()
	w2 := ws2.ReadEnvelope(t, 3*time.Second)
	if w2.Type != "welcome" || len(w2.Snapshot.Players) != 2 {
		t.Fatalf("expected 2 players in co-op room, got %+v", w2)
	}

	// 4. 玩家 1 发送移动指令 + 本命符法大招 + 联机表情，验证多人快照同步、特效皮肤透传与断线重连
	ws1.SendJSON(t, protocol.ClientMessage{Type: "input", Seq: 1, MoveX: 1, MoveY: 0})
	ws1.SendJSON(t, protocol.ClientMessage{Type: "cast_ultimate", Seq: 2})
	ws1.SendJSON(t, protocol.ClientMessage{Type: "emote", Seq: 3, EmoteID: "emote_spring_lantern"})

	// 核验玩家 1 装备的「金元宝祥云」特效皮肤实时体现在弹幕快照中
	seenVfxProj := false
	for i := 0; i < 6; i++ {
		env := ws2.ReadEnvelope(t, 3*time.Second)
		if env.Snapshot != nil {
			for _, pr := range env.Snapshot.Projectiles {
				if pr.OwnerID == "player_1" && pr.SpriteID == "vfx_proj_golden_ingot" && pr.VfxSkinID == "vfx_talisman_golden_ingot" {
					seenVfxProj = true
					break
				}
			}
		}
		if seenVfxProj {
			break
		}
	}
	if !seenVfxProj {
		t.Fatalf("expected teammate snapshot to display player_1 equipped golden ingot VFX projectile")
	}

	// 断线后使用 ReconnectToken 重连
	ws1.Close()
	ws1Re := dialTestWS(t, ts.URL+"/ws/battle?roomId=room_coop_001&playerId=player_1&ticket="+w1.ReconnectToken)
	defer ws1Re.Close()
	w1Re := ws1Re.ReadEnvelope(t, 3*time.Second)
	if w1Re.Type != "welcome" || w1Re.PlayerID != "player_1" {
		t.Fatalf("reconnect welcome failed: %+v", w1Re)
	}

	// 5. 触发“随时停”优雅收官结算，验证广播结算包 + 平台服 HMAC 签名回调
	ws1Re.SendJSON(t, protocol.ClientMessage{Type: "extract_now", Seq: 3})

	select {
	case <-settledCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for platform settlement callback")
	}

	settledMu.Lock()
	defer settledMu.Unlock()
	if settledSummary.MatchID != "match_coop_001" || settledSummary.Result != "extracted" || len(settledSummary.Players) != 2 {
		t.Fatalf("unexpected settlement callback payload: %+v", settledSummary)
	}
	for _, row := range settledSummary.Players {
		if row.PassXpEarned <= 0 {
			t.Fatalf("expected positive passXpEarned even on graceful extract, got %+v", row)
		}
	}
}
