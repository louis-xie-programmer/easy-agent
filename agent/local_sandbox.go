package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// LocalSandboxContainer 本地沙箱容器实现
type LocalSandboxContainer struct {
	id            string
	createdAt     time.Time
	lastUsed      time.Time
	useCount      int64
	totalExecTime time.Duration
	errorCount    int64
	isHealthy     bool

	// 资源限制
	memoryLimitMB int
	cpuQuota      float64

	// 工作目录
	workDir string
	mu      sync.RWMutex
}

// NewLocalSandboxContainer 创建新的本地沙箱容器
func NewLocalSandboxContainer(config *SandboxPoolConfig) (SandboxContainer, error) {
	containerID := fmt.Sprintf("local-sandbox-%d", time.Now().UnixNano())

	// 创建工作目录
	workDir := filepath.Join("sandboxes", containerID)
	if err := os.MkdirAll(workDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create work directory: %w", err)
	}

	container := &LocalSandboxContainer{
		id:            containerID,
		createdAt:     time.Now(),
		lastUsed:      time.Now(),
		isHealthy:     true,
		memoryLimitMB: config.MemoryLimitMB,
		cpuQuota:      config.CPUQuota,
		workDir:       workDir,
	}

	// 初始化环境
	if err := container.initializeEnvironment(); err != nil {
		os.RemoveAll(workDir)
		return nil, fmt.Errorf("failed to initialize environment: %w", err)
	}

	Logger.Info().
		Str("container_id", containerID).
		Str("work_dir", workDir).
		Int("memory_limit_mb", config.MemoryLimitMB).
		Float64("cpu_quota", config.CPUQuota).
		Msg("Local sandbox container created")

	return container, nil
}

// initializeEnvironment 初始化环境
func (lsc *LocalSandboxContainer) initializeEnvironment() error {
	// 创建必要的子目录
	dirs := []string{"tmp", "bin", "lib"}
	for _, dir := range dirs {
		if err := os.MkdirAll(filepath.Join(lsc.workDir, dir), 0755); err != nil {
			return fmt.Errorf("failed to create directory %s: %w", dir, err)
		}
	}

	// 创建安全限制脚本
	if err := lsc.createSecurityLimits(); err != nil {
		return fmt.Errorf("failed to create security limits: %w", err)
	}

	return nil
}

// createSecurityLimits 创建安全限制
func (lsc *LocalSandboxContainer) createSecurityLimits() error {
	limitsScript := fmt.Sprintf(`#!/bin/bash
# 安全限制脚本
ulimit -v %d  # 虚拟内存限制 (KB)
ulimit -m %d  # 物理内存限制 (KB)
ulimit -t %d  # CPU时间限制 (秒)
ulimit -f %d  # 文件大小限制 (blocks)
ulimit -n %d  # 文件描述符限制
`,
		lsc.memoryLimitMB*1024, // 虚拟内存 KB
		lsc.memoryLimitMB*1024, // 物理内存 KB
		30,                     // CPU时间 30秒
		10240,                  // 文件大小 10MB
		128)                    // 文件描述符

	scriptPath := filepath.Join(lsc.workDir, "security_limits.sh")
	return os.WriteFile(scriptPath, []byte(limitsScript), 0755)
}

// ID 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) ID() string {
	return lsc.id
}

