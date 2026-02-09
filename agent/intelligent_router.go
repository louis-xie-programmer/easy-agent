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

// IntelligentQueryRouter 智能查询路由器
type IntelligentQueryRouter struct {
	config      *QueryRoutingConfig
	analyzer    *QueryAnalyzer
	cacheWarmer *CacheWarmer
	toolCache   *ToolCache

	// 路由表
	routeTable map[string]string // 查询类型到Agent的映射
	tableMu    sync.RWMutex

	// 统计信息
	stats   *RouterStats
	statsMu sync.RWMutex

	// 生命周期管理
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// 上下文
	tracer trace.Tracer
}

// RouterStats 路由器统计信息
type RouterStats struct {
	TotalQueries    int64         // 总查询数
	RoutedQueries   int64         // 已路由查询数
	CacheHits       int64         // 缓存命中数
	CacheMisses     int64         // 缓存未命中数
	AvgRoutingTime  time.Duration // 平均路由时间
	SuccessRate     float64       // 成功率
	AdaptationCount int64         // 自适应调整次数
}

// RouteResult 路由结果
type RouteResult struct {
	Decision     *RouteDecision // 路由决策
	ActualRoute  string         // 实际路由
	ResponseTime time.Duration  // 响应时间
	Success      bool           // 是否成功
	Error        error          // 错误信息
}

// NewIntelligentQueryRouter 创建新的智能查询路由器
func NewIntelligentQueryRouter(config *QueryRoutingConfig, toolCache *ToolCache) *IntelligentQueryRouter {
	if config == nil {
		config = DefaultQueryRoutingConfig()
	}

	ctx, cancel := context.WithCancel(context.Background())

	// 创建分析器
	analyzer := NewQueryAnalyzer(config)

	// 创建缓存预热器
	cacheWarmer := NewCacheWarmer(analyzer, toolCache, config)

	router := &IntelligentQueryRouter{
		config:      config,
		analyzer:    analyzer,
		cacheWarmer: cacheWarmer,
		toolCache:   toolCache,
		routeTable:  make(map[string]string),
		stats:       &RouterStats{},
		ctx:         ctx,
		cancel:      cancel,
		tracer:      tracer,
	}

	// 初始化路由表
	router.initializeRouteTable()

	// 启动后台工作者
	router.startBackgroundWorkers()

	Logger.Info().Msg("Intelligent query router initialized")

	return router
}

// initializeRouteTable 初始化路由表
func (iqr *IntelligentQueryRouter) initializeRouteTable() {
	iqr.tableMu.Lock()
	defer iqr.tableMu.Unlock()

	// 基础路由映射
	iqr.routeTable["code_generation"] = "coder_general"
	iqr.routeTable["code_review"] = "reviewer"
	iqr.routeTable["bug_fixing"] = "coder_general"
	iqr.routeTable["documentation"] = "coder_general"
	iqr.routeTable["research"] = "researcher"
	iqr.routeTable["planning"] = "architect"
	iqr.routeTable["testing"] = "tester"
	iqr.routeTable["deployment"] = "coder_general"
	iqr.routeTable["general"] = "foreman"

	Logger.Info().Msg("Route table initialized")
}

// RouteQuery 路由查询
func (iqr *IntelligentQueryRouter) RouteQuery(ctx context.Context, query string, agentRole string) (*RouteResult, error) {
	var span trace.Span
	if iqr.config.EnableTracing {
		ctx, span = iqr.tracer.Start(ctx, "IntelligentQueryRouter.RouteQuery")
		defer span.End()
		span.SetAttributes(
			attribute.String("query", query),
			attribute.String("agent_role", agentRole),
		)
	}

	startTime := time.Now()
	atomic.AddInt64(&iqr.stats.TotalQueries, 1)

	// 预测查询意图
	intent := iqr.cacheWarmer.PredictIntent(ctx, query)

	// 生成路由决策
	decision := iqr.makeRoutingDecision(intent, query, agentRole)

	// 执行路由
	actualRoute, err := iqr.executeRoute(decision, agentRole)

	responseTime := time.Since(startTime)
	success := err == nil

	// 更新统计信息
	iqr.updateStats(success, responseTime)

	result := &RouteResult{
		Decision:     decision,
		ActualRoute:  actualRoute,
		ResponseTime: responseTime,
		Success:      success,
		Error:        err,
	}

	if iqr.config.EnableTracing && span != nil {
		span.SetAttributes(
			attribute.String("actual_route", actualRoute),
			attribute.Bool("success", success),
			attribute.Int64("response_time_ms", responseTime.Milliseconds()),
		)
	}

	Logger.Info().
		Str("query", query).
		Str("predicted_type", fmt.Sprintf("%d", intent.Type)).
		Float64("confidence", intent.Confidence).
		Str("recommended_route", decision.Route).
		Str("actual_route", actualRoute).
		Bool("success", success).
		Dur("response_time", responseTime).
		Msg("Query routed")

	return result, err
}

