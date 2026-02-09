package agent

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// SandboxType 定义沙箱类型
type SandboxType string

const (
	SandboxTypeLocal  SandboxType = "local"
	SandboxTypeDocker SandboxType = "docker"
)

// SandboxPoolConfig 沙箱池配置
type SandboxPoolConfig struct {
	// 池大小配置
	MinPoolSize int // 最小池大小
	MaxPoolSize int // 最大池大小
	InitialSize int // 初始池大小

	// 生命周期管理
	ContainerTTL time.Duration // 容器生存时间
	MaxUses      int           // 容器最大使用次数
	IdleTimeout  time.Duration // 空闲超时时间

	// 性能优化
	PreWarmWorkers      int           // 预热工作协程数
	HealthCheckInterval time.Duration // 健康检查间隔
	EnableMetrics       bool          // 启用指标收集
	EnableTracing       bool          // 启用追踪

	// 资源限制
	MemoryLimitMB int     // 内存限制(MB)
	CPUQuota      float64 // CPU配额

	// 沙箱类型
	Type SandboxType // 沙箱类型 (local 或 docker)
}

// DefaultSandboxPoolConfig 默认沙箱池配置
func DefaultSandboxPoolConfig() *SandboxPoolConfig {
	return &SandboxPoolConfig{
		MinPoolSize:         2,
		MaxPoolSize:         10,
		InitialSize:         3,
		ContainerTTL:        30 * time.Minute,
		MaxUses:             100,
		IdleTimeout:         5 * time.Minute,
		PreWarmWorkers:      2,
		HealthCheckInterval: 30 * time.Second,
		EnableMetrics:       true,
		EnableTracing:       true,
		MemoryLimitMB:       256,
		CPUQuota:            0.5,
		Type:                SandboxTypeDocker, // 默认为 Docker
	}
}

// SandboxContainer 沙箱容器接口
type SandboxContainer interface {
	// 基础操作
	ID() string
	Execute(ctx context.Context, language string, code string) (string, error)
	Close() error

	// 状态管理
	IsHealthy() bool
	GetStats() *ContainerStats
	Reset() error

	// 生命周期
	GetCreatedAt() time.Time
	GetLastUsed() time.Time
	GetUseCount() int
}

// ContainerStats 容器统计信息
type ContainerStats struct {
	ID            string        // 容器ID
	CreatedAt     time.Time     // 创建时间
	LastUsed      time.Time     // 最后使用时间
	UseCount      int           // 使用次数
	TotalExecTime time.Duration // 总执行时间
	AvgExecTime   time.Duration // 平均执行时间
	ErrorCount    int           // 错误次数
	IsHealthy     bool          // 是否健康
	MemoryUsageMB int           // 内存使用量(MB)
}

// SandboxPool 沙箱池管理器
type SandboxPool struct {
	config           *SandboxPoolConfig
	containerFactory func() (SandboxContainer, error)

	// 池状态
	pool   chan SandboxContainer
	active map[string]SandboxContainer
	idle   map[string]SandboxContainer

	// 并发控制
	mu   sync.RWMutex
	cond *sync.Cond

	// 统计信息
	stats   *PoolStats
	statsMu sync.RWMutex

	// 生命周期管理
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// 上下文
	tracer trace.Tracer
}

// PoolStats 池统计信息
type PoolStats struct {
	TotalCreated  int64         // 总创建数
	TotalClosed   int64         // 总关闭数
	ActiveCount   int64         // 活跃容器数
	IdleCount     int64         // 空闲容器数
	WaitingCount  int64         // 等待数量
	TotalRequests int64         // 总请求数
	SuccessCount  int64         // 成功次数
	ErrorCount    int64         // 错误次数
	AvgWaitTime   time.Duration // 平均等待时间
	AvgExecTime   time.Duration // 平均执行时间
}

