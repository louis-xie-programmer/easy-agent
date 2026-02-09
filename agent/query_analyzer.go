package agent

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// QueryRoutingConfig 查询路由配置
type QueryRoutingConfig struct {
	// 分析器配置
	EnableQueryAnalysis bool // 启用查询分析
	AnalysisDepth       int  // 分析深度
	MinQueryLength      int  // 最小查询长度
	MaxQueryLength      int  // 最大查询长度

	// 缓存预热配置
	EnableCacheWarmup bool          // 启用缓存预热
	WarmupThreshold   float64       // 预热阈值 (0-1)
	PredictionWindow  time.Duration // 预测窗口时间
	MaxWarmupItems    int           // 最大预热项目数

	// 路由策略配置
	DefaultRoute   string        // 默认路由
	RouteTimeout   time.Duration // 路由超时时间
	EnableAdaptive bool          // 启用自适应路由

	// 性能优化
	EnableMetrics        bool // 启用指标收集
	EnableTracing        bool // 启用追踪
	MaxPredictionHistory int  // 最大预测历史记录数
}

// DefaultQueryRoutingConfig 默认查询路由配置
func DefaultQueryRoutingConfig() *QueryRoutingConfig {
	return &QueryRoutingConfig{
		EnableQueryAnalysis:  true,
		AnalysisDepth:        3,
		MinQueryLength:       3,
		MaxQueryLength:       1000,
		EnableCacheWarmup:    true,
		WarmupThreshold:      0.7,
		PredictionWindow:     5 * time.Minute,
		MaxWarmupItems:       50,
		DefaultRoute:         "general",
		RouteTimeout:         100 * time.Millisecond,
		EnableAdaptive:       true,
		EnableMetrics:        true,
		EnableTracing:        true,
		MaxPredictionHistory: 1000,
	}
}

// QueryType 查询类型枚举
type QueryType int

const (
	QueryTypeUnknown QueryType = iota
	QueryTypeCodeGeneration
	QueryTypeCodeReview
	QueryTypeBugFixing
	QueryTypeDocumentation
	QueryTypeResearch
	QueryTypePlanning
	QueryTypeTesting
	QueryTypeDeployment
	QueryTypeGeneral
)

// QueryIntent 查询意图结构
type QueryIntent struct {
	Type        QueryType // 查询类型
	Confidence  float64   // 置信度 (0-1)
	Keywords    []string  // 关键词
	Entities    []string  // 实体
	Complexity  int       // 复杂度等级 (1-5)
	ToolsNeeded []string  // 需要的工具
	Agents      []string  // 建议的Agent
	Languages   []string  // 涉及的编程语言
}

// RouteDecision 路由决策
type RouteDecision struct {
	Intent      *QueryIntent  // 查询意图
	Route       string        // 路由目标
	Confidence  float64       // 路由置信度
	Reason      string        // 决策理由
	WarmupItems []string      // 需要预热的缓存项
	Timeout     time.Duration // 建议超时时间
}

// PredictionRecord 预测记录
type PredictionRecord struct {
	Query       string       // 查询内容
	Intent      *QueryIntent // 预测意图
	Timestamp   time.Time    // 时间戳
	ActualRoute string       // 实际路由
	Accuracy    float64      // 预测准确度
}

// QueryAnalyzer 查询分析器
type QueryAnalyzer struct {
	config    *QueryRoutingConfig
	patterns  map[QueryType][]*regexp.Regexp
	keywords  map[QueryType][]string
	languages map[string][]string

	// 预测模型
	predictionHistory []PredictionRecord
	historyMu         sync.RWMutex
	nextHistoryID     int64

	// 统计信息
	stats   *AnalyzerStats
	statsMu sync.RWMutex

	// 上下文
	tracer trace.Tracer
}

// AnalyzerStats 分析器统计信息
type AnalyzerStats struct {
	TotalQueries       int64         // 总查询数
	AnalyzedQueries    int64         // 已分析查询数
	CorrectPredictions int64         // 正确预测数
	AvgConfidence      float64       // 平均置信度
	AvgAnalysisTime    time.Duration // 平均分析时间
	PredictionAccuracy float64       // 预测准确率
}

// NewQueryAnalyzer 创建新的查询分析器
func NewQueryAnalyzer(config *QueryRoutingConfig) *QueryAnalyzer {
	if config == nil {
		config = DefaultQueryRoutingConfig()
	}

	qa := &QueryAnalyzer{
		config:            config,
		patterns:          make(map[QueryType][]*regexp.Regexp),
		keywords:          make(map[QueryType][]string),
		languages:         make(map[string][]string),
		predictionHistory: make([]PredictionRecord, 0, config.MaxPredictionHistory),
		stats:             &AnalyzerStats{},
		tracer:            tracer,
	}

	// 初始化模式和关键词
	qa.initializePatterns()
	qa.initializeKeywords()
	qa.initializeLanguages()

	return qa
}

