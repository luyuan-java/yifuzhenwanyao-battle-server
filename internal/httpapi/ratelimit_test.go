package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/luyuan-java/yifuzhenwanyao-battle-server/internal/sim"
)

func TestBattleServerRateLimitAndWSConnectionCap(t *testing.T) {
	mgr := sim.NewRoomManager("test-secret")
	defer mgr.ShutdownAll()

	srv := NewServer(mgr, "test-secret", "*")
	lim := NewGuardLimiter(1, 2, 2)
	srv.SetGuardLimiter(lim)

	// Token bucket: burst 2 passes, 3rd hits 429
	h := srv.Handler()
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/nonexistent", nil)
		req.RemoteAddr = "10.0.0.9:12345"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Fatalf("expected 404 before rate limit, got %d", w.Code)
		}
	}
	req3 := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/nonexistent", nil)
	req3.RemoteAddr = "10.0.0.9:12345"
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, req3)
	if w3.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after burst exceeded, got %d", w3.Code)
	}

	// Per-IP concurrent WebSocket cap = 2
	if !lim.AcquireWS("10.0.0.9") || !lim.AcquireWS("10.0.0.9") {
		t.Fatalf("expected first two WS acquires to succeed")
	}
	if lim.AcquireWS("10.0.0.9") {
		t.Fatalf("expected third concurrent WS acquire to be rejected")
	}
	lim.ReleaseWS("10.0.0.9")
	if !lim.AcquireWS("10.0.0.9") {
		t.Fatalf("expected WS acquire to succeed after release")
	}
	_ = time.Now()
}