// NewSandboxPool 创建新的沙箱池
func NewSandboxPool(config *SandboxPoolConfig) (*SandboxPool, error) {
	if config == nil {
		config = DefaultSandboxPoolConfig()
	}

	var factory func() (SandboxContainer, error)
	switch config.Type {
	case SandboxTypeDocker:
		factory = func() (SandboxContainer, error) {
			return NewDockerSandboxContainer(config)
		}
	case SandboxTypeLocal:
		factory = func() (SandboxContainer, error) {
			return NewLocalSandboxContainer(config)
		}
	default:
		return nil, fmt.Errorf("unsupported sandbox type: %s", config.Type)
	}

	ctx, cancel := context.WithCancel(context.Background())

	sp := &SandboxPool{
		config:           config,
		containerFactory: factory,
		pool:             make(chan SandboxContainer, config.MaxPoolSize),
		active:           make(map[string]SandboxContainer),
		idle:             make(map[string]SandboxContainer),
		stats:            &PoolStats{},
		ctx:              ctx,
		cancel:           cancel,
		tracer:           tracer,
	}

	sp.cond = sync.NewCond(&sp.mu)

	// 初始化池
	if err := sp.initializePool(); err != nil {
		cancel()
		return nil, fmt.Errorf("failed to initialize pool: %w", err)
	}

	// 启动后台管理工作协程
	sp.startBackgroundWorkers()

	return sp, nil
}

// initializePool 初始化池
func (sp *SandboxPool) initializePool() error {
	initialSize := sp.config.InitialSize
	if initialSize > sp.config.MaxPoolSize {
		initialSize = sp.config.MaxPoolSize
	}
	if initialSize < sp.config.MinPoolSize {
		initialSize = sp.config.MinPoolSize
	}

	Logger.Info().
		Int("initial_size", initialSize).
		Int("min_size", sp.config.MinPoolSize).
		Int("max_size", sp.config.MaxPoolSize).
		Msg("Initializing sandbox pool")

	// 创建初始容器
	for i := 0; i < initialSize; i++ {
		container, err := sp.containerFactory()
		if err != nil {
			Logger.Error().Err(err).Int("index", i).Msg("Failed to create initial container")
			continue
		}

		sp.mu.Lock()
		sp.idle[container.ID()] = container
		atomic.AddInt64(&sp.stats.IdleCount, 1)
		atomic.AddInt64(&sp.stats.TotalCreated, 1)
		sp.mu.Unlock()

		// 放入池中
		select {
		case sp.pool <- container:
		default:
			// 池已满，关闭容器
			container.Close()
			atomic.AddInt64(&sp.stats.TotalClosed, 1)
		}
	}

	Logger.Info().
		Int64("idle_containers", atomic.LoadInt64(&sp.stats.IdleCount)).
		Int64("total_created", atomic.LoadInt64(&sp.stats.TotalCreated)).
		Msg("Sandbox pool initialized")

	return nil
}

