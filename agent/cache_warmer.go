package agent

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// CacheWarmer 缓存预热器
type CacheWarmer struct {
	analyzer  *QueryAnalyzer
	toolCache *ToolCache

	config *QueryRoutingConfig

	// 预热队列
	warmupQueue chan *WarmupItem
	activeItems map[string]*WarmupItem
	itemsMu     sync.RWMutex

	// 预测缓存
	predictionCache map[string]*PredictionCacheEntry
	cacheMu         sync.RWMutex

	// 统计信息
	stats   *WarmerStats
	statsMu sync.RWMutex

	// 生命周期管理
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// 上下文
	tracer trace.Tracer
}

// WarmupItem 预热项目
type WarmupItem struct {
	Key         string       // 缓存键
	Query       string       // 查询内容
	Intent      *QueryIntent // 查询意图
	Priority    int          // 优先级 (1-10)
	CreatedAt   time.Time    // 创建时间
	LastAccess  time.Time    // 最后访问时间
	AccessCount int64        // 访问次数
	Status      WarmupStatus // 状态
}

// WarmupStatus 预热状态
type WarmupStatus int

const (
	WarmupStatusPending WarmupStatus = iota
	WarmupStatusInProgress
	WarmupStatusCompleted
	WarmupStatusFailed
	WarmupStatusExpired
)

// PredictionCacheEntry 预测缓存条目
type PredictionCacheEntry struct {
	Intent     *QueryIntent // 预测意图
	Confidence float64      // 预测置信度
	CreatedAt  time.Time    // 创建时间
	ExpiresAt  time.Time    // 过期时间
	HitCount   int64        // 命中次数
}

// WarmerStats 预热器统计信息
type WarmerStats struct {
	TotalItems         int64         // 总预热项目数
	CompletedItems     int64         // 完成的预热项目数
	FailedItems        int64         // 失败的预热项目数
	ActiveItems        int64         // 活跃项目数
	QueueSize          int64         // 队列大小
	AvgWarmupTime      time.Duration // 平均预热时间
	HitRate            float64       // 命中率
	PredictionAccuracy float64       // 预测准确率
}

// NewCacheWarmer 创建新的缓存预热器
func NewCacheWarmer(analyzer *QueryAnalyzer, toolCache *ToolCache, config *QueryRoutingConfig) *CacheWarmer {
	if config == nil {
		config = DefaultQueryRoutingConfig()
	}

	ctx, cancel := context.WithCancel(context.Background())

	cw := &CacheWarmer{
		analyzer:        analyzer,
		toolCache:       toolCache,
		config:          config,
		warmupQueue:     make(chan *WarmupItem, config.MaxWarmupItems),
		activeItems:     make(map[string]*WarmupItem),
		predictionCache: make(map[string]*PredictionCacheEntry),
		stats:           &WarmerStats{},
		ctx:             ctx,
		cancel:          cancel,
		tracer:          tracer,
	}

	// 启动后台工作者
	cw.startBackgroundWorkers()

	Logger.Info().
		Int("max_warmup_items", config.MaxWarmupItems).
		Dur("prediction_window", config.PredictionWindow).
		Msg("Cache warmer initialized")

	return cw
}

