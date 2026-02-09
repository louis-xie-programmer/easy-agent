package agent

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// TaskExecutorConfig 任务执行器配置
type TaskExecutorConfig struct {
	// 执行控制
	MaxRetries        int           // 最大重试次数
	RetryDelay        time.Duration // 重试延迟
	ExecutionTimeout  time.Duration // 执行超时时间
	HeartbeatInterval time.Duration // 心跳间隔

	// 并发控制
	MaxConcurrentTasks int // 最大并发任务数
	TaskQueueSize      int // 任务队列大小

	// 错误处理
	EnableErrorRecovery bool          // 启用错误恢复
	EnableFallback      bool          // 启用降级策略
	FallbackTimeout     time.Duration // 降级超时时间

	// 监控配置
	EnableMetrics     bool // 启用指标收集
	EnableTracing     bool // 启用追踪
	ProgressReporting bool // 启用进度报告
}

// DefaultTaskExecutorConfig 默认任务执行器配置
func DefaultTaskExecutorConfig() *TaskExecutorConfig {
	return &TaskExecutorConfig{
		MaxRetries:          3,
		RetryDelay:          2 * time.Second,
		ExecutionTimeout:    5 * time.Minute,
		HeartbeatInterval:   30 * time.Second,
		MaxConcurrentTasks:  5,
		TaskQueueSize:       50,
		EnableErrorRecovery: true,
		EnableFallback:      true,
		FallbackTimeout:     30 * time.Second,
		EnableMetrics:       true,
		EnableTracing:       true,
		ProgressReporting:   true,
	}
}

// ExecutionContext 执行上下文
type ExecutionContext struct {
	PlanID       int64               // 计划ID
	SessionID    string              // 会话ID
	MainTask     string              // 主任务
	Subtasks     map[string]*Subtask // 子任务映射
	Dependencies map[string][]string // 依赖关系
	Agent        *Agent              // 主Agent
	Events       chan<- StreamEvent  // 事件通道

	// 执行状态
	CompletedTasks map[string]bool // 已完成任务
	FailedTasks    map[string]bool // 失败任务
	RunningTasks   map[string]bool // 正在运行的任务

	// 同步控制
	mu sync.RWMutex
	wg sync.WaitGroup

	// 上下文
	Ctx    context.Context
	Cancel context.CancelFunc
	tracer trace.Tracer
}

// TaskResult 任务执行结果
type TaskResult struct {
	TaskID     string    // 任务ID
	Success    bool      // 是否成功
	Result     string    // 执行结果
	Error      error     // 错误信息
	StartTime  time.Time // 开始时间
	EndTime    time.Time // 结束时间
	RetryCount int       // 重试次数
}

// ExecutionReport 执行报告
type ExecutionReport struct {
	PlanID         int64                  // 计划ID
	MainTask       string                 // 主任务
	TotalTasks     int                    // 总任务数
	CompletedTasks int                    // 完成任务数
	FailedTasks    int                    // 失败任务数
	StartTime      time.Time              // 开始时间
	EndTime        time.Time              // 结束时间
	TotalTime      time.Duration          // 总耗时
	AvgTaskTime    time.Duration          // 平均任务时间
	SuccessRate    float64                // 成功率
	TaskResults    map[string]*TaskResult // 详细任务结果
}

// TaskExecutor 任务执行引擎
type TaskExecutor struct {
	config  *TaskExecutorConfig
	planner *TaskPlanner

	// 执行统计
	stats   *ExecutorStats
	statsMu sync.RWMutex

	// 任务队列
	taskQueue chan *QueuedTask
	workers   []*ExecutionWorker

	// 生命周期管理
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// 上下文
	tracer trace.Tracer
}

// ExecutorStats 执行器统计信息
type ExecutorStats struct {
	TotalExecutions      int64         // 总执行次数
	SuccessfulPlans      int64         // 成功计划数
	FailedPlans          int64         // 失败计划数
	TotalTasksExecuted   int64         // 总执行任务数
	AvgPlanExecutionTime time.Duration // 平均计划执行时间
	AvgTaskExecutionTime time.Duration // 平均任务执行时间
	CurrentConcurrency   int64         // 当前并发数
	MaxConcurrency       int64         // 最大并发数
}