// initializePatterns 初始化正则表达式模式
func (qa *QueryAnalyzer) initializePatterns() {
	// 代码生成模式
	qa.patterns[QueryTypeCodeGeneration] = []*regexp.Regexp{
		regexp.MustCompile(`(?i)写.*代码`),
		regexp.MustCompile(`(?i)实现.*功能`),
		regexp.MustCompile(`(?i)开发.*程序`),
		regexp.MustCompile(`(?i)创建.*应用`),
		regexp.MustCompile(`(?i)build.*application`),
		regexp.MustCompile(`(?i)create.*function`),
	}

	// 代码审查模式
	qa.patterns[QueryTypeCodeReview] = []*regexp.Regexp{
		regexp.MustCompile(`(?i)审查.*代码`),
		regexp.MustCompile(`(?i)检查.*代码`),
		regexp.MustCompile(`(?i)优化.*代码`),
		regexp.MustCompile(`(?i)code.*review`),
		regexp.MustCompile(`(?i)analyze.*code`),
	}

	// Bug修复模式
	qa.patterns[QueryTypeBugFixing] = []*regexp.Regexp{
		regexp.MustCompile(`(?i)修复.*bug`),
		regexp.MustCompile(`(?i)解决.*问题`),
		regexp.MustCompile(`(?i)debug.*issue`),
		regexp.MustCompile(`(?i)fix.*error`),
	}

	// 文档模式
	qa.patterns[QueryTypeDocumentation] = []*regexp.Regexp{
		regexp.MustCompile(`(?i)写.*文档`),
		regexp.MustCompile(`(?i)生成.*文档`),
		regexp.MustCompile(`(?i)documentation`),
		regexp.MustCompile(`(?i)write.*doc`),
	}

	// 研究模式
	qa.patterns[QueryTypeResearch] = []*regexp.Regexp{
		regexp.MustCompile(`(?i)搜索.*信息`),
		regexp.MustCompile(`(?i)查找.*资料`),
		regexp.MustCompile(`(?i)research.*topic`),
		regexp.MustCompile(`(?i)find.*information`),
	}
}

// initializeKeywords 初始化关键词
func (qa *QueryAnalyzer) initializeKeywords() {
	qa.keywords[QueryTypeCodeGeneration] = []string{
		"代码", "编程", "开发", "实现", "函数", "类", "模块",
		"code", "program", "develop", "implement", "function", "class",
	}

	qa.keywords[QueryTypeCodeReview] = []string{
		"审查", "检查", "优化", "重构", "改进", "review", "check", "optimize",
	}

	qa.keywords[QueryTypeBugFixing] = []string{
		"修复", "解决", "调试", "错误", "bug", "fix", "debug", "error",
	}

	qa.keywords[QueryTypeDocumentation] = []string{
		"文档", "说明", "教程", "指南", "doc", "document", "tutorial", "guide",
	}

	qa.keywords[QueryTypeResearch] = []string{
		"搜索", "查找", "研究", "资料", "信息", "search", "find", "research", "info",
	}

	qa.keywords[QueryTypePlanning] = []string{
		"计划", "设计", "架构", "方案", "plan", "design", "architecture", "solution",
	}

	qa.keywords[QueryTypeTesting] = []string{
		"测试", "验证", "单元测试", "集成测试", "test", "verify", "unit test", "integration",
	}
}

// initializeLanguages 初始化编程语言映射
func (qa *QueryAnalyzer) initializeLanguages() {
	qa.languages["python"] = []string{"python", "py", "🐍", "python3"}
	qa.languages["go"] = []string{"go", "golang", "gopher", "🐹"}
	qa.languages["javascript"] = []string{"javascript", "js", "node", "npm", "前端"}
	qa.languages["java"] = []string{"java", "spring", "maven"}
	qa.languages["cpp"] = []string{"c++", "cpp", "cplusplus"}
	qa.languages["rust"] = []string{"rust", "cargo"}
}

// AnalyzeQuery 分析查询并返回意图
func (qa *QueryAnalyzer) AnalyzeQuery(ctx context.Context, query string) *QueryIntent {
	if !qa.config.EnableQueryAnalysis {
		return &QueryIntent{Type: QueryTypeGeneral, Confidence: 0.5}
	}

	var span trace.Span
	if qa.config.EnableTracing {
		ctx, span = qa.tracer.Start(ctx, "QueryAnalyzer.AnalyzeQuery")
		defer span.End()
		span.SetAttributes(attribute.String("query", query))
	}

	startTime := time.Now()

	// 预处理查询
	processedQuery := qa.preprocessQuery(query)

	// 分析查询
	intent := qa.analyzeQueryInternal(processedQuery)

	// 更新统计信息
	qa.updateStats(intent, time.Since(startTime))

	if qa.config.EnableTracing && span != nil {
		span.SetAttributes(
			attribute.String("intent_type", fmt.Sprintf("%d", intent.Type)),
			attribute.Float64("confidence", intent.Confidence),
			attribute.Int("complexity", intent.Complexity),
		)
	}

	Logger.Debug().
		Str("query", query).
		Int("intent_type", int(intent.Type)).
		Float64("confidence", intent.Confidence).
		Strs("keywords", intent.Keywords).
		Msg("Query analyzed")

	return intent
}

