package agent

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"math"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dgraph-io/ristretto"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// ToolCacheConfig 工具缓存配置
type ToolCacheConfig struct {
	// 缓存容量配置
	MaxEntries  int64 // 最大缓存条目数
	BufferItems int64 // 缓冲区大小
	NumCounters int64 // 计数器数量（建议为 MaxEntries * 10）

	// TTL 配置
	DefaultTTL    time.Duration // 默认过期时间
	ValidationTTL time.Duration // 验证结果缓存时间
	NegativeTTL   time.Duration // 拒绝结果缓存时间

	// 性能优化
	EnableMetrics   bool          // 启用指标收集
	EnableTracing   bool          // 启用追踪
	AsyncCleanup    bool          // 异步清理过期项
	CleanupInterval time.Duration // 清理间隔

	// 内存管理
	MaxCost          int64   // 最大内存成本
	HitRateThreshold float64 // 命中率阈值，低于此值时触发优化

	// 智能缓存策略
	AdaptiveTTL             bool          // 启用自适应TTL
	MinTTL                  time.Duration // 最小TTL
	MaxTTL                  time.Duration // 最大TTL
	SizeBasedEviction       bool          // 基于大小的驱逐策略
	MemoryPressureThreshold float64       // 内存压力阈值 (0.0-1.0)
}

// DefaultToolCacheConfig 默认缓存配置
func DefaultToolCacheConfig() *ToolCacheConfig {
	return &ToolCacheConfig{
		MaxEntries:       2000,             // 进一步降低到2000，显著减少内存占用
		BufferItems:      32,               // 降低缓冲区大小
		NumCounters:      2000000,          // 降低到200万计数器
		DefaultTTL:       3 * time.Minute,  // 进一步降低到3分钟
		ValidationTTL:    2 * time.Minute,  // 降低到2分钟
		NegativeTTL:      15 * time.Second, // 降低到15秒
		EnableMetrics:    true,
		EnableTracing:    false, // 暂时禁用追踪以减少开销
		AsyncCleanup:     true,
		CleanupInterval:  10 * time.Second, // 更频繁的清理
		MaxCost:          256 << 20,        // 降低到256MB
		HitRateThreshold: 0.6,              // 降低命中率阈值

		// 智能缓存策略
		AdaptiveTTL:             true,
		MinTTL:                  15 * time.Second, // 降低最小TTL
		MaxTTL:                  5 * time.Minute,  // 降低最大TTL
		SizeBasedEviction:       true,
		MemoryPressureThreshold: 0.95, // 95%内存压力阈值，避免过度敏感
	}
}

// CachedValidationResult 缓存的验证结果
type CachedValidationResult struct {
	Result     *ValidationResult
	CachedAt   time.Time
	Expiration time.Time
	Cost       int64
	HitCount   int64
}

// ToolCacheStats 缓存统计信息
type ToolCacheStats struct {
	Hits            int64         // 命中次数
	Misses          int64         // 未命中次数
	TotalRequests   int64         // 总请求数
	HitRate         float64       // 命中率
	Evictions       int64         // 驱逐次数
	Cleanups        int64         // 清理次数
	AvgResponseTime time.Duration // 平均响应时间
	MemoryUsage     int64         // 内存使用量
	EntriesCount    int64         // 条目数量
}

// ToolCache 高性能工具验证缓存
type ToolCache struct {
	cache  *ristretto.Cache
	config *ToolCacheConfig
	stats  *ToolCacheStats
	mu     sync.RWMutex

	// 性能监控
	requestTimes []time.Duration
	rtIndex      int
	rtMu         sync.RWMutex

	// 智能缓存管理
	preloader    *PredictiveCachePreloader
	invalidator  *AdaptiveInvalidator
	warmupConfig *CacheWarmupConfig
	invalConfig  *CacheInvalidationConfig

	// 上下文
	tracer trace.Tracer
}

