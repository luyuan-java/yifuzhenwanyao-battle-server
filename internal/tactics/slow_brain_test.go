package tactics

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAutoFreeModelSelectionGuardSanitizeAndFailover(t *testing.T) {
	var prov1Calls atomic.Int32
	// Provider 1 returns 429 on chat to force cooldown + failover to Provider 2
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prov1Calls.Add(1)
		if strings.HasSuffix(r.URL.Path, "/models") {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv1.Close()

	// Provider 2 enforces ":free" suffix, returns both paid and free models, and wraps JSON in <think> + ```json
	var pickedModel string
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/models") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": "openai/gpt-5-paid", "created": 9999999},                  // must be rejected (no :free)
					{"id": "mistral/mistral-7b:free", "created": 1000},               // lower priority
					{"id": "deepseek/deepseek-r1-0528:free", "created": 2000},        // preferred strongest free
					{"id": "meta-llama/llama-4-scout:free", "created": 1800},         // second priority
				},
			})
			return
		}
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		pickedModel = body.Model
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{
					"message": map[string]string{
						"content": "<think>The healer is reviving, punish them now.</think>\n```json\n{\"directive\":\"hunt_rescuer\",\"focusPlayerId\":\"p1\",\"callout\":\"想救人？问过本座再说！\",\"ttlSec\":25}\n```",
					},
				},
			},
		})
	}))
	defer srv2.Close()

	tmpDir := t.TempDir()
	cfgPath := filepath.Join(tmpDir, "free_llm_providers.json")
	cfg := RegistryConfig{
		Version:            1,
		ModelRefreshSec:    1800,
		MaxStaleLatencyMs:  4500,
		DirectiveTTLMinSec: 15,
		DirectiveTTLMaxSec: 18,
		Providers: []ProviderConfig{
			{ID: "prov_429", BaseURL: srv1.URL, APIKeyEnv: "TEST_KEY_1", Model: "auto", TimeoutMs: 1500, CooldownSec: 120, Priority: 1},
			{ID: "openrouter_free", BaseURL: srv2.URL, APIKeyEnv: "TEST_KEY_2", Model: "auto", RequireFreeSuffix: ":free", PreferPatterns: []string{"deepseek-r1", "llama-4"}, TimeoutMs: 2000, CooldownSec: 60, Priority: 2},
		},
	}
	raw, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	sb := NewSlowBrain(cfgPath)
	sb.envFn = func(k string) string {
		if k == "TEST_KEY_1" || k == "TEST_KEY_2" {
			return "dummy-test-token"
		}
		return ""
	}

	brief := BattleBrief{
		Wave:             5,
		BossName:         "玄坛石尊",
		BossHpRatio:      0.6,
		ActiveRevive:     true,
		AlivePlayerCount: 2,
		LowestHpPlayerID: "p1",
		LowestHpRatio:    0.5,
	}
	dir := sb.Decide(context.Background(), brief)
	if pickedModel != "deepseek/deepseek-r1-0528:free" {
		t.Fatalf("expected auto free model deepseek/deepseek-r1-0528:free, got %q", pickedModel)
	}
	if dir.Directive != DirectiveHuntRescuer || dir.FocusPlayerID != "p1" {
		t.Fatalf("unexpected directive: %+v", dir)
	}
	if dir.TTLSec != 18 {
		t.Fatalf("expected TTL clamped to 18s, got %.1f", dir.TTLSec)
	}
	if !strings.Contains(dir.Source, "free_llm:openrouter_free/deepseek/deepseek-r1-0528:free") {
		t.Fatalf("unexpected source: %s", dir.Source)
	}

	// Second call must skip prov_429 because it is in cooldown
	beforeCalls := prov1Calls.Load()
	_ = sb.Decide(context.Background(), brief)
	if prov1Calls.Load() != beforeCalls {
		t.Fatalf("expected cooling-down provider to be skipped, calls before=%d after=%d", beforeCalls, prov1Calls.Load())
	}

	// Zero-restart mtime hot reload: update config to version 2 with new model preference
	cfg.Version = 2
	cfg.Providers[1].PreferPatterns = []string{"llama-4", "deepseek-r1"}
	raw2, _ := json.Marshal(cfg)
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(cfgPath, raw2, 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(cfgPath, future, future)

	ver, count := sb.ActiveConfigSummary()
	if ver != 2 || count != 2 {
		t.Fatalf("expected hot-reloaded version 2, got ver=%d count=%d", ver, count)
	}
	_ = sb.Decide(context.Background(), brief)
	if pickedModel != "meta-llama/llama-4-scout:free" {
		t.Fatalf("expected hot-reloaded model preference meta-llama/llama-4-scout:free, got %q", pickedModel)
	}
}