// preprocessQuery 预处理查询
func (qa *QueryAnalyzer) preprocessQuery(query string) string {
	// 长度检查
	if len(query) < qa.config.MinQueryLength {
		return ""
	}
	if len(query) > qa.config.MaxQueryLength {
		query = query[:qa.config.MaxQueryLength]
	}

	// 清理和标准化
	query = strings.TrimSpace(query)
	query = strings.ToLower(query)

	// 移除多余空格
	query = regexp.MustCompile(`\s+`).ReplaceAllString(query, " ")

	return query
}

// analyzeQueryInternal 内部查询分析逻辑
func (qa *QueryAnalyzer) analyzeQueryInternal(query string) *QueryIntent {
	if query == "" {
		return &QueryIntent{Type: QueryTypeUnknown, Confidence: 0.0}
	}

	// 初始化意图
	intent := &QueryIntent{
		Type:        QueryTypeUnknown,
		Confidence:  0.0,
		Keywords:    make([]string, 0),
		Entities:    make([]string, 0),
		Complexity:  1,
		ToolsNeeded: make([]string, 0),
		Agents:      make([]string, 0),
		Languages:   make([]string, 0),
	}

	// 基于正则表达式匹配
	bestMatchType := QueryTypeUnknown
	bestConfidence := 0.0

	for queryType, patterns := range qa.patterns {
		for _, pattern := range patterns {
			if pattern.MatchString(query) {
				confidence := 0.8 // 正则匹配的高置信度
				if confidence > bestConfidence {
					bestMatchType = queryType
					bestConfidence = confidence
				}
			}
		}
	}

	// 基于关键词匹配
	keywordMatches := make(map[QueryType]int)
	totalKeywords := 0

	for queryType, keywords := range qa.keywords {
		for _, keyword := range keywords {
			totalKeywords++
			if strings.Contains(query, keyword) {
				keywordMatches[queryType]++
			}
		}
	}

	// 计算关键词置信度
	for queryType, matches := range keywordMatches {
		if matches > 0 {
			confidence := float64(matches) / float64(totalKeywords/len(qa.keywords))
			if confidence > bestConfidence {
				bestMatchType = queryType
				bestConfidence = confidence
			}
		}
	}

	// 如果没有匹配到特定类型，使用通用类型
	if bestMatchType == QueryTypeUnknown {
		bestMatchType = QueryTypeGeneral
		bestConfidence = 0.3
	}

	intent.Type = bestMatchType
	intent.Confidence = bestConfidence

	// 提取关键词
	intent.Keywords = qa.extractKeywords(query)

	// 检测编程语言
	intent.Languages = qa.detectLanguages(query)

	// 评估复杂度
	intent.Complexity = qa.estimateComplexity(query, intent)

	// 确定需要的工具
	intent.ToolsNeeded = qa.determineTools(intent)

	// 建议Agent
	intent.Agents = qa.suggestAgents(intent)

	return intent
}

// extractKeywords 提取关键词
func (qa *QueryAnalyzer) extractKeywords(query string) []string {
	keywords := make([]string, 0)

	// 提取查询中的单词
	words := strings.Fields(query)

	// 简单的关键词提取（可以根据需要扩展）
	for _, word := range words {
		if len(word) > 2 && !qa.isStopWord(word) {
			keywords = append(keywords, word)
		}
	}

	// 去重
	uniqueKeywords := make([]string, 0)
	seen := make(map[string]bool)
	for _, keyword := range keywords {
		if !seen[keyword] {
			seen[keyword] = true
			uniqueKeywords = append(uniqueKeywords, keyword)
		}
	}

	return uniqueKeywords
}

// isStopWord 判断是否为停用词
func (qa *QueryAnalyzer) isStopWord(word string) bool {
	stopWords := []string{
		"的", "了", "在", "是", "我", "你", "他", "她", "它",
		"这", "那", "一个", "这个", "那个", "什么", "怎么", "为什么",
		"the", "a", "an", "and", "or", "but", "in", "on", "at", "to",
		"is", "are", "was", "were", "be", "been", "have", "has", "had",
	}

	for _, stopWord := range stopWords {
		if word == stopWord {
			return true
		}
	}
	return false
}