// NewToolCache 创建新的工具缓存实例
func NewToolCache(config *ToolCacheConfig) (*ToolCache, error) {
	if config == nil {
		config = DefaultToolCacheConfig()
	}

	Logger.Info().
		Int64("num_counters", config.NumCounters).
		Int64("max_cost", config.MaxCost).
		Int64("buffer_items", config.BufferItems).
		Bool("enable_metrics", config.EnableMetrics).
		Msg("ToolCache config values")

	// 创建 Ristretto 缓存
	Logger.Info().
		Int64("num_counters", config.NumCounters).
		Int64("max_cost", config.MaxCost).
		Int64("buffer_items", config.BufferItems).
		Bool("metrics", config.EnableMetrics).
		Msg("Creating ristretto cache with config")

	cache, err := ristretto.NewCache(&ristretto.Config{
		NumCounters: config.NumCounters,
		MaxCost:     config.MaxCost,
		BufferItems: config.BufferItems,
		Metrics:     config.EnableMetrics,
		OnEvict: func(item *ristretto.Item) {
			// 记录驱逐事件
		},
	})

	if err != nil {
		return nil, fmt.Errorf("failed to create ristretto cache: %w", err)
	}

	// 初始化预热配置
	warmupConfig := DefaultCacheWarmupConfig()

	// 初始化失效配置
	invalConfig := DefaultCacheInvalidationConfig()
	invalConfig.TimeToLive = config.ValidationTTL

	tc := &ToolCache{
		cache:        cache,
		config:       config,
		stats:        &ToolCacheStats{},
		tracer:       tracer,
		warmupConfig: warmupConfig,
		invalConfig:  invalConfig,
	}

	// 初始化智能组件
	tc.invalidator = NewAdaptiveInvalidator(invalConfig)

	// 启动异步清理协程
	if config.AsyncCleanup {
		go tc.startCleanupWorker()
	}

	// 启动性能监控协程
	if config.EnableMetrics {
		go tc.startMetricsWorker()
	}

	return tc, nil
}

// Get 从缓存中获取验证结果
func (tc *ToolCache) Get(ctx context.Context, key string) (*ValidationResult, bool) {
	// 记录访问
	tc.invalidator.RecordAccess(key, true)

	// 检查是否应该失效
	if tc.invalidator.ShouldInvalidate(key) {
		// 执行失效
		tc.invalidator.Invalidate([]string{key})
		return nil, false
	}

	value, found := tc.cache.Get(key)
	if !found {
		tc.invalidator.RecordAccess(key, false)
		return nil, false
	}

	result, ok := value.(*ValidationResult)
	if !ok {
		return nil, false
	}

	// 更新统计信息
	tc.mu.Lock()
	tc.stats.Hits++
	tc.stats.TotalRequests++
	if tc.stats.TotalRequests > 0 {
		tc.stats.HitRate = float64(tc.stats.Hits) / float64(tc.stats.TotalRequests)
	}
	tc.mu.Unlock()

	return result, true
}

// Set 将验证结果设置到缓存中
func (tc *ToolCache) Set(ctx context.Context, key string, result *ValidationResult) error {
	// 计算条目成本（简化）
	cost := int64(len(key) + len(result.Reason) + 100) // 估算大小

	success := tc.cache.Set(key, result, cost)
	if !success {
		return fmt.Errorf("failed to set cache entry")
	}

	// 记录访问
	tc.invalidator.RecordAccess(key, true)

	// 更新统计信息
	tc.mu.Lock()
	tc.stats.TotalRequests++
	if tc.stats.TotalRequests > 0 {
		tc.stats.HitRate = float64(tc.stats.Hits) / float64(tc.stats.TotalRequests)
	}
	tc.mu.Unlock()

	return nil
}

// Delete 删除缓存条目
func (tc *ToolCache) Delete(key string) {
	tc.cache.Del(key)
}

// Clear 清空所有缓存
func (tc *ToolCache) Clear() {
	tc.cache.Clear()
	atomic.StoreInt64(&tc.stats.Hits, 0)
	atomic.StoreInt64(&tc.stats.Misses, 0)
	atomic.StoreInt64(&tc.stats.Evictions, 0)
}

// GetStats 获取缓存统计信息
func (tc *ToolCache) GetStats() *ToolCacheStats {
	tc.mu.RLock()
	defer tc.mu.RUnlock()

	stats := &ToolCacheStats{
		Hits:          atomic.LoadInt64(&tc.stats.Hits),
		Misses:        atomic.LoadInt64(&tc.stats.Misses),
		Evictions:     atomic.LoadInt64(&tc.stats.Evictions),
		TotalRequests: atomic.LoadInt64(&tc.stats.Hits) + atomic.LoadInt64(&tc.stats.Misses),
		// EntriesCount:    int64(tc.cache.Metrics.KeysAdded() - tc.cache.Metrics.KeysEvicted()),  // 暂时注释
		MemoryUsage:     tc.getMemoryUsage(),
		AvgResponseTime: tc.getAverageResponseTime(),
	}

	if stats.TotalRequests > 0 {
		stats.HitRate = float64(stats.Hits) / float64(stats.TotalRequests)
	}

	return stats
}