func TestPaidModelBlockedAndHeuristicFallback(t *testing.T) {
	prov := ProviderConfig{
		ID:                "openrouter_free",
		RequireFreeSuffix: ":free",
		DenyPatterns:      []string{"whisper"},
	}
	if IsModelAllowedFree("anthropic/claude-opus-4", prov) {
		t.Fatalf("paid model without :free suffix must be rejected")
	}
	if !IsModelAllowedFree("qwen/qwen3-235b:free", prov) {
		t.Fatalf("valid :free model should be allowed")
	}

	// No keys configured -> 0-latency local heuristic fallback
	sb := NewSlowBrain(filepath.Join("..", "..", "config", "free_llm_providers.json"))
	sb.envFn = func(string) string { return "" }
	dir := sb.Decide(context.Background(), BattleBrief{
		Wave:             4,
		BossName:         "金甲招财蟾王",
		BossHpRatio:      0.7,
		LowestHpPlayerID: "p2",
		LowestHpRatio:    0.31,
		AlivePlayerCount: 2,
	})
	if dir.Source != "heuristic" || dir.Directive != DirectiveAllInBurst || dir.TTLSec < 15 || dir.TTLSec > 18 {
		t.Fatalf("expected heuristic all_in_burst fallback, got %+v", dir)
	}
}

func TestStaleAndBattlefieldMutationInterceptor(t *testing.T) {
	now := time.Now()
	live := BattleBrief{
		ActiveRevive:     false,
		AlivePlayerCount: 2,
		LowestHpPlayerID: "p2",
		LowestHpRatio:    0.80,
		Players: []PlayerBrief{
			{PlayerID: "p1", HpRatio: 0.0, Downed: true},
			{PlayerID: "p2", HpRatio: 0.80, Downed: false},
			{PlayerID: "p3", HpRatio: 0.90, Downed: false},
		},
	}

	// 1. Stale latency rejected
	staleDir := MacroDirective{
		Directive: DirectivePressAll,
		IssuedAt:  now.Add(-6 * time.Second),
		ExpiresAt: now.Add(10 * time.Second),
	}
	if _, ok, reason := ValidateDirectiveAgainstLive(staleDir, live, now, 4500*time.Millisecond); ok || reason != "stale_ttl" {
		t.Fatalf("expected stale_ttl rejection, got ok=%v reason=%s", ok, reason)
	}

	// 2. Revive ended intercepts hunt_rescuer
	revDir := MacroDirective{
		Directive: DirectiveHuntRescuer,
		IssuedAt:  now.Add(-500 * time.Millisecond),
		ExpiresAt: now.Add(16 * time.Second),
	}
	if _, ok, reason := ValidateDirectiveAgainstLive(revDir, live, now, 4500*time.Millisecond); ok || reason != "revive_ended" {
		t.Fatalf("expected revive_ended interception, got ok=%v reason=%s", ok, reason)
	}

	// 3. Target healed intercepts all_in_burst
	burstDir := MacroDirective{
		Directive:     DirectiveAllInBurst,
		FocusPlayerID: "p2",
		IssuedAt:      now.Add(-500 * time.Millisecond),
		ExpiresAt:     now.Add(16 * time.Second),
	}
	if _, ok, reason := ValidateDirectiveAgainstLive(burstDir, live, now, 4500*time.Millisecond); ok || reason != "target_healed" {
		t.Fatalf("expected target_healed interception, got ok=%v reason=%s", ok, reason)
	}

	// 4. Downed focus target automatically retargeted to alive player
	flankDir := MacroDirective{
		Directive:     DirectiveFlankSurround,
		FocusPlayerID: "p1", // downed!
		IssuedAt:      now.Add(-300 * time.Millisecond),
		ExpiresAt:     now.Add(16 * time.Second),
	}
	adj, ok, reason := ValidateDirectiveAgainstLive(flankDir, live, now, 4500*time.Millisecond)
	if !ok || reason != "retargeted_alive" || adj.FocusPlayerID != "p2" {
		t.Fatalf("expected retargeted_alive -> p2, got ok=%v reason=%s focus=%s", ok, reason, adj.FocusPlayerID)
	}
}
