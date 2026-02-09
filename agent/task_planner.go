package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// TaskPlannerConfig 任务规划器配置
type TaskPlannerConfig struct {
	// 分解策略
	MaxSubtasks          int           // 最大子任务数
	MinSubtaskComplexity int           // 最小子任务复杂度
	DecompositionTimeout time.Duration // 分解超时时间

	// 依赖管理
	EnableDependencyAnalysis bool // 启用依赖分析
	MaxDependencies          int  // 最大依赖数
	CircularDepCheckDepth    int  // 循环依赖检查深度

	// 优化策略
	EnableParallelExecution bool                // 启用并行执行
	MaxParallelTasks        int                 // 最大并行任务数
	LoadBalancingStrategy   LoadBalanceStrategy // 负载均衡策略

	// 自适应配置
	EnableAdaptivePlanning bool    // 启用自适应规划
	LearningWindowSize     int     // 学习窗口大小
	PerformanceThreshold   float64 // 性能阈值

	// 性能监控
	EnableMetrics bool // 启用指标收集
	EnableTracing bool // 启用追踪
}

// DefaultTaskPlannerConfig 默认任务规划器配置
func DefaultTaskPlannerConfig() *TaskPlannerConfig {
	return &TaskPlannerConfig{
		MaxSubtasks:              10,
		MinSubtaskComplexity:     2,
		DecompositionTimeout:     30 * time.Second,
		EnableDependencyAnalysis: true,
		MaxDependencies:          5,
		CircularDepCheckDepth:    3,
		EnableParallelExecution:  true,
		MaxParallelTasks:         3,
		LoadBalancingStrategy:    LoadBalanceStrategyRoundRobin,
		EnableAdaptivePlanning:   true,
		LearningWindowSize:       100,
		PerformanceThreshold:     0.8,
		EnableMetrics:            true,
		EnableTracing:            true,
	}
}

// LoadBalanceStrategy 负载均衡策略
type LoadBalanceStrategy int

const (
	LoadBalanceStrategyRoundRobin LoadBalanceStrategy = iota // 轮询
	LoadBalanceStrategyLeastBusy                             // 最少忙碌
	LoadBalanceStrategyWeighted                              // 加权分配
	LoadBalanceStrategyAdaptive                              // 自适应
)

// TaskComplexity 任务复杂度评估
type TaskComplexity struct {
	CodeLines       int           // 代码行数估计
	Dependencies    int           // 依赖项数量
	ExternalAPIs    int           // 外部API调用数
	FileOperations  int           // 文件操作数
	NetworkOps      int           // 网络操作数
	EstimatedTime   time.Duration // 估计执行时间
	ComplexityScore float64       // 复杂度分数 (0-1)
}

// Subtask 子任务结构
type Subtask struct {
	ID           string         // 子任务ID
	Title        string         // 任务标题
	Description  string         // 详细描述
	Type         TaskType       // 任务类型
	Complexity   TaskComplexity // 复杂度评估
	Dependencies []string       // 依赖的其他子任务ID
	AssignedTo   string         // 分配给的Agent角色
	Priority     TaskPriority   // 任务优先级
	Status       TaskStatus     // 任务状态
	StartTime    time.Time      // 开始时间
	EndTime      time.Time      // 结束时间
	Result       string         // 执行结果
	Error        error          // 错误信息
}

// TaskType 任务类型
type TaskType string

const (
	TaskTypeCodeGeneration TaskType = "code_generation"
	TaskTypeCodeReview     TaskType = "code_review"
	TaskTypeTesting        TaskType = "testing"
	TaskTypeResearch       TaskType = "research"
	TaskTypeDocumentation  TaskType = "documentation"
	TaskTypeDeployment     TaskType = "deployment"
	TaskTypeRefactoring    TaskType = "refactoring"
	TaskTypeBugFixing      TaskType = "bug_fixing"
	TaskTypeAnalysis       TaskType = "analysis"
	TaskTypeIntegration    TaskType = "integration"
)

// TaskStatus 任务状态
type TaskStatus string

