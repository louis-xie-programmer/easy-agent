package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/docker/docker/api/types"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
)

// DockerSandboxContainer Docker沙箱容器实现
type DockerSandboxContainer struct {
	id            string
	containerID   string
	cli           *client.Client
	createdAt     time.Time
	lastUsed      time.Time
	useCount      int64
	totalExecTime time.Duration
	errorCount    int64
	isHealthy     bool

	// 资源限制
	memoryLimitMB int
	cpuQuota      float64

	mu sync.RWMutex
}

// NewDockerSandboxContainer 创建新的Docker沙箱容器
func NewDockerSandboxContainer(config *SandboxPoolConfig) (SandboxContainer, error) {
	ctx := context.Background()

	// 初始化Docker客户端
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return nil, fmt.Errorf("failed to create docker client: %w", err)
	}

	// 准备容器配置
	// 使用轻量级的Alpine镜像作为基础
	imageName := "alpine:latest"

	// 检查镜像是否存在，不存在则拉取
	_, _, err = cli.ImageInspectWithRaw(ctx, imageName)
	if client.IsErrNotFound(err) {
		Logger.Info().Str("image", imageName).Msg("Pulling docker image")
		reader, err := cli.ImagePull(ctx, imageName, types.ImagePullOptions{})
		if err != nil {
			return nil, fmt.Errorf("failed to pull image: %w", err)
		}
		defer reader.Close()
		io.Copy(io.Discard, reader) // 等待拉取完成
	}

	// 容器配置
	containerConfig := &container.Config{
		Image: imageName,
		// 保持容器运行
		Cmd: []string{"tail", "-f", "/dev/null"},
		// 设置工作目录
		WorkingDir: "/workspace",
		// 禁用网络（除非明确需要）
		NetworkDisabled: true,
	}

	// 主机配置（资源限制）
	hostConfig := &container.HostConfig{
		Resources: container.Resources{
			Memory:     int64(config.MemoryLimitMB) * 1024 * 1024,
			NanoCPUs:   int64(config.CPUQuota * 1e9),
			MemorySwap: int64(config.MemoryLimitMB) * 1024 * 1024, // 禁用Swap
		},
		// 自动删除（可选，但在池化模式下我们手动管理）
		AutoRemove: false,
	}

	// 创建容器
	resp, err := cli.ContainerCreate(ctx, containerConfig, hostConfig, &network.NetworkingConfig{}, nil, "")
	if err != nil {
		return nil, fmt.Errorf("failed to create container: %w", err)
	}

	// 启动容器
	if err := cli.ContainerStart(ctx, resp.ID, container.StartOptions{}); err != nil {
		// 清理创建的容器
		cli.ContainerRemove(ctx, resp.ID, container.RemoveOptions{Force: true})
		return nil, fmt.Errorf("failed to start container: %w", err)
	}

	// 初始化环境（安装必要的工具）
	// 注意：Alpine默认只有sh，如果需要python/go等需要安装
	// 这里我们假设基础镜像已经包含了需要的环境，或者我们在运行时安装
	// 为了演示，我们先安装python3和go
	// 在生产环境中，应该使用预构建的包含所有工具的镜像
	execConfig := types.ExecConfig{
		Cmd: []string{"apk", "add", "--no-cache", "python3", "go", "bash"},
	}
	execIDResp, err := cli.ContainerExecCreate(ctx, resp.ID, execConfig)
	if err == nil {
		cli.ContainerExecStart(ctx, execIDResp.ID, types.ExecStartCheck{})
		// 等待安装完成...这里简化处理
		time.Sleep(5 * time.Second)
	}

	dsc := &DockerSandboxContainer{
		id:            fmt.Sprintf("docker-%s", resp.ID[:12]),
		containerID:   resp.ID,
		cli:           cli,
		createdAt:     time.Now(),
		lastUsed:      time.Now(),
		isHealthy:     true,
		memoryLimitMB: config.MemoryLimitMB,
		cpuQuota:      config.CPUQuota,
	}

	Logger.Info().
		Str("container_id", dsc.id).
		Str("docker_id", resp.ID).
		Msg("Docker sandbox container created")

	return dsc, nil
}

// ID 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) ID() string {
	return dsc.id
}

