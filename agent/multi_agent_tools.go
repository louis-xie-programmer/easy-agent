// Package agent provides the core functionality for AI agents.
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// =================================================================================
//
//	多 Agent 协作工具参数结构体 (Multi-Agent Tool Argument Structs)
//
// =================================================================================

// UpdateKnowledgeBaseArgs 定义了 `update_knowledge_base` 工具所需的参数。
// 注意：这个结构体已经在 knowledge.go 中定义，所以这里不需要重复定义

// RequestUserFeedbackArgs 定义了 `request_user_feedback` 工具所需的参数。
type RequestUserFeedbackArgs struct {
	Question string   `json:"question"`          // 向用户提出的问题。
	Options  []string `json:"options,omitempty"` // （可选）提供给用户的选项列表。
}

// =================================================================================
//
//	多 Agent 协作工具实现 (Multi-Agent Tool Implementations)
//
// =================================================================================

// CallCoderGeneralTool 将编码任务委托给 "coder_general" Agent。
type CallCoderGeneralTool struct{}

func (t *CallCoderGeneralTool) Name() string { return "call_coder_general" }
func (t *CallCoderGeneralTool) Description() string {
	return "将编码任务委托给 Coder Agent。用于编写、修改或审查代码。"
}
func (t *CallCoderGeneralTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":        map[string]any{"type": "string", "description": "任务类型, 例如 'string'"},
					"description": map[string]any{"type": "string", "description": "要执行的编码任务的详细描述。"},
				},
				"required": []string{"type", "description"},
			},
		},
		"required": []string{"task"},
	}
}
func (t *CallCoderGeneralTool) IsSensitive() bool { return false }
func (t *CallCoderGeneralTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.CallCoderGeneral") // 更新追踪名称
	defer span.End()

	// 尝试解析标准格式参数
	var argsStandard struct {
		Task struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"task"`
	}

	// 尝试解析简化的字符串格式参数
	var argsSimple struct {
		Task string `json:"task"`
	}

	errStandard := json.Unmarshal([]byte(argsJSON), &argsStandard)
	errSimple := json.Unmarshal([]byte(argsJSON), &argsSimple)

	var taskDescription string

	if errStandard == nil && argsStandard.Task.Description != "" {
		// 使用标准格式
		taskDescription = argsStandard.Task.Description
	} else if errSimple == nil && argsSimple.Task != "" {
		// 使用简化格式
		taskDescription = argsSimple.Task
	} else {
		// 如果两种格式都不匹配，尝试解析为纯字符串描述
		var rawArgs map[string]interface{}
		if err := json.Unmarshal([]byte(argsJSON), &rawArgs); err == nil {
			// 查找可能包含任务描述的字段
			if desc, ok := rawArgs["task"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["description"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["question"].(string); ok {
				taskDescription = desc
			} else {
				// 如果以上都不匹配，返回验证错误
				return "", NewAgentError(ErrCodeValidation, "无效的参数", fmt.Errorf("无法解析任务参数，期望包含task字段的对象"))
			}
		} else {
			return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("coder_task", taskDescription).Msg("Foreman 正在调用 Coder Agent")

	// 防止 Agent 调用自己导致无限递归
	if a.role == "coder_general" {
		Logger.Error().Str("calling_agent", a.role).Str("target_agent", "coder_general").Msg("阻止自调用以防止无限递归")
		return "", NewAgentError(ErrCodeToolExec, "不允许 Coder General Agent 调用自己", nil)
	}

	// 从当前 Agent (foreman) 的 `otherAgents` 引用中找到 "coder_general" Agent。
	coderAgent, ok := a.otherAgents["coder_general"]
	if !ok {
		Logger.Error().Str("foreman_agent", a.role).Msg("在 otherAgents 映射中未找到 Coder Agent")
		return "", NewAgentError(ErrCodeToolExec, "未找到 coder_general agent", nil)
	}

	// 创建一个新的事件通道，用于接收子 Agent (coder) 的事件流。
	subAgentEvents := make(chan StreamEvent)
	// 在一个新的 goroutine 中启动子 Agent 的主执行循环，实现异步委托。
	go coderAgent.StreamRunWithSessionAndImages(ctx, taskDescription, "", nil, "", subAgentEvents)

	var finalAnswer strings.Builder
	// 监听子 Agent 的事件通道。
	for event := range subAgentEvents {
		// 关键：将子 Agent 的所有事件原封不动地转发到当前 Agent (foreman) 的事件流中。
		// 这使得前端可以透明地看到子 Agent 的所有工作过程。
		events <- event

		// 同时，收集子 Agent 返回的最终答案（通过 "token" 事件）或错误。
		if event.Type == "token" {
			if p, ok := event.Payload.(TokenEventPayload); ok {
				finalAnswer.WriteString(p.Text)
			}
		} else if event.Type == "error" {
			if p, ok := event.Payload.(ErrorEventPayload); ok {
				Logger.Error().Str("coder_agent_error", p.Message).Msg("Coder Agent 返回了一个错误")
				return "", NewAgentError(ErrCodeToolExec, "Coder Agent 返回了一个错误", fmt.Errorf(p.Message))
			}
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("coder_result_preview", truncateString(finalAnswer.String(), 100)).Msg("Coder Agent 已返回结果")
	// 将子 Agent 的最终回答作为此工具的执行结果返回。
	return finalAnswer.String(), nil
}

// CallCoderGoTool 将Go语言编码任务委托给 "coder_go" Agent。
type CallCoderGoTool struct{}

func (t *CallCoderGoTool) Name() string { return "call_coder_go" }
func (t *CallCoderGoTool) Description() string {
	return "将Go语言编码任务委托给 Coder Go Agent。用于编写、修改或审查Go代码。"
}
func (t *CallCoderGoTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":        map[string]any{"type": "string", "description": "任务类型, 例如 'string'"},
					"description": map[string]any{"type": "string", "description": "要执行的Go编码任务的详细描述。"},
				},
				"required": []string{"type", "description"},
			},
		},
		"required": []string{"task"},
	}
}
func (t *CallCoderGoTool) IsSensitive() bool { return false }
func (t *CallCoderGoTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.CallCoderGo") // 更新追踪名称
	defer span.End()

	// 尝试解析标准格式参数
	var argsStandard struct {
		Task struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"task"`
	}

	// 尝试解析简化的字符串格式参数
	var argsSimple struct {
		Task string `json:"task"`
	}

	errStandard := json.Unmarshal([]byte(argsJSON), &argsStandard)
	errSimple := json.Unmarshal([]byte(argsJSON), &argsSimple)

	var taskDescription string

	if errStandard == nil && argsStandard.Task.Description != "" {
		// 使用标准格式
		taskDescription = argsStandard.Task.Description
	} else if errSimple == nil && argsSimple.Task != "" {
		// 使用简化格式
		taskDescription = argsSimple.Task
	} else {
		// 如果两种格式都不匹配，尝试解析为纯字符串描述
		var rawArgs map[string]interface{}
		if err := json.Unmarshal([]byte(argsJSON), &rawArgs); err == nil {
			// 查找可能包含任务描述的字段
			if desc, ok := rawArgs["task"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["description"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["question"].(string); ok {
				taskDescription = desc
			} else {
				// 如果以上都不匹配，返回验证错误
				return "", NewAgentError(ErrCodeValidation, "无效的参数", fmt.Errorf("无法解析任务参数，期望包含task字段的对象"))
			}
		} else {
			return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("coder_go_task", taskDescription).Msg("Foreman 正在调用 Coder Go Agent")

	// 防止 Agent 调用自己导致无限递归
	if a.role == "coder_go" {
		Logger.Error().Str("calling_agent", a.role).Str("target_agent", "coder_go").Msg("阻止自调用以防止无限递归")
		return "", NewAgentError(ErrCodeToolExec, "不允许 Coder Go Agent 调用自己", nil)
	}

	coderAgent, ok := a.otherAgents["coder_go"]
	if !ok {
		Logger.Error().Str("foreman_agent", a.role).Msg("在 otherAgents 映射中未找到 Coder Go Agent")
		return "", NewAgentError(ErrCodeToolExec, "未找到 coder_go agent", nil)
	}

	subAgentEvents := make(chan StreamEvent)
	go coderAgent.StreamRunWithSessionAndImages(ctx, taskDescription, "", nil, "", subAgentEvents)

	var finalAnswer strings.Builder
	for event := range subAgentEvents {
		events <- event
		if event.Type == "token" {
			if p, ok := event.Payload.(TokenEventPayload); ok {
				finalAnswer.WriteString(p.Text)
			}
		} else if event.Type == "error" {
			if p, ok := event.Payload.(ErrorEventPayload); ok {
				Logger.Error().Str("coder_go_agent_error", p.Message).Msg("Coder Go Agent 返回了一个错误")
				return "", NewAgentError(ErrCodeToolExec, "Coder Go Agent 返回了一个错误", fmt.Errorf(p.Message))
			}
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("coder_go_result_preview", truncateString(finalAnswer.String(), 100)).Msg("Coder Go Agent 已返回结果")
	return finalAnswer.String(), nil
}

// CallCoderPythonTool 将Python语言编码任务委托给 "coder_python" Agent。
type CallCoderPythonTool struct{}

func (t *CallCoderPythonTool) Name() string { return "call_coder_python" }
func (t *CallCoderPythonTool) Description() string {
	return "将Python语言编码任务委托给 Coder Python Agent。用于编写、修改或审查Python代码。"
}
func (t *CallCoderPythonTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":        map[string]any{"type": "string", "description": "任务类型, 例如 'string'"},
					"description": map[string]any{"type": "string", "description": "要执行的Python编码任务的详细描述。"},
				},
				"required": []string{"type", "description"},
			},
		},
		"required": []string{"task"},
	}
}
func (t *CallCoderPythonTool) IsSensitive() bool { return false }
func (t *CallCoderPythonTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.CallCoderPython") // 更新追踪名称
	defer span.End()

	// 尝试解析标准格式参数
	var argsStandard struct {
		Task struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"task"`
	}

	// 尝试解析简化的字符串格式参数
	var argsSimple struct {
		Task string `json:"task"`
	}

	errStandard := json.Unmarshal([]byte(argsJSON), &argsStandard)
	errSimple := json.Unmarshal([]byte(argsJSON), &argsSimple)

	var taskDescription string

	if errStandard == nil && argsStandard.Task.Description != "" {
		// 使用标准格式
		taskDescription = argsStandard.Task.Description
	} else if errSimple == nil && argsSimple.Task != "" {
		// 使用简化格式
		taskDescription = argsSimple.Task
	} else {
		// 如果两种格式都不匹配，尝试解析为纯字符串描述
		var rawArgs map[string]interface{}
		if err := json.Unmarshal([]byte(argsJSON), &rawArgs); err == nil {
			// 查找可能包含任务描述的字段
			if desc, ok := rawArgs["task"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["description"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["question"].(string); ok {
				taskDescription = desc
			} else {
				// 如果以上都不匹配，返回验证错误
				return "", NewAgentError(ErrCodeValidation, "无效的参数", fmt.Errorf("无法解析任务参数，期望包含task字段的对象"))
			}
		} else {
			return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("coder_python_task", taskDescription).Msg("Foreman 正在调用 Coder Python Agent")

	// 防止 Agent 调用自己导致无限递归
	if a.role == "coder_python" {
		Logger.Error().Str("calling_agent", a.role).Str("target_agent", "coder_python").Msg("阻止自调用以防止无限递归")
		return "", NewAgentError(ErrCodeToolExec, "不允许 Coder Python Agent 调用自己", nil)
	}

	coderAgent, ok := a.otherAgents["coder_python"]
	if !ok {
		Logger.Error().Str("foreman_agent", a.role).Msg("在 otherAgents 映射中未找到 Coder Python Agent")
		return "", NewAgentError(ErrCodeToolExec, "未找到 coder_python agent", nil)
	}

	subAgentEvents := make(chan StreamEvent)
	go coderAgent.StreamRunWithSessionAndImages(ctx, taskDescription, "", nil, "", subAgentEvents)

	var finalAnswer strings.Builder
	for event := range subAgentEvents {
		events <- event
		if event.Type == "token" {
			if p, ok := event.Payload.(TokenEventPayload); ok {
				finalAnswer.WriteString(p.Text)
			}
		} else if event.Type == "error" {
			if p, ok := event.Payload.(ErrorEventPayload); ok {
				Logger.Error().Str("coder_python_agent_error", p.Message).Msg("Coder Python Agent 返回了一个错误")
				return "", NewAgentError(ErrCodeToolExec, "Coder Python Agent 返回了一个错误", fmt.Errorf(p.Message))
			}
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("coder_python_result_preview", truncateString(finalAnswer.String(), 100)).Msg("Coder Python Agent 已返回结果")
	return finalAnswer.String(), nil
}

// CallResearcherTool 将研究任务委托给 "researcher" Agent。
type CallResearcherTool struct{}

func (t *CallResearcherTool) Name() string { return "call_researcher" }
func (t *CallResearcherTool) Description() string {
	return "将研究任务委托给 Researcher Agent。用于搜索网页或知识库。"
}
func (t *CallResearcherTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"type":        map[string]any{"type": "string", "description": "任务类型, 例如 'string'"},
					"description": map[string]any{"type": "string", "description": "要执行的研究任务的详细描述。"},
				},
				"required": []string{"type", "description"},
			},
		},
		"required": []string{"task"},
	}
}
func (t *CallResearcherTool) IsSensitive() bool { return false }
func (t *CallResearcherTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.CallResearcher") // 更新追踪名称
	defer span.End()

	// 尝试解析标准格式参数
	var argsStandard struct {
		Task struct {
			Type        string `json:"type"`
			Description string `json:"description"`
		} `json:"task"`
	}

	// 尝试解析简化的字符串格式参数
	var argsSimple struct {
		Task string `json:"task"`
	}

	errStandard := json.Unmarshal([]byte(argsJSON), &argsStandard)
	errSimple := json.Unmarshal([]byte(argsJSON), &argsSimple)

	var taskDescription string

	if errStandard == nil && argsStandard.Task.Description != "" {
		// 使用标准格式
		taskDescription = argsStandard.Task.Description
	} else if errSimple == nil && argsSimple.Task != "" {
		// 使用简化格式
		taskDescription = argsSimple.Task
	} else {
		// 如果两种格式都不匹配，尝试解析为纯字符串描述
		var rawArgs map[string]interface{}
		if err := json.Unmarshal([]byte(argsJSON), &rawArgs); err == nil {
			// 查找可能包含任务描述的字段
			if desc, ok := rawArgs["task"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["description"].(string); ok {
				taskDescription = desc
			} else if desc, ok := rawArgs["question"].(string); ok {
				taskDescription = desc
			} else {
				// 如果以上都不匹配，返回验证错误
				return "", NewAgentError(ErrCodeValidation, "无效的参数", fmt.Errorf("无法解析任务参数，期望包含task字段的对象"))
			}
		} else {
			return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("researcher_task", taskDescription).Msg("Foreman 正在调用 Researcher Agent")

	// 防止 Agent 调用自己导致无限递归
	if a.role == "researcher" {
		Logger.Error().Str("calling_agent", a.role).Str("target_agent", "researcher").Msg("阻止自调用以防止无限递归")
		return "", NewAgentError(ErrCodeToolExec, "不允许 Researcher Agent 调用自己", nil)
	}

	// 找到 "researcher" Agent。
	researcherAgent, ok := a.otherAgents["researcher"]
	if !ok {
		Logger.Error().Str("foreman_agent", a.role).Msg("在 otherAgents 映射中未找到 Researcher Agent")
		return "", NewAgentError(ErrCodeToolExec, "未找到 researcher agent", nil)
	}

	subAgentEvents := make(chan StreamEvent)
	go researcherAgent.StreamRunWithSessionAndImages(ctx, taskDescription, "", nil, "", subAgentEvents)

	var finalAnswer strings.Builder
	for event := range subAgentEvents {
		events <- event
		if event.Type == "token" {
			if p, ok := event.Payload.(TokenEventPayload); ok {
				finalAnswer.WriteString(p.Text)
			}
		} else if event.Type == "error" {
			if p, ok := event.Payload.(ErrorEventPayload); ok {
				Logger.Error().Str("researcher_agent_error", p.Message).Msg("Researcher Agent 返回了一个错误")
				return "", NewAgentError(ErrCodeToolExec, "Researcher Agent 返回了一个错误", fmt.Errorf(p.Message))
			}
		}
	}

	Logger.Info().Str("foreman_agent", a.role).Str("researcher_result_preview", truncateString(finalAnswer.String(), 100)).Msg("Researcher Agent 已返回结果")
	return finalAnswer.String(), nil
}