const (
	TaskStatusPending   TaskStatus = "pending"
	TaskStatusRunning   TaskStatus = "running"
	TaskStatusCompleted TaskStatus = "completed"
	TaskStatusFailed    TaskStatus = "failed"
	TaskStatusCancelled TaskStatus = "cancelled"
	TaskStatusBlocked   TaskStatus = "blocked"
)

// TaskPlan 任务计划
type TaskPlan struct {
	MainTask       string        // 主任务描述
	Subtasks       []*Subtask    // 子任务列表
	Dependencies   [][]string    // 依赖关系图
	ExecutionOrder []string      // 执行顺序
	EstimatedTime  time.Duration // 总估计时间
	ParallelGroups [][]string    // 并行执行组
}

// TaskPlanner 智能任务规划器
type TaskPlanner struct {
	config *TaskPlannerConfig
	agent  *Agent

	// 学习和适应
	history    []*TaskExecutionRecord
	historyMu  sync.RWMutex
	nextPlanID int64

	// 性能监控
	stats   *PlannerStats
	statsMu sync.RWMutex

	// 上下文
	tracer trace.Tracer
}

// PlannerStats 规划器统计信息
type PlannerStats struct {
	TotalPlansGenerated   int64         // 总生成计划数
	SuccessfulExecutions  int64         // 成功执行数
	FailedExecutions      int64         // 失败执行数
	AvgPlanningTime       time.Duration // 平均规划时间
	AvgExecutionTime      time.Duration // 平均执行时间
	BestDecompositionSize int           // 最佳分解大小
	AdaptationCount       int64         // 自适应调整次数
}

// TaskExecutionRecord 任务执行记录
type TaskExecutionRecord struct {
	PlanID      int64         // 计划ID
	TaskPlan    *TaskPlan     // 任务计划
	ActualTime  time.Duration // 实际执行时间
	Success     bool          // 是否成功
	Performance float64       // 性能评分 (0-1)
	Timestamp   time.Time     // 时间戳
}

// NewTaskPlanner 创建新的任务规划器
func NewTaskPlanner(config *TaskPlannerConfig, agent *Agent) *TaskPlanner {
	if config == nil {
		config = DefaultTaskPlannerConfig()
	}

	return &TaskPlanner{
		config:  config,
		agent:   agent,
		history: make([]*TaskExecutionRecord, 0),
		stats:   &PlannerStats{},
		tracer:  tracer,
	}
}

// GeneratePlan 生成任务计划
func (tp *TaskPlanner) GeneratePlan(ctx context.Context, taskDescription string) (*TaskPlan, error) {
	ctx, span := tp.tracer.Start(ctx, "TaskPlanner.GeneratePlan",
		trace.WithAttributes(
			attribute.String("task_description", taskDescription),
		))
	defer span.End()

	startTime := time.Now()
	planID := atomic.AddInt64(&tp.nextPlanID, 1)

	Logger.Info().
		Int64("plan_id", planID).
		Str("task", taskDescription).
		Msg("Starting task plan generation")

	// 应用超时控制
	timeoutCtx, cancel := context.WithTimeout(ctx, tp.config.DecompositionTimeout)
	defer cancel()

	var plan *TaskPlan
	var err error

	// 根据配置选择规划策略
	if tp.config.EnableAdaptivePlanning && len(tp.history) > 10 {
		plan, err = tp.generateAdaptivePlan(timeoutCtx, taskDescription, planID)
	} else {
		plan, err = tp.generateStaticPlan(timeoutCtx, taskDescription, planID)
	}

	executionTime := time.Since(startTime)

	// 更新统计信息
	tp.statsMu.Lock()
	tp.stats.TotalPlansGenerated++
	tp.stats.AvgPlanningTime = (tp.stats.AvgPlanningTime*time.Duration(tp.stats.TotalPlansGenerated-1) + executionTime) / time.Duration(tp.stats.TotalPlansGenerated)
	tp.statsMu.Unlock()

	if err != nil {
		Logger.Error().
			Int64("plan_id", planID).
			Err(err).
			Msg("Failed to generate task plan")
		span.RecordError(err)
		return nil, err
	}

	Logger.Info().
		Int64("plan_id", planID).
		Int("subtasks", len(plan.Subtasks)).
		Dur("planning_time", executionTime).
		Msg("Task plan generated successfully")

	return plan, nil
}

