package agent

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// WorkerPoolConfig 工作池配置
type WorkerPoolConfig struct {
	// 基础配置
	MinWorkers int // 最小工作协程数
	MaxWorkers int // 最大工作协程数
	QueueSize  int // 任务队列大小

	// 性能优化
	WorkerIdleTimeout time.Duration // 工作协程空闲超时
	TaskTimeout       time.Duration // 任务执行超时
	EnableMetrics     bool          // 启用指标收集
	EnableTracing     bool          // 启用追踪

	// 调度策略
	PreemptiveScheduling bool // 抢占式调度
	PriorityLevels       int  // 优先级级别数
	FairScheduling       bool // 公平调度

	// 资源管理
	MaxGoroutines int // 最大goroutine总数限制
	MemoryLimitMB int // 内存使用限制(MB)
}

// DefaultWorkerPoolConfig 默认工作池配置
func DefaultWorkerPoolConfig() *WorkerPoolConfig {
	numCPU := runtime.NumCPU()
	return &WorkerPoolConfig{
		MinWorkers:           numCPU,
		MaxWorkers:           numCPU * 4,
		QueueSize:            1000,
		WorkerIdleTimeout:    5 * time.Minute,
		TaskTimeout:          30 * time.Second,
		EnableMetrics:        true,
		EnableTracing:        true,
		PreemptiveScheduling: true,
		PriorityLevels:       3,
		FairScheduling:       true,
		MaxGoroutines:        1000,
		MemoryLimitMB:        512,
	}
}

// TaskPriority 任务优先级
type TaskPriority int

const (
	PriorityLow    TaskPriority = iota // 低优先级
	PriorityNormal                     // 正常优先级
	PriorityHigh                       // 高优先级
)

// WorkerTask 工作任务接口
type WorkerTask interface {
	Execute(ctx context.Context) (interface{}, error)
	GetPriority() TaskPriority
	GetID() string
}

// SimpleTask 简单任务实现
type SimpleTask struct {
	ID       string
	Priority TaskPriority
	Func     func(context.Context) (interface{}, error)
}

func (st *SimpleTask) Execute(ctx context.Context) (interface{}, error) {
	return st.Func(ctx)
}

func (st *SimpleTask) GetPriority() TaskPriority {
	return st.Priority
}

func (st *SimpleTask) GetID() string {
	return st.ID
}

// WorkerPoolStats 工作池统计信息
type WorkerPoolStats struct {
	TotalTasks     int64         // 总任务数
	CompletedTasks int64         // 完成任务数
	FailedTasks    int64         // 失败任务数
	ActiveWorkers  int64         // 活跃工作协程数
	IdleWorkers    int64         // 空闲工作协程数
	QueuedTasks    int64         // 队列中任务数
	AvgTaskTime    time.Duration // 平均任务执行时间
	MaxQueueWait   time.Duration // 最大队列等待时间
	GoroutineCount int           // 当前goroutine数
	MemoryUsageMB  int64         // 内存使用量(MB)
}

// priorityQueue 优先级队列
type priorityQueue struct {
	queues     []chan WorkerTask
	priorities []TaskPriority
	mu         sync.RWMutex
}

func newPriorityQueue(levels int) *priorityQueue {
	queues := make([]chan WorkerTask, levels)
	priorities := make([]TaskPriority, levels)

	for i := 0; i < levels; i++ {
		queues[i] = make(chan WorkerTask, 100) // 每个优先级队列的缓冲大小
		priorities[i] = TaskPriority(i)
	}

	return &priorityQueue{
		queues:     queues,
		priorities: priorities,
	}
}

func (pq *priorityQueue) Push(task WorkerTask) bool {
	priority := int(task.GetPriority())
	if priority >= len(pq.queues) {
		priority = len(pq.queues) - 1
	}

	select {
	case pq.queues[priority] <- task:
		return true
	default:
		// 队列满了，尝试放入更低优先级的队列
		for i := priority + 1; i < len(pq.queues); i++ {
			select {
			case pq.queues[i] <- task:
				return true
			default:
				continue
			}
		}
		return false
	}
}

func (pq *priorityQueue) Pop() (WorkerTask, bool) {
	pq.mu.RLock()
	defer pq.mu.RUnlock()

	// 按优先级顺序尝试获取任务
	for i := 0; i < len(pq.queues); i++ {
		select {
		case task := <-pq.queues[i]:
			return task, true
		default:
			continue
		}
	}
	return nil, false
}