// Acquire 获取沙箱容器
func (sp *SandboxPool) Acquire(ctx context.Context) (SandboxContainer, error) {
	var span trace.Span
	if sp.config.EnableTracing {
		ctx, span = sp.tracer.Start(ctx, "SandboxPool.Acquire")
		defer span.End()
	}

	startTime := time.Now()
	atomic.AddInt64(&sp.stats.TotalRequests, 1)

	// 等待可用容器
	select {
	case container := <-sp.pool:
		// 从池中获取到容器
		sp.mu.Lock()
		delete(sp.idle, container.ID())
		sp.active[container.ID()] = container
		atomic.AddInt64(&sp.stats.ActiveCount, 1)
		atomic.AddInt64(&sp.stats.IdleCount, -1)
		waitTime := time.Since(startTime)
		if waitTime > sp.stats.AvgWaitTime {
			sp.stats.AvgWaitTime = waitTime
		}
		sp.mu.Unlock()

		// 检查容器健康状态
		if !container.IsHealthy() {
			Logger.Warn().Str("container_id", container.ID()).Msg("Acquired unhealthy container, recreating")
			sp.recreateContainer(container)
			return sp.Acquire(ctx) // 递归获取新的容器
		}

		if sp.config.EnableTracing && span != nil {
			span.SetAttributes(
				attribute.String("container_id", container.ID()),
				attribute.Bool("from_pool", true),
			)
		}

		Logger.Debug().
			Str("container_id", container.ID()).
			Dur("wait_time", time.Since(startTime)).
			Msg("Container acquired from pool")

		return container, nil

	case <-ctx.Done():
		atomic.AddInt64(&sp.stats.ErrorCount, 1)
		return nil, ctx.Err()

	default:
		// 池中无可用容器，尝试创建新容器
		sp.mu.Lock()
		totalContainers := len(sp.active) + len(sp.idle)
		sp.mu.Unlock()

		if totalContainers < sp.config.MaxPoolSize {
			// 可以创建新容器
			container, err := sp.containerFactory()
			if err != nil {
				atomic.AddInt64(&sp.stats.ErrorCount, 1)
				return nil, fmt.Errorf("failed to create new container: %w", err)
			}

			sp.mu.Lock()
			sp.active[container.ID()] = container
			atomic.AddInt64(&sp.stats.ActiveCount, 1)
			atomic.AddInt64(&sp.stats.TotalCreated, 1)
			sp.mu.Unlock()

			if sp.config.EnableTracing && span != nil {
				span.SetAttributes(
					attribute.String("container_id", container.ID()),
					attribute.Bool("from_pool", false),
					attribute.Bool("newly_created", true),
				)
			}

			Logger.Info().
				Str("container_id", container.ID()).
				Dur("wait_time", time.Since(startTime)).
				Msg("New container created")

			return container, nil
		}

		// 达到最大池大小，等待
		atomic.AddInt64(&sp.stats.WaitingCount, 1)

		waitStart := time.Now()
		sp.cond.L.Lock()
		for {
			select {
			case container := <-sp.pool:
				sp.cond.L.Unlock()
				atomic.AddInt64(&sp.stats.WaitingCount, -1)

				sp.mu.Lock()
				delete(sp.idle, container.ID())
				sp.active[container.ID()] = container
				atomic.AddInt64(&sp.stats.ActiveCount, 1)
				atomic.AddInt64(&sp.stats.IdleCount, -1)
				waitTime := time.Since(waitStart)
				if waitTime > sp.stats.AvgWaitTime {
					sp.stats.AvgWaitTime = waitTime
				}
				sp.mu.Unlock()

				if sp.config.EnableTracing && span != nil {
					span.SetAttributes(
						attribute.String("container_id", container.ID()),
						attribute.Bool("from_pool", true),
						attribute.Int64("wait_duration_ms", waitTime.Milliseconds()),
					)
				}

				Logger.Debug().
					Str("container_id", container.ID()).
					Dur("wait_time", time.Since(startTime)).
					Dur("queue_wait", waitTime).
					Msg("Container acquired after waiting")

				return container, nil

			case <-ctx.Done():
				sp.cond.L.Unlock()
				atomic.AddInt64(&sp.stats.WaitingCount, -1)
				atomic.AddInt64(&sp.stats.ErrorCount, 1)
				return nil, ctx.Err()

			default:
				sp.cond.Wait()
			}
		}
	}
}

// Release 释放沙箱容器
func (sp *SandboxPool) Release(container SandboxContainer) {
	if container == nil {
		return
	}

	containerID := container.ID()

	sp.mu.Lock()
	delete(sp.active, containerID)

	// 检查容器是否应该回收
	shouldRecycle := sp.shouldRecycleContainer(container)
	sp.mu.Unlock()

	if shouldRecycle {
		// 回收容器
		Logger.Debug().Str("container_id", containerID).Msg("Recycling container")
		container.Close()
		atomic.AddInt64(&sp.stats.TotalClosed, 1)
		atomic.AddInt64(&sp.stats.ActiveCount, -1)

		// 尝试补充池
		go sp.maybeRefillPool()
	} else {
		// 放回池中
		Logger.Debug().Str("container_id", containerID).Msg("Returning container to pool")

		// 更新最后使用时间
		// 这里假设容器有更新最后使用时间的方法

		sp.mu.Lock()
		sp.idle[containerID] = container
		atomic.AddInt64(&sp.stats.IdleCount, 1)
		atomic.AddInt64(&sp.stats.ActiveCount, -1)
		sp.mu.Unlock()

		// 放入池通道
		select {
		case sp.pool <- container:
			sp.cond.Signal() // 通知等待者
		default:
			// 池已满，关闭容器
			Logger.Debug().Str("container_id", containerID).Msg("Pool full, closing container")
			container.Close()
			atomic.AddInt64(&sp.stats.TotalClosed, 1)
			atomic.AddInt64(&sp.stats.IdleCount, -1)
		}
	}
}