// generateStaticPlan 生成静态任务计划
func (tp *TaskPlanner) generateStaticPlan(ctx context.Context, taskDescription string, planID int64) (*TaskPlan, error) {
	// 1. 分析任务复杂度
	complexity := tp.analyzeTaskComplexity(taskDescription)

	// 2. 分解任务
	subtasks := tp.decomposeTask(taskDescription, complexity)

	// 3. 分析依赖关系
	dependencies := tp.analyzeDependencies(subtasks)

	// 4. 确定执行顺序
	executionOrder := tp.determineExecutionOrder(subtasks, dependencies)

	// 5. 创建并行执行组
	parallelGroups := tp.createParallelGroups(subtasks, dependencies)

	// 6. 计算总估计时间
	totalTime := tp.calculateTotalTime(subtasks)

	plan := &TaskPlan{
		MainTask:       taskDescription,
		Subtasks:       subtasks,
		Dependencies:   dependencies,
		ExecutionOrder: executionOrder,
		EstimatedTime:  totalTime,
		ParallelGroups: parallelGroups,
	}

	return plan, nil
}

// generateAdaptivePlan 生成自适应任务计划
func (tp *TaskPlanner) generateAdaptivePlan(ctx context.Context, taskDescription string, planID int64) (*TaskPlan, error) {
	// 基于历史记录调整策略
	bestPattern := tp.findBestExecutionPattern(taskDescription)

	if bestPattern != nil {
		// 使用学习到的最佳模式
		Logger.Debug().
			Int64("plan_id", planID).
			Msg("Using learned execution pattern")

		plan := tp.applyLearnedPattern(taskDescription, bestPattern)
		return plan, nil
	}

	// 回退到静态规划
	return tp.generateStaticPlan(ctx, taskDescription, planID)
}

// analyzeTaskComplexity 分析任务复杂度
func (tp *TaskPlanner) analyzeTaskComplexity(taskDescription string) TaskComplexity {
	// 基于关键词分析复杂度
	lowerDesc := strings.ToLower(taskDescription)

	codeLines := 0
	dependencies := 0
	externalAPIs := 0
	fileOps := 0
	networkOps := 0

	// 代码复杂度估算
	if strings.Contains(lowerDesc, "web") || strings.Contains(lowerDesc, "api") {
		codeLines += 200
		externalAPIs += 2
	}
	if strings.Contains(lowerDesc, "database") {
		codeLines += 150
		dependencies += 3
	}
	if strings.Contains(lowerDesc, "machine learning") || strings.Contains(lowerDesc, "ai") {
		codeLines += 300
		dependencies += 5
		externalAPIs += 3
	}
	if strings.Contains(lowerDesc, "test") {
		codeLines += 100
	}

	// 文件操作
	if strings.Contains(lowerDesc, "read") || strings.Contains(lowerDesc, "write") ||
		strings.Contains(lowerDesc, "file") {
		fileOps += 2
	}

	// 网络操作
	if strings.Contains(lowerDesc, "http") || strings.Contains(lowerDesc, "network") ||
		strings.Contains(lowerDesc, "download") || strings.Contains(lowerDesc, "upload") {
		networkOps += 3
	}

	// 计算复杂度分数
	baseScore := float64(codeLines)/500.0 +
		float64(dependencies)/10.0 +
		float64(externalAPIs)/5.0 +
		float64(fileOps)/5.0 +
		float64(networkOps)/5.0

	complexityScore := baseScore / 5.0 // 归一化到0-1
	if complexityScore > 1.0 {
		complexityScore = 1.0
	}

	estimatedTime := time.Duration(codeLines*50) * time.Millisecond // 每行代码50ms估计

	return TaskComplexity{
		CodeLines:       codeLines,
		Dependencies:    dependencies,
		ExternalAPIs:    externalAPIs,
		FileOperations:  fileOps,
		NetworkOps:      networkOps,
		EstimatedTime:   estimatedTime,
		ComplexityScore: complexityScore,
	}
}