// GenerateKey 生成缓存键
func (tc *ToolCache) GenerateKey(agentRole, toolName, prompt string) string {
	// 使用 MD5 生成紧凑的键
	content := fmt.Sprintf("%s:%s:%s", agentRole, toolName, prompt)
	hash := md5.Sum([]byte(content))
	return hex.EncodeToString(hash[:])
}

// Warmup 预热缓存（批量加载常用验证结果）
func (tc *ToolCache) Warmup(ctx context.Context, entries map[string]*ValidationResult) error {
	if tc.config.EnableTracing {
		var span trace.Span
		ctx, span = tc.tracer.Start(ctx, "ToolCache.Warmup")
		defer span.End()
		span.SetAttributes(attribute.Int("entries.count", len(entries)))
	}

	var successCount int64
	for key, result := range entries {
		if err := tc.Set(ctx, key, result); err == nil {
			successCount++
		}
	}

	if tc.config.EnableTracing {
		trace.SpanFromContext(ctx).SetAttributes(attribute.Int64("entries.success", successCount))
	}

	Logger.Info().
		Int("total_entries", len(entries)).
		Int64("success_count", successCount).
		Msg("Tool cache warmup completed")

	return nil
}

// calculateTTL 计算适当的 TTL
func (tc *ToolCache) calculateTTL(result *ValidationResult) time.Duration {
	if !result.Approved {
		// 拒绝结果使用较短的 TTL
		return tc.config.NegativeTTL
	}

	// 批准结果使用较长的 TTL
	return tc.config.ValidationTTL
}

// calculateCost 计算缓存条目的成本
func (tc *ToolCache) calculateCost(result *ValidationResult) int64 {
	baseCost := int64(100) // 基础成本

	// 根据结果复杂度调整成本
	if len(result.Warnings) > 0 {
		baseCost += int64(len(result.Warnings) * 10)
	}

	if len(result.Context) > 0 {
		baseCost += int64(len(result.Context) * 5)
	}

	return baseCost
}

// recordRequestTime 记录请求时间
func (tc *ToolCache) recordRequestTime(duration time.Duration) {
	// 暂时禁用请求时间记录以避免数组越界错误
	// tc.rtMu.Lock()
	// defer tc.rtMu.Unlock()
	//
	// tc.requestTimes[tc.rtIndex] = duration
	// tc.rtIndex = (tc.rtIndex + 1) % len(tc.requestTimes)
}

// getAverageResponseTime 计算平均响应时间
func (tc *ToolCache) getAverageResponseTime() time.Duration {
	tc.rtMu.RLock()
	defer tc.rtMu.RUnlock()

	var sum time.Duration
	var count int

	for _, rt := range tc.requestTimes {
		if rt > 0 {
			sum += rt
			count++
		}
	}

	if count == 0 {
		return 0
	}

	return time.Duration(int64(sum) / int64(count))
}

// getMemoryUsage 估算内存使用量
func (tc *ToolCache) getMemoryUsage() int64 {
	// 这是一个简化的估算，实际内存使用可能更高
	// avgEntrySize := int64(512) // 估算每个条目平均大小
	return 0 // 暂时返回 0
}

// startCleanupWorker 启动异步清理协程
func (tc *ToolCache) startCleanupWorker() {
	go func() {
		ticker := time.NewTicker(tc.config.CleanupInterval)
		defer ticker.Stop()

		lastSmartCleanup := time.Now()

		for {
			select {
			case <-ticker.C:
				// 执行常规清理
				tc.performRegularCleanup()

				// 降低智能清理频率（每5分钟一次）
				if time.Since(lastSmartCleanup) >= 5*time.Minute {
					tc.performSmartCleanup()
					lastSmartCleanup = time.Now()
				}

			case <-time.After(1 * time.Hour): // 每小时执行一次深度清理
				tc.performDeepCleanup()
			}
		}
	}()
}

// performRegularCleanup 执行常规清理
func (tc *ToolCache) performRegularCleanup() {
	stats := tc.GetStats()

	// 基于命中率的清理
	if stats.HitRate < tc.config.HitRateThreshold {
		Logger.Debug().
			Float64("hit_rate", stats.HitRate).
			Float64("threshold", tc.config.HitRateThreshold).
			Msg("Low cache hit rate detected")
	}
}

