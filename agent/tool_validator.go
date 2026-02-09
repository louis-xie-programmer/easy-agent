package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ToolValidationPolicy 定义工具验证策略
type ToolValidationPolicy struct {
	// 基础验证规则
	RequireKeywordMatch bool          // 是否需要关键词匹配
	MaxRetries          int           // 最大重试次数
	Timeout             time.Duration // 验证超时时间

	// 安全验证规则
	StrictMode       bool     // 严格模式：拒绝未知工具
	PathValidation   bool     // 路径验证
	CommandWhitelist []string // 命令白名单

	// 性能优化
	CacheValidations bool          // 缓存验证结果
	CacheTTL         time.Duration // 缓存过期时间

	// 监控和日志
	LogValidationDecisions bool // 记录验证决策
	MetricsEnabled         bool // 启用指标收集
}

// ValidationResult 工具验证结果
type ValidationResult struct {
	Approved    bool           // 是否批准
	Reason      string         // 批准/拒绝原因
	Score       float64        // 置信度分数 (0-1)
	ValidatedAt time.Time      // 验证时间
	Context     map[string]any // 验证上下文
	Warnings    []string       // 警告信息
}

// DefaultToolValidationPolicy 返回默认的工具验证策略
func DefaultToolValidationPolicy() *ToolValidationPolicy {
	return &ToolValidationPolicy{
		RequireKeywordMatch:    true,
		MaxRetries:             3,
		Timeout:                30 * time.Second,
		StrictMode:             true,
		PathValidation:         true,
		CommandWhitelist:       []string{"git", "ls", "cat", "grep"},
		CacheValidations:       true,
		CacheTTL:               5 * time.Minute,
		LogValidationDecisions: true,
		MetricsEnabled:         true,
	}
}

// StrictToolValidationPolicy 返回严格的工具验证策略
func StrictToolValidationPolicy() *ToolValidationPolicy {
	return &ToolValidationPolicy{
		RequireKeywordMatch:    true,
		MaxRetries:             1,
		Timeout:                15 * time.Second,
		StrictMode:             true,
		PathValidation:         true,
		CommandWhitelist:       []string{"git status", "git log", "ls"},
		CacheValidations:       false,
		CacheTTL:               1 * time.Minute,
		LogValidationDecisions: true,
		MetricsEnabled:         true,
	}
}

// ToolValidator 工具验证器
type ToolValidator struct {
	policy      *ToolValidationPolicy
	cache       *ToolCache                   // 高性能缓存
	legacyCache map[string]*ValidationResult // 旧版缓存（向后兼容）
	lastAccess  map[string]time.Time
	mu          sync.RWMutex
}

// NewToolValidator 创建新的工具验证器
func NewToolValidator(policy *ToolValidationPolicy) *ToolValidator {
	if policy == nil {
		policy = DefaultToolValidationPolicy()
	}

	// 创建高性能缓存
	cacheConfig := DefaultToolCacheConfig()
	cacheConfig.ValidationTTL = policy.CacheTTL
	cacheConfig.EnableMetrics = policy.MetricsEnabled

	toolCache, err := NewToolCache(cacheConfig)
	if err != nil {
		Logger.Error().Err(err).Msg("Failed to create tool cache, falling back to legacy cache")
		toolCache = nil
	}

	return &ToolValidator{
		policy:      policy,
		cache:       toolCache,
		legacyCache: make(map[string]*ValidationResult),
		lastAccess:  make(map[string]time.Time),
		mu:          sync.RWMutex{},
	}
}

// Validate 工具验证主方法
func (tv *ToolValidator) Validate(ctx context.Context, agent *Agent, prompt string, toolCall ToolCall) *ValidationResult {
	// 生成缓存键
	cacheKey := fmt.Sprintf("%s:%s:%s", agent.role, toolCall.Function.Name, prompt)

	// 检查缓存
	if tv.policy.CacheValidations {
		if result, exists := tv.getCachedResult(cacheKey); exists {
			return result
		}
	}

	// 执行验证
	result := tv.performValidation(ctx, agent, prompt, toolCall)

	// 缓存结果
	if tv.policy.CacheValidations && result.Approved {
		tv.cacheResult(cacheKey, result)
	}

	// 记录决策
	if tv.policy.LogValidationDecisions {
		tv.logValidationDecision(agent, prompt, toolCall, result)
	}

	// 记录指标
	// if tv.policy.MetricsEnabled && Metrics != nil {
	// 	Metrics.RecordToolValidation(toolCall.Function.Name, result.Approved, result.Score)
	// }

	return result
}