// decomposeTask 分解任务
func (tp *TaskPlanner) decomposeTask(taskDescription string, complexity TaskComplexity) []*Subtask {
	var subtasks []*Subtask

	// 根据复杂度确定子任务数量
	numSubtasks := tp.determineSubtaskCount(complexity)

	// 基本分解逻辑
	baseSubtasks := []struct {
		title string
		desc  string
		typ   TaskType
	}{
		{"需求分析", "分析和理解任务需求", TaskTypeAnalysis},
		{"设计规划", "制定实现方案和技术选型", TaskTypeAnalysis},
		{"编码实现", "编写核心代码逻辑", TaskTypeCodeGeneration},
		{"代码审查", "检查代码质量和最佳实践", TaskTypeCodeReview},
		{"测试验证", "编写和运行测试用例", TaskTypeTesting},
		{"文档编写", "编写相关文档和说明", TaskTypeDocumentation},
	}

	// 根据任务特征调整子任务
	selectedSubtasks := tp.selectRelevantSubtasks(taskDescription, baseSubtasks, numSubtasks)

	for i, st := range selectedSubtasks {
		subtask := &Subtask{
			ID:          fmt.Sprintf("subtask_%d", i+1),
			Title:       st.title,
			Description: st.desc,
			Type:        st.typ,
			Complexity:  tp.estimateSubtaskComplexity(st.typ, taskDescription),
			Priority:    tp.calculatePriority(st.typ, i, len(selectedSubtasks)),
			Status:      TaskStatusPending,
		}
		subtasks = append(subtasks, subtask)
	}

	return subtasks
}

// determineSubtaskCount 确定子任务数量
func (tp *TaskPlanner) determineSubtaskCount(complexity TaskComplexity) int {
	if complexity.ComplexityScore < 0.3 {
		return 3 // 简单任务
	} else if complexity.ComplexityScore < 0.7 {
		return 5 // 中等复杂度任务
	} else {
		return tp.config.MaxSubtasks // 复杂任务
	}
}

// selectRelevantSubtasks 选择相关的子任务
func (tp *TaskPlanner) selectRelevantSubtasks(taskDescription string, baseSubtasks []struct {
	title string
	desc  string
	typ   TaskType
}, targetCount int) []struct {
	title string
	desc  string
	typ   TaskType
} {
	lowerDesc := strings.ToLower(taskDescription)
	var relevant []struct {
		title string
		desc  string
		typ   TaskType
	}

	// 根据任务描述筛选相关子任务
	for _, st := range baseSubtasks {
		shouldInclude := false

		switch st.typ {
		case TaskTypeAnalysis:
			shouldInclude = true // 总是包含分析阶段
		case TaskTypeCodeGeneration:
			shouldInclude = strings.Contains(lowerDesc, "code") ||
				strings.Contains(lowerDesc, "implement") ||
				strings.Contains(lowerDesc, "build")
		case TaskTypeCodeReview:
			shouldInclude = strings.Contains(lowerDesc, "review") ||
				strings.Contains(lowerDesc, "check") ||
				targetCount > 3 // 复杂任务才需要审查
		case TaskTypeTesting:
			shouldInclude = strings.Contains(lowerDesc, "test") ||
				strings.Contains(lowerDesc, "verify") ||
				strings.Contains(lowerDesc, "debug")
		case TaskTypeDocumentation:
			shouldInclude = strings.Contains(lowerDesc, "document") ||
				strings.Contains(lowerDesc, "explain") ||
				targetCount > 4 // 复杂任务需要文档
		}

		if shouldInclude {
			relevant = append(relevant, st)
		}
	}

	// 如果选择的子任务太少，补充基础任务
	for len(relevant) < targetCount && len(relevant) < len(baseSubtasks) {
		for _, st := range baseSubtasks {
			found := false
			for _, r := range relevant {
				if r.typ == st.typ {
					found = true
					break
				}
			}
			if !found {
				relevant = append(relevant, st)
				break
			}
		}
	}

	// 限制最大数量
	if len(relevant) > targetCount {
		relevant = relevant[:targetCount]
	}

	return relevant
}