// detectLanguages 检测编程语言
func (qa *QueryAnalyzer) detectLanguages(query string) []string {
	languages := make([]string, 0)

	for lang, identifiers := range qa.languages {
		for _, identifier := range identifiers {
			if strings.Contains(query, identifier) {
				languages = append(languages, lang)
				break
			}
		}
	}

	return languages
}

// estimateComplexity 评估复杂度
func (qa *QueryAnalyzer) estimateComplexity(query string, intent *QueryIntent) int {
	complexity := 1

	// 基于查询长度
	if len(query) > 50 {
		complexity++
	}
	if len(query) > 100 {
		complexity++
	}

	// 基于关键词数量
	if len(intent.Keywords) > 5 {
		complexity++
	}

	// 基于涉及的语言数量
	if len(intent.Languages) > 1 {
		complexity++
	}

	// 限制在1-5范围内
	if complexity > 5 {
		complexity = 5
	}

	return complexity
}

// determineTools 确定需要的工具
func (qa *QueryAnalyzer) determineTools(intent *QueryIntent) []string {
	tools := make([]string, 0)

	switch intent.Type {
	case QueryTypeCodeGeneration:
		tools = append(tools, "run_code", "read_file", "write_file")
	case QueryTypeCodeReview:
		tools = append(tools, "read_file", "git_cmd")
	case QueryTypeBugFixing:
		tools = append(tools, "run_code", "read_file", "write_file")
	case QueryTypeDocumentation:
		tools = append(tools, "read_file", "write_file")
	case QueryTypeResearch:
		tools = append(tools, "web_search", "knowledge_search")
	case QueryTypeTesting:
		tools = append(tools, "run_code", "read_file")
	}

	return tools
}

// suggestAgents 建议Agent
func (qa *QueryAnalyzer) suggestAgents(intent *QueryIntent) []string {
	agents := make([]string, 0)

	switch intent.Type {
	case QueryTypeCodeGeneration:
		if len(intent.Languages) > 0 {
			for _, lang := range intent.Languages {
				switch lang {
				case "go":
					agents = append(agents, "coder_go")
				case "python":
					agents = append(agents, "coder_python")
				default:
					agents = append(agents, "coder_general")
				}
			}
		} else {
			agents = append(agents, "coder_general")
		}
	case QueryTypeCodeReview:
		agents = append(agents, "reviewer")
	case QueryTypeBugFixing:
		agents = append(agents, "coder_general")
	case QueryTypeDocumentation:
		agents = append(agents, "coder_general")
	case QueryTypeResearch:
		agents = append(agents, "researcher")
	case QueryTypePlanning:
		agents = append(agents, "architect")
	case QueryTypeTesting:
		agents = append(agents, "tester")
	default:
		agents = append(agents, "general")
	}

	return agents
}

// updateStats 更新统计信息
func (qa *QueryAnalyzer) updateStats(intent *QueryIntent, analysisTime time.Duration) {
	qa.statsMu.Lock()
	defer qa.statsMu.Unlock()

	atomic.AddInt64(&qa.stats.TotalQueries, 1)
	atomic.AddInt64(&qa.stats.AnalyzedQueries, 1)

	// 更新平均置信度
	currentAvg := qa.stats.AvgConfidence
	newAvg := (currentAvg*float64(qa.stats.AnalyzedQueries-1) + intent.Confidence) / float64(qa.stats.AnalyzedQueries)
	qa.stats.AvgConfidence = newAvg

	// 更新平均分析时间
	currentAvgTime := qa.stats.AvgAnalysisTime
	newAvgTime := (currentAvgTime*time.Duration(qa.stats.AnalyzedQueries-1) + analysisTime) / time.Duration(qa.stats.AnalyzedQueries)
	qa.stats.AvgAnalysisTime = newAvgTime
}

// GetStats 获取统计信息
func (qa *QueryAnalyzer) GetStats() *AnalyzerStats {
	qa.statsMu.RLock()
	defer qa.statsMu.RUnlock()

	return &AnalyzerStats{
		TotalQueries:       atomic.LoadInt64(&qa.stats.TotalQueries),
		AnalyzedQueries:    atomic.LoadInt64(&qa.stats.AnalyzedQueries),
		CorrectPredictions: atomic.LoadInt64(&qa.stats.CorrectPredictions),
		AvgConfidence:      qa.stats.AvgConfidence,
		AvgAnalysisTime:    qa.stats.AvgAnalysisTime,
		PredictionAccuracy: qa.stats.PredictionAccuracy,
	}
}

// Close 关闭分析器
func (qa *QueryAnalyzer) Close() error {
	// 清理资源
	qa.patterns = nil
	qa.keywords = nil
	qa.languages = nil
	qa.predictionHistory = nil

	Logger.Info().Msg("Query analyzer closed")
	return nil
}