func (pq *priorityQueue) Len() int {
	total := 0
	for _, queue := range pq.queues {
		total += len(queue)
	}
	return total
}

// WorkerPool 高性能工作池
type WorkerPool struct {
	config    *WorkerPoolConfig
	taskQueue *priorityQueue

	// 工作协程管理
	workers      []*Worker
	workerMu     sync.RWMutex
	nextWorkerID int64

	// 统计信息
	stats   *WorkerPoolStats
	statsMu sync.RWMutex

	// 生命周期管理
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// 资源监控
	resourceMonitor *ResourceMonitor

	// 上下文
	tracer trace.Tracer
}

// Worker 工作协程
type Worker struct {
	ID       int64
	Pool     *WorkerPool
	TaskChan chan WorkerTask
	Ctx      context.Context
	Cancel   context.CancelFunc
	IsActive bool
	LastTask time.Time
	mu       sync.RWMutex
}

// ResourceMonitor 资源监控器
type ResourceMonitor struct {
	pool     *WorkerPool
	interval time.Duration
	stopChan chan struct{}
}

// NewWorkerPool 创建新的工作池
func NewWorkerPool(config *WorkerPoolConfig) (*WorkerPool, error) {
	if config == nil {
		config = DefaultWorkerPoolConfig()
	}

	ctx, cancel := context.WithCancel(context.Background())

	wp := &WorkerPool{
		config:    config,
		taskQueue: newPriorityQueue(config.PriorityLevels),
		workers:   make([]*Worker, 0, config.MaxWorkers),
		stats:     &WorkerPoolStats{},
		ctx:       ctx,
		cancel:    cancel,
		tracer:    tracer,
	}

	// 初始化资源监控器
	wp.resourceMonitor = &ResourceMonitor{
		pool:     wp,
		interval: 1 * time.Second,
		stopChan: make(chan struct{}),
	}

	// 初始化最小工作协程数
	if err := wp.initializeWorkers(); err != nil {
		cancel()
		return nil, fmt.Errorf("failed to initialize workers: %w", err)
	}

	// 启动后台管理协程
	wp.startBackgroundWorkers()

	Logger.Info().
		Int("min_workers", config.MinWorkers).
		Int("max_workers", config.MaxWorkers).
		Int("queue_size", config.QueueSize).
		Msg("Worker pool initialized")

	return wp, nil
}

// initializeWorkers 初始化工作协程
func (wp *WorkerPool) initializeWorkers() error {
	for i := 0; i < wp.config.MinWorkers; i++ {
		if err := wp.createWorker(); err != nil {
			return fmt.Errorf("failed to create worker %d: %w", i, err)
		}
	}
	return nil
}

// createWorker 创建新的工作协程
func (wp *WorkerPool) createWorker() error {
	if len(wp.workers) >= wp.config.MaxWorkers {
		return fmt.Errorf("maximum workers reached")
	}

	workerID := atomic.AddInt64(&wp.nextWorkerID, 1)
	ctx, cancel := context.WithCancel(wp.ctx)

	worker := &Worker{
		ID:       workerID,
		Pool:     wp,
		TaskChan: make(chan WorkerTask, 10),
		Ctx:      ctx,
		Cancel:   cancel,
		IsActive: false,
		LastTask: time.Now(),
	}

	wp.workerMu.Lock()
	wp.workers = append(wp.workers, worker)
	atomic.AddInt64(&wp.stats.IdleWorkers, 1)
	wp.workerMu.Unlock()

	// 启动工作协程
	wp.wg.Add(1)
	go worker.run()

	return nil
}