// estimateSubtaskComplexity 估算子任务复杂度
func (tp *TaskPlanner) estimateSubtaskComplexity(taskType TaskType, mainTask string) TaskComplexity {
	baseComplexity := TaskComplexity{
		CodeLines:       50,
		Dependencies:    1,
		ExternalAPIs:    0,
		FileOperations:  1,
		NetworkOps:      0,
		EstimatedTime:   2 * time.Minute,
		ComplexityScore: 0.3,
	}

	switch taskType {
	case TaskTypeCodeGeneration:
		baseComplexity.CodeLines = 150
		baseComplexity.Dependencies = 3
		baseComplexity.EstimatedTime = 10 * time.Minute
		baseComplexity.ComplexityScore = 0.7
	case TaskTypeCodeReview:
		baseComplexity.CodeLines = 0
		baseComplexity.Dependencies = 1
		baseComplexity.EstimatedTime = 3 * time.Minute
		baseComplexity.ComplexityScore = 0.2
	case TaskTypeTesting:
		baseComplexity.CodeLines = 80
		baseComplexity.Dependencies = 2
		baseComplexity.EstimatedTime = 5 * time.Minute
		baseComplexity.ComplexityScore = 0.4
	case TaskTypeDocumentation:
		baseComplexity.CodeLines = 30
		baseComplexity.Dependencies = 1
		baseComplexity.EstimatedTime = 4 * time.Minute
		baseComplexity.ComplexityScore = 0.2
	}

	return baseComplexity
}

// calculatePriority 计算任务优先级
func (tp *TaskPlanner) calculatePriority(taskType TaskType, position, total int) TaskPriority {
	// 前置任务优先级更高
	progressRatio := float64(position) / float64(total)

	if progressRatio < 0.3 {
		return PriorityHigh // 前30%高优先级
	} else if progressRatio < 0.7 {
		return PriorityNormal // 中间40%正常优先级
	} else {
		return PriorityLow // 后30%低优先级
	}
}

// analyzeDependencies 分析依赖关系
func (tp *TaskPlanner) analyzeDependencies(subtasks []*Subtask) [][]string {
	dependencies := make([][]string, len(subtasks))

	// 基本的顺序依赖：每个任务依赖前一个任务
	for i := 1; i < len(subtasks); i++ {
		dependencies[i] = []string{subtasks[i-1].ID}
	}

	// 特殊依赖关系
	for i, task := range subtasks {
		switch task.Type {
		case TaskTypeCodeReview:
			// 代码审查依赖编码实现
			for _, prevTask := range subtasks {
				if prevTask.Type == TaskTypeCodeGeneration {
					dependencies[i] = append(dependencies[i], prevTask.ID)
				}
			}
		case TaskTypeTesting:
			// 测试依赖编码和审查
			for _, prevTask := range subtasks {
				if prevTask.Type == TaskTypeCodeGeneration || prevTask.Type == TaskTypeCodeReview {
					dependencies[i] = append(dependencies[i], prevTask.ID)
				}
			}
		case TaskTypeDocumentation:
			// 文档可以在多个任务完成后编写
			for _, prevTask := range subtasks {
				if prevTask.Type == TaskTypeCodeGeneration || prevTask.Type == TaskTypeTesting {
					dependencies[i] = append(dependencies[i], prevTask.ID)
				}
			}
		}
	}

	return dependencies
}

// determineExecutionOrder 确定执行顺序
func (tp *TaskPlanner) determineExecutionOrder(subtasks []*Subtask, dependencies [][]string) []string {
	// 拓扑排序算法
	inDegree := make(map[string]int)
	graph := make(map[string][]string)

	// 构建图
	for i, deps := range dependencies {
		taskID := subtasks[i].ID
		inDegree[taskID] = len(deps)
		for _, depID := range deps {
			graph[depID] = append(graph[depID], taskID)
		}
	}

	// 初始化队列
	queue := make([]string, 0)
	for _, task := range subtasks {
		if inDegree[task.ID] == 0 {
			queue = append(queue, task.ID)
		}
	}

	// 拓扑排序
	result := make([]string, 0)
	for len(queue) > 0 {
		// 按优先级排序
		sort.Slice(queue, func(i, j int) bool {
			taskI := tp.findSubtaskByID(subtasks, queue[i])
			taskJ := tp.findSubtaskByID(subtasks, queue[j])
			return taskI.Priority > taskJ.Priority
		})

		current := queue[0]
		queue = queue[1:]
		result = append(result, current)

		// 更新依赖
		for _, neighbor := range graph[current] {
			inDegree[neighbor]--
			if inDegree[neighbor] == 0 {
				queue = append(queue, neighbor)
			}
		}
	}

	return result
}