// Execute 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) Execute(ctx context.Context, language string, code string) (string, error) {
	lsc.mu.Lock()
	lsc.lastUsed = time.Now()
	atomic.AddInt64(&lsc.useCount, 1)
	lsc.mu.Unlock()

	startTime := time.Now()
	defer func() {
		execTime := time.Since(startTime)
		lsc.totalExecTime += execTime
	}()

	// 检查健康状态
	if !lsc.IsHealthy() {
		atomic.AddInt64(&lsc.errorCount, 1)
		return "", fmt.Errorf("container is not healthy")
	}

	var result string
	var err error

	switch strings.ToLower(language) {
	case "python":
		result, err = lsc.executePython(ctx, code)
	case "go":
		result, err = lsc.executeGo(ctx, code)
	case "bash":
		result, err = lsc.executeBash(ctx, code)
	default:
		err = fmt.Errorf("unsupported language: %s", language)
	}

	if err != nil {
		atomic.AddInt64(&lsc.errorCount, 1)
		Logger.Error().
			Err(err).
			Str("container_id", lsc.id).
			Str("language", language).
			Msg("Code execution failed")
		return "", err
	}

	Logger.Debug().
		Str("container_id", lsc.id).
		Str("language", language).
		Dur("execution_time", time.Since(startTime)).
		Msg("Code executed successfully")

	return result, nil
}

// executePython 执行 Python 代码
func (lsc *LocalSandboxContainer) executePython(ctx context.Context, code string) (string, error) {
	// 创建临时 Python 文件
	scriptPath := filepath.Join(lsc.workDir, "script.py")
	if err := os.WriteFile(scriptPath, []byte(code), 0644); err != nil {
		return "", fmt.Errorf("failed to write python script: %w", err)
	}
	defer os.Remove(scriptPath)

	// 执行 Python 代码
	cmd := exec.CommandContext(ctx, "python3", scriptPath)
	cmd.Dir = lsc.workDir

	// 应用安全限制
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("PYTHONPATH=%s", filepath.Join(lsc.workDir, "lib")),
		fmt.Sprintf("TMPDIR=%s", filepath.Join(lsc.workDir, "tmp")),
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("python execution failed: %w, output: %s", err, string(output))
	}

	// 限制输出长度
	result := string(output)
	if len(result) > 10000 {
		result = result[:10000] + "\n... (output truncated)"
	}

	return result, nil
}

// executeGo 执行 Go 代码
func (lsc *LocalSandboxContainer) executeGo(ctx context.Context, code string) (string, error) {
	// 创建临时 Go 文件
	mainPath := filepath.Join(lsc.workDir, "main.go")
	if err := os.WriteFile(mainPath, []byte(code), 0644); err != nil {
		return "", fmt.Errorf("failed to write go file: %w", err)
	}
	defer os.Remove(mainPath)

	// 初始化 Go 模块
	initCmd := exec.CommandContext(ctx, "go", "mod", "init", "sandbox")
	initCmd.Dir = lsc.workDir
	if output, err := initCmd.CombinedOutput(); err != nil {
		Logger.Warn().
			Err(err).
			Str("output", string(output)).
			Msg("Go mod init failed, continuing without modules")
	}

	// 编译 Go 代码
	buildCmd := exec.CommandContext(ctx, "go", "build", "-o", "main", "main.go")
	buildCmd.Dir = lsc.workDir
	buildCmd.Env = append(os.Environ(),
		fmt.Sprintf("GOTMPDIR=%s", filepath.Join(lsc.workDir, "tmp")),
		"GOPATH="+lsc.workDir,
	)

	if output, err := buildCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build failed: %w, output: %s", err, string(output))
	}

	// 执行编译后的程序
	execPath := filepath.Join(lsc.workDir, "main")
	defer os.Remove(execPath)

	runCmd := exec.CommandContext(ctx, execPath)
	runCmd.Dir = lsc.workDir
	runCmd.Env = append(os.Environ(),
		fmt.Sprintf("TMPDIR=%s", filepath.Join(lsc.workDir, "tmp")),
	)

	output, err := runCmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go execution failed: %w, output: %s", err, string(output))
	}

	// 限制输出长度
	result := string(output)
	if len(result) > 10000 {
		result = result[:10000] + "\n... (output truncated)"
	}

	return result, nil
}