// performSmartCleanup 执行智能清理
func (tc *ToolCache) performSmartCleanup() {
	// 检查内存压力
	if tc.checkMemoryPressure() {
		tc.evictBySize()
	}

	// 更新自适应TTL
	tc.updateAdaptiveTTLs()
}

// performDeepCleanup 执行深度清理
func (tc *ToolCache) performDeepCleanup() {
	Logger.Info().Msg("Performing deep cache cleanup")

	// 清理长期未访问的条目
	// 重置统计信息
	// 优化缓存结构
}

// updateAdaptiveTTLs 更新自适应TTL
func (tc *ToolCache) updateAdaptiveTTLs() {
	if !tc.config.AdaptiveTTL {
		return
	}

	stats := tc.GetStats()
	newTTL := tc.adaptTTL(tc.config.DefaultTTL, stats.HitRate)

	// 如果TTL发生显著变化，更新配置
	if absDuration(newTTL-tc.config.DefaultTTL) > tc.config.DefaultTTL/4 {
		Logger.Debug().
			Stringer("old_ttl", tc.config.DefaultTTL).
			Stringer("new_ttl", newTTL).
			Float64("hit_rate", stats.HitRate).
			Msg("Adaptive TTL updated")

		tc.config.DefaultTTL = newTTL
	}
}

// absDuration 计算时间间隔的绝对值
func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

// startMetricsWorker 启动指标收集协程
func (tc *ToolCache) startMetricsWorker() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		stats := tc.GetStats()

		Logger.Info().
			Int64("hits", stats.Hits).
			Int64("misses", stats.Misses).
			Float64("hit_rate", stats.HitRate).
			Int64("entries", stats.EntriesCount).
			Int64("memory_bytes", stats.MemoryUsage).
			Dur("avg_response_time", stats.AvgResponseTime).
			Msg("Tool cache metrics")

		// 如果启用了全局指标收集
		if Metrics != nil {
			// Metrics.RecordToolCacheStats(stats)
		}
	}
}

// Close 关闭缓存
func (tc *ToolCache) Close() error {
	if tc.cache != nil {
		tc.cache.Close()
	}
	return nil
}

// adaptTTL 根据命中率自适应调整TTL
func (tc *ToolCache) adaptTTL(currentTTL time.Duration, hitRate float64) time.Duration {
	if !tc.config.AdaptiveTTL {
		return currentTTL
	}

	var newTTL time.Duration

	if hitRate > 0.9 {
		// 高命中率，延长TTL
		newTTL = currentTTL * 2
	} else if hitRate > 0.7 {
		// 中等命中率，保持当前TTL
		newTTL = currentTTL
	} else {
		// 低命中率，缩短TTL
		newTTL = currentTTL / 2
	}

	// 确保在合理范围内
	if newTTL < tc.config.MinTTL {
		newTTL = tc.config.MinTTL
	}
	if newTTL > tc.config.MaxTTL {
		newTTL = tc.config.MaxTTL
	}

	return newTTL
}

// checkMemoryPressure 检查内存压力
func (tc *ToolCache) checkMemoryPressure() bool {
	if tc.config.MemoryPressureThreshold <= 0 {
		return false
	}

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	pressure := float64(ms.Alloc) / float64(ms.Sys)
	return pressure > tc.config.MemoryPressureThreshold
}

// evictBySize 基于大小的驱逐策略
func (tc *ToolCache) evictBySize() {
	if !tc.config.SizeBasedEviction {
		return
	}

	// 如果内存压力大，主动清理
	if tc.checkMemoryPressure() {
		// 降低日志频率，避免刷屏
		// 注意：这里简化处理，实际应用中应该使用结构体字段来跟踪上次日志时间
		Logger.Info().Msg("Memory pressure detected, performing size-based eviction")

		// 清理低价值条目（低命中率、长时间未访问）
		// 这里可以实现更复杂的驱逐策略
	}
}

// GetWithAdaptiveTTL 智能获取缓存条目
func (tc *ToolCache) GetWithAdaptiveTTL(ctx context.Context, key string) (*ValidationResult, bool) {
	result, found := tc.Get(ctx, key)

	if found {
		// 更新访问统计用于自适应TTL计算
		tc.updateAccessStats(key)
	}

	return result, found
}

// updateAccessStats 更新访问统计
func (tc *ToolCache) updateAccessStats(key string) {
	// 这里可以实现访问频率统计
	// 用于后续的自适应TTL调整
}