// findSubtaskByID 根据ID查找子任务
func (tp *TaskPlanner) findSubtaskByID(subtasks []*Subtask, id string) *Subtask {
	for _, task := range subtasks {
		if task.ID == id {
			return task
		}
	}
	return nil
}

// createParallelGroups 创建并行执行组
func (tp *TaskPlanner) createParallelGroups(subtasks []*Subtask, dependencies [][]string) [][]string {
	if !tp.config.EnableParallelExecution {
		// 串行执行
		groups := make([][]string, len(subtasks))
		for i, task := range subtasks {
			groups[i] = []string{task.ID}
		}
		return groups
	}

	executionOrder := tp.determineExecutionOrder(subtasks, dependencies)
	groups := make([][]string, 0)

	i := 0
	for i < len(executionOrder) {
		currentGroup := make([]string, 0)
		maxInGroup := tp.config.MaxParallelTasks

		// 收集可以并行执行的任务
		for j := i; j < len(executionOrder) && len(currentGroup) < maxInGroup; j++ {
			taskID := executionOrder[j]
			// task := tp.findSubtaskByID(subtasks, taskID) // 暂时不使用，保留注释

			// 检查是否可以与当前组并行
			canParallel := true
			for _, groupTaskID := range currentGroup {
				if tp.hasDependency(subtasks, dependencies, taskID, groupTaskID) ||
					tp.hasDependency(subtasks, dependencies, groupTaskID, taskID) {
					canParallel = false
					break
				}
			}

			if canParallel {
				currentGroup = append(currentGroup, taskID)
			}
		}

		if len(currentGroup) > 0 {
			groups = append(groups, currentGroup)
			i += len(currentGroup)
		} else {
			// 如果无法并行，单独执行下一个任务
			groups = append(groups, []string{executionOrder[i]})
			i++
		}
	}

	return groups
}

// hasDependency 检查任务间是否存在依赖关系
func (tp *TaskPlanner) hasDependency(subtasks []*Subtask, dependencies [][]string, taskID, depID string) bool {
	taskIndex := -1
	for i, task := range subtasks {
		if task.ID == taskID {
			taskIndex = i
			break
		}
	}

	if taskIndex == -1 {
		return false
	}

	for _, dep := range dependencies[taskIndex] {
		if dep == depID {
			return true
		}
	}
	return false
}

// calculateTotalTime 计算总估计时间
func (tp *TaskPlanner) calculateTotalTime(subtasks []*Subtask) time.Duration {
	var totalTime time.Duration
	for _, task := range subtasks {
		totalTime += task.Complexity.EstimatedTime
	}
	return totalTime
}

// findBestExecutionPattern 查找最佳执行模式
func (tp *TaskPlanner) findBestExecutionPattern(taskDescription string) *TaskExecutionRecord {
	tp.historyMu.RLock()
	defer tp.historyMu.RUnlock()

	if len(tp.history) == 0 {
		return nil
	}

	// 简单的相似性匹配（实际应用中可以使用更复杂的算法）
	bestMatch := tp.history[0]
	bestScore := 0.0

	for _, record := range tp.history {
		score := tp.calculateSimilarity(taskDescription, record.TaskPlan.MainTask)
		if score > bestScore && record.Success && record.Performance > tp.config.PerformanceThreshold {
			bestScore = score
			bestMatch = record
		}
	}

	if bestScore > 0.7 { // 相似度阈值
		return bestMatch
	}

	return nil
}

// calculateSimilarity 计算任务描述相似度
func (tp *TaskPlanner) calculateSimilarity(desc1, desc2 string) float64 {
	words1 := strings.Fields(strings.ToLower(desc1))
	words2 := strings.Fields(strings.ToLower(desc2))

	commonWords := 0
	wordSet := make(map[string]bool)

	for _, word := range words1 {
		wordSet[word] = true
	}

	for _, word := range words2 {
		if wordSet[word] {
			commonWords++
			delete(wordSet, word)
		}
	}

	totalWords := len(words1) + len(words2)
	if totalWords == 0 {
		return 0
	}

	return float64(2*commonWords) / float64(totalWords)
}