// QueuedTask 队列中的任务
type QueuedTask struct {
	Task       *Subtask          // 子任务
	Context    *ExecutionContext // 执行上下文
	ResultChan chan *TaskResult  // 结果通道
	Priority   TaskPriority      // 优先级
}

// ExecutionWorker 执行工作协程
type ExecutionWorker struct {
	ID       int64              // 工作者ID
	Executor *TaskExecutor      // 执行器引用
	Ctx      context.Context    // 上下文
	Cancel   context.CancelFunc // 取消函数
}

// NewTaskExecutor 创建新的任务执行器
func NewTaskExecutor(config *TaskExecutorConfig, planner *TaskPlanner) *TaskExecutor {
	if config == nil {
		config = DefaultTaskExecutorConfig()
	}

	ctx, cancel := context.WithCancel(context.Background())

	executor := &TaskExecutor{
		config:    config,
		planner:   planner,
		stats:     &ExecutorStats{},
		taskQueue: make(chan *QueuedTask, config.TaskQueueSize),
		ctx:       ctx,
		cancel:    cancel,
		tracer:    tracer,
	}

	// 启动工作者协程
	executor.startWorkers()

	return executor
}

// ExecutePlan 执行任务计划
func (te *TaskExecutor) ExecutePlan(ctx context.Context, plan *TaskPlan, agent *Agent, sessionID string, events chan<- StreamEvent) (*ExecutionReport, error) {
	ctx, span := te.tracer.Start(ctx, "TaskExecutor.ExecutePlan",
		trace.WithAttributes(
			attribute.String("session_id", sessionID),
			attribute.Int("subtasks", len(plan.Subtasks)),
		))
	defer span.End()

	startTime := time.Now()
	planID := plan.hashCode()

	Logger.Info().
		Int64("plan_id", planID).
		Str("session_id", sessionID).
		Int("subtasks", len(plan.Subtasks)).
		Msg("Starting plan execution")

	// 创建执行上下文
	execCtx := te.createExecutionContext(plan, agent, sessionID, events, planID)

	// 发送开始事件
	if events != nil {
		events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: fmt.Sprintf("开始执行包含%d个子任务的计划", len(plan.Subtasks)),
			},
		}
	}

	// 按执行组并发执行任务
	report, err := te.executeParallelGroups(ctx, plan, execCtx)

	executionTime := time.Since(startTime)

	// 更新统计信息
	te.statsMu.Lock()
	te.stats.TotalExecutions++
	te.stats.TotalTasksExecuted += int64(len(plan.Subtasks))
	te.stats.AvgPlanExecutionTime = (te.stats.AvgPlanExecutionTime*time.Duration(te.stats.TotalExecutions-1) + executionTime) / time.Duration(te.stats.TotalExecutions)

	if report.SuccessRate >= 0.8 { // 80%成功率视为成功
		te.stats.SuccessfulPlans++
	} else {
		te.stats.FailedPlans++
	}
	te.statsMu.Unlock()

	// 记录执行结果用于学习
	if te.planner != nil {
		te.planner.RecordExecution(plan, executionTime, err == nil, report.SuccessRate)
	}

	if err != nil {
		Logger.Error().
			Int64("plan_id", planID).
			Err(err).
			Msg("Plan execution failed")
		span.RecordError(err)
		return report, err
	}

	Logger.Info().
		Int64("plan_id", planID).
		Str("session_id", sessionID).
		Float64("success_rate", report.SuccessRate).
		Dur("execution_time", executionTime).
		Msg("Plan execution completed")

	return report, nil
}

// createExecutionContext 创建执行上下文
func (te *TaskExecutor) createExecutionContext(plan *TaskPlan, agent *Agent, sessionID string, events chan<- StreamEvent, planID int64) *ExecutionContext {
	ctx, cancel := context.WithCancel(context.Background())

	// 构建子任务映射
	subtasks := make(map[string]*Subtask)
	for _, task := range plan.Subtasks {
		subtasks[task.ID] = task
	}

	// 构建依赖关系映射
	dependencies := make(map[string][]string)
	for i, deps := range plan.Dependencies {
		if i < len(plan.Subtasks) {
			taskID := plan.Subtasks[i].ID
			dependencies[taskID] = deps
		}
	}

	return &ExecutionContext{
		PlanID:         planID,
		SessionID:      sessionID,
		MainTask:       plan.MainTask,
		Subtasks:       subtasks,
		Dependencies:   dependencies,
		Agent:          agent,
		Events:         events,
		CompletedTasks: make(map[string]bool),
		FailedTasks:    make(map[string]bool),
		RunningTasks:   make(map[string]bool),
		Ctx:            ctx,
		Cancel:         cancel,
		tracer:         te.tracer,
	}
}

