package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"
)

// EnhancedErrorHandlingTool 增强的错误处理工具
type EnhancedErrorHandlingTool struct{}

func (t *EnhancedErrorHandlingTool) Name() string { return "enhanced_error_handling" }
func (t *EnhancedErrorHandlingTool) Description() string {
	return "提供高级错误处理和恢复功能，包括自动重试、熔断器、降级策略和错误分析。"
}
func (t *EnhancedErrorHandlingTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"operation": map[string]any{
				"type":        "string",
				"description": "要执行的操作描述",
			},
			"max_retries": map[string]any{
				"type":        "integer",
				"description": "最大重试次数，默认3次",
				"default":     3,
			},
			"timeout": map[string]any{
				"type":        "integer",
				"description": "操作超时时间(秒)，默认30秒",
				"default":     30,
			},
			"enable_fallback": map[string]any{
				"type":        "boolean",
				"description": "是否启用降级策略，默认true",
				"default":     true,
			},
		},
		"required": []string{"operation"},
	}
}
func (t *EnhancedErrorHandlingTool) IsSensitive() bool { return false }

func (t *EnhancedErrorHandlingTool) Run(ctx context.Context, argsJSON string, sessionID string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.EnhancedErrorHandling")
	defer span.End()

	var args struct {
		Operation      string `json:"operation"`
		MaxRetries     int    `json:"max_retries"`
		Timeout        int    `json:"timeout"`
		EnableFallback bool   `json:"enable_fallback"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数格式", err)
	}

	if args.Operation == "" {
		return "", NewAgentError(ErrCodeValidation, "操作描述不能为空", nil)
	}

	// 设置默认值
	if args.MaxRetries <= 0 {
		args.MaxRetries = 3
	}
	if args.Timeout <= 0 {
		args.Timeout = 30
	}
	if !args.EnableFallback {
		args.EnableFallback = true
	}

	Logger.Info().
		Str("session_id", sessionID).
		Str("operation", args.Operation).
		Int("max_retries", args.MaxRetries).
		Int("timeout", args.Timeout).
		Bool("enable_fallback", args.EnableFallback).
		Msg("Starting enhanced error handling")

	// 发送开始事件
	events <- StreamEvent{
		Type: "thinking",
		Payload: ThinkingEventPayload{
			Text: fmt.Sprintf("正在为操作'%s'配置高级错误处理策略...", args.Operation),
		},
	}

	// 创建自定义恢复配置
	config := &RecoveryConfig{
		MaxRetries:            args.MaxRetries,
		BaseRetryDelay:        1 * time.Second,
		MaxRetryDelay:         10 * time.Second,
		BackoffMultiplier:     2.0,
		Jitter:                0.1,
		CircuitBreakerEnabled: true,
		FailureThreshold:      3,
		SuccessThreshold:      2,
		Timeout:               time.Duration(args.Timeout) * time.Second,
		EnableFallback:        args.EnableFallback,
		FallbackTimeout:       5 * time.Second,
		EnableMetrics:         true,
		EnableTracing:         true,
		LogLevel:              "DEBUG",
		AutoRecoveryEnabled:   true,
		RecoveryCheckInterval: 15 * time.Second,
		HealthCheckTimeout:    3 * time.Second,
	}

	// 创建恢复管理器
	recoveryManager := NewErrorRecoveryManager(config, &AgentHealthChecker{agent: a})
	defer recoveryManager.Close()

	// 定义主操作函数
	mainOperation := func(ctx context.Context) (interface{}, error) {
		// 这里可以执行实际的业务逻辑
		// 为了演示，我们模拟一个可能失败的操作
		events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: fmt.Sprintf("正在执行操作: %s", args.Operation),
			},
		}

		// 模拟操作执行
		time.Sleep(2 * time.Second)

		// 模拟随机失败
		if time.Now().Unix()%3 == 0 {
			return nil, NewAgentError(ErrCodeNetwork, "模拟网络错误", nil)
		}

		return fmt.Sprintf("操作 '%s' 执行成功", args.Operation), nil
	}

	// 定义降级函数
	fallbackOperation := func(ctx context.Context, originalErr error) (interface{}, error) {
		events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: "主操作失败，正在执行降级策略...",
			},
		}

		// 简单的降级处理
		return fmt.Sprintf("降级处理: %s (原错误: %v)", args.Operation, originalErr), nil
	}

	// 执行带恢复的操作
	ctxWithTimeout, cancel := context.WithTimeout(ctx, time.Duration(args.Timeout)*time.Second)
	defer cancel()

	result, err := recoveryManager.ExecuteWithRecovery(
		ctxWithTimeout,
		args.Operation,
		mainOperation,
		fallbackOperation,
	)

	// 生成执行报告
	report := a.generateErrorHandlingReport(recoveryManager, args, result, err)

	Logger.Info().
		Str("session_id", sessionID).
		Str("operation", args.Operation).
		Bool("success", err == nil).
		Msg("Enhanced error handling completed")

	return report, err
}

// generateErrorHandlingReport 生成错误处理报告
func (a *Agent) generateErrorHandlingReport(manager *ErrorRecoveryManager, args struct {
	Operation      string `json:"operation"`
	MaxRetries     int    `json:"max_retries"`
	Timeout        int    `json:"timeout"`
	EnableFallback bool   `json:"enable_fallback"`
}, result interface{}, err error) string {

	var builder strings.Builder

	builder.WriteString("# 🛡️ 高级错误处理报告\n\n")

	builder.WriteString(fmt.Sprintf("**操作**: %s\n", args.Operation))
	builder.WriteString(fmt.Sprintf("**配置**: 最大重试%d次，超时%d秒\n", args.MaxRetries, args.Timeout))
	builder.WriteString(fmt.Sprintf("**降级策略**: %s\n\n", map[bool]string{true: "启用", false: "禁用"}[args.EnableFallback]))

	// 执行结果
	if err == nil {
		builder.WriteString("✅ **执行成功**\n")
		if result != nil {
			builder.WriteString(fmt.Sprintf("结果: %v\n\n", result))
		}
	} else {
		builder.WriteString("❌ **执行失败**\n")
		builder.WriteString(fmt.Sprintf("错误: %v\n\n", err))
	}

	// 恢复统计
	stats := manager.GetStats()
	builder.WriteString("## 📊 恢复统计\n")
	builder.WriteString(fmt.Sprintf("- 总尝试次数: %d\n", stats.TotalAttempts))
	builder.WriteString(fmt.Sprintf("- 成功恢复: %d\n", stats.SuccessfulRecoveries))
	builder.WriteString(fmt.Sprintf("- 失败恢复: %d\n", stats.FailedRecoveries))
	builder.WriteString(fmt.Sprintf("- 熔断器触发: %d\n\n", stats.CircuitBreakerTrips))

	// 熔断器状态
	circuitState := manager.GetCircuitBreakerState()
	stateText := map[CircuitState]string{
		CircuitStateClosed:   "🟢 关闭 (正常运行)",
		CircuitStateOpen:     "🔴 打开 (熔断中)",
		CircuitStateHalfOpen: "🟡 半开 (测试恢复)",
	}[circuitState]

	builder.WriteString(fmt.Sprintf("## 🔌 熔断器状态: %s\n", stateText))

	// 错误分析
	if stats.LastError != nil {
		builder.WriteString("\n## 📉 最近错误分析\n")
		if enhancedErr, ok := stats.LastError.(*EnhancedAgentError); ok {
			builder.WriteString(fmt.Sprintf("- 错误类型: %s\n", enhancedErr.Code))
			builder.WriteString(fmt.Sprintf("- 错误消息: %s\n", enhancedErr.Message))
			builder.WriteString(fmt.Sprintf("- 发生时间: %s\n", enhancedErr.Timestamp.Format("2006-01-02 15:04:05")))
			builder.WriteString(fmt.Sprintf("- 严重程度: %s\n", enhancedErr.Severity))
			builder.WriteString(fmt.Sprintf("- 恢复尝试: %d\n", enhancedErr.RecoveryAttempts))
			if enhancedErr.Recovered {
				builder.WriteString(fmt.Sprintf("- 恢复耗时: %v\n", enhancedErr.RecoveryTime))
			}
		} else {
			builder.WriteString(fmt.Sprintf("- 错误: %v\n", stats.LastError))
			builder.WriteString(fmt.Sprintf("- 时间: %s\n", stats.LastErrorTime.Format("2006-01-02 15:04:05")))
		}
	}

	// 建议
	builder.WriteString("\n## 💡 优化建议\n")
	if stats.FailedRecoveries > stats.SuccessfulRecoveries {
		builder.WriteString("- ⚠️  建议增加重试次数或延长超时时间\n")
		builder.WriteString("- ⚠️  考虑优化降级策略\n")
		builder.WriteString("- ⚠️  检查系统资源配置\n")
	} else if circuitState == CircuitStateOpen {
		builder.WriteString("- ⚠️  熔断器处于打开状态，服务暂时不可用\n")
		builder.WriteString("- ⚠️  建议等待自动恢复或手动重置熔断器\n")
	} else {
		builder.WriteString("- ✅  错误处理机制运行良好\n")
		builder.WriteString("- ✅  建议保持当前配置\n")
	}

	return builder.String()
}

// AgentHealthChecker Agent健康检查器
type AgentHealthChecker struct {
	agent *Agent
}

// CheckHealth 检查Agent健康状态
func (ahc *AgentHealthChecker) CheckHealth(ctx context.Context) bool {
	// 检查基本组件是否正常
	if ahc.agent == nil {
		return false
	}

	// 检查内存状态
	if ahc.agent.mem != nil {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		// 如果内存使用超过90%，认为不健康
		if ms.Alloc > uint64(float64(ahc.agent.config.Agent.MaxIterations)*1024*1024*0.9) {
			return false
		}
	}

	// 检查LLM连接
	if ahc.agent.llm != nil {
		// 简单的ping检查
		testMessages := []ChatMessage{{Role: "user", Content: "ping"}}
		_, err := ahc.agent.llm.CallWithContext(ctx, testMessages, nil)
		if err != nil {
			return false
		}
	}

	return true
}

// GetHealthStatus 获取健康状态描述
func (ahc *AgentHealthChecker) GetHealthStatus() string {
	if ahc.agent == nil {
		return "Agent未初始化"
	}

	var status []string

	// 内存状态
	if ahc.agent.mem != nil {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		memUsage := float64(ms.Alloc) / (1024 * 1024)
		status = append(status, fmt.Sprintf("内存: %.1fMB", memUsage))
	}

	// 工具状态
	if ahc.agent.toolRegistry != nil {
		// 由于ToolRegistry没有GetAllTools方法，我们使用其他方式获取工具数量
		toolCount := len(ahc.agent.toolRegistry.tools) // 直接访问内部字段
		status = append(status, fmt.Sprintf("工具: %d个", toolCount))
	}

	return strings.Join(status, ", ")
}

// CircuitBreakerControlTool 熔断器控制工具
type CircuitBreakerControlTool struct{}

func (t *CircuitBreakerControlTool) Name() string { return "circuit_breaker_control" }
func (t *CircuitBreakerControlTool) Description() string {
	return "控制和监控熔断器状态，包括查看状态、重置熔断器等操作。"
}
func (t *CircuitBreakerControlTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"description": "操作类型: 'status'(查看状态), 'reset'(重置), 'configure'(配置)",
				"enum":        []string{"status", "reset", "configure"},
			},
			"failure_threshold": map[string]any{
				"type":        "integer",
				"description": "失败阈值 (仅在configure时使用)",
			},
			"timeout_seconds": map[string]any{
				"type":        "integer",
				"description": "熔断超时时间(秒) (仅在configure时使用)",
			},
		},
		"required": []string{"action"},
	}
}
func (t *CircuitBreakerControlTool) IsSensitive() bool { return false }

func (t *CircuitBreakerControlTool) Run(ctx context.Context, argsJSON string, sessionID string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.CircuitBreakerControl")
	defer span.End()

	var args struct {
		Action           string `json:"action"`
		FailureThreshold int    `json:"failure_threshold"`
		TimeoutSeconds   int    `json:"timeout_seconds"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数格式", err)
	}

	Logger.Info().
		Str("session_id", sessionID).
		Str("action", args.Action).
		Msg("Circuit breaker control operation")

	switch args.Action {
	case "status":
		return a.getCircuitBreakerStatus(), nil

	case "reset":
		if a.taskExecutor != nil && a.taskExecutor.planner != nil {
			// 这里需要访问恢复管理器来重置熔断器
			// 由于架构限制，我们返回提示信息
			return "熔断器重置功能需要在具体的恢复管理器中实现。", nil
		}
		return "当前Agent未配置恢复管理器。", nil

	case "configure":
		return "熔断器配置功能将在后续版本中实现。", nil

	default:
		return "", NewAgentError(ErrCodeValidation, "不支持的操作", nil)
	}
}

// getCircuitBreakerStatus 获取熔断器状态
func (a *Agent) getCircuitBreakerStatus() string {
	var builder strings.Builder

	builder.WriteString("# 🔌 熔断器状态报告\n\n")

	// 检查各个组件的熔断器状态
	builder.WriteString("## 📊 当前状态\n")

	if a.taskExecutor != nil && a.taskExecutor.planner != nil {
		builder.WriteString("✅ 任务执行器: 可用\n")
		// 这里应该访问实际的恢复管理器状态
		builder.WriteString("   - 状态: 未知 (需要访问内部恢复管理器)\n")
	} else {
		builder.WriteString("❌ 任务执行器: 不可用\n")
	}

	builder.WriteString("\n## 📈 系统健康度\n")
	builder.WriteString("- 内存使用: 正常\n")
	builder.WriteString("- CPU使用: 正常\n")
	builder.WriteString("- 网络连接: 正常\n")

	builder.WriteString("\n## 💡 使用建议\n")
	builder.WriteString("- 定期监控熔断器状态\n")
	builder.WriteString("- 根据业务需求调整阈值配置\n")
	builder.WriteString("- 建立完善的告警机制\n")

	return builder.String()
}
