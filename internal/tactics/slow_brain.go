package tactics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// 支持的宏观战术指令（严禁触碰帧级微操，仅指导 15~18 秒内宏观方针）。
const (
	DirectivePressAll      = "press_all"
	DirectiveHuntRescuer   = "hunt_rescuer"
	DirectiveAllInBurst    = "all_in_burst"
	DirectiveFlankSurround = "flank_surround"
	DirectiveKiteAttrition = "kite_attrition"
	DirectiveBaitedFeint   = "baited_feint"
)

var validDirectives = map[string]bool{
	DirectivePressAll:      true,
	DirectiveHuntRescuer:   true,
	DirectiveAllInBurst:    true,
	DirectiveFlankSurround: true,
	DirectiveKiteAttrition: true,
	DirectiveBaitedFeint:   true,
}

var (
	thinkTagRe = regexp.MustCompile(`(?is)<think>.*?</think>`)
	fenceRe    = regexp.MustCompile("(?is)```(?:json)?\\s*(.*?)\\s*```")
)

type ProviderConfig struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	BaseURL           string   `json:"baseUrl"`
	APIKeyEnv         string   `json:"apiKeyEnv"`
	NoKeyRequired     bool     `json:"noKeyRequired"`
	EnabledByEnv      string   `json:"enabledByEnv"`
	Model             string   `json:"model"` // "auto" 或具体免费模型 ID
	RequireFreeSuffix string   `json:"requireFreeSuffix"`
	AllowPatterns     []string `json:"allowPatterns"`
	PreferPatterns    []string `json:"preferPatterns"`
	DenyPatterns      []string `json:"denyPatterns"`
	TimeoutMs         int      `json:"timeoutMs"`
	CooldownSec       int      `json:"cooldownSec"`
	Priority          int      `json:"priority"`
}

type RegistryConfig struct {
	Version            int              `json:"version"`
	ModelRefreshSec    int              `json:"modelRefreshSec"`
	RemoteConfigURL    string           `json:"remoteConfigUrl"`
	RemoteRefreshSec   int              `json:"remoteRefreshSec"`
	MaxStaleLatencyMs  int              `json:"maxStaleLatencyMs"`
	DirectiveTTLMinSec int              `json:"directiveTtlMinSec"`
	DirectiveTTLMaxSec int              `json:"directiveTtlMaxSec"`
	Providers          []ProviderConfig `json:"providers"`
}

type PlayerBrief struct {
	PlayerID  string  `json:"playerId"`
	Nickname  string  `json:"nickname"`
	HpRatio   float32 `json:"hpRatio"`
	Downed    bool    `json:"downed"`
	Reviving  bool    `json:"reviving"`
	JustUlted bool    `json:"justUlted"`
}

type BattleBrief struct {
	Wave              int           `json:"wave"`
	ElapsedSec        float32       `json:"elapsedSec"`
	BossActorID       string        `json:"bossActorId"`
	BossName          string        `json:"bossName"`
	BossHpRatio       float32       `json:"bossHpRatio"`
	Personality       string        `json:"personality"`
	ActiveRevive      bool          `json:"activeRevive"`
	LowestHpPlayerID  string        `json:"lowestHpPlayerId"`
	LowestHpRatio     float32       `json:"lowestHpRatio"`
	AlivePlayerCount  int           `json:"alivePlayerCount"`
	EasterEggsEnabled bool          `json:"easterEggsEnabled"`
	Players           []PlayerBrief `json:"players"`
}