// WarmupForQuery 为查询预热缓存
func (cw *CacheWarmer) WarmupForQuery(ctx context.Context, query string, agentRole string) error {
	if !cw.config.EnableCacheWarmup {
		return nil
	}

	if cw.config.EnableTracing {
		var span trace.Span
		ctx, span = cw.tracer.Start(ctx, "CacheWarmer.WarmupForQuery")
		defer span.End()
		span.SetAttributes(
			attribute.String("query", query),
			attribute.String("agent_role", agentRole),
		)
	}

	// 分析查询意图
	intent := cw.analyzer.AnalyzeQuery(ctx, query)

	// 生成缓存键
	cacheKey := cw.generateCacheKey(query, agentRole, intent)

	// 检查是否已经在预热中
	cw.itemsMu.RLock()
	_, exists := cw.activeItems[cacheKey]
	cw.itemsMu.RUnlock()

	if exists {
		Logger.Debug().
			Str("cache_key", cacheKey).
			Msg("Query already being warmed up")
		return nil
	}

	// 创建预热项目
	item := &WarmupItem{
		Key:         cacheKey,
		Query:       query,
		Intent:      intent,
		Priority:    cw.calculatePriority(intent),
		CreatedAt:   time.Now(),
		LastAccess:  time.Now(),
		AccessCount: 1,
		Status:      WarmupStatusPending,
	}

	// 添加到活跃项目
	cw.itemsMu.Lock()
	cw.activeItems[cacheKey] = item
	atomic.AddInt64(&cw.stats.ActiveItems, 1)
	cw.itemsMu.Unlock()

	// 尝试加入预热队列
	select {
	case cw.warmupQueue <- item:
		Logger.Debug().
			Str("cache_key", cacheKey).
			Int("priority", item.Priority).
			Msg("Query added to warmup queue")
		return nil
	default:
		// 队列已满，移除最低优先级的项目
		cw.evictLowestPriorityItem()
		select {
		case cw.warmupQueue <- item:
			Logger.Debug().
				Str("cache_key", cacheKey).
				Int("priority", item.Priority).
				Msg("Query added to warmup queue after eviction")
			return nil
		default:
			// 仍然无法加入，标记为失败
			cw.markItemFailed(item)
			return fmt.Errorf("warmup queue is full")
		}
	}
}

// generateCacheKey 生成缓存键
func (cw *CacheWarmer) generateCacheKey(query, agentRole string, intent *QueryIntent) string {
	// 简化的键生成逻辑
	return fmt.Sprintf("warmup:%s:%s:%d", agentRole, query, intent.Type)
}

// calculatePriority 计算优先级
func (cw *CacheWarmer) calculatePriority(intent *QueryIntent) int {
	priority := 5 // 默认优先级

	// 基于置信度调整
	if intent.Confidence > 0.9 {
		priority += 3
	} else if intent.Confidence > 0.7 {
		priority += 2
	} else if intent.Confidence > 0.5 {
		priority += 1
	}

	// 基于复杂度调整
	priority += intent.Complexity

	// 基于查询类型调整
	switch intent.Type {
	case QueryTypeCodeGeneration, QueryTypeBugFixing:
		priority += 2
	case QueryTypeResearch, QueryTypeDocumentation:
		priority += 1
	}

	// 限制在1-10范围内
	if priority > 10 {
		priority = 10
	}
	if priority < 1 {
		priority = 1
	}

	return priority
}

// evictLowestPriorityItem 驱逐最低优先级的项目
func (cw *CacheWarmer) evictLowestPriorityItem() {
	cw.itemsMu.Lock()
	defer cw.itemsMu.Unlock()

	if len(cw.activeItems) == 0 {
		return
	}

	// 找到最低优先级的项目
	var lowestItem *WarmupItem
	for _, item := range cw.activeItems {
		if lowestItem == nil || item.Priority < lowestItem.Priority {
			lowestItem = item
		}
	}

	if lowestItem != nil {
		delete(cw.activeItems, lowestItem.Key)
		atomic.AddInt64(&cw.stats.ActiveItems, -1)
		cw.markItemFailed(lowestItem)
		Logger.Debug().
			Str("cache_key", lowestItem.Key).
			Int("priority", lowestItem.Priority).
			Msg("Evicted low priority warmup item")
	}
}

// markItemFailed 标记项目失败
func (cw *CacheWarmer) markItemFailed(item *WarmupItem) {
	item.Status = WarmupStatusFailed
	atomic.AddInt64(&cw.stats.FailedItems, 1)
	atomic.AddInt64(&cw.stats.ActiveItems, -1)
}

// startBackgroundWorkers 启动后台工作者
func (cw *CacheWarmer) startBackgroundWorkers() {
	// 启动预热处理工作者
	numWorkers := 3
	for i := 0; i < numWorkers; i++ {
		cw.wg.Add(1)
		go cw.warmupWorker(i)
	}

	// 启动清理工作者
	cw.wg.Add(1)
	go cw.cleanupWorker()

	// 启动指标收集工作者
	if cw.config.EnableMetrics {
		cw.wg.Add(1)
		go cw.metricsWorker()
	}
}

// warmupWorker 预热工作者
func (cw *CacheWarmer) warmupWorker(workerID int) {
	defer cw.wg.Done()

	Logger.Debug().Int("worker_id", workerID).Msg("Warmup worker started")

	for {
		select {
		case <-cw.ctx.Done():
			Logger.Debug().Int("worker_id", workerID).Msg("Warmup worker stopping")
			return

		case item := <-cw.warmupQueue:
			cw.processWarmupItem(item)
		}
	}
}

