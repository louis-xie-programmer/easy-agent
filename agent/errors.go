// Package agent provides the core functionality for AI agents.
package agent

import (
	"encoding/json"
	"fmt"
	"time"
)

// ErrorCode 定义了标准化的错误代码，用于区分不同类型的错误。
type ErrorCode string

const (
	// ErrCodeValidation 表示输入验证失败。
	ErrCodeValidation ErrorCode = "VALIDATION_ERROR"
	// ErrCodeToolExec 表示工具执行失败。
	ErrCodeToolExec ErrorCode = "TOOL_EXECUTION_ERROR"
	// ErrCodeLLMCall 表示与大语言模型的通信失败。
	ErrCodeLLMCall ErrorCode = "LLM_CALL_ERROR"
	// ErrCodeMemory 表示与记忆存储相关的错误。
	ErrCodeMemory ErrorCode = "MEMORY_ERROR"
	// ErrCodeSecurity 表示安全相关的错误（如权限不足、路径遍历等）。
	ErrCodeSecurity ErrorCode = "SECURITY_ERROR"
	// ErrCodeResourceExhausted 表示资源耗尽错误（如内存不足、并发限制等）。
	ErrCodeResourceExhausted ErrorCode = "RESOURCE_EXHAUSTED_ERROR"
	// ErrCodeTimeout 表示操作超时。
	ErrCodeTimeout ErrorCode = "TIMEOUT_ERROR"
	// ErrCodeNetwork 表示网络相关错误。
	ErrCodeNetwork ErrorCode = "NETWORK_ERROR"
	// ErrCodeConfiguration 表示配置错误。
	ErrCodeConfiguration ErrorCode = "CONFIGURATION_ERROR"
	// ErrCodeUnknown 表示未知或未分类的错误。
	ErrCodeUnknown ErrorCode = "UNKNOWN_ERROR"
)

// AgentError 是一个结构化的错误类型，用于在 Agent 系统中传递错误信息。
// 它包含了错误代码、人类可读的消息、可选的详细信息以及原始的底层错误。
type AgentError struct {
	Code      ErrorCode      `json:"code"`               // 错误代码
	Message   string         `json:"message"`            // 简短的、人类可读的错误消息
	Details   string         `json:"details,omitempty"`  // （可选）更详细的错误描述或上下文
	Cause     error          `json:"-"`                  // 原始的底层错误，不会被序列化到 JSON 中
	Context   map[string]any `json:"context,omitempty"`  // 错误上下文信息
	Timestamp time.Time      `json:"timestamp"`          // 错误发生时间
	Severity  string         `json:"severity,omitempty"` // 错误严重程度
}

// Error 实现了 Go 的 error 接口。
func (e *AgentError) Error() string {
	baseMsg := fmt.Sprintf("[%s] %s", e.Code, e.Message)
	if e.Details != "" {
		baseMsg = fmt.Sprintf("%s: %s", baseMsg, e.Details)
	}
	if e.Cause != nil {
		baseMsg = fmt.Sprintf("%s: %v", baseMsg, e.Cause)
	}
	return baseMsg
}

// MarshalJSON 实现 JSON 序列化，排除 Cause 字段
func (e *AgentError) MarshalJSON() ([]byte, error) {
	type Alias AgentError
	return json.Marshal(&struct {
		*Alias
	}{
		Alias: (*Alias)(e),
	})
}

// Unwrap 提供了对底层错误的支持，以便与 Go 1.13+ 的错误处理（如 errors.Is 和 errors.As）兼容。
func (e *AgentError) Unwrap() error {
	return e.Cause
}

// NewAgentError 是一个辅助函数，用于快速创建一个新的 AgentError。
func NewAgentError(code ErrorCode, message string, cause error) *AgentError {
	return &AgentError{
		Code:      code,
		Message:   message,
		Cause:     cause,
		Timestamp: time.Now(),
		Severity:  "MEDIUM",
	}
}

// NewAgentErrorWithDetails 创建包含详细信息的 AgentError
func NewAgentErrorWithDetails(code ErrorCode, message, details string, cause error) *AgentError {
	return &AgentError{
		Code:      code,
		Message:   message,
		Details:   details,
		Cause:     cause,
		Timestamp: time.Now(),
		Severity:  "MEDIUM",
	}
}

// NewAgentErrorWithContext 创建包含上下文信息的 AgentError
func NewAgentErrorWithContext(code ErrorCode, message string, context map[string]any, cause error) *AgentError {
	return &AgentError{
		Code:      code,
		Message:   message,
		Cause:     cause,
		Context:   context,
		Timestamp: time.Now(),
		Severity:  "MEDIUM",
	}
}

// NewSecurityError 创建安全相关的错误
func NewSecurityError(message, details string, context map[string]any) *AgentError {
	return &AgentError{
		Code:      ErrCodeSecurity,
		Message:   message,
		Details:   details,
		Context:   context,
		Timestamp: time.Now(),
		Severity:  "HIGH",
	}
}

// NewResourceExhaustedError 创建资源耗尽错误
func NewResourceExhaustedError(resource string, limit, current int64) *AgentError {
	context := map[string]any{
		"resource": resource,
		"limit":    limit,
		"current":  current,
	}
	return &AgentError{
		Code:      ErrCodeResourceExhausted,
		Message:   fmt.Sprintf("Resource %s exhausted", resource),
		Details:   fmt.Sprintf("Limit: %d, Current: %d", limit, current),
		Context:   context,
		Timestamp: time.Now(),
		Severity:  "HIGH",
	}
}

// IsCritical 判断错误是否为关键错误
func (e *AgentError) IsCritical() bool {
	return e.Severity == "CRITICAL" ||
		e.Code == ErrCodeSecurity ||
		e.Code == ErrCodeResourceExhausted
}

// AddContext 向错误添加上下文信息
func (e *AgentError) AddContext(key string, value any) {
	if e.Context == nil {
		e.Context = make(map[string]any)
	}
	e.Context[key] = value
}