type MacroDirective struct {
	Directive     string    `json:"directive"`
	FocusPlayerID string    `json:"focusPlayerId"`
	Callout       string    `json:"callout"`
	TTLSec        float32   `json:"ttlSec"`
	Source        string    `json:"source"`
	IssuedAt      time.Time `json:"issuedAt"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

type providerRuntime struct {
	resolvedModel string
	modelLoadedAt time.Time
	cooldownUntil time.Time
}

// SlowBrain 异步宏观军师：按注册表级联调用最新最强免费大模型，支持文件 mtime 免重启热换、
// /v1/models 自动升级免费模型、429 冷却切换，以及零延迟本地启发式兜底。
type SlowBrain struct {
	configPath string
	httpClient *http.Client
	nowFn      func() time.Time
	envFn      func(string) string

	mu            sync.Mutex
	cfg           RegistryConfig
	lastModTime   time.Time
	lastRemoteAt  time.Time
	runtimeByProv map[string]*providerRuntime
}

func NewSlowBrain(configPath string) *SlowBrain {
	sb := &SlowBrain{
		configPath:    configPath,
		httpClient:    &http.Client{Timeout: 5 * time.Second},
		nowFn:         time.Now,
		envFn:         os.Getenv,
		runtimeByProv: make(map[string]*providerRuntime),
	}
	sb.reloadConfigLocked(true)
	return sb
}

func (s *SlowBrain) MaxStaleLatency() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	ms := s.cfg.MaxStaleLatencyMs
	if ms <= 0 {
		ms = 4500
	}
	return time.Duration(ms) * time.Millisecond
}

// ActiveConfigVersion 返回已加载注册表的版本号与源数量（便于运维监控与单测核验热重载）。
func (s *SlowBrain) ActiveConfigSummary() (version int, providerCount int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadConfigLocked(false)
	return s.cfg.Version, len(s.cfg.Providers)
}

func (s *SlowBrain) reloadConfigLocked(force bool) {
	if s.configPath != "" {
		if info, err := os.Stat(s.configPath); err == nil {
			if force || info.ModTime().After(s.lastModTime) {
				if raw, err := os.ReadFile(s.configPath); err == nil {
					var parsed RegistryConfig
					if json.Unmarshal(raw, &parsed) == nil && len(parsed.Providers) > 0 {
						s.applyConfigLocked(parsed)
						s.lastModTime = info.ModTime()
					}
				}
			}
		}
	}
	// 可选远端配置热拉取（无需重启即可同步最新免费源注册表）
	remoteURL := strings.TrimSpace(s.cfg.RemoteConfigURL)
	if remoteURL == "" {
		remoteURL = strings.TrimSpace(s.envFn("YIFU_FREE_LLM_REMOTE_CONFIG_URL"))
	}
	refreshSec := s.cfg.RemoteRefreshSec
	if refreshSec <= 0 {
		refreshSec = 600
	}
	now := s.nowFn()
	if remoteURL != "" && (s.lastRemoteAt.IsZero() || now.Sub(s.lastRemoteAt) >= time.Duration(refreshSec)*time.Second) {
		s.lastRemoteAt = now
		req, err := http.NewRequest(http.MethodGet, remoteURL, nil)
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			req = req.WithContext(ctx)
			resp, err := s.httpClient.Do(req)
			cancel()
			if err == nil && resp != nil {
				if resp.StatusCode == http.StatusOK {
					if raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 256*1024)); rerr == nil {
						var parsed RegistryConfig
						if json.Unmarshal(raw, &parsed) == nil && len(parsed.Providers) > 0 {
							s.applyConfigLocked(parsed)
						}
					}
				}
				_ = resp.Body.Close()
			}
		}
	}
}

func (s *SlowBrain) applyConfigLocked(parsed RegistryConfig) {
	if parsed.DirectiveTTLMinSec <= 0 {
		parsed.DirectiveTTLMinSec = 15
	}
	if parsed.DirectiveTTLMaxSec < parsed.DirectiveTTLMinSec {
		parsed.DirectiveTTLMaxSec = 18
	}
	if parsed.ModelRefreshSec <= 0 {
		parsed.ModelRefreshSec = 1800
	}
	if parsed.MaxStaleLatencyMs <= 0 {
		parsed.MaxStaleLatencyMs = 4500
	}
	sort.SliceStable(parsed.Providers, func(i, j int) bool {
		return parsed.Providers[i].Priority < parsed.Providers[j].Priority
	})
	s.cfg = parsed
	// 清空已缓存模型，确保改配后立刻生效
	for _, rt := range s.runtimeByProv {
		rt.resolvedModel = ""
		rt.modelLoadedAt = time.Time{}
	}
}

// Decide 执行一次宏观战术决策：按优先级级联可用免费大模型，未配置 Key 或全部限流/失败时 0 延迟回退本地启发式军师。
func (s *SlowBrain) Decide(ctx context.Context, brief BattleBrief) MacroDirective {
	s.mu.Lock()
	s.reloadConfigLocked(false)
	providers := append([]ProviderConfig(nil), s.cfg.Providers...)
	ttlMin := float32(s.cfg.DirectiveTTLMinSec)
	ttlMax := float32(s.cfg.DirectiveTTLMaxSec)
	refreshSec := s.cfg.ModelRefreshSec
	s.mu.Unlock()

	if ttlMin < 15 {
		ttlMin = 15
	}
	if ttlMax < ttlMin || ttlMax > 18 {
		ttlMax = 18
	}

	now := s.nowFn()
	for _, prov := range providers {
		apiKey, enabled := s.resolveProviderCreds(prov)
		if !enabled {
			continue
		}
		if s.isCoolingDown(prov.ID, now) {
			continue
		}
		modelID, err := s.resolveBestFreeModel(ctx, prov, apiKey, refreshSec, now)
		if err != nil || modelID == "" {
			s.markCooldown(prov, now)
			continue
		}
		dir, err := s.callProviderChat(ctx, prov, apiKey, modelID, brief, ttlMin, ttlMax, now)
		if err != nil {
			s.markCooldown(prov, now)
			continue
		}
		return dir
	}

	return HeuristicDirective(brief, now, ttlMin, ttlMax)
}

func (s *SlowBrain) resolveProviderCreds(prov ProviderConfig) (string, bool) {
	if prov.EnabledByEnv != "" {
		v := strings.TrimSpace(s.envFn(prov.EnabledByEnv))
		if !strings.EqualFold(v, "true") && v != "1" {
			return "", false
		}
	}
	if prov.NoKeyRequired {
		return "", true
	}
	if prov.APIKeyEnv == "" {
		return "", false
	}
	key := strings.TrimSpace(s.envFn(prov.APIKeyEnv))
	if key == "" {
		return "", false
	}
	return key, true
}

func (s *SlowBrain) isCoolingDown(provID string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rt, ok := s.runtimeByProv[provID]; ok && now.Before(rt.cooldownUntil) {
		return true
	}
	return false
}

func (s *SlowBrain) markCooldown(prov ProviderConfig, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rt, ok := s.runtimeByProv[prov.ID]
	if !ok {
		rt = &providerRuntime{}
		s.runtimeByProv[prov.ID] = rt
	}
	cd := prov.CooldownSec
	if cd <= 0 {
		cd = 60
	}
	rt.cooldownUntil = now.Add(time.Duration(cd) * time.Second)
}

func (s *SlowBrain) resolveBestFreeModel(ctx context.Context, prov ProviderConfig, apiKey string, refreshSec int, now time.Time) (string, error) {
	if prov.Model != "" && !strings.EqualFold(prov.Model, "auto") {
		if !IsModelAllowedFree(prov.Model, prov) {
			return "", fmt.Errorf("configured model %q violates free-only constraint", prov.Model)
		}
		return prov.Model, nil
	}

	s.mu.Lock()
	rt, ok := s.runtimeByProv[prov.ID]
	if ok && rt.resolvedModel != "" && now.Sub(rt.modelLoadedAt) < time.Duration(refreshSec)*time.Second {
		m := rt.resolvedModel
		s.mu.Unlock()
		return m, nil
	}
	s.mu.Unlock()

	timeout := time.Duration(prov.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 3200 * time.Millisecond
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	endpoint := strings.TrimRight(prov.BaseURL, "/") + "/models"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 400 {
		return "", fmt.Errorf("models endpoint status=%d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", err
	}
	var payload struct {
		Data []struct {
			ID      string `json:"id"`
			Created int64  `json:"created"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", err
	}
	type candidate struct {
		id      string
		created int64
		score   int
	}
	var cands []candidate
	for _, m := range payload.Data {
		if !IsModelAllowedFree(m.ID, prov) {
			continue
		}
		cands = append(cands, candidate{
			id:      m.ID,
			created: m.Created,
			score:   scoreModelPreference(m.ID, prov.PreferPatterns),
		})
	}
	if len(cands) == 0 {
		return "", errors.New("no eligible free models returned")
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		if cands[i].created != cands[j].created {
			return cands[i].created > cands[j].created
		}
		return cands[i].id > cands[j].id
	})
	picked := cands[0].id

	s.mu.Lock()
	if s.runtimeByProv[prov.ID] == nil {
		s.runtimeByProv[prov.ID] = &providerRuntime{}
	}
	s.runtimeByProv[prov.ID].resolvedModel = picked
	s.runtimeByProv[prov.ID].modelLoadedAt = now
	s.mu.Unlock()
	return picked, nil
}