// Submit 提交任务到工作池
func (wp *WorkerPool) Submit(ctx context.Context, task WorkerTask) error {
	var span trace.Span
	if wp.config.EnableTracing {
		ctx, span = wp.tracer.Start(ctx, "WorkerPool.Submit")
		defer span.End()
		span.SetAttributes(
			attribute.String("task_id", task.GetID()),
			attribute.Int("priority", int(task.GetPriority())),
		)
	}

	startTime := time.Now()

	// 检查资源限制
	if !wp.checkResources() {
		atomic.AddInt64(&wp.stats.FailedTasks, 1)
		return fmt.Errorf("resource limit exceeded")
	}

	// 尝试将任务加入队列
	if !wp.taskQueue.Push(task) {
		atomic.AddInt64(&wp.stats.FailedTasks, 1)
		return fmt.Errorf("task queue is full")
	}

	atomic.AddInt64(&wp.stats.TotalTasks, 1)
	atomic.AddInt64(&wp.stats.QueuedTasks, 1)

	queueWait := time.Since(startTime)
	if queueWait > wp.stats.MaxQueueWait {
		wp.stats.MaxQueueWait = queueWait
	}

	// 检查是否需要扩容
	wp.checkScaleUp()

	if wp.config.EnableTracing && span != nil {
		span.SetAttributes(
			attribute.Int64("queue_wait_time_ms", queueWait.Milliseconds()),
			attribute.Int64("queued_tasks", atomic.LoadInt64(&wp.stats.QueuedTasks)),
		)
	}

	Logger.Debug().
		Str("task_id", task.GetID()).
		Int("priority", int(task.GetPriority())).
		Dur("queue_wait", queueWait).
		Msg("Task submitted to worker pool")

	return nil
}

// SubmitFunc 提交函数任务的便捷方法
func (wp *WorkerPool) SubmitFunc(ctx context.Context, taskID string, priority TaskPriority, fn func(context.Context) (interface{}, error)) error {
	task := &SimpleTask{
		ID:       taskID,
		Priority: priority,
		Func:     fn,
	}
	return wp.Submit(ctx, task)
}

// run 工作协程主循环
func (w *Worker) run() {
	defer w.Pool.wg.Done()
	defer w.Cancel()

	Logger.Debug().Int64("worker_id", w.ID).Msg("Worker started")

	for {
		select {
		case <-w.Ctx.Done():
			Logger.Debug().Int64("worker_id", w.ID).Msg("Worker stopping")
			return

		case task := <-w.TaskChan:
			w.executeTask(task)

		case <-time.After(w.Pool.config.WorkerIdleTimeout):
			// 空闲超时检查
			w.mu.RLock()
			idleTime := time.Since(w.LastTask)
			w.mu.RUnlock()

			if idleTime > w.Pool.config.WorkerIdleTimeout && len(w.Pool.workers) > w.Pool.config.MinWorkers {
				w.Pool.removeWorker(w)
				Logger.Debug().Int64("worker_id", w.ID).Dur("idle_time", idleTime).Msg("Worker removed due to idle timeout")
				return
			}
		}
	}
}

// executeTask 执行任务
func (w *Worker) executeTask(task WorkerTask) {
	w.mu.Lock()
	w.IsActive = true
	w.LastTask = time.Now()
	w.mu.Unlock()

	atomic.AddInt64(&w.Pool.stats.ActiveWorkers, 1)
	atomic.AddInt64(&w.Pool.stats.IdleWorkers, -1)
	atomic.AddInt64(&w.Pool.stats.QueuedTasks, -1)

	startTime := time.Now()

	// 创建任务上下文，支持超时
	taskCtx, cancel := context.WithTimeout(w.Ctx, w.Pool.config.TaskTimeout)
	defer cancel()

	// 执行任务
	_, err := task.Execute(taskCtx)
	execTime := time.Since(startTime)

	// 更新统计信息
	w.Pool.statsMu.Lock()
	if err != nil {
		atomic.AddInt64(&w.Pool.stats.FailedTasks, 1)
	} else {
		atomic.AddInt64(&w.Pool.stats.CompletedTasks, 1)
	}

	if execTime > w.Pool.stats.AvgTaskTime {
		w.Pool.stats.AvgTaskTime = execTime
	}
	w.Pool.statsMu.Unlock()

	w.mu.Lock()
	w.IsActive = false
	w.mu.Unlock()

	atomic.AddInt64(&w.Pool.stats.ActiveWorkers, -1)
	atomic.AddInt64(&w.Pool.stats.IdleWorkers, 1)

	Logger.Debug().
		Int64("worker_id", w.ID).
		Str("task_id", task.GetID()).
		Dur("execution_time", execTime).
		Bool("success", err == nil).
		Msg("Task executed")
}