// shouldRecycleContainer 判断容器是否应该回收
func (sp *SandboxPool) shouldRecycleContainer(container SandboxContainer) bool {
	stats := container.GetStats()

	// 检查使用次数
	if stats.UseCount >= sp.config.MaxUses {
		Logger.Debug().
			Str("container_id", container.ID()).
			Int("use_count", stats.UseCount).
			Int("max_uses", sp.config.MaxUses).
			Msg("Container exceeded max uses")
		return true
	}

	// 检查生存时间
	if time.Since(stats.CreatedAt) > sp.config.ContainerTTL {
		Logger.Debug().
			Str("container_id", container.ID()).
			Time("created_at", stats.CreatedAt).
			Dur("ttl", sp.config.ContainerTTL).
			Msg("Container exceeded TTL")
		return true
	}

	// 检查健康状态
	if !stats.IsHealthy {
		Logger.Debug().
			Str("container_id", container.ID()).
			Msg("Container is unhealthy")
		return true
	}

	// 检查错误次数
	if stats.ErrorCount > 10 {
		Logger.Debug().
			Str("container_id", container.ID()).
			Int("error_count", stats.ErrorCount).
			Msg("Container has too many errors")
		return true
	}

	return false
}

// recreateContainer 重新创建容器
func (sp *SandboxPool) recreateContainer(oldContainer SandboxContainer) {
	oldContainer.Close()
	atomic.AddInt64(&sp.stats.TotalClosed, 1)
	atomic.AddInt64(&sp.stats.ActiveCount, -1)

	// 创建新容器
	newContainer, err := sp.containerFactory()
	if err != nil {
		Logger.Error().Err(err).Msg("Failed to recreate container")
		return
	}

	sp.mu.Lock()
	sp.active[newContainer.ID()] = newContainer
	atomic.AddInt64(&sp.stats.ActiveCount, 1)
	atomic.AddInt64(&sp.stats.TotalCreated, 1)
	sp.mu.Unlock()

	Logger.Info().
		Str("old_container_id", oldContainer.ID()).
		Str("new_container_id", newContainer.ID()).
		Msg("Container recreated")
}

// maybeRefillPool 尝试补充池
func (sp *SandboxPool) maybeRefillPool() {
	sp.mu.RLock()
	idleCount := len(sp.idle)
	activeCount := len(sp.active)
	totalContainers := idleCount + activeCount
	needMore := sp.config.MinPoolSize - idleCount
	sp.mu.RUnlock()

	if needMore > 0 && totalContainers < sp.config.MaxPoolSize {
		Logger.Debug().
			Int("current_idle", idleCount).
			Int("need_more", needMore).
			Msg("Refilling pool")

		for i := 0; i < needMore && totalContainers+i < sp.config.MaxPoolSize; i++ {
			container, err := sp.containerFactory()
			if err != nil {
				Logger.Error().Err(err).Int("attempt", i).Msg("Failed to create refill container")
				continue
			}

			sp.mu.Lock()
			sp.idle[container.ID()] = container
			atomic.AddInt64(&sp.stats.IdleCount, 1)
			atomic.AddInt64(&sp.stats.TotalCreated, 1)
			sp.mu.Unlock()

			select {
			case sp.pool <- container:
			default:
				// 池已满，关闭容器
				container.Close()
				atomic.AddInt64(&sp.stats.TotalClosed, 1)
				atomic.AddInt64(&sp.stats.IdleCount, -1)
			}
		}
	}
}

// startBackgroundWorkers 启动后台工作协程
func (sp *SandboxPool) startBackgroundWorkers() {
	// 启动健康检查协程
	sp.wg.Add(1)
	go sp.healthCheckWorker()

	// 启动池维护协程
	sp.wg.Add(1)
	go sp.poolMaintenanceWorker()

	// 启动指标收集协程
	if sp.config.EnableMetrics {
		sp.wg.Add(1)
		go sp.metricsWorker()
	}
}

