package agent

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// RecoveryConfig 错误恢复配置
type RecoveryConfig struct {
	// 基础恢复配置
	MaxRetries        int           // 最大重试次数
	BaseRetryDelay    time.Duration // 基础重试延迟
	MaxRetryDelay     time.Duration // 最大重试延迟
	BackoffMultiplier float64       // 退避乘数
	Jitter            float64       // 抖动因子 (0.0-1.0)

	// 熔断器配置
	CircuitBreakerEnabled bool          // 是否启用熔断器
	FailureThreshold      int           // 失败阈值
	SuccessThreshold      int           // 成功阈值
	Timeout               time.Duration // 熔断超时时间

	// 降级配置
	EnableFallback  bool          // 启用降级策略
	FallbackTimeout time.Duration // 降级超时时间

	// 监控配置
	EnableMetrics bool   // 启用指标收集
	EnableTracing bool   // 启用追踪
	LogLevel      string // 日志级别

	// 自动恢复配置
	AutoRecoveryEnabled   bool          // 启用自动恢复
	RecoveryCheckInterval time.Duration // 恢复检查间隔
	HealthCheckTimeout    time.Duration // 健康检查超时
}

// DefaultRecoveryConfig 默认恢复配置
func DefaultRecoveryConfig() *RecoveryConfig {
	return &RecoveryConfig{
		MaxRetries:            3,
		BaseRetryDelay:        1 * time.Second,
		MaxRetryDelay:         30 * time.Second,
		BackoffMultiplier:     2.0,
		Jitter:                0.1,
		CircuitBreakerEnabled: true,
		FailureThreshold:      5,
		SuccessThreshold:      3,
		Timeout:               60 * time.Second,
		EnableFallback:        true,
		FallbackTimeout:       10 * time.Second,
		EnableMetrics:         true,
		EnableTracing:         true,
		LogLevel:              "INFO",
		AutoRecoveryEnabled:   true,
		RecoveryCheckInterval: 30 * time.Second,
		HealthCheckTimeout:    5 * time.Second,
	}
}

// CircuitState 熔断器状态
type CircuitState int

const (
	CircuitStateClosed   CircuitState = iota // 关闭状态 - 正常运行
	CircuitStateOpen                         // 打开状态 - 熔断中
	CircuitStateHalfOpen                     // 半开状态 - 测试恢复
)

// ErrorClassifier 错误分类器
type ErrorClassifier struct {
	transientErrors map[ErrorCode]bool // 瞬时错误
	permanentErrors map[ErrorCode]bool // 永久错误
	retryableErrors map[ErrorCode]bool // 可重试错误
	criticalErrors  map[ErrorCode]bool // 关键错误
}

// NewErrorClassifier 创建错误分类器
func NewErrorClassifier() *ErrorClassifier {
	return &ErrorClassifier{
		transientErrors: map[ErrorCode]bool{
			ErrCodeNetwork: true,
			ErrCodeTimeout: true,
			ErrCodeLLMCall: true,
		},
		permanentErrors: map[ErrorCode]bool{
			ErrCodeValidation: true,
			ErrCodeSecurity:   true,
		},
		retryableErrors: map[ErrorCode]bool{
			ErrCodeNetwork:  true,
			ErrCodeTimeout:  true,
			ErrCodeLLMCall:  true,
			ErrCodeToolExec: true,
		},
		criticalErrors: map[ErrorCode]bool{
			ErrCodeSecurity:          true,
			ErrCodeResourceExhausted: true,
		},
	}
}

// ClassifyError 对错误进行分类
func (ec *ErrorClassifier) ClassifyError(err error) ErrorCategory {
	if agentErr, ok := err.(*AgentError); ok {
		if ec.transientErrors[agentErr.Code] {
			return ErrorCategoryTransient
		}
		if ec.permanentErrors[agentErr.Code] {
			return ErrorCategoryPermanent
		}
		if ec.retryableErrors[agentErr.Code] {
			return ErrorCategoryRetryable
		}
		if ec.criticalErrors[agentErr.Code] {
			return ErrorCategoryCritical
		}
	}

	// 默认分类为瞬时错误
	return ErrorCategoryTransient
}

// ErrorCategory 错误类别
type ErrorCategory string

const (
	ErrorCategoryTransient ErrorCategory = "TRANSIENT" // 瞬时错误
	ErrorCategoryPermanent ErrorCategory = "PERMANENT" // 永久错误
	ErrorCategoryRetryable ErrorCategory = "RETRYABLE" // 可重试错误
	ErrorCategoryCritical  ErrorCategory = "CRITICAL"  // 关键错误
	ErrorCategoryUnknown   ErrorCategory = "UNKNOWN"   // 未知错误
)