// checkResources 检查资源限制
func (wp *WorkerPool) checkResources() bool {
	// 检查goroutine数量
	if runtime.NumGoroutine() > wp.config.MaxGoroutines {
		Logger.Warn().
			Int("current_goroutines", runtime.NumGoroutine()).
			Int("max_goroutines", wp.config.MaxGoroutines).
			Msg("Goroutine limit exceeded")
		return false
	}

	// 检查内存使用（简化实现）
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	memoryMB := m.Alloc / 1024 / 1024
	if int64(memoryMB) > int64(wp.config.MemoryLimitMB) {
		Logger.Warn().
			Int64("current_memory_mb", int64(memoryMB)).
			Int("limit_memory_mb", wp.config.MemoryLimitMB).
			Msg("Memory limit exceeded")
		return false
	}

	return true
}

// checkScaleUp 检查是否需要扩容
func (wp *WorkerPool) checkScaleUp() {
	wp.workerMu.RLock()
	currentWorkers := len(wp.workers)
	queuedTasks := wp.taskQueue.Len()
	wp.workerMu.RUnlock()

	// 如果队列任务过多且未达到最大工作协程数，则扩容
	if queuedTasks > currentWorkers*2 && currentWorkers < wp.config.MaxWorkers {
		wp.createWorker()
		Logger.Debug().
			Int("current_workers", currentWorkers).
			Int("queued_tasks", queuedTasks).
			Msg("Scaling up worker pool")
	}
}

// removeWorker 移除工作协程
func (wp *WorkerPool) removeWorker(worker *Worker) {
	wp.workerMu.Lock()
	defer wp.workerMu.Unlock()

	// 从工作协程切片中移除
	for i, w := range wp.workers {
		if w.ID == worker.ID {
			wp.workers = append(wp.workers[:i], wp.workers[i+1:]...)
			break
		}
	}

	worker.Cancel()
	atomic.AddInt64(&wp.stats.IdleWorkers, -1)
}

// startBackgroundWorkers 启动后台管理协程
func (wp *WorkerPool) startBackgroundWorkers() {
	// 启动资源监控协程
	wp.wg.Add(1)
	go wp.resourceMonitor.run()

	// 启动任务分发协程
	wp.wg.Add(1)
	go wp.taskDispatcher()

	// 启动指标收集协程
	if wp.config.EnableMetrics {
		wp.wg.Add(1)
		go wp.metricsWorker()
	}
}

// taskDispatcher 任务分发协程
func (wp *WorkerPool) taskDispatcher() {
	defer wp.wg.Done()

	for {
		select {
		case <-wp.ctx.Done():
			return

		default:
			// 获取任务
			task, ok := wp.taskQueue.Pop()
			if !ok {
				time.Sleep(10 * time.Millisecond)
				continue
			}

			// 寻找可用的工作协程
			worker := wp.findAvailableWorker()
			if worker != nil {
				select {
				case worker.TaskChan <- task:
					// 任务已分发
				default:
					// 工作协程忙，重新放回队列
					wp.taskQueue.Push(task)
					time.Sleep(1 * time.Millisecond)
				}
			} else {
				// 没有可用工作协程，重新放回队列
				wp.taskQueue.Push(task)
				time.Sleep(1 * time.Millisecond)
			}
		}
	}
}

// findAvailableWorker 寻找可用的工作协程
func (wp *WorkerPool) findAvailableWorker() *Worker {
	wp.workerMu.RLock()
	defer wp.workerMu.RUnlock()

	// 优先选择空闲的工作协程
	for _, worker := range wp.workers {
		worker.mu.RLock()
		isActive := worker.IsActive
		worker.mu.RUnlock()

		if !isActive {
			return worker
		}
	}

	return nil
}

// run 资源监控协程主循环
func (rm *ResourceMonitor) run() {
	defer rm.pool.wg.Done()

	ticker := time.NewTicker(rm.interval)
	defer ticker.Stop()

	for {
		select {
		case <-rm.stopChan:
			return
		case <-ticker.C:
			rm.monitorResources()
		}
	}
}

// monitorResources 监控资源使用情况
func (rm *ResourceMonitor) monitorResources() {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	memoryMB := int64(m.Alloc / 1024 / 1024)

	rm.pool.statsMu.Lock()
	rm.pool.stats.GoroutineCount = runtime.NumGoroutine()
	rm.pool.stats.MemoryUsageMB = memoryMB
	rm.pool.statsMu.Unlock()

	// 如果资源使用过高，考虑缩减工作协程
	if memoryMB > int64(rm.pool.config.MemoryLimitMB)*80/100 {
		rm.pool.scaleDownIfNeeded()
	}
}

