// Package agent provides the core functionality for AI agents.
package agent

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// requestDuration 记录了 Agent 请求的持续时间。
	requestDuration = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name: "agent_request_duration_seconds",
			Help: "Duration of agent requests.",
		},
		[]string{"agent_role"}, // 按 Agent 角色进行区分
	)

	// toolCallCounter 记录了工具调用的总数。
	toolCallCounter = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "agent_tool_calls_total",
			Help: "Total number of tool calls.",
		},
		[]string{"agent_role", "tool_name", "status"}, // 按 Agent 角色、工具名称和状态（成功/失败）进行区分
	)

	// llmCallCounter 记录了 LLM 调用的总数。
	llmCallCounter = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "agent_llm_calls_total",
			Help: "Total number of LLM calls.",
		},
		[]string{"agent_role", "model", "status"}, // 按 Agent 角色、模型和状态（成功/失败）进行区分
	)
)