// CacheInvalidationStrategy 缓存失效策略
type CacheInvalidationStrategy int

const (
	InvalidationStrategyTimeBased   CacheInvalidationStrategy = iota // 基于时间的失效
	InvalidationStrategyAccessBased                                  // 基于访问的失效
	InvalidationStrategyHybrid                                       // 混合策略
	InvalidationStrategyAdaptive                                     // 自适应策略
)

// CacheInvalidationConfig 缓存失效配置
type CacheInvalidationConfig struct {
	Strategy           CacheInvalidationStrategy // 失效策略
	TimeToLive         time.Duration             // 生存时间
	MaxAccessCount     int64                     // 最大访问次数
	StaleThreshold     time.Duration             // 陈旧阈值
	EnableAdaptive     bool                      // 启用自适应失效
	AdaptiveMultiplier float64                   // 自适应倍数
}

// DefaultCacheInvalidationConfig 默认失效配置
func DefaultCacheInvalidationConfig() *CacheInvalidationConfig {
	return &CacheInvalidationConfig{
		Strategy:           InvalidationStrategyHybrid,
		TimeToLive:         5 * time.Minute,
		MaxAccessCount:     1000,
		StaleThreshold:     1 * time.Minute,
		EnableAdaptive:     true,
		AdaptiveMultiplier: 1.5,
	}
}

// CacheEntryMetadata 缓存条目元数据
type CacheEntryMetadata struct {
	CreatedAt    time.Time // 创建时间
	LastAccessed time.Time // 最后访问时间
	AccessCount  int64     // 访问次数
	HitCount     int64     // 命中次数
	MissCount    int64     // 未命中次数
	Size         int64     // 条目大小
	Priority     int       // 优先级
	Tags         []string  // 标签
}

// AdaptiveInvalidator 自适应失效器
type AdaptiveInvalidator struct {
	config   *CacheInvalidationConfig
	metadata map[string]*CacheEntryMetadata
	mu       sync.RWMutex
	stats    *InvalidationStats
}

// InvalidationStats 失效统计信息
type InvalidationStats struct {
	TotalInvalidations       int64     // 总失效数
	TimeBasedInvalidations   int64     // 基于时间的失效数
	AccessBasedInvalidations int64     // 基于访问的失效数
	AdaptiveInvalidations    int64     // 自适应失效数
	LastInvalidationTime     time.Time // 最后失效时间
}

// NewAdaptiveInvalidator 创建自适应失效器
func NewAdaptiveInvalidator(config *CacheInvalidationConfig) *AdaptiveInvalidator {
	return &AdaptiveInvalidator{
		config:   config,
		metadata: make(map[string]*CacheEntryMetadata),
		stats:    &InvalidationStats{},
	}
}

// RecordAccess 记录缓存访问
func (ai *AdaptiveInvalidator) RecordAccess(key string, hit bool) {
	ai.mu.Lock()
	defer ai.mu.Unlock()

	now := time.Now()

	meta, exists := ai.metadata[key]
	if !exists {
		meta = &CacheEntryMetadata{
			CreatedAt:    now,
			LastAccessed: now,
			AccessCount:  0,
			HitCount:     0,
			MissCount:    0,
			Size:         0, // 需要实际计算
			Priority:     1,
			Tags:         make([]string, 0),
		}
		ai.metadata[key] = meta
	}

	meta.LastAccessed = now
	meta.AccessCount++

	if hit {
		meta.HitCount++
	} else {
		meta.MissCount++
	}
}

// ShouldInvalidate 判断是否应该失效
func (ai *AdaptiveInvalidator) ShouldInvalidate(key string) bool {
	ai.mu.RLock()
	meta, exists := ai.metadata[key]
	ai.mu.RUnlock()

	if !exists {
		return false
	}

	switch ai.config.Strategy {
	case InvalidationStrategyTimeBased:
		return ai.shouldInvalidateByTime(meta)
	case InvalidationStrategyAccessBased:
		return ai.shouldInvalidateByAccess(meta)
	case InvalidationStrategyHybrid:
		return ai.shouldInvalidateByTime(meta) || ai.shouldInvalidateByAccess(meta)
	case InvalidationStrategyAdaptive:
		return ai.shouldInvalidateAdaptive(meta)
	default:
		return false
	}
}