// applyLearnedPattern 应用学习到的模式
func (tp *TaskPlanner) applyLearnedPattern(taskDescription string, pattern *TaskExecutionRecord) *TaskPlan {
	// 基于历史成功模式创建新计划
	newPlan := &TaskPlan{
		MainTask:       taskDescription,
		Subtasks:       make([]*Subtask, len(pattern.TaskPlan.Subtasks)),
		Dependencies:   pattern.TaskPlan.Dependencies,
		ExecutionOrder: pattern.TaskPlan.ExecutionOrder,
		EstimatedTime:  pattern.TaskPlan.EstimatedTime,
		ParallelGroups: pattern.TaskPlan.ParallelGroups,
	}

	// 复制并调整子任务
	for i, originalTask := range pattern.TaskPlan.Subtasks {
		newTask := &Subtask{
			ID:           fmt.Sprintf("subtask_%d", i+1),
			Title:        originalTask.Title,
			Description:  tp.adaptTaskDescription(originalTask.Description, taskDescription),
			Type:         originalTask.Type,
			Complexity:   originalTask.Complexity, // 可以根据新任务调整
			Dependencies: originalTask.Dependencies,
			Priority:     originalTask.Priority,
			Status:       TaskStatusPending,
		}
		newPlan.Subtasks[i] = newTask
	}

	return newPlan
}

// adaptTaskDescription 适配任务描述
func (tp *TaskPlanner) adaptTaskDescription(originalDesc, newMainTask string) string {
	// 简单的描述适配，实际应用中可以更智能
	return fmt.Sprintf("针对'%s'执行%s", newMainTask, strings.ToLower(strings.TrimPrefix(originalDesc, "执行")))
}

// RecordExecution 记录执行结果
func (tp *TaskPlanner) RecordExecution(plan *TaskPlan, actualTime time.Duration, success bool, performance float64) {
	record := &TaskExecutionRecord{
		PlanID:      plan.hashCode(),
		TaskPlan:    plan,
		ActualTime:  actualTime,
		Success:     success,
		Performance: performance,
		Timestamp:   time.Now(),
	}

	tp.historyMu.Lock()
	tp.history = append(tp.history, record)

	// 维护历史记录窗口大小
	if len(tp.history) > tp.config.LearningWindowSize {
		tp.history = tp.history[1:]
	}
	tp.historyMu.Unlock()

	// 更新统计信息
	tp.statsMu.Lock()
	if success {
		tp.stats.SuccessfulExecutions++
	} else {
		tp.stats.FailedExecutions++
	}
	tp.stats.AvgExecutionTime = (tp.stats.AvgExecutionTime*time.Duration(tp.stats.SuccessfulExecutions+tp.stats.FailedExecutions-1) + actualTime) / time.Duration(tp.stats.SuccessfulExecutions+tp.stats.FailedExecutions)
	tp.statsMu.Unlock()

	Logger.Debug().
		Int64("plan_id", record.PlanID).
		Bool("success", success).
		Float64("performance", performance).
		Dur("actual_time", actualTime).
		Msg("Execution recorded")
}

// hashCode 计算计划的哈希码
func (plan *TaskPlan) hashCode() int64 {
	data, _ := json.Marshal(plan)
	hash := int64(0)
	for _, b := range data {
		hash = hash*31 + int64(b)
	}
	return hash
}

// GetStats 获取统计信息
func (tp *TaskPlanner) GetStats() *PlannerStats {
	tp.statsMu.RLock()
	defer tp.statsMu.RUnlock()

	// 返回副本
	stats := *tp.stats
	return &stats
}

// ResetHistory 重置历史记录
func (tp *TaskPlanner) ResetHistory() {
	tp.historyMu.Lock()
	tp.history = make([]*TaskExecutionRecord, 0)
	tp.historyMu.Unlock()

	tp.statsMu.Lock()
	tp.stats = &PlannerStats{}
	tp.statsMu.Unlock()
}