// executeParallelGroups 执行并行任务组
func (te *TaskExecutor) executeParallelGroups(ctx context.Context, plan *TaskPlan, execCtx *ExecutionContext) (*ExecutionReport, error) {
	report := &ExecutionReport{
		PlanID:      execCtx.PlanID,
		MainTask:    execCtx.MainTask,
		TotalTasks:  len(plan.Subtasks),
		StartTime:   time.Now(),
		TaskResults: make(map[string]*TaskResult),
	}

	// 按组执行任务
	for groupIndex, taskGroup := range plan.ParallelGroups {
		Logger.Debug().
			Int64("plan_id", execCtx.PlanID).
			Int("group_index", groupIndex).
			Int("group_size", len(taskGroup)).
			Msg("Executing task group")

		// 并发执行组内任务
		results := te.executeTaskGroup(ctx, taskGroup, execCtx)

		// 处理结果
		groupSuccess := true
		for _, result := range results {
			report.TaskResults[result.TaskID] = result
			if result.Success {
				report.CompletedTasks++
				execCtx.markTaskCompleted(result.TaskID)
			} else {
				report.FailedTasks++
				execCtx.markTaskFailed(result.TaskID)
				groupSuccess = false

				// 检查是否启用错误恢复
				if !te.config.EnableErrorRecovery {
					execCtx.Cancel()
					return report, fmt.Errorf("task %s failed: %w", result.TaskID, result.Error)
				}
			}
		}

		// 如果组执行失败且启用了降级策略
		if !groupSuccess && te.config.EnableFallback {
			Logger.Warn().
				Int64("plan_id", execCtx.PlanID).
				Int("group_index", groupIndex).
				Msg("Task group failed, attempting fallback execution")

			fallbackResults := te.executeFallbackGroup(ctx, taskGroup, execCtx)
			for _, result := range fallbackResults {
				if result.Success {
					report.TaskResults[result.TaskID] = result
					report.CompletedTasks++
					report.FailedTasks-- // 减去之前的失败计数
					execCtx.markTaskCompleted(result.TaskID)
				}
			}
		}

		// 检查上下文是否取消
		select {
		case <-ctx.Done():
			report.EndTime = time.Now()
			report.TotalTime = report.EndTime.Sub(report.StartTime)
			return report, ctx.Err()
		default:
		}
	}

	report.EndTime = time.Now()
	report.TotalTime = report.EndTime.Sub(report.StartTime)
	report.AvgTaskTime = time.Duration(int64(report.TotalTime) / int64(len(plan.Subtasks)))
	report.SuccessRate = float64(report.CompletedTasks) / float64(report.TotalTasks)

	return report, nil
}

