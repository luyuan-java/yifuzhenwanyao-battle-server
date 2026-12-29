package sim

import (
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/tactics"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
)

// RoomManager 负责创建、索引并回收独立的 BattleRoom Actor 实例。
type RoomManager struct {
	mu           sync.RWMutex
	rooms        map[string]*BattleRoom
	sharedSecret string
	slowBrain    *tactics.SlowBrain
}

func NewRoomManager(sharedSecret string) *RoomManager {
	cfgPath := os.Getenv("YIFU_FREE_LLM_CONFIG")
	if cfgPath == "" {
		cfgPath = "config/free_llm_providers.json"
	}
	return &RoomManager{
		rooms:        make(map[string]*BattleRoom),
		sharedSecret: sharedSecret,
		slowBrain:    tactics.NewSlowBrain(cfgPath),
	}
}

func (m *RoomManager) SetSlowBrain(sb *tactics.SlowBrain) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.slowBrain = sb
}

func (m *RoomManager) CreateSession(req protocol.CreateSessionRequest) (*BattleRoom, protocol.CreateSessionResponse) {
	if req.RoomID == "" {
		req.RoomID = fmt.Sprintf("room_%d", time.Now().UnixNano())
	}
	if req.MatchID == "" {
		req.MatchID = fmt.Sprintf("match_%d", time.Now().UnixNano())
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	if existing, ok := m.rooms[req.RoomID]; ok {
		st := existing.Status()
		if !st.Settled {
			return existing, protocol.CreateSessionResponse{
				Ok:          true,
				MatchID:     st.MatchID,
				RoomID:      st.RoomID,
				WsPath:      "/ws/battle",
				Mode:        req.Mode,
				Affixes:     st.Affixes,
				RoomThemeID: st.RoomThemeID,
				CombatBonus: 0,
			}
		}
	}

	room := NewBattleRoomWithSlowBrain(req, m.sharedSecret, m.slowBrain, func(roomID string) {
		// 结算完成后延迟清理，留出查询与断线回看窗口
		time.AfterFunc(2*time.Minute, func() {
			m.mu.Lock()
			if cur, ok := m.rooms[roomID]; ok {
				if cur.Status().Settled {
					delete(m.rooms, roomID)
				}
			}
			m.mu.Unlock()
		})
	})
	m.rooms[req.RoomID] = room
	return room, protocol.CreateSessionResponse{
		Ok:          true,
		MatchID:     req.MatchID,
		RoomID:      req.RoomID,
		WsPath:      "/ws/battle",
		Mode:        room.mode,
		Affixes:     append([]string(nil), room.affixes...),
		RoomThemeID: room.roomThemeID,
		CombatBonus: 0,
	}
}

// GetOrCreateFromTicket 允许单人秒开或平台服签发直连票据后直接落入对应房间。
func (m *RoomManager) GetOrCreateFromTicket(claims ticket.BattleClaims) *BattleRoom {
	m.mu.RLock()
	room, ok := m.rooms[claims.RoomID]
	m.mu.RUnlock()
	if ok {
		return room
	}
	room, _ = m.CreateSession(protocol.CreateSessionRequest{
		MatchID:          claims.MatchID,
		RoomID:           claims.RoomID,
		Mode:             "coop",
		MaxPlayers:       5,
		Affixes:          claims.Affixes,
		RoomThemeID:      claims.RoomThemeID,
		SharedByPlayerID: claims.SharedByPlayerID,
	})
	return room
}

func (m *RoomManager) Get(roomID string) (*BattleRoom, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.rooms[roomID]
	return r, ok
}

func (m *RoomManager) ActiveCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.rooms)
}

func (m *RoomManager) ShutdownAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rooms {
		r.Stop()
	}
}