// CircuitBreaker 熔断器
type CircuitBreaker struct {
	config      *RecoveryConfig
	state       CircuitState
	failures    int64
	successes   int64
	lastFailure time.Time
	mu          sync.RWMutex
}

// NewCircuitBreaker 创建熔断器
func NewCircuitBreaker(config *RecoveryConfig) *CircuitBreaker {
	return &CircuitBreaker{
		config: config,
		state:  CircuitStateClosed,
	}
}

// AllowRequest 检查是否允许请求
func (cb *CircuitBreaker) AllowRequest() bool {
	cb.mu.RLock()
	defer cb.mu.RUnlock()

	switch cb.state {
	case CircuitStateClosed:
		return true
	case CircuitStateOpen:
		// 检查是否应该进入半开状态
		if time.Since(cb.lastFailure) >= cb.config.Timeout {
			cb.mu.RUnlock()
			cb.mu.Lock()
			if cb.state == CircuitStateOpen {
				cb.state = CircuitStateHalfOpen
				cb.successes = 0
			}
			cb.mu.Unlock()
			cb.mu.RLock()
			return true
		}
		return false
	case CircuitStateHalfOpen:
		return true
	default:
		return true
	}
}

// OnSuccess 记录成功
func (cb *CircuitBreaker) OnSuccess() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case CircuitStateClosed:
		atomic.AddInt64(&cb.successes, 1)
	case CircuitStateHalfOpen:
		atomic.AddInt64(&cb.successes, 1)
		if atomic.LoadInt64(&cb.successes) >= int64(cb.config.SuccessThreshold) {
			cb.state = CircuitStateClosed
			atomic.StoreInt64(&cb.failures, 0)
			atomic.StoreInt64(&cb.successes, 0)
			Logger.Info().Msg("Circuit breaker closed - service recovered")
		}
	case CircuitStateOpen:
		// 不应该在打开状态下记录成功
	}
}

// OnFailure 记录失败
func (cb *CircuitBreaker) OnFailure() {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case CircuitStateClosed:
		atomic.AddInt64(&cb.failures, 1)
		if atomic.LoadInt64(&cb.failures) >= int64(cb.config.FailureThreshold) {
			cb.state = CircuitStateOpen
			cb.lastFailure = time.Now()
			Logger.Warn().Msg("Circuit breaker opened - service unavailable")
		}
	case CircuitStateHalfOpen:
		cb.state = CircuitStateOpen
		cb.lastFailure = time.Now()
		Logger.Warn().Msg("Circuit breaker reopened - recovery failed")
	case CircuitStateOpen:
		// 已经是打开状态，更新失败时间
		cb.lastFailure = time.Now()
	}
}

// GetState 获取当前状态
func (cb *CircuitBreaker) GetState() CircuitState {
	cb.mu.RLock()
	defer cb.mu.RUnlock()
	return cb.state
}

// ErrorRecoveryManager 错误恢复管理器
type ErrorRecoveryManager struct {
	config     *RecoveryConfig
	classifier *ErrorClassifier
	breaker    *CircuitBreaker
	stats      *RecoveryStats
	statsMu    sync.RWMutex

	// 自动恢复
	healthChecker     HealthChecker
	autoRecoveryTimer *time.Timer

	// 上下文
	tracer trace.Tracer
}

// RecoveryStats 恢复统计信息
type RecoveryStats struct {
	TotalAttempts        int64         // 总尝试次数
	SuccessfulRecoveries int64         // 成功恢复次数
	FailedRecoveries     int64         // 失败恢复次数
	CircuitBreakerTrips  int64         // 熔断器触发次数
	AvgRecoveryTime      time.Duration // 平均恢复时间
	LastError            error         // 最后一个错误
	LastErrorTime        time.Time     // 最后错误时间
}

// HealthChecker 健康检查器接口
type HealthChecker interface {
	CheckHealth(ctx context.Context) bool
	GetHealthStatus() string
}

// NewErrorRecoveryManager 创建错误恢复管理器
func NewErrorRecoveryManager(config *RecoveryConfig, healthChecker HealthChecker) *ErrorRecoveryManager {
	if config == nil {
		config = DefaultRecoveryConfig()
	}

	manager := &ErrorRecoveryManager{
		config:        config,
		classifier:    NewErrorClassifier(),
		breaker:       NewCircuitBreaker(config),
		stats:         &RecoveryStats{},
		healthChecker: healthChecker,
		tracer:        tracer,
	}

	// 启动自动恢复检查
	if config.AutoRecoveryEnabled {
		manager.startAutoRecovery()
	}

	return manager
}