// processWarmupItem 处理预热项目
func (cw *CacheWarmer) processWarmupItem(item *WarmupItem) {
	startTime := time.Now()
	item.Status = WarmupStatusInProgress

	Logger.Debug().
		Str("cache_key", item.Key).
		Str("query", item.Query).
		Int("priority", item.Priority).
		Msg("Processing warmup item")

	// 执行预热逻辑
	success := cw.executeWarmup(item)

	execTime := time.Since(startTime)

	if success {
		item.Status = WarmupStatusCompleted
		atomic.AddInt64(&cw.stats.CompletedItems, 1)

		// 更新平均预热时间
		cw.statsMu.Lock()
		currentAvg := cw.stats.AvgWarmupTime
		newAvg := (currentAvg*time.Duration(cw.stats.CompletedItems-1) + execTime) / time.Duration(cw.stats.CompletedItems)
		cw.stats.AvgWarmupTime = newAvg
		cw.statsMu.Unlock()

		Logger.Debug().
			Str("cache_key", item.Key).
			Dur("execution_time", execTime).
			Msg("Warmup item completed successfully")
	} else {
		item.Status = WarmupStatusFailed
		atomic.AddInt64(&cw.stats.FailedItems, 1)
		Logger.Warn().
			Str("cache_key", item.Key).
			Dur("execution_time", execTime).
			Msg("Warmup item failed")
	}

	atomic.AddInt64(&cw.stats.ActiveItems, -1)
}

// executeWarmup 执行预热逻辑
func (cw *CacheWarmer) executeWarmup(item *WarmupItem) bool {
	// 这里实现具体的预热逻辑
	// 例如：预计算工具验证结果、预加载常用数据等

	// 模拟预热过程
	time.Sleep(10 * time.Millisecond)

	// 示例：预热工具验证缓存
	if cw.toolCache != nil && len(item.Intent.ToolsNeeded) > 0 {
		for _, toolName := range item.Intent.ToolsNeeded {
			// 创建模拟的验证结果进行预热
			result := &ValidationResult{
				Approved:    true,
				Reason:      fmt.Sprintf("Pre-warmed validation for %s", toolName),
				Score:       0.9,
				ValidatedAt: time.Now(),
				Context:     map[string]any{"source": "cache_warmer"},
			}

			// 生成缓存键
			cacheKey := fmt.Sprintf("validation:%s:%s", item.Query, toolName)

			// 设置到缓存
			ctx := context.Background()
			if err := cw.toolCache.Set(ctx, cacheKey, result); err != nil {
				Logger.Error().
					Err(err).
					Str("cache_key", cacheKey).
					Msg("Failed to set pre-warmed cache entry")
				return false
			}
		}
	}

	return true
}

// cleanupWorker 清理工作者
func (cw *CacheWarmer) cleanupWorker() {
	defer cw.wg.Done()

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-cw.ctx.Done():
			return
		case <-ticker.C:
			cw.performCleanup()
		}
	}
}

// performCleanup 执行清理
func (cw *CacheWarmer) performCleanup() {
	now := time.Now()

	cw.itemsMu.Lock()
	defer cw.itemsMu.Unlock()

	// 清理过期的项目
	for key, item := range cw.activeItems {
		if now.Sub(item.CreatedAt) > cw.config.PredictionWindow ||
			now.Sub(item.LastAccess) > cw.config.PredictionWindow {
			delete(cw.activeItems, key)
			atomic.AddInt64(&cw.stats.ActiveItems, -1)

			if item.Status == WarmupStatusCompleted {
				atomic.AddInt64(&cw.stats.CompletedItems, -1)
			} else if item.Status == WarmupStatusFailed {
				atomic.AddInt64(&cw.stats.FailedItems, -1)
			}

			Logger.Debug().
				Str("cache_key", key).
				Msg("Cleaned up expired warmup item")
		}
	}

	// 清理预测缓存
	cw.cacheMu.Lock()
	for key, entry := range cw.predictionCache {
		if now.After(entry.ExpiresAt) {
			delete(cw.predictionCache, key)
		}
	}
	cw.cacheMu.Unlock()
}