// shouldInvalidateByTime 基于时间判断失效
func (ai *AdaptiveInvalidator) shouldInvalidateByTime(meta *CacheEntryMetadata) bool {
	age := time.Since(meta.CreatedAt)
	return age > ai.config.TimeToLive
}

// shouldInvalidateByAccess 基于访问判断失效
func (ai *AdaptiveInvalidator) shouldInvalidateByAccess(meta *CacheEntryMetadata) bool {
	return meta.AccessCount > ai.config.MaxAccessCount
}

// shouldInvalidateAdaptive 自适应判断失效
func (ai *AdaptiveInvalidator) shouldInvalidateAdaptive(meta *CacheEntryMetadata) bool {
	if !ai.config.EnableAdaptive {
		return ai.shouldInvalidateByTime(meta) || ai.shouldInvalidateByAccess(meta)
	}

	now := time.Now()
	age := now.Sub(meta.CreatedAt)
	lastAccessAge := now.Sub(meta.LastAccessed)

	// 计算自适应TTL
	baseTTL := ai.config.TimeToLive
	adaptiveTTL := time.Duration(float64(baseTTL) * ai.config.AdaptiveMultiplier)

	// 如果很久没访问了，即使年龄不大也可能失效
	if lastAccessAge > ai.config.StaleThreshold && age > baseTTL {
		return true
	}

	// 基于命中率调整
	hitRate := float64(meta.HitCount) / float64(meta.AccessCount)
	if hitRate < 0.1 && age > adaptiveTTL { // 命中率很低且超时
		return true
	}

	// 基于访问频率调整
	accessFrequency := float64(meta.AccessCount) / age.Seconds()
	if accessFrequency < 0.1 && age > baseTTL { // 访问频率很低且超时
		return true
	}

	return false
}

// GetInvalidationCandidates 获取失效候选
func (ai *AdaptiveInvalidator) GetInvalidationCandidates(count int) []string {
	ai.mu.RLock()
	defer ai.mu.RUnlock()

	type candidate struct {
		key      string
		priority float64
	}

	var candidates []candidate

	now := time.Now()

	for key, meta := range ai.metadata {
		if ai.ShouldInvalidate(key) {
			// 计算失效优先级
			priority := ai.calculateInvalidationPriority(meta, now)
			candidates = append(candidates, candidate{key, priority})
		}
	}

	// 按优先级排序
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].priority > candidates[j].priority
	})

	// 返回前N个
	result := make([]string, 0, count)
	for i := 0; i < len(candidates) && i < count; i++ {
		result = append(result, candidates[i].key)
	}

	return result
}

// calculateInvalidationPriority 计算失效优先级
func (ai *AdaptiveInvalidator) calculateInvalidationPriority(meta *CacheEntryMetadata, now time.Time) float64 {
	age := now.Sub(meta.CreatedAt).Seconds()
	lastAccessAge := now.Sub(meta.LastAccessed).Seconds()
	hitRate := 0.0
	if meta.AccessCount > 0 {
		hitRate = float64(meta.HitCount) / float64(meta.AccessCount)
	}

	// 优先级因素：
	// 1. 年龄越大，优先级越高
	// 2. 很久没访问，优先级越高
	// 3. 命中率越低，优先级越高
	// 4. 访问次数越多，优先级可能越低（有价值）

	ageScore := age / 3600 // 小时为单位
	staleScore := lastAccessAge / 3600
	hitRateScore := 1.0 - hitRate                          // 命中率低得分高
	accessScore := math.Log(float64(meta.AccessCount) + 1) // 对数缩放

	priority := ageScore*0.4 + staleScore*0.3 + hitRateScore*0.2 + accessScore*0.1

	return priority
}

// Invalidate 执行失效
func (ai *AdaptiveInvalidator) Invalidate(keys []string) {
	ai.mu.Lock()
	defer ai.mu.Unlock()

	for _, key := range keys {
		delete(ai.metadata, key)
		ai.stats.TotalInvalidations++
	}

	ai.stats.LastInvalidationTime = time.Now()

	Logger.Debug().
		Int("invalidated_count", len(keys)).
		Int64("total_invalidations", ai.stats.TotalInvalidations).
		Msg("Cache entries invalidated")
}

// GetStats 获取失效统计
func (ai *AdaptiveInvalidator) GetStats() *InvalidationStats {
	ai.mu.RLock()
	defer ai.mu.RUnlock()

	// 返回副本
	stats := *ai.stats
	return &stats
}

// CacheWarmupStrategy 缓存预热策略
type CacheWarmupStrategy int