// ExecuteWithRecovery 带恢复机制的执行
func (erm *ErrorRecoveryManager) ExecuteWithRecovery(
	ctx context.Context,
	operation string,
	fn func(context.Context) (interface{}, error),
	fallbackFn func(context.Context, error) (interface{}, error),
) (interface{}, error) {

	ctx, span := erm.tracer.Start(ctx, "ErrorRecoveryManager.ExecuteWithRecovery",
		trace.WithAttributes(
			attribute.String("operation", operation),
		))
	defer span.End()

	// 检查熔断器状态
	if erm.config.CircuitBreakerEnabled && !erm.breaker.AllowRequest() {
		err := fmt.Errorf("circuit breaker is open for operation: %s", operation)
		span.RecordError(err)
		span.SetStatus(codes.Error, "Circuit breaker open")

		// 尝试降级处理
		if erm.config.EnableFallback && fallbackFn != nil {
			Logger.Warn().
				Str("operation", operation).
				Msg("Circuit breaker open, attempting fallback")

			result, fallbackErr := fallbackFn(ctx, err)
			if fallbackErr == nil {
				Logger.Info().
					Str("operation", operation).
					Msg("Fallback execution successful")
				return result, nil
			}

			Logger.Error().
				Str("operation", operation).
				Err(fallbackErr).
				Msg("Fallback execution failed")
		}

		return nil, err
	}

	// 执行带重试的操作
	result, err := erm.executeWithRetry(ctx, operation, fn)

	// 更新熔断器状态
	if err != nil {
		if erm.config.CircuitBreakerEnabled {
			erm.breaker.OnFailure()
		}
		erm.recordFailure(operation, err)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	} else {
		if erm.config.CircuitBreakerEnabled {
			erm.breaker.OnSuccess()
		}
		erm.recordSuccess(operation)
		span.SetStatus(codes.Ok, "Operation successful")
	}

	return result, err
}