// makeRoutingDecision 生成路由决策
func (iqr *IntelligentQueryRouter) makeRoutingDecision(intent *QueryIntent, query, agentRole string) *RouteDecision {
	decision := &RouteDecision{
		Intent:      intent,
		Confidence:  intent.Confidence,
		WarmupItems: make([]string, 0),
		Timeout:     iqr.config.RouteTimeout,
	}

	// 基于意图类型选择路由
	switch intent.Type {
	case QueryTypeCodeGeneration:
		if len(intent.Languages) > 0 {
			// 根据编程语言选择专门的coder
			decision.Route = iqr.selectCoderByLanguage(intent.Languages[0])
		} else {
			decision.Route = "coder_general"
		}
		decision.Reason = "Code generation task detected"

	case QueryTypeCodeReview:
		decision.Route = "reviewer"
		decision.Reason = "Code review task detected"

	case QueryTypeBugFixing:
		decision.Route = "coder_general"
		decision.Reason = "Bug fixing task detected"

	case QueryTypeDocumentation:
		decision.Route = "coder_general"
		decision.Reason = "Documentation task detected"

	case QueryTypeResearch:
		decision.Route = "researcher"
		decision.Reason = "Research task detected"

	case QueryTypePlanning:
		decision.Route = "architect"
		decision.Reason = "Planning/architecture task detected"

	case QueryTypeTesting:
		decision.Route = "tester"
		decision.Reason = "Testing task detected"

	default:
		decision.Route = iqr.config.DefaultRoute
		decision.Reason = "Default routing applied"
	}

	// 基于置信度调整
	if intent.Confidence < iqr.config.WarmupThreshold {
		// 置信度较低，使用默认路由但增加超时时间
		decision.Route = iqr.config.DefaultRoute
		decision.Reason = "Low confidence, using default route"
		decision.Timeout = iqr.config.RouteTimeout * 2
	}

	// 确定需要预热的缓存项
	decision.WarmupItems = iqr.identifyWarmupItems(intent, query, agentRole)

	return decision
}

// selectCoderByLanguage 根据编程语言选择coder
func (iqr *IntelligentQueryRouter) selectCoderByLanguage(language string) string {
	switch language {
	case "go":
		return "coder_go"
	case "python":
		return "coder_python"
	case "javascript":
		return "coder_javascript"
	default:
		return "coder_general"
	}
}

// identifyWarmupItems 识别需要预热的缓存项
func (iqr *IntelligentQueryRouter) identifyWarmupItems(intent *QueryIntent, query, agentRole string) []string {
	items := make([]string, 0)

	// 基于工具需求预热
	for _, tool := range intent.ToolsNeeded {
		items = append(items, fmt.Sprintf("tool_validation:%s:%s", agentRole, tool))
	}

	// 基于查询类型预热
	items = append(items, fmt.Sprintf("query_analysis:%s", query))

	// 限制预热项数量
	if len(items) > iqr.config.MaxWarmupItems {
		items = items[:iqr.config.MaxWarmupItems]
	}

	return items
}

// executeRoute 执行路由
func (iqr *IntelligentQueryRouter) executeRoute(decision *RouteDecision, agentRole string) (string, error) {
	// 检查路由表
	iqr.tableMu.RLock()
	route, exists := iqr.routeTable[fmt.Sprintf("%d", decision.Intent.Type)]
	iqr.tableMu.RUnlock()

	if !exists {
		route = decision.Route
	}

	// 如果启用了自适应路由，根据历史表现调整
	if iqr.config.EnableAdaptive {
		route = iqr.adaptRoute(decision, route, agentRole)
	}

	// 触发缓存预热
	if iqr.config.EnableCacheWarmup && len(decision.WarmupItems) > 0 {
		go iqr.triggerCacheWarmup(decision.WarmupItems, agentRole)
	}

	return route, nil
}

// adaptRoute 自适应路由调整
func (iqr *IntelligentQueryRouter) adaptRoute(decision *RouteDecision, currentRoute, agentRole string) string {
	// 简单的自适应逻辑：如果置信度很高且与当前路由不同，则使用预测路由
	if decision.Confidence > 0.9 && decision.Route != currentRoute {
		atomic.AddInt64(&iqr.stats.AdaptationCount, 1)
		Logger.Debug().
			Str("from_route", currentRoute).
			Str("to_route", decision.Route).
			Float64("confidence", decision.Confidence).
			Msg("Route adapted based on high confidence")
		return decision.Route
	}

	return currentRoute
}

// triggerCacheWarmup 触发缓存预热
func (iqr *IntelligentQueryRouter) triggerCacheWarmup(items []string, agentRole string) {
	// ctx := context.Background()  // 暂时注释掉未使用的变量

	for _, item := range items {
		// 这里应该触发具体的预热逻辑
		// 为简化，我们记录日志
		Logger.Debug().
			Str("warmup_item", item).
			Str("agent_role", agentRole).
			Msg("Cache warmup triggered")
	}
}