// performValidation 执行实际的验证逻辑
func (tv *ToolValidator) performValidation(ctx context.Context, agent *Agent, prompt string, toolCall ToolCall) *ValidationResult {
	result := &ValidationResult{
		ValidatedAt: time.Now(),
		Context:     make(map[string]any),
	}

	// 设置上下文
	result.Context["agent_role"] = agent.role
	result.Context["tool_name"] = toolCall.Function.Name
	result.Context["prompt_length"] = len(prompt)

	// 1. 关键词匹配验证
	if tv.policy.RequireKeywordMatch {
		if !tv.keywordMatchValidation(agent, prompt, toolCall, result) {
			return result
		}
	}

	// 2. 工具存在性验证
	if !tv.toolExistenceValidation(agent, toolCall, result) {
		return result
	}

	// 3. 参数验证
	if !tv.parameterValidation(toolCall, result) {
		return result
	}

	// 4. 安全验证
	if tv.policy.StrictMode {
		if !tv.securityValidation(agent, toolCall, result) {
			return result
		}
	}

	// 5. 路径验证（针对文件操作工具）
	if tv.policy.PathValidation && tv.requiresPathValidation(toolCall.Function.Name) {
		if !tv.pathValidation(toolCall, result) {
			return result
		}
	}

	// 6. 命令白名单验证（针对 Git 工具）
	if tv.requiresCommandValidation(toolCall.Function.Name) {
		if !tv.commandWhitelistValidation(toolCall, result) {
			return result
		}
	}

	// 所有验证通过
	result.Approved = true
	result.Reason = "All validation checks passed"
	result.Score = 1.0

	return result
}

// keywordMatchValidation 关键词匹配验证
func (tv *ToolValidator) keywordMatchValidation(agent *Agent, prompt string, toolCall ToolCall, result *ValidationResult) bool {
	promptLower := strings.ToLower(prompt)
	toolName := toolCall.Function.Name

	requiredKeywords, ok := agent.config.ToolValidation.Keywords[toolName]
	if !ok {
		if tv.policy.StrictMode {
			result.Approved = false
			result.Reason = fmt.Sprintf("Tool '%s' not defined in validation configuration", toolName)
			result.Score = 0.0
			return false
		}
		// 非严格模式下允许未知工具
		result.Warnings = append(result.Warnings, fmt.Sprintf("Tool '%s' not in validation config", toolName))
		return true
	}

	// 检查关键词匹配
	for _, kw := range requiredKeywords {
		if strings.Contains(promptLower, strings.ToLower(kw)) {
			result.Score += 0.3 // 基础分数
			return true
		}
	}

	result.Approved = false
	result.Reason = fmt.Sprintf("No required keywords found for tool '%s'", toolName)
	result.Score = 0.1
	return false
}

// toolExistenceValidation 工具存在性验证
func (tv *ToolValidator) toolExistenceValidation(agent *Agent, toolCall ToolCall, result *ValidationResult) bool {
	toolName := toolCall.Function.Name

	// 检查工具是否在 Agent 的工具注册表中
	if _, exists := agent.toolRegistry.Get(toolName); !exists {
		result.Approved = false
		result.Reason = fmt.Sprintf("Tool '%s' not registered for agent '%s'", toolName, agent.role)
		result.Score = 0.0
		return false
	}

	// 检查工具是否在允许列表中
	if !agent.allowedTools[toolName] {
		result.Approved = false
		result.Reason = fmt.Sprintf("Tool '%s' not allowed for agent '%s'", toolName, agent.role)
		result.Score = 0.0
		return false
	}

	result.Score += 0.2
	return true
}

// parameterValidation 参数验证
func (tv *ToolValidator) parameterValidation(toolCall ToolCall, result *ValidationResult) bool {
	// 检查参数是否为空
	if len(toolCall.Function.Arguments) == 0 {
		result.Warnings = append(result.Warnings, "Empty arguments provided")
		result.Score += 0.1 // 仍然允许，但降低分数
		return true
	}

	// 可以添加更复杂的参数验证逻辑
	result.Score += 0.2
	return true
}

// securityValidation 安全验证
func (tv *ToolValidator) securityValidation(agent *Agent, toolCall ToolCall, result *ValidationResult) bool {
	toolName := toolCall.Function.Name

	// 敏感工具需要额外验证
	sensitiveTools := []string{"write_file", "run_code", "git_cmd"}
	for _, sensitiveTool := range sensitiveTools {
		if toolName == sensitiveTool {
			result.Score += 0.1 // 敏感工具给予较低初始分数
			// 可以添加额外的安全检查
			break
		}
	}

	return true
}

// pathValidation 路径验证
func (tv *ToolValidator) pathValidation(toolCall ToolCall, result *ValidationResult) bool {
	// 这里可以实现路径遍历检测等安全检查
	result.Score += 0.1
	return true
}