// Execute 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) Execute(ctx context.Context, language string, code string) (string, error) {
	dsc.mu.Lock()
	dsc.lastUsed = time.Now()
	atomic.AddInt64(&dsc.useCount, 1)
	dsc.mu.Unlock()

	startTime := time.Now()
	defer func() {
		execTime := time.Since(startTime)
		dsc.totalExecTime += execTime
	}()

	// 1. 将代码写入容器
	filename := "script"
	ext := ""
	cmd := []string{}

	switch strings.ToLower(language) {
	case "python":
		ext = ".py"
		cmd = []string{"python3", filename + ext}
	case "go":
		ext = ".go"
		cmd = []string{"go", "run", filename + ext}
	case "bash", "sh":
		ext = ".sh"
		cmd = []string{"/bin/bash", filename + ext}
	default:
		return "", fmt.Errorf("unsupported language: %s", language)
	}

	if err := dsc.copyToContainer(ctx, filename+ext, []byte(code)); err != nil {
		atomic.AddInt64(&dsc.errorCount, 1)
		return "", fmt.Errorf("failed to copy code to container: %w", err)
	}

	// 2. 执行命令
	execConfig := types.ExecConfig{
		Cmd:          cmd,
		AttachStdout: true,
		AttachStderr: true,
		WorkingDir:   "/workspace",
	}

	execIDResp, err := dsc.cli.ContainerExecCreate(ctx, dsc.containerID, execConfig)
	if err != nil {
		atomic.AddInt64(&dsc.errorCount, 1)
		return "", fmt.Errorf("failed to create exec: %w", err)
	}

	resp, err := dsc.cli.ContainerExecAttach(ctx, execIDResp.ID, types.ExecStartCheck{})
	if err != nil {
		atomic.AddInt64(&dsc.errorCount, 1)
		return "", fmt.Errorf("failed to attach exec: %w", err)
	}
	defer resp.Close()

	// 读取输出
	var outBuf, errBuf bytes.Buffer
	// Docker使用多路复用流，需要使用stdcopy解析
	_, err = stdcopy.StdCopy(&outBuf, &errBuf, resp.Reader)
	if err != nil {
		return "", fmt.Errorf("failed to read execution output: %w", err)
	}

	output := outBuf.String()
	if errStr := errBuf.String(); errStr != "" {
		output += "\nError:\n" + errStr
	}

	return output, nil
}

// copyToContainer 将内容复制到容器中
func (dsc *DockerSandboxContainer) copyToContainer(ctx context.Context, filename string, content []byte) error {
	// 创建tar归档
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	header := &tar.Header{
		Name: filename,
		Mode: 0644,
		Size: int64(len(content)),
	}

	if err := tw.WriteHeader(header); err != nil {
		return err
	}

	if _, err := tw.Write(content); err != nil {
		return err
	}

	if err := tw.Close(); err != nil {
		return err
	}

	// 复制到容器
	return dsc.cli.CopyToContainer(ctx, dsc.containerID, "/workspace", &buf, types.CopyToContainerOptions{})
}

// Close 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) Close() error {
	dsc.mu.Lock()
	defer dsc.mu.Unlock()

	dsc.isHealthy = false

	ctx := context.Background()
	// 强制移除容器
	if err := dsc.cli.ContainerRemove(ctx, dsc.containerID, container.RemoveOptions{Force: true}); err != nil {
		Logger.Error().Err(err).Str("container_id", dsc.id).Msg("Failed to remove docker container")
		return err
	}

	dsc.cli.Close()

	Logger.Debug().Str("container_id", dsc.id).Msg("Docker sandbox container closed")
	return nil
}

// IsHealthy 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) IsHealthy() bool {
	dsc.mu.RLock()
	defer dsc.mu.RUnlock()

	if !dsc.isHealthy {
		return false
	}

	// 检查容器是否仍在运行
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	json, err := dsc.cli.ContainerInspect(ctx, dsc.containerID)
	if err != nil {
		return false
	}

	return json.State.Running
}

// GetStats 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) GetStats() *ContainerStats {
	dsc.mu.RLock()
	defer dsc.mu.RUnlock()

	var avgExecTime time.Duration
	useCount := atomic.LoadInt64(&dsc.useCount)
	if useCount > 0 {
		avgExecTime = dsc.totalExecTime / time.Duration(useCount)
	}

	return &ContainerStats{
		ID:            dsc.id,
		CreatedAt:     dsc.createdAt,
		LastUsed:      dsc.lastUsed,
		UseCount:      int(useCount),
		TotalExecTime: dsc.totalExecTime,
		AvgExecTime:   avgExecTime,
		ErrorCount:    int(atomic.LoadInt64(&dsc.errorCount)),
		IsHealthy:     dsc.isHealthy,
		MemoryUsageMB: dsc.memoryLimitMB,
	}
}

// Reset 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) Reset() error {
	dsc.mu.Lock()
	defer dsc.mu.Unlock()

	// 重置统计信息
	atomic.StoreInt64(&dsc.useCount, 0)
	atomic.StoreInt64(&dsc.errorCount, 0)
	dsc.totalExecTime = 0
	dsc.lastUsed = time.Now()

	// 清理工作空间
	ctx := context.Background()
	execConfig := types.ExecConfig{
		Cmd: []string{"sh", "-c", "rm -rf /workspace/*"},
	}
	execIDResp, err := dsc.cli.ContainerExecCreate(ctx, dsc.containerID, execConfig)
	if err != nil {
		return err
	}

	return dsc.cli.ContainerExecStart(ctx, execIDResp.ID, types.ExecStartCheck{})
}

// GetCreatedAt 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) GetCreatedAt() time.Time {
	dsc.mu.RLock()
	defer dsc.mu.RUnlock()
	return dsc.createdAt
}

// GetLastUsed 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) GetLastUsed() time.Time {
	dsc.mu.RLock()
	defer dsc.mu.RUnlock()
	return dsc.lastUsed
}

// GetUseCount 实现 SandboxContainer 接口
func (dsc *DockerSandboxContainer) GetUseCount() int {
	return int(atomic.LoadInt64(&dsc.useCount))
}