// updateStats 更新统计信息
func (iqr *IntelligentQueryRouter) updateStats(success bool, responseTime time.Duration) {
	iqr.statsMu.Lock()
	defer iqr.statsMu.Unlock()

	atomic.AddInt64(&iqr.stats.RoutedQueries, 1)

	if success {
		// 更新平均响应时间
		currentAvg := iqr.stats.AvgRoutingTime
		newAvg := (currentAvg*time.Duration(iqr.stats.RoutedQueries-1) + responseTime) / time.Duration(iqr.stats.RoutedQueries)
		iqr.stats.AvgRoutingTime = newAvg

		// 更新成功率
		currentSuccess := iqr.stats.SuccessRate
		newSuccess := (currentSuccess*float64(iqr.stats.RoutedQueries-1) + 1.0) / float64(iqr.stats.RoutedQueries)
		iqr.stats.SuccessRate = newSuccess
	}
}

// GetStats 获取统计信息
func (iqr *IntelligentQueryRouter) GetStats() *RouterStats {
	iqr.statsMu.RLock()
	defer iqr.statsMu.RUnlock()

	return &RouterStats{
		TotalQueries:    atomic.LoadInt64(&iqr.stats.TotalQueries),
		RoutedQueries:   atomic.LoadInt64(&iqr.stats.RoutedQueries),
		CacheHits:       atomic.LoadInt64(&iqr.stats.CacheHits),
		CacheMisses:     atomic.LoadInt64(&iqr.stats.CacheMisses),
		AvgRoutingTime:  iqr.stats.AvgRoutingTime,
		SuccessRate:     iqr.stats.SuccessRate,
		AdaptationCount: atomic.LoadInt64(&iqr.stats.AdaptationCount),
	}
}

// UpdateRouteTable 更新路由表
func (iqr *IntelligentQueryRouter) UpdateRouteTable(updates map[string]string) {
	iqr.tableMu.Lock()
	defer iqr.tableMu.Unlock()

	for key, value := range updates {
		iqr.routeTable[key] = value
	}

	Logger.Info().
		Int("updates_count", len(updates)).
		Msg("Route table updated")
}

// GetRouteTable 获取路由表
func (iqr *IntelligentQueryRouter) GetRouteTable() map[string]string {
	iqr.tableMu.RLock()
	defer iqr.tableMu.RUnlock()

	// 返回副本以避免并发问题
	table := make(map[string]string)
	for k, v := range iqr.routeTable {
		table[k] = v
	}

	return table
}

// startBackgroundWorkers 启动后台工作者
func (iqr *IntelligentQueryRouter) startBackgroundWorkers() {
	// 启动指标收集工作者
	if iqr.config.EnableMetrics {
		iqr.wg.Add(1)
		go iqr.metricsWorker()
	}
}

// metricsWorker 指标收集工作者
func (iqr *IntelligentQueryRouter) metricsWorker() {
	defer iqr.wg.Done()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-iqr.ctx.Done():
			return
		case <-ticker.C:
			iqr.collectMetrics()
		}
	}
}

// collectMetrics 收集指标
func (iqr *IntelligentQueryRouter) collectMetrics() {
	stats := iqr.GetStats()

	Logger.Info().
		Int64("total_queries", stats.TotalQueries).
		Int64("routed_queries", stats.RoutedQueries).
		Int64("cache_hits", stats.CacheHits).
		Int64("cache_misses", stats.CacheMisses).
		Dur("avg_routing_time", stats.AvgRoutingTime).
		Float64("success_rate", stats.SuccessRate).
		Int64("adaptation_count", stats.AdaptationCount).
		Msg("Intelligent query router metrics")

	// 收集分析器和预热器的指标
	analyzerStats := iqr.analyzer.GetStats()
	warmerStats := iqr.cacheWarmer.GetStats()

	Logger.Info().
		Int64("analyzed_queries", analyzerStats.AnalyzedQueries).
		Float64("avg_confidence", analyzerStats.AvgConfidence).
		Dur("avg_analysis_time", analyzerStats.AvgAnalysisTime).
		Int64("completed_warmups", warmerStats.CompletedItems).
		Float64("warmup_hit_rate", warmerStats.HitRate).
		Msg("Component metrics collected")
}

// Close 关闭路由器
func (iqr *IntelligentQueryRouter) Close() error {
	Logger.Info().Msg("Closing intelligent query router")

	iqr.cancel()
	iqr.wg.Wait()

	// 关闭组件
	if iqr.analyzer != nil {
		iqr.analyzer.Close()
	}

	if iqr.cacheWarmer != nil {
		iqr.cacheWarmer.Close()
	}

	Logger.Info().Msg("Intelligent query router closed")
	return nil
}