// healthCheckWorker 健康检查工作协程
func (sp *SandboxPool) healthCheckWorker() {
	defer sp.wg.Done()

	ticker := time.NewTicker(sp.config.HealthCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-sp.ctx.Done():
			return
		case <-ticker.C:
			sp.performHealthCheck()
		}
	}
}

// performHealthCheck 执行健康检查
func (sp *SandboxPool) performHealthCheck() {
	sp.mu.RLock()
	containersToCheck := make([]SandboxContainer, 0, len(sp.idle))
	for _, container := range sp.idle {
		containersToCheck = append(containersToCheck, container)
	}
	sp.mu.RUnlock()

	for _, container := range containersToCheck {
		if !container.IsHealthy() {
			Logger.Warn().Str("container_id", container.ID()).Msg("Removing unhealthy idle container")
			sp.removeContainer(container)
		}
	}
}

// removeContainer 移除容器
func (sp *SandboxPool) removeContainer(container SandboxContainer) {
	containerID := container.ID()

	sp.mu.Lock()
	delete(sp.idle, containerID)
	sp.mu.Unlock()

	container.Close()
	atomic.AddInt64(&sp.stats.TotalClosed, 1)
	atomic.AddInt64(&sp.stats.IdleCount, -1)

	// 尝试补充池
	go sp.maybeRefillPool()
}

// poolMaintenanceWorker 池维护工作协程
func (sp *SandboxPool) poolMaintenanceWorker() {
	defer sp.wg.Done()

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-sp.ctx.Done():
			return
		case <-ticker.C:
			sp.performPoolMaintenance()
		}
	}
}

// performPoolMaintenance 执行池维护
func (sp *SandboxPool) performPoolMaintenance() {
	now := time.Now()

	sp.mu.Lock()
	defer sp.mu.Unlock()

	// 清理长时间空闲的容器
	for id, container := range sp.idle {
		if now.Sub(container.GetLastUsed()) > sp.config.IdleTimeout {
			Logger.Debug().
				Str("container_id", id).
				Dur("idle_time", now.Sub(container.GetLastUsed())).
				Msg("Removing idle timeout container")

			delete(sp.idle, id)
			container.Close()
			atomic.AddInt64(&sp.stats.TotalClosed, 1)
			atomic.AddInt64(&sp.stats.IdleCount, -1)
		}
	}

	// 确保最小池大小
	currentIdle := len(sp.idle)
	if currentIdle < sp.config.MinPoolSize {
		needMore := sp.config.MinPoolSize - currentIdle
		sp.mu.Unlock() // 解锁以便创建容器

		for i := 0; i < needMore; i++ {
			container, err := sp.containerFactory()
			if err != nil {
				Logger.Error().Err(err).Int("attempt", i).Msg("Failed to create maintenance container")
				continue
			}

			sp.mu.Lock()
			sp.idle[container.ID()] = container
			atomic.AddInt64(&sp.stats.IdleCount, 1)
			atomic.AddInt64(&sp.stats.TotalCreated, 1)

			select {
			case sp.pool <- container:
			default:
				container.Close()
				atomic.AddInt64(&sp.stats.TotalClosed, 1)
				atomic.AddInt64(&sp.stats.IdleCount, -1)
			}
			sp.mu.Unlock()
		}

		sp.mu.Lock() // 重新加锁
	}
}

// metricsWorker 指标收集工作协程
func (sp *SandboxPool) metricsWorker() {
	defer sp.wg.Done()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-sp.ctx.Done():
			return
		case <-ticker.C:
			sp.collectMetrics()
		}
	}
}