// metricsWorker 指标收集工作者
func (cw *CacheWarmer) metricsWorker() {
	defer cw.wg.Done()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-cw.ctx.Done():
			return
		case <-ticker.C:
			cw.collectMetrics()
		}
	}
}

// collectMetrics 收集指标
func (cw *CacheWarmer) collectMetrics() {
	cw.statsMu.RLock()
	stats := *cw.stats
	cw.statsMu.RUnlock()

	// 计算命中率
	var hitRate float64
	if stats.CompletedItems+stats.FailedItems > 0 {
		hitRate = float64(stats.CompletedItems) / float64(stats.CompletedItems+stats.FailedItems)
	}

	// 更新统计信息
	cw.statsMu.Lock()
	cw.stats.HitRate = hitRate
	cw.stats.QueueSize = int64(len(cw.warmupQueue))
	cw.statsMu.Unlock()

	Logger.Info().
		Int64("total_items", atomic.LoadInt64(&cw.stats.TotalItems)).
		Int64("completed_items", atomic.LoadInt64(&cw.stats.CompletedItems)).
		Int64("failed_items", atomic.LoadInt64(&cw.stats.FailedItems)).
		Int64("active_items", atomic.LoadInt64(&cw.stats.ActiveItems)).
		Int64("queue_size", atomic.LoadInt64(&cw.stats.QueueSize)).
		Dur("avg_warmup_time", cw.stats.AvgWarmupTime).
		Float64("hit_rate", cw.stats.HitRate).
		Msg("Cache warmer metrics")
}

// GetStats 获取统计信息
func (cw *CacheWarmer) GetStats() *WarmerStats {
	cw.statsMu.RLock()
	defer cw.statsMu.RUnlock()

	return &WarmerStats{
		TotalItems:         atomic.LoadInt64(&cw.stats.TotalItems),
		CompletedItems:     atomic.LoadInt64(&cw.stats.CompletedItems),
		FailedItems:        atomic.LoadInt64(&cw.stats.FailedItems),
		ActiveItems:        atomic.LoadInt64(&cw.stats.ActiveItems),
		QueueSize:          atomic.LoadInt64(&cw.stats.QueueSize),
		AvgWarmupTime:      cw.stats.AvgWarmupTime,
		HitRate:            cw.stats.HitRate,
		PredictionAccuracy: cw.stats.PredictionAccuracy,
	}
}

// PredictIntent 预测查询意图（使用缓存）
func (cw *CacheWarmer) PredictIntent(ctx context.Context, query string) *QueryIntent {
	// 检查预测缓存
	cacheKey := fmt.Sprintf("prediction:%s", query)

	cw.cacheMu.RLock()
	entry, exists := cw.predictionCache[cacheKey]
	cw.cacheMu.RUnlock()

	if exists && time.Now().Before(entry.ExpiresAt) {
		atomic.AddInt64(&entry.HitCount, 1)
		Logger.Debug().
			Str("cache_key", cacheKey).
			Float64("confidence", entry.Confidence).
			Msg("Using cached prediction")
		return entry.Intent
	}

	// 缓存未命中，执行分析
	intent := cw.analyzer.AnalyzeQuery(ctx, query)

	// 缓存预测结果
	cw.cachePrediction(cacheKey, intent)

	return intent
}

// cachePrediction 缓存预测结果
func (cw *CacheWarmer) cachePrediction(cacheKey string, intent *QueryIntent) {
	entry := &PredictionCacheEntry{
		Intent:     intent,
		Confidence: intent.Confidence,
		CreatedAt:  time.Now(),
		ExpiresAt:  time.Now().Add(cw.config.PredictionWindow),
		HitCount:   0,
	}

	cw.cacheMu.Lock()
	cw.predictionCache[cacheKey] = entry
	cw.cacheMu.Unlock()

	Logger.Debug().
		Str("cache_key", cacheKey).
		Float64("confidence", intent.Confidence).
		Msg("Cached prediction result")
}

// Close 关闭预热器
func (cw *CacheWarmer) Close() error {
	Logger.Info().Msg("Closing cache warmer")

	cw.cancel()
	cw.wg.Wait()

	// 清理资源
	close(cw.warmupQueue)
	cw.activeItems = nil
	cw.predictionCache = nil

	Logger.Info().Msg("Cache warmer closed")
	return nil
}