// executeTaskGroup 执行任务组
func (te *TaskExecutor) executeTaskGroup(ctx context.Context, taskIDs []string, execCtx *ExecutionContext) []*TaskResult {
	results := make([]*TaskResult, len(taskIDs))
	resultChans := make([]chan *TaskResult, len(taskIDs))

	// 为每个任务创建结果通道
	for i := range taskIDs {
		resultChans[i] = make(chan *TaskResult, 1)
	}

	// 并发提交任务
	for i, taskID := range taskIDs {
		task := execCtx.Subtasks[taskID]
		if task == nil {
			results[i] = &TaskResult{
				TaskID:    taskID,
				Success:   false,
				Error:     fmt.Errorf("task %s not found", taskID),
				StartTime: time.Now(),
				EndTime:   time.Now(),
			}
			continue
		}

		// 检查依赖是否满足
		if !te.checkDependencies(taskID, execCtx) {
			results[i] = &TaskResult{
				TaskID:    taskID,
				Success:   false,
				Error:     fmt.Errorf("dependencies not satisfied for task %s", taskID),
				StartTime: time.Now(),
				EndTime:   time.Now(),
			}
			continue
		}

		// 提交任务到队列
		queuedTask := &QueuedTask{
			Task:       task,
			Context:    execCtx,
			ResultChan: resultChans[i],
			Priority:   task.Priority,
		}

		select {
		case te.taskQueue <- queuedTask:
			// 任务已提交
		case <-ctx.Done():
			results[i] = &TaskResult{
				TaskID:    taskID,
				Success:   false,
				Error:     ctx.Err(),
				StartTime: time.Now(),
				EndTime:   time.Now(),
			}
			return results
		}
	}

	// 收集结果
	for i, resultChan := range resultChans {
		if results[i] != nil {
			// 已经有错误结果
			continue
		}

		select {
		case result := <-resultChan:
			results[i] = result
		case <-ctx.Done():
			results[i] = &TaskResult{
				TaskID:    taskIDs[i],
				Success:   false,
				Error:     ctx.Err(),
				StartTime: time.Now(),
				EndTime:   time.Now(),
			}
		case <-time.After(te.config.ExecutionTimeout):
			results[i] = &TaskResult{
				TaskID:    taskIDs[i],
				Success:   false,
				Error:     fmt.Errorf("task execution timeout"),
				StartTime: time.Now(),
				EndTime:   time.Now(),
			}
		}
	}

	return results
}

// executeFallbackGroup 执行降级任务组
func (te *TaskExecutor) executeFallbackGroup(ctx context.Context, taskIDs []string, execCtx *ExecutionContext) []*TaskResult {
	ctx, cancel := context.WithTimeout(ctx, te.config.FallbackTimeout)
	defer cancel()

	results := make([]*TaskResult, len(taskIDs))

	for i, taskID := range taskIDs {
		task := execCtx.Subtasks[taskID]
		if task == nil {
			continue
		}

		startTime := time.Now()

		// 简化的降级执行 - 直接在主线程执行
		result, err := te.executeTaskDirectly(ctx, task, execCtx)

		results[i] = &TaskResult{
			TaskID:    taskID,
			Success:   err == nil,
			Result:    result,
			Error:     err,
			StartTime: startTime,
			EndTime:   time.Now(),
		}
	}

	return results
}

// checkDependencies 检查任务依赖
func (te *TaskExecutor) checkDependencies(taskID string, execCtx *ExecutionContext) bool {
	execCtx.mu.RLock()
	defer execCtx.mu.RUnlock()

	deps, exists := execCtx.Dependencies[taskID]
	if !exists {
		return true // 无依赖
	}

	for _, depID := range deps {
		if !execCtx.CompletedTasks[depID] {
			return false // 依赖未完成
		}
	}

	return true
}

// executeTaskDirectly 直接执行任务
func (te *TaskExecutor) executeTaskDirectly(ctx context.Context, task *Subtask, execCtx *ExecutionContext) (string, error) {
	// 根据任务类型选择执行方式
	switch task.Type {
	case TaskTypeCodeGeneration:
		return te.executeCodeGeneration(ctx, task, execCtx)
	case TaskTypeCodeReview:
		return te.executeCodeReview(ctx, task, execCtx)
	case TaskTypeTesting:
		return te.executeTesting(ctx, task, execCtx)
	case TaskTypeResearch:
		return te.executeResearch(ctx, task, execCtx)
	case TaskTypeDocumentation:
		return te.executeDocumentation(ctx, task, execCtx)
	default:
		return te.executeGenericTask(ctx, task, execCtx)
	}
}

// executeCodeGeneration 执行代码生成任务
func (te *TaskExecutor) executeCodeGeneration(ctx context.Context, task *Subtask, execCtx *ExecutionContext) (string, error) {
	// 构造适合coder agent的任务描述
	taskDesc := fmt.Sprintf("请执行以下编码任务：%s\n\n任务详情：%s", task.Title, task.Description)

	// 根据复杂度选择合适的coder agent
	var coderAgent *Agent
	var agentName string

	if task.Complexity.CodeLines > 200 {
		coderAgent = execCtx.Agent.otherAgents["coder_general"]
		agentName = "coder_general"
	} else {
		coderAgent = execCtx.Agent.otherAgents["coder_python"]
		agentName = "coder_python"
	}

	if coderAgent == nil {
		return "", fmt.Errorf("required agent %s not available", agentName)
	}

	// 发送进度事件
	if execCtx.Events != nil {
		execCtx.Events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: fmt.Sprintf("正在调用%s执行代码生成任务...", agentName),
			},
		}
	}

	// 执行任务
	result, err := te.callAgentWithRetry(ctx, coderAgent, taskDesc, execCtx.SessionID, execCtx.Events)
	if err != nil {
		return "", fmt.Errorf("code generation failed: %w", err)
	}

	return result, nil
}