// scaleDownIfNeeded 如果需要则缩减工作协程
func (wp *WorkerPool) scaleDownIfNeeded() {
	wp.workerMu.RLock()
	currentWorkers := len(wp.workers)
	wp.workerMu.RUnlock()

	if currentWorkers > wp.config.MinWorkers {
		// 移除一个空闲的工作协程
		wp.workerMu.Lock()
		if len(wp.workers) > wp.config.MinWorkers {
			workerToRemove := wp.workers[len(wp.workers)-1]
			wp.workers = wp.workers[:len(wp.workers)-1]
			workerToRemove.Cancel()
			atomic.AddInt64(&wp.stats.IdleWorkers, -1)
			Logger.Debug().Msg("Scaled down worker pool due to high resource usage")
		}
		wp.workerMu.Unlock()
	}
}

// metricsWorker 指标收集协程
func (wp *WorkerPool) metricsWorker() {
	defer wp.wg.Done()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-wp.ctx.Done():
			return
		case <-ticker.C:
			wp.collectMetrics()
		}
	}
}

// collectMetrics 收集指标
func (wp *WorkerPool) collectMetrics() {
	wp.statsMu.RLock()
	wp.statsMu.RUnlock()

	Logger.Info().
		Int64("total_tasks", atomic.LoadInt64(&wp.stats.TotalTasks)).
		Int64("completed_tasks", atomic.LoadInt64(&wp.stats.CompletedTasks)).
		Int64("failed_tasks", atomic.LoadInt64(&wp.stats.FailedTasks)).
		Int64("active_workers", atomic.LoadInt64(&wp.stats.ActiveWorkers)).
		Int64("idle_workers", atomic.LoadInt64(&wp.stats.IdleWorkers)).
		Int64("queued_tasks", atomic.LoadInt64(&wp.stats.QueuedTasks)).
		Dur("avg_task_time", wp.stats.AvgTaskTime).
		Dur("max_queue_wait", wp.stats.MaxQueueWait).
		Int("goroutine_count", wp.stats.GoroutineCount).
		Int64("memory_usage_mb", wp.stats.MemoryUsageMB).
		Msg("Worker pool metrics")

	// 如果启用了全局指标收集
	if Metrics != nil {
		// Metrics.RecordWorkerPoolStats(stats)
	}
}

// GetStats 获取工作池统计信息
func (wp *WorkerPool) GetStats() *WorkerPoolStats {
	wp.statsMu.RLock()
	defer wp.statsMu.RUnlock()

	return &WorkerPoolStats{
		TotalTasks:     atomic.LoadInt64(&wp.stats.TotalTasks),
		CompletedTasks: atomic.LoadInt64(&wp.stats.CompletedTasks),
		FailedTasks:    atomic.LoadInt64(&wp.stats.FailedTasks),
		ActiveWorkers:  atomic.LoadInt64(&wp.stats.ActiveWorkers),
		IdleWorkers:    atomic.LoadInt64(&wp.stats.IdleWorkers),
		QueuedTasks:    atomic.LoadInt64(&wp.stats.QueuedTasks),
		AvgTaskTime:    wp.stats.AvgTaskTime,
		MaxQueueWait:   wp.stats.MaxQueueWait,
		GoroutineCount: wp.stats.GoroutineCount,
		MemoryUsageMB:  wp.stats.MemoryUsageMB,
	}
}

// Close 关闭工作池
func (wp *WorkerPool) Close() error {
	Logger.Info().Msg("Closing worker pool")

	wp.cancel()
	close(wp.resourceMonitor.stopChan)
	wp.wg.Wait()

	// 清理所有工作协程
	wp.workerMu.Lock()
	for _, worker := range wp.workers {
		worker.Cancel()
	}
	wp.workerMu.Unlock()

	Logger.Info().
		Int64("total_tasks", atomic.LoadInt64(&wp.stats.TotalTasks)).
		Int64("completed_tasks", atomic.LoadInt64(&wp.stats.CompletedTasks)).
		Int64("failed_tasks", atomic.LoadInt64(&wp.stats.FailedTasks)).
		Msg("Worker pool closed")

	return nil
}
