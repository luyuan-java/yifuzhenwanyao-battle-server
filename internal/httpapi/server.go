package httpapi

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/protocol"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/sim"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ticket"
	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/ws"
)

type Server struct {
	manager      *sim.RoomManager
	sharedSecret string
	corsOrigin   string
	limiter      *GuardLimiter
	maxWSMsgSize int
}

func NewServer(manager *sim.RoomManager, sharedSecret string, corsOrigin string) *Server {
	if corsOrigin == "" {
		corsOrigin = "*"
	}
	return &Server{
		manager:      manager,
		sharedSecret: sharedSecret,
		corsOrigin:   corsOrigin,
		limiter:      NewGuardLimiterFromEnv(),
		maxWSMsgSize: envInt("YIFU_WS_MAX_MSG_BYTES", 16<<10),
	}
}

func (s *Server) SetGuardLimiter(limiter *GuardLimiter) {
	s.limiter = limiter
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/internal/v1/sessions/create", s.handleCreateSession)
	mux.HandleFunc("/api/v1/sessions/", s.handleSessionStatus)
	mux.HandleFunc("/ws/battle", s.handleBattleWS)
	return s.withCORS(s.withRateLimit(mux))
}

func (s *Server) withRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if s.limiter != nil && !s.limiter.Allow("ip:"+clientIP(r), time.Now()) {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// withCORS 为 WebGL / 微信小游戏 / 抖音小游戏 / Poki / Discord 等浏览器宿主放行跨域预检。
func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", s.corsOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Platform-Id, X-Client-Version, X-Request-Id, X-Yifu-Signature")
		w.Header().Set("Access-Control-Max-Age", "86400")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, protocol.HealthResponse{
		Ok:           true,
		Service:      "yifuzhenwanyao-battle-server",
		ActiveRooms:  s.manager.ActiveCount(),
		ServerTimeMs: time.Now().UnixMilli(),
	})
}

func (s *Server) handleCreateSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read body")
		return
	}
	sig := r.Header.Get("X-Yifu-Signature")
	if sig == "" || !ticket.VerifyBody(body, sig, s.sharedSecret) {
		writeError(w, http.StatusUnauthorized, "invalid internal signature")
		return
	}
	var req protocol.CreateSessionRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json payload")
		return
	}
	_, resp := s.manager.CreateSession(req)
	log.Printf("battle session created room=%s match=%s mode=%s theme=%s", resp.RoomID, resp.MatchID, resp.Mode, resp.RoomThemeID)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleSessionStatus(w http.ResponseWriter, r *http.Request) {
	roomID := strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/")
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		writeError(w, http.StatusBadRequest, "missing roomId")
		return
	}
	room, ok := s.manager.Get(roomID)
	if !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	writeJSON(w, http.StatusOK, room.Status())
}

func (s *Server) handleBattleWS(w http.ResponseWriter, r *http.Request) {
	tok := r.URL.Query().Get("ticket")
	if tok == "" {
		writeError(w, http.StatusUnauthorized, "missing battle ticket")
		return
	}
	claims, err := ticket.Verify(tok, s.sharedSecret, time.Now())
	if err != nil {
		writeError(w, http.StatusUnauthorized, err.Error())
		return
	}
	if qRoom := r.URL.Query().Get("roomId"); qRoom != "" && qRoom != claims.RoomID {
		writeError(w, http.StatusForbidden, "roomId mismatch")
		return
	}
	if qPlayer := r.URL.Query().Get("playerId"); qPlayer != "" && qPlayer != claims.PlayerID {
		writeError(w, http.StatusForbidden, "playerId mismatch")
		return
	}

	ip := clientIP(r)
	if s.limiter != nil {
		if !s.limiter.Allow("acct:"+claims.PlayerID, time.Now()) {
			w.Header().Set("Retry-After", "1")
			writeError(w, http.StatusTooManyRequests, "account rate limit exceeded")
			return
		}
		if !s.limiter.AcquireWS(ip) {
			writeError(w, http.StatusTooManyRequests, "too many concurrent websocket connections from ip")
			return
		}
	}

	conn, err := ws.Upgrade(w, r)
	if err != nil {
		if s.limiter != nil {
			s.limiter.ReleaseWS(ip)
		}
		log.Printf("websocket upgrade failed player=%s err=%v", claims.PlayerID, err)
		return
	}
	conn.SetMaxMessageBytes(s.maxWSMsgSize)
	room := s.manager.GetOrCreateFromTicket(claims)
	log.Printf("{\"audit\":\"battle_ws_join\",\"roomId\":%q,\"playerId\":%q,\"heroId\":%q,\"ip\":%q,\"reconnect\":%v}", claims.RoomID, claims.PlayerID, claims.HeroID, ip, claims.IsReconnect)
	room.AttachClientWithCleanup(claims, conn, func() {
		if s.limiter != nil {
			s.limiter.ReleaseWS(ip)
		}
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"ok": false, "errorMessage": msg})
}