// executeWithRetry 带重试的执行
func (erm *ErrorRecoveryManager) executeWithRetry(
	ctx context.Context,
	operation string,
	fn func(context.Context) (interface{}, error),
) (interface{}, error) {

	var lastErr error

	for attempt := 0; attempt <= erm.config.MaxRetries; attempt++ {
		// 检查上下文是否取消
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		// 执行操作
		result, err := fn(ctx)
		if err == nil {
			return result, nil
		}

		lastErr = err
		errorCategory := erm.classifier.ClassifyError(err)

		// 检查是否应该重试
		if !erm.shouldRetry(errorCategory, attempt) {
			Logger.Debug().
				Str("operation", operation).
				Str("error_category", string(errorCategory)).
				Int("attempt", attempt).
				Msg("Not retrying error")
			break
		}

		// 计算延迟时间
		delay := erm.calculateDelay(attempt)

		Logger.Warn().
			Str("operation", operation).
			Err(err).
			Int("attempt", attempt).
			Int("max_retries", erm.config.MaxRetries).
			Dur("delay", delay).
			Msg("Operation failed, retrying")

		// 等待重试延迟
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	return nil, lastErr
}

// shouldRetry 判断是否应该重试
func (erm *ErrorRecoveryManager) shouldRetry(category ErrorCategory, attempt int) bool {
	if attempt >= erm.config.MaxRetries {
		return false
	}

	switch category {
	case ErrorCategoryPermanent:
		return false
	case ErrorCategoryCritical:
		return false
	case ErrorCategoryTransient:
		return true
	case ErrorCategoryRetryable:
		return true
	default:
		return attempt < 2 // 未知错误最多重试2次
	}
}

// calculateDelay 计算重试延迟
func (erm *ErrorRecoveryManager) calculateDelay(attempt int) time.Duration {
	// 指数退避
	delay := time.Duration(float64(erm.config.BaseRetryDelay) *
		pow(erm.config.BackoffMultiplier, float64(attempt)))

	// 限制最大延迟
	if delay > erm.config.MaxRetryDelay {
		delay = erm.config.MaxRetryDelay
	}

	// 添加抖动
	if erm.config.Jitter > 0 {
		jitter := time.Duration(float64(delay) * erm.config.Jitter * (0.5 - float64(randFloat())))
		delay += jitter
	}

	return delay
}

// Helper function for exponentiation
func pow(base, exp float64) float64 {
	return float64(int64(1) << uint64(exp)) // 简化实现
}

// Helper function for random float
func randFloat() float64 {
	return float64(time.Now().UnixNano()%1000000) / 1000000.0
}

// recordSuccess 记录成功
func (erm *ErrorRecoveryManager) recordSuccess(operation string) {
	erm.statsMu.Lock()
	defer erm.statsMu.Unlock()

	erm.stats.TotalAttempts++
	erm.stats.SuccessfulRecoveries++

	Logger.Debug().
		Str("operation", operation).
		Int64("total_attempts", erm.stats.TotalAttempts).
		Int64("successful_recoveries", erm.stats.SuccessfulRecoveries).
		Msg("Operation successful")
}

// recordFailure 记录失败
func (erm *ErrorRecoveryManager) recordFailure(operation string, err error) {
	erm.statsMu.Lock()
	defer erm.statsMu.Unlock()

	erm.stats.TotalAttempts++
	erm.stats.FailedRecoveries++
	erm.stats.LastError = err
	erm.stats.LastErrorTime = time.Now()

	Logger.Error().
		Str("operation", operation).
		Err(err).
		Int64("total_attempts", erm.stats.TotalAttempts).
		Int64("failed_recoveries", erm.stats.FailedRecoveries).
		Msg("Operation failed")
}

// startAutoRecovery 启动自动恢复
func (erm *ErrorRecoveryManager) startAutoRecovery() {
	if erm.healthChecker == nil {
		return
	}

	erm.autoRecoveryTimer = time.AfterFunc(erm.config.RecoveryCheckInterval, func() {
		erm.performHealthCheck()
		erm.autoRecoveryTimer.Reset(erm.config.RecoveryCheckInterval)
	})
}

// performHealthCheck 执行健康检查
func (erm *ErrorRecoveryManager) performHealthCheck() {
	ctx, cancel := context.WithTimeout(context.Background(), erm.config.HealthCheckTimeout)
	defer cancel()

	healthy := erm.healthChecker.CheckHealth(ctx)
	status := erm.healthChecker.GetHealthStatus()

	Logger.Debug().
		Bool("healthy", healthy).
		Str("status", status).
		Msg("Health check completed")

	if healthy && erm.breaker.GetState() == CircuitStateOpen {
		// 尝试重置熔断器
		erm.breaker.mu.Lock()
		if erm.breaker.state == CircuitStateOpen {
			erm.breaker.state = CircuitStateHalfOpen
			erm.breaker.successes = 0
			Logger.Info().Msg("Health check passed, moving circuit breaker to half-open state")
		}
		erm.breaker.mu.Unlock()
	}
}

// GetStats 获取恢复统计信息
func (erm *ErrorRecoveryManager) GetStats() *RecoveryStats {
	erm.statsMu.RLock()
	defer erm.statsMu.RUnlock()

	// 返回副本
	stats := *erm.stats
	return &stats
}

// GetCircuitBreakerState 获取熔断器状态
func (erm *ErrorRecoveryManager) GetCircuitBreakerState() CircuitState {
	return erm.breaker.GetState()
}

// ResetCircuitBreaker 重置熔断器
func (erm *ErrorRecoveryManager) ResetCircuitBreaker() {
	erm.breaker.mu.Lock()
	defer erm.breaker.mu.Unlock()

	erm.breaker.state = CircuitStateClosed
	atomic.StoreInt64(&erm.breaker.failures, 0)
	atomic.StoreInt64(&erm.breaker.successes, 0)
	erm.breaker.lastFailure = time.Time{}

	Logger.Info().Msg("Circuit breaker manually reset")
}

// Close 关闭恢复管理器
func (erm *ErrorRecoveryManager) Close() {
	if erm.autoRecoveryTimer != nil {
		erm.autoRecoveryTimer.Stop()
	}

	Logger.Info().Msg("Error recovery manager closed")
}

// EnhancedAgentError 增强的Agent错误类型
type EnhancedAgentError struct {
	*AgentError
	StackTrace       string        // 堆栈跟踪
	RecoveryAttempts int           // 恢复尝试次数
	Recovered        bool          // 是否已恢复
	RecoveryTime     time.Duration // 恢复耗时
}

// NewEnhancedAgentError 创建增强的Agent错误
func NewEnhancedAgentError(code ErrorCode, message string, cause error) *EnhancedAgentError {
	stackTrace := captureStackTrace()

	return &EnhancedAgentError{
		AgentError: NewAgentError(code, message, cause),
		StackTrace: stackTrace,
	}
}

// captureStackTrace 捕获堆栈跟踪
func captureStackTrace() string {
	buf := make([]byte, 1024)
	n := runtime.Stack(buf, false)
	return string(buf[:n])
}

// WithRecoveryAttempts 设置恢复尝试次数
func (eae *EnhancedAgentError) WithRecoveryAttempts(attempts int) *EnhancedAgentError {
	eae.RecoveryAttempts = attempts
	return eae
}

// MarkRecovered 标记为已恢复
func (eae *EnhancedAgentError) MarkRecovered(duration time.Duration) *EnhancedAgentError {
	eae.Recovered = true
	eae.RecoveryTime = duration
	return eae
}