// collectMetrics 收集指标
func (sp *SandboxPool) collectMetrics() {
	sp.statsMu.RLock()
	sp.statsMu.RUnlock()

	Logger.Info().
		Int64("total_created", atomic.LoadInt64(&sp.stats.TotalCreated)).
		Int64("total_closed", atomic.LoadInt64(&sp.stats.TotalClosed)).
		Int64("active_count", atomic.LoadInt64(&sp.stats.ActiveCount)).
		Int64("idle_count", atomic.LoadInt64(&sp.stats.IdleCount)).
		Int64("waiting_count", atomic.LoadInt64(&sp.stats.WaitingCount)).
		Int64("total_requests", atomic.LoadInt64(&sp.stats.TotalRequests)).
		Int64("success_count", atomic.LoadInt64(&sp.stats.SuccessCount)).
		Int64("error_count", atomic.LoadInt64(&sp.stats.ErrorCount)).
		Dur("avg_wait_time", sp.stats.AvgWaitTime).
		Dur("avg_exec_time", sp.stats.AvgExecTime).
		Msg("Sandbox pool metrics")

	// 如果启用了全局指标收集
	if Metrics != nil {
		// Metrics.RecordSandboxPoolStats(stats)
	}
}

// ExecuteInSandbox 在沙箱中执行代码
func (sp *SandboxPool) ExecuteInSandbox(ctx context.Context, language string, code string) (string, error) {
	var span trace.Span
	if sp.config.EnableTracing {
		ctx, span = sp.tracer.Start(ctx, "SandboxPool.ExecuteInSandbox")
		defer span.End()
		span.SetAttributes(
			attribute.String("language", language),
			attribute.Int("code_length", len(code)),
		)
	}

	startTime := time.Now()

	// 获取容器
	container, err := sp.Acquire(ctx)
	if err != nil {
		atomic.AddInt64(&sp.stats.ErrorCount, 1)
		return "", fmt.Errorf("failed to acquire container: %w", err)
	}
	defer sp.Release(container)

	// 执行代码
	result, err := container.Execute(ctx, language, code)
	execTime := time.Since(startTime)

	// 更新统计信息
	sp.statsMu.Lock()
	if err != nil {
		atomic.AddInt64(&sp.stats.ErrorCount, 1)
	} else {
		atomic.AddInt64(&sp.stats.SuccessCount, 1)
	}
	if execTime > sp.stats.AvgExecTime {
		sp.stats.AvgExecTime = execTime
	}
	sp.statsMu.Unlock()

	if sp.config.EnableTracing && span != nil && span.IsRecording() {
		span.SetAttributes(
			attribute.Bool("success", err == nil),
			attribute.Int64("execution_time_ms", execTime.Milliseconds()),
		)
	}

	return result, err
}

// GetStats 获取池统计信息
func (sp *SandboxPool) GetStats() *PoolStats {
	sp.statsMu.RLock()
	defer sp.statsMu.RUnlock()
	return &PoolStats{
		TotalCreated:  atomic.LoadInt64(&sp.stats.TotalCreated),
		TotalClosed:   atomic.LoadInt64(&sp.stats.TotalClosed),
		ActiveCount:   atomic.LoadInt64(&sp.stats.ActiveCount),
		IdleCount:     atomic.LoadInt64(&sp.stats.IdleCount),
		WaitingCount:  atomic.LoadInt64(&sp.stats.WaitingCount),
		TotalRequests: atomic.LoadInt64(&sp.stats.TotalRequests),
		SuccessCount:  atomic.LoadInt64(&sp.stats.SuccessCount),
		ErrorCount:    atomic.LoadInt64(&sp.stats.ErrorCount),
		AvgWaitTime:   sp.stats.AvgWaitTime,
		AvgExecTime:   sp.stats.AvgExecTime,
	}
}

// Close 关闭沙箱池
func (sp *SandboxPool) Close() error {
	Logger.Info().Msg("Closing sandbox pool")

	sp.cancel()
	sp.wg.Wait()

	// 关闭所有容器
	sp.mu.Lock()
	defer sp.mu.Unlock()

	for _, container := range sp.active {
		container.Close()
		atomic.AddInt64(&sp.stats.TotalClosed, 1)
	}

	for _, container := range sp.idle {
		container.Close()
		atomic.AddInt64(&sp.stats.TotalClosed, 1)
	}

	close(sp.pool)

	Logger.Info().
		Int64("total_created", atomic.LoadInt64(&sp.stats.TotalCreated)).
		Int64("total_closed", atomic.LoadInt64(&sp.stats.TotalClosed)).
		Msg("Sandbox pool closed")

	return nil
}
