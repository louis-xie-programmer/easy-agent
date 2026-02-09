package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// SmartTaskDecompositionTool 智能任务分解工具
type SmartTaskDecompositionTool struct{}

func (t *SmartTaskDecompositionTool) Name() string { return "smart_task_decomposition" }
func (t *SmartTaskDecompositionTool) Description() string {
	return "智能分析用户请求，自动判断是否需要任务分解，并生成最优执行计划。"
}
func (t *SmartTaskDecompositionTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"request": map[string]any{
				"type":        "string",
				"description": "用户的原始请求或任务描述",
			},
			"preferred_approach": map[string]any{
				"type":        "string",
				"description": "首选执行方式: 'auto'(自动判断), 'sequential'(顺序执行), 'parallel'(并行执行)",
				"enum":        []string{"auto", "sequential", "parallel"},
				"default":     "auto",
			},
		},
		"required": []string{"request"},
	}
}
func (t *SmartTaskDecompositionTool) IsSensitive() bool { return false }

func (t *SmartTaskDecompositionTool) Run(ctx context.Context, argsJSON string, sessionID string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.SmartTaskDecomposition")
	defer span.End()

	var args struct {
		Request           string `json:"request"`
		PreferredApproach string `json:"preferred_approach"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数格式", err)
	}

	if args.Request == "" {
		return "", NewAgentError(ErrCodeValidation, "请求内容不能为空", nil)
	}

	if args.PreferredApproach == "" {
		args.PreferredApproach = "auto"
	}

	Logger.Info().
		Str("session_id", sessionID).
		Str("request_preview", truncateString(args.Request, 100)).
		Str("approach", args.PreferredApproach).
		Msg("Starting smart task decomposition")

	// 发送分析开始事件
	events <- StreamEvent{
		Type: "thinking",
		Payload: ThinkingEventPayload{
			Text: "正在分析任务复杂度和执行策略...",
		},
	}

	// 1. 分析任务复杂度
	complexity := a.analyzeRequestComplexity(args.Request)

	// 2. 判断是否需要任务分解
	needDecomposition := a.shouldDecomposeTask(args.Request, complexity, args.PreferredApproach)

	if !needDecomposition {
		// 简单任务，直接执行
		result := fmt.Sprintf("任务分析完成：这是一个相对简单的任务，可以直接执行。\n\n任务描述：%s\n复杂度评分：%.2f/1.0\n推荐策略：直接执行",
			args.Request, complexity.Score)

		events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: "任务较为简单，推荐直接执行",
			},
		}

		return result, nil
	}

	// 3. 生成任务计划
	events <- StreamEvent{
		Type: "thinking",
		Payload: ThinkingEventPayload{
			Text: "任务较复杂，正在生成详细的执行计划...",
		},
	}

	plan, err := a.taskPlanner.GeneratePlan(ctx, args.Request)
	if err != nil {
		Logger.Error().Err(err).Msg("Failed to generate task plan")
		return "", NewAgentError(ErrCodeToolExec, "任务计划生成失败", err)
	}

	// 4. 执行任务计划
	events <- StreamEvent{
		Type: "thinking",
		Payload: ThinkingEventPayload{
			Text: fmt.Sprintf("计划生成完成，共%d个子任务，开始执行...", len(plan.Subtasks)),
		},
	}

	report, err := a.taskExecutor.ExecutePlan(ctx, plan, a, sessionID, events)
	if err != nil {
		Logger.Error().Err(err).Msg("Failed to execute task plan")
		return "", NewAgentError(ErrCodeToolExec, "任务执行失败", err)
	}

	// 5. 生成执行报告
	result := a.formatExecutionReport(report, plan, complexity)

	Logger.Info().
		Int64("plan_id", report.PlanID).
		Int("total_tasks", report.TotalTasks).
		Int("completed_tasks", report.CompletedTasks).
		Float64("success_rate", report.SuccessRate).
		Msg("Task decomposition and execution completed")

	return result, nil
}

// analyzeRequestComplexity 分析请求复杂度
func (a *Agent) analyzeRequestComplexity(request string) *RequestComplexity {
	lowerReq := strings.ToLower(request)

	complexity := &RequestComplexity{
		Score:      0.0,
		Indicators: make([]string, 0),
		Estimate:   ComplexityLevelSimple,
	}

	// 复杂度指标计分
	score := 0.0

	// 关键词分析
	if strings.Contains(lowerReq, "项目") || strings.Contains(lowerReq, "project") {
		score += 0.3
		complexity.Indicators = append(complexity.Indicators, "项目级别任务")
	}

	if strings.Contains(lowerReq, "网站") || strings.Contains(lowerReq, "web") || strings.Contains(lowerReq, "application") {
		score += 0.25
		complexity.Indicators = append(complexity.Indicators, "应用开发任务")
	}

	if strings.Contains(lowerReq, "多个") || strings.Contains(lowerReq, "multi") || strings.Contains(lowerReq, "several") {
		score += 0.2
		complexity.Indicators = append(complexity.Indicators, "多组件任务")
	}

	if strings.Contains(lowerReq, "集成") || strings.Contains(lowerReq, "integration") {
		score += 0.25
		complexity.Indicators = append(complexity.Indicators, "系统集成任务")
	}

	if strings.Contains(lowerReq, "部署") || strings.Contains(lowerReq, "deploy") {
		score += 0.2
		complexity.Indicators = append(complexity.Indicators, "部署任务")
	}

	// 规范化分数到0-1范围
	if score > 1.0 {
		score = 1.0
	}

	complexity.Score = score

	// 确定复杂度等级
	if score < 0.3 {
		complexity.Estimate = ComplexityLevelSimple
	} else if score < 0.7 {
		complexity.Estimate = ComplexityLevelModerate
	} else {
		complexity.Estimate = ComplexityLevelComplex
	}

	return complexity
}

// shouldDecomposeTask 判断是否需要任务分解
func (a *Agent) shouldDecomposeTask(request string, complexity *RequestComplexity, preferredApproach string) bool {
	// 根据首选方法决定
	switch preferredApproach {
	case "sequential":
		return true // 总是分解
	case "parallel":
		return true // 总是分解
	case "auto":
		// 自动判断逻辑
		break
	default:
		// 默认为auto
	}

	// 自动判断条件
	if complexity.Score >= 0.5 {
		return true // 高复杂度任务需要分解
	}

	// 检查明确的分解指示
	lowerReq := strings.ToLower(request)
	decompositionIndicators := []string{
		"分解", "拆分", "分步", "逐步", "分阶段",
		"break down", "split", "step by step", "phase",
	}

	for _, indicator := range decompositionIndicators {
		if strings.Contains(lowerReq, indicator) {
			return true
		}
	}

	return false // 简单任务，无需分解
}

// formatExecutionReport 格式化执行报告
func (a *Agent) formatExecutionReport(report *ExecutionReport, plan *TaskPlan, complexity *RequestComplexity) string {
	var builder strings.Builder

	builder.WriteString("# 📋 智能任务执行报告\n\n")

	builder.WriteString(fmt.Sprintf("**主任务**：%s\n", report.MainTask))
	builder.WriteString(fmt.Sprintf("**复杂度评分**：%.2f/1.0 (%s)\n", complexity.Score, complexity.Estimate))
	builder.WriteString(fmt.Sprintf("**计划ID**：%d\n\n", report.PlanID))

	builder.WriteString("## 📊 执行统计\n")
	builder.WriteString(fmt.Sprintf("- 总任务数：%d\n", report.TotalTasks))
	builder.WriteString(fmt.Sprintf("- 完成任务：%d\n", report.CompletedTasks))
	builder.WriteString(fmt.Sprintf("- 失败任务：%d\n", report.FailedTasks))
	builder.WriteString(fmt.Sprintf("- 成功率：%.1f%%\n", report.SuccessRate*100))
	builder.WriteString(fmt.Sprintf("- 执行时间：%v\n", report.TotalTime))
	builder.WriteString(fmt.Sprintf("- 平均任务时间：%v\n\n", report.AvgTaskTime))

	builder.WriteString("## 📋 任务详情\n")
	for _, subtask := range plan.Subtasks {
		result, exists := report.TaskResults[subtask.ID]
		statusEmoji := "⏳"
		statusText := "待执行"

		if exists {
			if result.Success {
				statusEmoji = "✅"
				statusText = "已完成"
			} else {
				statusEmoji = "❌"
				statusText = "失败"
			}
		} else if subtask.Status == TaskStatusRunning {
			statusEmoji = "🔄"
			statusText = "执行中"
		}

		builder.WriteString(fmt.Sprintf("\n### %s %s - %s\n", statusEmoji, subtask.Title, statusText))
		builder.WriteString(fmt.Sprintf("**类型**：%s  ", subtask.Type))
		builder.WriteString(fmt.Sprintf("**优先级**：%s\n", a.getPriorityText(subtask.Priority)))
		builder.WriteString(fmt.Sprintf("**描述**：%s\n", subtask.Description))

		if exists {
			builder.WriteString(fmt.Sprintf("**执行时间**：%v\n", result.EndTime.Sub(result.StartTime)))
			if !result.Success {
				builder.WriteString(fmt.Sprintf("**错误信息**：%v\n", result.Error))
			} else {
				builder.WriteString(fmt.Sprintf("**执行结果**：%s\n", truncateString(result.Result, 200)))
			}
		}
		builder.WriteString("\n---\n")
	}

	builder.WriteString("\n## 📈 性能分析\n")
	if report.SuccessRate >= 0.9 {
		builder.WriteString("🟢 **优秀** - 任务执行非常成功\n")
	} else if report.SuccessRate >= 0.7 {
		builder.WriteString("🟡 **良好** - 任务执行基本成功\n")
	} else {
		builder.WriteString("🔴 **需要改进** - 任务执行存在问题\n")
	}

	builder.WriteString(fmt.Sprintf("\n**总执行时间**：%v\n", report.TotalTime))
	builder.WriteString(fmt.Sprintf("**效率评分**：%.1f/10.0\n", (report.SuccessRate*8.0)+(float64(report.CompletedTasks)/float64(report.TotalTasks))*2.0))

	return builder.String()
}

// getPriorityText 获取优先级文本
func (a *Agent) getPriorityText(priority TaskPriority) string {
	switch priority {
	case PriorityHigh:
		return "高"
	case PriorityNormal:
		return "中"
	case PriorityLow:
		return "低"
	default:
		return "未知"
	}
}

// RequestComplexity 请求复杂度分析结果
type RequestComplexity struct {
	Score      float64         // 复杂度分数 (0-1)
	Indicators []string        // 复杂度指标
	Estimate   ComplexityLevel // 复杂度等级估计
}

// ComplexityLevel 复杂度等级
type ComplexityLevel string

const (
	ComplexityLevelSimple   ComplexityLevel = "simple"   // 简单
	ComplexityLevelModerate ComplexityLevel = "moderate" // 中等
	ComplexityLevelComplex  ComplexityLevel = "complex"  // 复杂
)

// AutoTaskExecutionTool 自动任务执行工具
type AutoTaskExecutionTool struct{}

func (t *AutoTaskExecutionTool) Name() string { return "auto_task_execution" }
func (t *AutoTaskExecutionTool) Description() string {
	return "自动判断任务复杂度并选择最优执行策略。"
}
func (t *AutoTaskExecutionTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type":        "string",
				"description": "要执行的任务描述",
			},
		},
		"required": []string{"task"},
	}
}
func (t *AutoTaskExecutionTool) IsSensitive() bool { return false }

func (t *AutoTaskExecutionTool) Run(ctx context.Context, argsJSON string, sessionID string, a *Agent, events chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.AutoTaskExecution")
	defer span.End()

	var args struct {
		Task string `json:"task"`
	}

	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数格式", err)
	}

	if args.Task == "" {
		return "", NewAgentError(ErrCodeValidation, "任务内容不能为空", nil)
	}

	Logger.Info().
		Str("session_id", sessionID).
		Str("task_preview", truncateString(args.Task, 100)).
		Msg("Starting auto task execution")

	// 发送分析事件
	events <- StreamEvent{
		Type: "thinking",
		Payload: ThinkingEventPayload{
			Text: "正在智能分析任务并选择最优执行策略...",
		},
	}

	// 1. 分析任务
	complexity := a.analyzeRequestComplexity(args.Task)

	// 2. 判断执行策略
	if complexity.Score < 0.4 {
		// 简单任务，直接执行
		events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: "检测到简单任务，直接执行...",
			},
		}

		// 直接调用LLM执行
		messages := []ChatMessage{
			{Role: "system", Content: a.prompts.GetSystemPrompt()},
			{Role: "user", Content: fmt.Sprintf("请直接执行以下任务：\n\n%s", args.Task)},
		}

		resp, err := a.llm.CallWithContext(ctx, messages, nil)
		if err != nil {
			return "", NewAgentError(ErrCodeToolExec, "任务执行失败", err)
		}

		if len(resp.Choices) > 0 {
			result := resp.Choices[0].Message.Content
			return fmt.Sprintf("✅ 任务已直接执行完成：\n\n%s", result), nil
		}

		return "", NewAgentError(ErrCodeToolExec, "未能获得有效的执行结果", nil)
	} else {
		// 复杂任务，使用智能分解
		events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: "检测到复杂任务，启动智能任务分解...",
			},
		}

		// 复用智能分解工具的逻辑
		decompArgs := fmt.Sprintf(`{"request": "%s", "preferred_approach": "auto"}`, args.Task)
		return (&SmartTaskDecompositionTool{}).Run(ctx, decompArgs, sessionID, a, events)
	}
}