// executeCodeReview 执行代码审查任务
func (te *TaskExecutor) executeCodeReview(ctx context.Context, task *Subtask, execCtx *ExecutionContext) (string, error) {
	taskDesc := fmt.Sprintf("请对已完成的代码进行审查：%s\n\n审查要点：%s", task.Title, task.Description)

	coderAgent := execCtx.Agent.otherAgents["coder_general"]
	if coderAgent == nil {
		return "", fmt.Errorf("coder_general agent not available")
	}

	if execCtx.Events != nil {
		execCtx.Events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: "正在调用coder_general执行代码审查...",
			},
		}
	}

	result, err := te.callAgentWithRetry(ctx, coderAgent, taskDesc, execCtx.SessionID, execCtx.Events)
	if err != nil {
		return "", fmt.Errorf("code review failed: %w", err)
	}

	return result, nil
}

// executeTesting 执行测试任务
func (te *TaskExecutor) executeTesting(ctx context.Context, task *Subtask, execCtx *ExecutionContext) (string, error) {
	taskDesc := fmt.Sprintf("请编写和执行测试用例：%s\n\n测试要求：%s", task.Title, task.Description)

	testerAgent := execCtx.Agent.otherAgents["tester"]
	if testerAgent == nil {
		// 如果没有专门的tester，使用coder
		testerAgent = execCtx.Agent.otherAgents["coder_general"]
	}

	if testerAgent == nil {
		return "", fmt.Errorf("no suitable agent available for testing")
	}

	agentName := "tester"
	if execCtx.Agent.otherAgents["tester"] == nil {
		agentName = "coder_general"
	}

	if execCtx.Events != nil {
		execCtx.Events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: fmt.Sprintf("正在调用%s执行测试任务...", agentName),
			},
		}
	}

	result, err := te.callAgentWithRetry(ctx, testerAgent, taskDesc, execCtx.SessionID, execCtx.Events)
	if err != nil {
		return "", fmt.Errorf("testing failed: %w", err)
	}

	return result, nil
}

// executeResearch 执行研究任务
func (te *TaskExecutor) executeResearch(ctx context.Context, task *Subtask, execCtx *ExecutionContext) (string, error) {
	taskDesc := fmt.Sprintf("请进行相关研究：%s\n\n研究内容：%s", task.Title, task.Description)

	researcherAgent := execCtx.Agent.otherAgents["researcher"]
	if researcherAgent == nil {
		return "", fmt.Errorf("researcher agent not available")
	}

	if execCtx.Events != nil {
		execCtx.Events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: "正在调用researcher执行研究任务...",
			},
		}
	}

	result, err := te.callAgentWithRetry(ctx, researcherAgent, taskDesc, execCtx.SessionID, execCtx.Events)
	if err != nil {
		return "", fmt.Errorf("research failed: %w", err)
	}

	return result, nil
}

// executeDocumentation 执行文档任务
func (te *TaskExecutor) executeDocumentation(ctx context.Context, task *Subtask, execCtx *ExecutionContext) (string, error) {
	taskDesc := fmt.Sprintf("请编写相关文档：%s\n\n文档要求：%s", task.Title, task.Description)

	// 文档任务通常由通用agent处理
	docAgent := execCtx.Agent.otherAgents["coder_general"]
	if docAgent == nil {
		docAgent = execCtx.Agent // 使用主agent
	}

	if execCtx.Events != nil {
		execCtx.Events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: "正在生成相关文档...",
			},
		}
	}

	result, err := te.callAgentWithRetry(ctx, docAgent, taskDesc, execCtx.SessionID, execCtx.Events)
	if err != nil {
		return "", fmt.Errorf("documentation failed: %w", err)
	}

	return result, nil
}