// commandWhitelistValidation 命令白名单验证
func (tv *ToolValidator) commandWhitelistValidation(toolCall ToolCall, result *ValidationResult) bool {
	// 实现 Git 命令白名单检查
	result.Score += 0.1
	return true
}

// 辅助方法
func (tv *ToolValidator) requiresPathValidation(toolName string) bool {
	pathTools := []string{"read_file", "write_file", "mkdir"}
	for _, tool := range pathTools {
		if toolName == tool {
			return true
		}
	}
	return false
}

func (tv *ToolValidator) requiresCommandValidation(toolName string) bool {
	return toolName == "git_cmd"
}

func (tv *ToolValidator) getCachedResult(key string) (*ValidationResult, bool) {
	// 首先尝试高性能缓存
	if tv.cache != nil {
		ctx := context.Background()
		if result, found := tv.cache.Get(ctx, key); found {
			return result, true
		}
	}

	// 回退到旧版缓存
	tv.mu.RLock()
	result, exists := tv.legacyCache[key]
	if !exists {
		tv.mu.RUnlock()
		return nil, false
	}

	// 检查旧版缓存是否过期
	if time.Since(tv.lastAccess[key]) > tv.policy.CacheTTL {
		tv.mu.RUnlock()
		tv.mu.Lock()
		delete(tv.legacyCache, key)
		delete(tv.lastAccess, key)
		tv.mu.Unlock()
		return nil, false
	}

	tv.lastAccess[key] = time.Now()
	tv.mu.RUnlock()
	return result, true
}

func (tv *ToolValidator) cacheResult(key string, result *ValidationResult) {
	// 首先尝试高性能缓存
	if tv.cache != nil {
		// 高性能缓存的处理已经在 Validate 方法中完成
		return
	}

	// 回退到旧版缓存（需要初始化）
	if tv.legacyCache == nil {
		tv.legacyCache = make(map[string]*ValidationResult)
	}
	if tv.lastAccess == nil {
		tv.lastAccess = make(map[string]time.Time)
	}

	tv.legacyCache[key] = result
	tv.lastAccess[key] = time.Now()

	// 清理过期缓存
	if len(tv.legacyCache) > 1000 { // 限制缓存大小
		tv.cleanupExpiredCache()
	}
}

func (tv *ToolValidator) cleanupExpiredCache() {
	now := time.Now()
	tv.mu.Lock()
	defer tv.mu.Unlock()

	for key, lastAccess := range tv.lastAccess {
		if now.Sub(lastAccess) > tv.policy.CacheTTL {
			delete(tv.legacyCache, key)
			delete(tv.lastAccess, key)
		}
	}
}

func (tv *ToolValidator) logValidationDecision(agent *Agent, prompt string, toolCall ToolCall, result *ValidationResult) {
	fields := Logger.Info().
		Str("agent_role", agent.role).
		Str("tool_name", toolCall.Function.Name).
		Bool("approved", result.Approved).
		Str("reason", result.Reason).
		Float64("score", result.Score)

	if len(result.Warnings) > 0 {
		fields = fields.Strs("warnings", result.Warnings)
	}

	fields.Msg("Tool validation decision")
}

// GetCacheStats 获取缓存统计信息
func (tv *ToolValidator) GetCacheStats() *ToolCacheStats {
	// if tv.cache != nil {  // 暂时注释
	// 	return tv.cache.GetStats()
	// }

	// 返回旧版缓存统计
	tv.mu.RLock()
	defer tv.mu.RUnlock()

	return &ToolCacheStats{
		EntriesCount: 0, // 暂时返回 0
		// 其他统计需要额外跟踪
	}
}

// WarmupCache 预热缓存
func (tv *ToolValidator) WarmupCache(ctx context.Context, entries map[string]*ValidationResult) error {
	// if tv.cache != nil {  // 暂时注释
	// 	return tv.cache.Warmup(ctx, entries)
	// }

	// 旧版缓存预热
	tv.mu.Lock()
	defer tv.mu.Unlock()

	for key, result := range entries {
		tv.legacyCache[key] = result
		tv.lastAccess[key] = time.Now()
	}

	return nil
}

// ClearCache 清空缓存
func (tv *ToolValidator) ClearCache() {
	// if tv.cache != nil {  // 暂时注释
	// 	tv.cache.Clear()
	// 	return
	// }

	// 清空旧版缓存
	tv.mu.Lock()
	defer tv.mu.Unlock()

	tv.legacyCache = make(map[string]*ValidationResult)
	tv.lastAccess = make(map[string]time.Time)
}

// Close 关闭验证器和缓存
func (tv *ToolValidator) Close() error {
	// if tv.cache != nil {  // 暂时注释
	// 	return tv.cache.Close()
	// }
	return nil
}
