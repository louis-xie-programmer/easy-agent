package agent

import (
	"context"
	"fmt"
	"runtime"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/prometheus"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	semconv "go.opentelemetry.io/otel/semconv/v1.17.0"
)

// MetricsCollector handles application metrics collection
type MetricsCollector struct {
	meter metric.Meter

	// Agent metrics
	agentRunDuration    metric.Float64Histogram
	toolCallCounter     metric.Int64Counter
	tokenUsage          metric.Int64Counter
	vectorSearchLatency metric.Float64Histogram
	agentIterationGauge metric.Int64UpDownCounter

	// System metrics
	cpuUsage       metric.Float64Gauge
	memoryUsage    metric.Int64Gauge
	goroutineCount metric.Int64Gauge
}

// NewMetricsCollector creates a new metrics collector
func NewMetricsCollector(serviceName string) (*MetricsCollector, error) {
	// Create resource with service information
	res := resource.NewWithAttributes(
		semconv.SchemaURL,
		semconv.ServiceNameKey.String(serviceName),
		semconv.ServiceVersionKey.String("1.0.0"),
	)

	// Create Prometheus exporter
	exporter, err := prometheus.New()
	if err != nil {
		return nil, fmt.Errorf("failed to create prometheus exporter: %w", err)
	}

	// Create meter provider
	provider := sdkmetric.NewMeterProvider(
		sdkmetric.WithReader(exporter),
		sdkmetric.WithResource(res),
	)

	otel.SetMeterProvider(provider)

	meter := provider.Meter("easy-agent")

	mc := &MetricsCollector{
		meter: meter,
	}

	// Initialize metrics
	if err := mc.initMetrics(); err != nil {
		return nil, fmt.Errorf("failed to initialize metrics: %w", err)
	}

	return mc, nil
}