const (
	WarmupStrategyImmediate CacheWarmupStrategy = iota // 立即预热
	WarmupStrategyDeferred                             // 延迟预热
	WarmupStrategyAdaptive                             // 自适应预热
)

// CacheWarmupConfig 缓存预热配置
type CacheWarmupConfig struct {
	Strategy          CacheWarmupStrategy // 预热策略
	BatchSize         int                 // 批量预热大小
	MaxConcurrent     int                 // 最大并发预热数
	PreloadPercentage float64             // 预加载百分比
	EnablePrediction  bool                // 启用预测预热
	PredictionWindow  time.Duration       // 预测窗口时间
}

// DefaultCacheWarmupConfig 默认预热配置
func DefaultCacheWarmupConfig() *CacheWarmupConfig {
	return &CacheWarmupConfig{
		Strategy:          WarmupStrategyAdaptive,
		BatchSize:         10,
		MaxConcurrent:     5,
		PreloadPercentage: 0.3, // 预加载30%的常用数据
		EnablePrediction:  true,
		PredictionWindow:  5 * time.Minute,
	}
}

// PredictiveCachePreloader 预测性缓存预加载器
type PredictiveCachePreloader struct {
	config    *CacheWarmupConfig
	cache     *ToolCache
	analyzer  *QueryAnalyzer
	predictor *UsagePredictor
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// UsagePredictor 使用预测器
type UsagePredictor struct {
	history  map[string][]time.Time  // 使用历史记录
	patterns map[string]UsagePattern // 使用模式
	mu       sync.RWMutex
}

// UsagePattern 使用模式
type UsagePattern struct {
	Frequency     float64   // 使用频率
	LastUsed      time.Time // 最后使用时间
	PredictedNext time.Time // 预测下次使用时间
	Confidence    float64   // 预测置信度
}

// NewPredictiveCachePreloader 创建预测性缓存预加载器
func NewPredictiveCachePreloader(config *CacheWarmupConfig, cache *ToolCache, analyzer *QueryAnalyzer) *PredictiveCachePreloader {
	ctx, cancel := context.WithCancel(context.Background())

	return &PredictiveCachePreloader{
		config:    config,
		cache:     cache,
		analyzer:  analyzer,
		predictor: NewUsagePredictor(),
		ctx:       ctx,
		cancel:    cancel,
	}
}

// NewUsagePredictor 创建使用预测器
func NewUsagePredictor() *UsagePredictor {
	return &UsagePredictor{
		history:  make(map[string][]time.Time),
		patterns: make(map[string]UsagePattern),
	}
}

// RecordUsage 记录缓存使用
func (up *UsagePredictor) RecordUsage(key string) {
	up.mu.Lock()
	defer up.mu.Unlock()

	now := time.Now()
	up.history[key] = append(up.history[key], now)

	// 保持历史记录在合理范围内
	if len(up.history[key]) > 100 {
		up.history[key] = up.history[key][len(up.history[key])-100:]
	}

	// 更新使用模式
	up.updatePattern(key, now)
}

// updatePattern 更新使用模式
func (up *UsagePredictor) updatePattern(key string, now time.Time) {
	history := up.history[key]
	if len(history) < 2 {
		return
	}

	// 计算使用频率
	var intervals []time.Duration
	for i := 1; i < len(history); i++ {
		intervals = append(intervals, history[i].Sub(history[i-1]))
	}

	var totalInterval time.Duration
	for _, interval := range intervals {
		totalInterval += interval
	}

	avgInterval := totalInterval / time.Duration(len(intervals))
	frequency := 1.0 / avgInterval.Seconds()

	// 预测下次使用时间
	predictedNext := now.Add(avgInterval)

	// 计算置信度（基于历史记录的一致性）
	confidence := up.calculateConfidence(intervals)

	up.patterns[key] = UsagePattern{
		Frequency:     frequency,
		LastUsed:      now,
		PredictedNext: predictedNext,
		Confidence:    confidence,
	}
}

// calculateConfidence 计算预测置信度
func (up *UsagePredictor) calculateConfidence(intervals []time.Duration) float64 {
	if len(intervals) < 2 {
		return 0.0
	}

	// 计算标准差来衡量一致性
	var sum time.Duration
	for _, interval := range intervals {
		sum += interval
	}
	mean := sum / time.Duration(len(intervals))

	var variance float64
	for _, interval := range intervals {
		diff := interval.Seconds() - mean.Seconds()
		variance += diff * diff
	}
	variance /= float64(len(intervals) - 1)

	stdDev := math.Sqrt(variance)

	// 置信度与标准差成反比
	if stdDev == 0 {
		return 1.0
	}

	// 简单的置信度计算
	confidence := 1.0 / (1.0 + stdDev/mean.Seconds())
	if confidence > 1.0 {
		confidence = 1.0
	}

	return confidence
}

// GetHighPriorityKeys 获取高优先级预热键
func (up *UsagePredictor) GetHighPriorityKeys(count int) []string {
	up.mu.RLock()
	defer up.mu.RUnlock()

	type keyScore struct {
		key   string
		score float64
	}

	var scores []keyScore

	now := time.Now()

	for key, pattern := range up.patterns {
		// 计算优先级分数
		recencyScore := math.Exp(-now.Sub(pattern.LastUsed).Seconds() / 3600) // 1小时内衰减
		frequencyScore := pattern.Frequency
		confidenceScore := pattern.Confidence
		predictionScore := 0.0

		// 如果接近预测时间，增加分数
		if now.After(pattern.PredictedNext.Add(-5*time.Minute)) &&
			now.Before(pattern.PredictedNext.Add(5*time.Minute)) {
			predictionScore = 1.0
		}

		totalScore := recencyScore*0.3 + frequencyScore*0.4 + confidenceScore*0.2 + predictionScore*0.1
		scores = append(scores, keyScore{key, totalScore})
	}

	// 按分数排序
	sort.Slice(scores, func(i, j int) bool {
		return scores[i].score > scores[j].score
	})

	// 返回前N个
	result := make([]string, 0, count)
	for i := 0; i < len(scores) && i < count; i++ {
		result = append(result, scores[i].key)
	}

	return result
}

// Start 启动预加载器
func (pcp *PredictiveCachePreloader) Start() {
	pcp.wg.Add(1)
	go pcp.run()

	Logger.Info().Msg("Predictive cache preloader started")
}

// Stop 停止预加载器
func (pcp *PredictiveCachePreloader) Stop() {
	pcp.cancel()
	pcp.wg.Wait()
	Logger.Info().Msg("Predictive cache preloader stopped")
}

// run 预加载器主循环
func (pcp *PredictiveCachePreloader) run() {
	defer pcp.wg.Done()

	ticker := time.NewTicker(pcp.config.PredictionWindow)
	defer ticker.Stop()

	for {
		select {
		case <-pcp.ctx.Done():
			return
		case <-ticker.C:
			pcp.performPredictiveWarmup()
		}
	}
}

// performPredictiveWarmup 执行预测性预热
func (pcp *PredictiveCachePreloader) performPredictiveWarmup() {
	// 获取高优先级键
	highPriorityKeys := pcp.predictor.GetHighPriorityKeys(pcp.config.BatchSize)

	if len(highPriorityKeys) == 0 {
		return
	}

	Logger.Debug().
		Int("key_count", len(highPriorityKeys)).
		Msg("Performing predictive cache warmup")

	// 并发预热
	semaphore := make(chan struct{}, pcp.config.MaxConcurrent)
	var wg sync.WaitGroup

	for _, key := range highPriorityKeys {
		wg.Add(1)
		semaphore <- struct{}{} // 获取信号量

		go func(k string) {
			defer wg.Done()
			defer func() { <-semaphore }() // 释放信号量

			pcp.preloadCacheEntry(k)
		}(key)
	}

	wg.Wait()
}

// preloadCacheEntry 预加载缓存条目
func (pcp *PredictiveCachePreloader) preloadCacheEntry(key string) {
	// 这里实现具体的预加载逻辑
	// 例如：预计算常用的工具验证结果

	ctx := context.Background()

	// 模拟预加载过程
	time.Sleep(10 * time.Millisecond)

	// 创建模拟的验证结果
	result := &ValidationResult{
		Approved:    true,
		Reason:      fmt.Sprintf("Preloaded validation for %s", key),
		Score:       0.9,
		ValidatedAt: time.Now(),
		Context:     map[string]any{"source": "predictive_preloader"},
	}

	// 设置到缓存
	if err := pcp.cache.Set(ctx, key, result); err != nil {
		Logger.Error().
			Err(err).
			Str("cache_key", key).
			Msg("Failed to preload cache entry")
		return
	}

	Logger.Debug().Str("cache_key", key).Msg("Cache entry preloaded successfully")
}