// IsModelAllowedFree 严格校验模型是否符合免费源规则（如 OpenRouter 必须含 :free 后缀），杜绝误用收费模型。
func IsModelAllowedFree(modelID string, prov ProviderConfig) bool {
	id := strings.TrimSpace(modelID)
	if id == "" {
		return false
	}
	low := strings.ToLower(id)
	if prov.RequireFreeSuffix != "" && !strings.HasSuffix(low, strings.ToLower(prov.RequireFreeSuffix)) {
		return false
	}
	for _, deny := range prov.DenyPatterns {
		if deny != "" && strings.Contains(low, strings.ToLower(deny)) {
			return false
		}
	}
	if len(prov.AllowPatterns) > 0 {
		matched := false
		for _, allow := range prov.AllowPatterns {
			if allow != "" && strings.Contains(low, strings.ToLower(allow)) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

func scoreModelPreference(modelID string, prefer []string) int {
	low := strings.ToLower(modelID)
	for i, pat := range prefer {
		if pat != "" && strings.Contains(low, strings.ToLower(pat)) {
			return (len(prefer)-i)*100 + 10
		}
	}
	return 1
}

func (s *SlowBrain) callProviderChat(ctx context.Context, prov ProviderConfig, apiKey, modelID string, brief BattleBrief, ttlMin, ttlMax float32, now time.Time) (MacroDirective, error) {
	timeout := time.Duration(prov.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 3500 * time.Millisecond
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	briefJSON, _ := json.Marshal(brief)
	systemPrompt := `You are a Daoist-fantasy Boss macro strategist. Return ONLY strict JSON (no markdown, no explanation):
{"directive":"press_all|hunt_rescuer|all_in_burst|flank_surround|kite_attrition|baited_feint","focusPlayerId":"<playerId or empty>","callout":"<short witty Chinese line <=22 chars>","ttlSec":16}
Rules: never output frame micro commands; if activeRevive is true consider hunt_rescuer; if lowestHpRatio<0.4 consider all_in_burst; ttlSec must be 15..18.`

	reqBody, _ := json.Marshal(map[string]any{
		"model":       modelID,
		"temperature": 0.4,
		"max_tokens":  180,
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": string(briefJSON)},
		},
	})
	endpoint := strings.TrimRight(prov.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(reqBody))
	if err != nil {
		return MacroDirective{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return MacroDirective{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 400 {
		return MacroDirective{}, fmt.Errorf("chat completion status=%d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return MacroDirective{}, err
	}
	var completion struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &completion); err != nil || len(completion.Choices) == 0 {
		return MacroDirective{}, errors.New("empty chat completion")
	}

	cleaned := SanitizeLLMJSON(completion.Choices[0].Message.Content)
	var parsed struct {
		Directive     string  `json:"directive"`
		FocusPlayerID string  `json:"focusPlayerId"`
		Callout       string  `json:"callout"`
		TTLSec        float32 `json:"ttlSec"`
	}
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		return MacroDirective{}, fmt.Errorf("parse llm json: %w", err)
	}
	if !validDirectives[parsed.Directive] {
		return MacroDirective{}, fmt.Errorf("invalid directive: %q", parsed.Directive)
	}
	ttl := parsed.TTLSec
	if ttl < ttlMin {
		ttl = ttlMin
	}
	if ttl > ttlMax {
		ttl = ttlMax
	}
	callout := truncateRunes(strings.TrimSpace(parsed.Callout), 32)
	return MacroDirective{
		Directive:     parsed.Directive,
		FocusPlayerID: strings.TrimSpace(parsed.FocusPlayerID),
		Callout:       callout,
		TTLSec:        ttl,
		Source:        fmt.Sprintf("free_llm:%s/%s", prov.ID, modelID),
		IssuedAt:      now,
		ExpiresAt:     now.Add(time.Duration(ttl*1000) * time.Millisecond),
	}, nil
}

// SanitizeLLMJSON 自动剥离推理模型的 <think>...</think> 思考块与 Markdown ```json 围栏，提取最外层 JSON 对象。
func SanitizeLLMJSON(raw string) string {
	s := thinkTagRe.ReplaceAllString(raw, "")
	s = strings.TrimSpace(s)
	if m := fenceRe.FindStringSubmatch(s); len(m) >= 2 {
		s = strings.TrimSpace(m[1])
	}
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return strings.TrimSpace(s[start : end+1])
	}
	return s
}

// HeuristicDirective 0 延迟本地启发式军师：未配置免费大模型 Key 或全部源限流冷却时即时接管宏观方针。
func HeuristicDirective(brief BattleBrief, now time.Time, ttlMin, ttlMax float32) MacroDirective {
	ttl := (ttlMin + ttlMax) * 0.5
	if ttl < 15 || ttl > 18 {
		ttl = 16.0
	}
	dir := DirectivePressAll
	focus := brief.LowestHpPlayerID
	callout := "稳住阵脚，看本座慢慢拆解你们的走位！"

	switch {
	case brief.ActiveRevive:
		dir = DirectiveHuntRescuer
		callout = "正想拉人？先尝尝本座的断救压制！"
	case brief.LowestHpPlayerID != "" && brief.LowestHpRatio < 0.42:
		dir = DirectiveAllInBurst
		callout = "有人气血告急了，全军趁势收割！"
	case brief.Personality == "feint":
		dir = DirectiveBaitedFeint
		callout = "虚晃一枪，看谁先忍不住交位移！"
	case brief.Personality == "kite" || brief.BossHpRatio < 0.35:
		dir = DirectiveKiteAttrition
		callout = "硬拼吃亏，先拉开身位风筝消耗！"
	case brief.Personality == "flank" || brief.AlivePlayerCount >= 2:
		dir = DirectiveFlankSurround
		callout = "左右弧线包抄，别给他们留后路！"
	}
	if brief.EasterEggsEnabled && brief.Wave >= 3 && dir == DirectivePressAll {
		callout = "新春招财局也别大意，元宝可是会咬人的！"
	}

	return MacroDirective{
		Directive:     dir,
		FocusPlayerID: focus,
		Callout:       callout,
		TTLSec:        ttl,
		Source:        "heuristic",
		IssuedAt:      now,
		ExpiresAt:     now.Add(time.Duration(ttl*1000) * time.Millisecond),
	}
}

// ValidateDirectiveAgainstLive 异步回包「过时 & 战局突变拦截器」：
// 1. 延迟超时或 TTL 过期 -> 整包作废 (stale_ttl)
// 2. 救人已结束 -> 拦截 hunt_rescuer (revive_ended)
// 3. 残血已奶满 (>=65%) -> 拦截 all_in_burst (target_healed)
// 4. 集火目标中途倒地/离线 -> 自动改选当前存活最低血目标（若无存活玩家则拦截 no_alive_target）
func ValidateDirectiveAgainstLive(dir MacroDirective, live BattleBrief, now time.Time, maxLatency time.Duration) (MacroDirective, bool, string) {
	if !validDirectives[dir.Directive] {
		return MacroDirective{}, false, "invalid_directive"
	}
	if maxLatency <= 0 {
		maxLatency = 4500 * time.Millisecond
	}
	if !dir.IssuedAt.IsZero() && now.Sub(dir.IssuedAt) > maxLatency {
		return MacroDirective{}, false, "stale_ttl"
	}
	if !dir.ExpiresAt.IsZero() && now.After(dir.ExpiresAt) {
		return MacroDirective{}, false, "stale_ttl"
	}
	if live.AlivePlayerCount <= 0 {
		return MacroDirective{}, false, "no_alive_target"
	}
	if dir.Directive == DirectiveHuntRescuer && !live.ActiveRevive {
		return MacroDirective{}, false, "revive_ended"
	}
	if dir.Directive == DirectiveAllInBurst && live.LowestHpRatio >= 0.65 {
		return MacroDirective{}, false, "target_healed"
	}

	out := dir
	if out.FocusPlayerID != "" {
		aliveTarget := false
		for _, p := range live.Players {
			if p.PlayerID == out.FocusPlayerID && !p.Downed {
				aliveTarget = true
				break
			}
		}
		if !aliveTarget {
			if live.LowestHpPlayerID != "" {
				out.FocusPlayerID = live.LowestHpPlayerID
			} else {
				out.FocusPlayerID = ""
			}
			return out, true, "retargeted_alive"
		}
	}
	return out, true, "accepted"
}

func DirectiveLabelCN(directive string) string {
	switch directive {
	case DirectiveHuntRescuer:
		return "断救围猎"
	case DirectiveAllInBurst:
		return "残血集火"
	case DirectiveFlankSurround:
		return "弧线包抄"
	case DirectiveKiteAttrition:
		return "拉扯风筝"
	case DirectiveBaitedFeint:
		return "虚晃诱招"
	default:
		return "全线施压"
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