// executeGenericTask 执行通用任务
func (te *TaskExecutor) executeGenericTask(ctx context.Context, task *Subtask, execCtx *ExecutionContext) (string, error) {
	taskDesc := fmt.Sprintf("请执行以下任务：%s\n\n任务描述：%s", task.Title, task.Description)

	// 根据任务优先级和类型选择合适的agent
	var targetAgent *Agent

	switch {
	case task.Priority == PriorityHigh:
		targetAgent = execCtx.Agent.otherAgents["foreman"]
	case task.Type == TaskTypeAnalysis:
		targetAgent = execCtx.Agent.otherAgents["requirement_analyst"]
	default:
		targetAgent = execCtx.Agent.otherAgents["coder_general"]
	}

	if targetAgent == nil {
		targetAgent = execCtx.Agent // 使用主agent作为后备
	}

	if execCtx.Events != nil {
		execCtx.Events <- StreamEvent{
			Type: "thinking",
			Payload: ThinkingEventPayload{
				Text: fmt.Sprintf("正在执行%s任务...", task.Title),
			},
		}
	}

	result, err := te.callAgentWithRetry(ctx, targetAgent, taskDesc, execCtx.SessionID, execCtx.Events)
	if err != nil {
		return "", fmt.Errorf("generic task execution failed: %w", err)
	}

	return result, nil
}

// callAgentWithRetry 带重试的agent调用
func (te *TaskExecutor) callAgentWithRetry(ctx context.Context, agent *Agent, taskDesc, sessionID string, events chan<- StreamEvent) (string, error) {
	var lastErr error

	for attempt := 0; attempt <= te.config.MaxRetries; attempt++ {
		if attempt > 0 {
			// 重试延迟
			select {
			case <-time.After(te.config.RetryDelay):
			case <-ctx.Done():
				return "", ctx.Err()
			}

			Logger.Debug().
				Int("attempt", attempt).
				Str("task_desc", taskDesc).
				Msg("Retrying task execution")
		}

		// 创建子上下文用于单次执行
		execCtx, cancel := context.WithTimeout(ctx, te.config.ExecutionTimeout)
		defer cancel()

		// 执行agent调用
		result, err := te.callAgent(execCtx, agent, taskDesc, sessionID, events)
		if err == nil {
			return result, nil
		}

		lastErr = err
		Logger.Warn().
			Int("attempt", attempt).
			Err(err).
			Msg("Task execution attempt failed")
	}

	return "", fmt.Errorf("task execution failed after %d attempts: %w", te.config.MaxRetries+1, lastErr)
}