// initMetrics initializes all application metrics
func (mc *MetricsCollector) initMetrics() error {
	var err error

	// Agent run duration histogram
	mc.agentRunDuration, err = mc.meter.Float64Histogram(
		"agent.run.duration",
		metric.WithDescription("Duration of agent run loops in seconds"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return fmt.Errorf("failed to create agent run duration histogram: %w", err)
	}

	// Tool call counter
	mc.toolCallCounter, err = mc.meter.Int64Counter(
		"agent.tool.calls",
		metric.WithDescription("Number of tool calls made by agents"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return fmt.Errorf("failed to create tool call counter: %w", err)
	}

	// Token usage counter
	mc.tokenUsage, err = mc.meter.Int64Counter(
		"llm.token.usage",
		metric.WithDescription("Number of tokens used in LLM calls"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return fmt.Errorf("failed to create token usage counter: %w", err)
	}

	// Vector search latency histogram
	mc.vectorSearchLatency, err = mc.meter.Float64Histogram(
		"vector.search.latency",
		metric.WithDescription("Latency of vector search operations in seconds"),
		metric.WithUnit("s"),
	)
	if err != nil {
		return fmt.Errorf("failed to create vector search latency histogram: %w", err)
	}

	// Agent iteration counter
	mc.agentIterationGauge, err = mc.meter.Int64UpDownCounter(
		"agent.iterations",
		metric.WithDescription("Number of iterations in agent loops"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return fmt.Errorf("failed to create agent iteration gauge: %w", err)
	}

	// System metrics (gauges - will be updated periodically)
	mc.cpuUsage, err = mc.meter.Float64Gauge(
		"system.cpu.usage",
		metric.WithDescription("CPU usage percentage"),
		metric.WithUnit("%"),
	)
	if err != nil {
		return fmt.Errorf("failed to create CPU usage gauge: %w", err)
	}

	mc.memoryUsage, err = mc.meter.Int64Gauge(
		"system.memory.usage",
		metric.WithDescription("Memory usage in bytes"),
		metric.WithUnit("By"),
	)
	if err != nil {
		return fmt.Errorf("failed to create memory usage gauge: %w", err)
	}

	mc.goroutineCount, err = mc.meter.Int64Gauge(
		"runtime.goroutines",
		metric.WithDescription("Number of goroutines"),
		metric.WithUnit("1"),
	)
	if err != nil {
		return fmt.Errorf("failed to create goroutine count gauge: %w", err)
	}

	return nil
}

// RecordAgentRun records metrics for an agent run
func (mc *MetricsCollector) RecordAgentRun(agentID string, duration time.Duration, iterations int) {
	ctx := context.Background()

	mc.agentRunDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(
		attribute.String("agent.id", agentID),
	))

	mc.agentIterationGauge.Add(ctx, int64(iterations), metric.WithAttributes(
		attribute.String("agent.id", agentID),
	))
}

// RecordToolCall records metrics for a tool call
func (mc *MetricsCollector) RecordToolCall(agentID, toolName string) {
	ctx := context.Background()

	mc.toolCallCounter.Add(ctx, 1, metric.WithAttributes(
		attribute.String("agent.id", agentID),
		attribute.String("tool.name", toolName),
	))
}

// RecordTokenUsage records metrics for token usage
func (mc *MetricsCollector) RecordTokenUsage(modelName string, tokens int64) {
	ctx := context.Background()

	mc.tokenUsage.Add(ctx, tokens, metric.WithAttributes(
		attribute.String("model.name", modelName),
	))
}

// RecordVectorSearch records metrics for vector search
func (mc *MetricsCollector) RecordVectorSearch(topK int, duration time.Duration) {
	ctx := context.Background()

	mc.vectorSearchLatency.Record(ctx, duration.Seconds(), metric.WithAttributes(
		attribute.Int("top_k", topK),
	))
}

// UpdateSystemMetrics updates system metrics
func (mc *MetricsCollector) UpdateSystemMetrics() {
	ctx := context.Background()

	// Get memory stats
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	// Record metrics
	mc.cpuUsage.Record(ctx, 0.0) // We don't have actual CPU usage without additional libraries
	mc.memoryUsage.Record(ctx, int64(m.Alloc))
	mc.goroutineCount.Record(ctx, int64(runtime.NumGoroutine()))
}

// Tracer wraps OpenTelemetry tracer functionality
type Tracer struct {
	tracer interface{} // Using interface{} to avoid conflicts with existing tracer
}

// NewTracer creates a new tracer instance
func NewTracer(serviceName string) *Tracer {
	tracer := otel.Tracer(serviceName)
	return &Tracer{tracer: tracer}
}

// StartSpan starts a new span
func (t *Tracer) StartSpan(ctx context.Context, spanName string, attrs ...attribute.KeyValue) (context.Context, *TracerSpan) {
	ctx, span := otel.Tracer("easy-agent").Start(ctx, spanName)

	// Apply attributes if provided
	if len(attrs) > 0 {
		// span.SetAttributes would be here, but using interface{}
	}

	return ctx, &TracerSpan{span: span}
}

// TracerSpan wraps OpenTelemetry span
type TracerSpan struct {
	span interface{} // Using interface{} to avoid direct dependency on OTel span type
}

// End ends the span
func (ts *TracerSpan) End() {
	// Implementation would depend on actual span interface
	// This is a placeholder to maintain the structure
}

// AddAttributes adds attributes to the span
func (ts *TracerSpan) AddAttributes(attributes map[string]interface{}) {
	// Implementation would depend on actual span interface
	// This is a placeholder to maintain the structure
}

// SetError marks the span as having an error
func (ts *TracerSpan) SetError(err error) {
	// Implementation would depend on actual span interface
	// This is a placeholder to maintain the structure
}

// LoggingEnhancer provides enhanced logging capabilities
type LoggingEnhancer struct {
	logLevel string
}

// NewLoggingEnhancer creates a new logging enhancer
func NewLoggingEnhancer(logLevel string) *LoggingEnhancer {
	return &LoggingEnhancer{
		logLevel: logLevel,
	}
}

// LogRequest logs incoming requests with structured fields
func (le *LoggingEnhancer) LogRequest(method, url string, duration time.Duration, userAgent string) {
	Logger.Info().
		Str("method", method).
		Str("url", url).
		Dur("duration", duration).
		Str("user_agent", userAgent).
		Msg("Incoming request")
}

// LogAgentActivity logs agent activities
func (le *LoggingEnhancer) LogAgentActivity(agentID, activity string, metadata map[string]interface{}) {
	logger := Logger.Info().Str("agent_id", agentID).Str("activity", activity)

	for k, v := range metadata {
		logger = logger.Interface(k, v)
	}

	logger.Msg("Agent activity")
}

// LogError logs errors with context
func (le *LoggingEnhancer) LogError(operation string, err error, contextData map[string]interface{}) {
	logger := Logger.Error().Str("operation", operation).Err(err)

	for k, v := range contextData {
		logger = logger.Interface(k, v)
	}

	logger.Msg("Operation failed")
}

// RecordToolValidation 记录工具验证结果
func (mc *MetricsCollector) RecordToolValidation(toolName string, approved bool, score float64) {
	if mc == nil {
		return
	}

	// ctx := context.Background()  // 暂时注释
	// attrs := []attribute.KeyValue{  // 暂时注释
	// 	attribute.String("tool_name", toolName),
	// 	attribute.Bool("approved", approved),
	// }

	// mc.toolValidationCounter.Add(ctx, 1, metric.WithAttributes(attrs...))  // 暂时注释
}

// RecordToolValidationDuration 记录工具验证耗时
func (mc *MetricsCollector) RecordToolValidationDuration(toolName string, duration time.Duration) {
	if mc == nil {
		return
	}

	// ctx := context.Background()  // 暂时注释
	// mc.toolValidationDuration.Record(ctx, duration.Seconds(),  // 暂时注释
	// 	metric.WithAttributes(attribute.String("tool_name", toolName)))
}

// RecordToolCacheHit 记录工具缓存命中
func (mc *MetricsCollector) RecordToolCacheHit() {
	if mc == nil {
		return
	}

	// ctx := context.Background()  // 暂时注释
	// mc.toolCacheHitCounter.Add(ctx, 1)  // 暂时注释
}

// RecordToolCacheMiss 记录工具缓存未命中
func (mc *MetricsCollector) RecordToolCacheMiss() {
	if mc == nil {
		return
	}

	// ctx := context.Background()  // 暂时注释
	// mc.toolCacheMissCounter.Add(ctx, 1)  // 暂时注释
}

// RecordToolCacheStats 记录工具缓存统计
func (mc *MetricsCollector) RecordToolCacheStats(stats *ToolCacheStats) {
	if mc == nil || stats == nil {
		return
	}

	// ctx := context.Background()  // 暂时注释

	// 记录命中率
	// mc.meter.Float64Gauge("tool.cache.hit_rate").Record(ctx, stats.HitRate)  // 暂时注释

	// 记录条目数量
	// mc.meter.Int64Gauge("tool.cache.entries").Record(ctx, stats.EntriesCount)  // 暂时注释

	// 记录内存使用
	// mc.meter.Int64Gauge("tool.cache.memory_bytes").Record(ctx, stats.MemoryUsage)  // 暂时注释

	// 记录平均响应时间
	// mc.meter.Float64Gauge("tool.cache.avg_response_time").Record(ctx, stats.AvgResponseTime.Seconds())  // 暂时注释
}

// LogPerformanceMetric logs performance metrics
func (le *LoggingEnhancer) LogPerformanceMetric(metricName string, value float64, unit string, tags map[string]string) {
	logger := Logger.Info().Str("metric", metricName).Float64("value", value).Str("unit", unit)

	for k, v := range tags {
		logger = logger.Str(k, v)
	}

	logger.Msg("Performance metric recorded")
}

// Global metrics collector instance
var Metrics *MetricsCollector

// InitializeMetrics initializes the global metrics collector
func InitializeMetrics(serviceName string) error {
	var err error
	Metrics, err = NewMetricsCollector(serviceName)
	if err != nil {
		return fmt.Errorf("failed to initialize metrics: %w", err)
	}
	return nil
}

// UpdateSystemMetricsPeriodically periodically updates system metrics
func UpdateSystemMetricsPeriodically(interval time.Duration) {
	ticker := time.NewTicker(interval)
	go func() {
		for range ticker.C {
			if Metrics != nil {
				Metrics.UpdateSystemMetrics()
			}
		}
	}()
}