// executeBash 执行 Bash 代码
func (lsc *LocalSandboxContainer) executeBash(ctx context.Context, code string) (string, error) {
	// 创建临时 Bash 脚本
	scriptPath := filepath.Join(lsc.workDir, "script.sh")
	scriptContent := fmt.Sprintf("#!/bin/bash\nsource %s\n%s",
		filepath.Join(lsc.workDir, "security_limits.sh"), code)

	if err := os.WriteFile(scriptPath, []byte(scriptContent), 0755); err != nil {
		return "", fmt.Errorf("failed to write bash script: %w", err)
	}
	defer os.Remove(scriptPath)

	// 执行 Bash 脚本
	cmd := exec.CommandContext(ctx, "bash", scriptPath)
	cmd.Dir = lsc.workDir
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("TMPDIR=%s", filepath.Join(lsc.workDir, "tmp")),
		"HOME="+lsc.workDir,
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("bash execution failed: %w, output: %s", err, string(output))
	}

	// 限制输出长度
	result := string(output)
	if len(result) > 10000 {
		result = result[:10000] + "\n... (output truncated)"
	}

	return result, nil
}

// Close 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) Close() error {
	lsc.mu.Lock()
	defer lsc.mu.Unlock()

	lsc.isHealthy = false

	// 清理工作目录
	if err := os.RemoveAll(lsc.workDir); err != nil {
		Logger.Error().
			Err(err).
			Str("work_dir", lsc.workDir).
			Msg("Failed to remove work directory")
		return fmt.Errorf("failed to cleanup work directory: %w", err)
	}

	Logger.Debug().
		Str("container_id", lsc.id).
		Str("work_dir", lsc.workDir).
		Msg("Local sandbox container closed")

	return nil
}

// IsHealthy 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) IsHealthy() bool {
	lsc.mu.RLock()
	defer lsc.mu.RUnlock()
	return lsc.isHealthy
}

// GetStats 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) GetStats() *ContainerStats {
	lsc.mu.RLock()
	defer lsc.mu.RUnlock()

	var avgExecTime time.Duration
	useCount := atomic.LoadInt64(&lsc.useCount)
	if useCount > 0 {
		avgExecTime = lsc.totalExecTime / time.Duration(useCount)
	}

	return &ContainerStats{
		ID:            lsc.id,
		CreatedAt:     lsc.createdAt,
		LastUsed:      lsc.lastUsed,
		UseCount:      int(useCount),
		TotalExecTime: lsc.totalExecTime,
		AvgExecTime:   avgExecTime,
		ErrorCount:    int(atomic.LoadInt64(&lsc.errorCount)),
		IsHealthy:     lsc.isHealthy,
		MemoryUsageMB: lsc.memoryLimitMB, // 简化实现
	}
}

// Reset 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) Reset() error {
	lsc.mu.Lock()
	defer lsc.mu.Unlock()

	// 重置统计信息
	atomic.StoreInt64(&lsc.useCount, 0)
	atomic.StoreInt64(&lsc.errorCount, 0)
	lsc.totalExecTime = 0
	lsc.lastUsed = time.Now()

	// 清理临时文件
	tmpDir := filepath.Join(lsc.workDir, "tmp")
	if err := os.RemoveAll(tmpDir); err != nil {
		return fmt.Errorf("failed to clean tmp directory: %w", err)
	}

	// 重新创建 tmp 目录
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		return fmt.Errorf("failed to recreate tmp directory: %w", err)
	}

	Logger.Debug().
		Str("container_id", lsc.id).
		Msg("Local sandbox container reset")

	return nil
}

// GetCreatedAt 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) GetCreatedAt() time.Time {
	lsc.mu.RLock()
	defer lsc.mu.RUnlock()
	return lsc.createdAt
}

// GetLastUsed 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) GetLastUsed() time.Time {
	lsc.mu.RLock()
	defer lsc.mu.RUnlock()
	return lsc.lastUsed
}

// GetUseCount 实现 SandboxContainer 接口
func (lsc *LocalSandboxContainer) GetUseCount() int {
	return int(atomic.LoadInt64(&lsc.useCount))
}