// callAgent 调用agent执行任务
func (te *TaskExecutor) callAgent(ctx context.Context, agent *Agent, taskDesc, sessionID string, events chan<- StreamEvent) (string, error) {
	// 创建结果通道
	resultChan := make(chan string, 1)
	errorChan := make(chan error, 1)

	// 启动agent执行
	go func() {
		defer close(resultChan)
		defer close(errorChan)

		// 创建子事件通道
		subEvents := make(chan StreamEvent, 100)
		defer close(subEvents)

		// 转发事件
		go func() {
			for event := range subEvents {
				if events != nil {
					events <- event
				}
			}
		}()

		// 执行agent
		agent.StreamRunWithSessionAndImages(ctx, taskDesc, sessionID, nil, "", subEvents)

		// 收集最终结果
		var result strings.Builder
		for event := range subEvents {
			if event.Type == "token" {
				if payload, ok := event.Payload.(TokenEventPayload); ok {
					result.WriteString(payload.Text)
				}
			} else if event.Type == "error" {
				if payload, ok := event.Payload.(ErrorEventPayload); ok {
					errorChan <- fmt.Errorf(payload.Message)
					return
				}
			}
		}

		resultChan <- result.String()
	}()

	// 等待结果
	select {
	case result := <-resultChan:
		return result, nil
	case err := <-errorChan:
		return "", err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// startWorkers 启动工作者协程
func (te *TaskExecutor) startWorkers() {
	for i := 0; i < te.config.MaxConcurrentTasks; i++ {
		ctx, cancel := context.WithCancel(te.ctx)
		worker := &ExecutionWorker{
			ID:       int64(i + 1),
			Executor: te,
			Ctx:      ctx,
			Cancel:   cancel,
		}

		te.workers = append(te.workers, worker)
		te.wg.Add(1)
		go worker.run()
	}
}

// run 工作者协程主循环
func (ew *ExecutionWorker) run() {
	defer ew.Executor.wg.Done()

	Logger.Debug().
		Int64("worker_id", ew.ID).
		Msg("Execution worker started")

	for {
		select {
		case <-ew.Ctx.Done():
			Logger.Debug().
				Int64("worker_id", ew.ID).
				Msg("Execution worker stopped")
			return

		case queuedTask := <-ew.Executor.taskQueue:
			ew.executeQueuedTask(queuedTask)
		}
	}
}

// executeQueuedTask 执行队列中的任务
func (ew *ExecutionWorker) executeQueuedTask(queuedTask *QueuedTask) {
	startTime := time.Now()

	// 更新并发统计
	atomic.AddInt64(&ew.Executor.stats.CurrentConcurrency, 1)
	defer atomic.AddInt64(&ew.Executor.stats.CurrentConcurrency, -1)

	currentConcurrency := atomic.LoadInt64(&ew.Executor.stats.CurrentConcurrency)
	if currentConcurrency > atomic.LoadInt64(&ew.Executor.stats.MaxConcurrency) {
		atomic.StoreInt64(&ew.Executor.stats.MaxConcurrency, currentConcurrency)
	}

	// 标记任务为运行中
	queuedTask.Context.markTaskRunning(queuedTask.Task.ID)

	// 执行任务
	result, err := ew.Executor.executeTaskDirectly(queuedTask.Context.Ctx, queuedTask.Task, queuedTask.Context)

	endTime := time.Now()
	executionTime := endTime.Sub(startTime)

	// 更新平均任务执行时间统计
	ew.Executor.statsMu.Lock()
	ew.Executor.stats.AvgTaskExecutionTime = (ew.Executor.stats.AvgTaskExecutionTime*time.Duration(ew.Executor.stats.TotalTasksExecuted) + executionTime) / time.Duration(ew.Executor.stats.TotalTasksExecuted+1)
	ew.Executor.statsMu.Unlock()

	// 创建结果
	taskResult := &TaskResult{
		TaskID:    queuedTask.Task.ID,
		Success:   err == nil,
		Result:    result,
		Error:     err,
		StartTime: startTime,
		EndTime:   endTime,
	}

	// 发送结果
	select {
	case queuedTask.ResultChan <- taskResult:
	case <-queuedTask.Context.Ctx.Done():
		// 上下文已取消，丢弃结果
	}

	// 更新任务状态
	if err == nil {
		queuedTask.Context.markTaskCompleted(queuedTask.Task.ID)
	} else {
		queuedTask.Context.markTaskFailed(queuedTask.Task.ID)
	}

	Logger.Debug().
		Int64("worker_id", ew.ID).
		Str("task_id", queuedTask.Task.ID).
		Bool("success", err == nil).
		Dur("execution_time", executionTime).
		Msg("Task executed by worker")
}

// markTaskRunning 标记任务为运行中
func (ec *ExecutionContext) markTaskRunning(taskID string) {
	ec.mu.Lock()
	defer ec.mu.Unlock()
	ec.RunningTasks[taskID] = true
}

// markTaskCompleted 标记任务为已完成
func (ec *ExecutionContext) markTaskCompleted(taskID string) {
	ec.mu.Lock()
	defer ec.mu.Unlock()
	delete(ec.RunningTasks, taskID)
	ec.CompletedTasks[taskID] = true
	delete(ec.FailedTasks, taskID)
}

// markTaskFailed 标记任务为失败
func (ec *ExecutionContext) markTaskFailed(taskID string) {
	ec.mu.Lock()
	defer ec.mu.Unlock()
	delete(ec.RunningTasks, taskID)
	ec.FailedTasks[taskID] = true
	delete(ec.CompletedTasks, taskID)
}

// Close 关闭执行器
func (te *TaskExecutor) Close() {
	te.cancel()
	te.wg.Wait()

	Logger.Info().Msg("Task executor closed")
}

// GetStats 获取执行器统计信息
func (te *TaskExecutor) GetStats() *ExecutorStats {
	te.statsMu.RLock()
	defer te.statsMu.RUnlock()

	// 返回副本
	stats := *te.stats
	return &stats
}
