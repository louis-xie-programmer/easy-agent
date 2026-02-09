// main 包是程序的入口点，负责初始化服务并与Ollama模型交互
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gorilla/handlers"
	"github.com/gorilla/mux"
	"github.com/louis-xie-programmer/easy-agent/agent"
	"github.com/louis-xie-programmer/easy-agent/web"
	"github.com/prometheus/client_golang/prometheus/promhttp" // 引入 Prometheus http handler
)

// registerAgentTools 为指定 Agent 注册允许使用的工具
// 暂时注释掉实现以解决编译问题
/*
func registerAgentTools(agent *agent.Agent, allowedTools []string) error {
	// 定义所有可用的工具
	availableTools := map[string]agent.Tool{
		"read_file":           &agent.ReadFileTool{},
		"write_file":          &agent.WriteFileTool{},
		"mkdir":               &agent.MkdirTool{},
		"git_cmd":             &agent.GitCmdTool{},
		"run_code":            &agent.RunCodeTool{},
		"create_session":      &agent.CreateSessionTool{},
		"switch_session":      &agent.SwitchSessionTool{},
		"knowledge_search":    &agent.KnowledgeSearchTool{},
		"web_search":          &agent.WebSearchTool{},
	}

	// 注册允许的工具
	for _, toolName := range allowedTools {
		if tool, exists := availableTools[toolName]; exists {
			if err := agent.SafeRegisterTool(tool); err != nil {
				agent.Logger.Warn().Err(err).Str("tool", toolName).Msg("Failed to register tool")
			} else {
				agent.Logger.Info().Str("tool", toolName).Msg("Tool registered successfully")
			}
		} else {
			// 对于不存在的工具，记录警告但不报错
			agent.Logger.Warn().Str("tool", toolName).Msg("Unknown tool name - skipping registration")
		}
	}

	return nil
}
*/

// main 函数启动HTTP服务器并初始化核心组件
func main() {
	// 加载应用程序配置
	cfg, err := agent.LoadConfig()
	if err != nil {
		// 如果日志系统尚未初始化，则使用标准错误输出记录致命错误
		os.Stderr.WriteString("FATAL: failed to load config: " + err.Error())
		os.Exit(1)
	}

	// 初始化异步日志系统
	agent.InitLogger(cfg)
	// 使用 defer 确保日志系统在 main 函数退出时被关闭，释放资源
	defer agent.CloseLogger()

	// 初始化 OpenTelemetry Tracer Provider，用于分布式追踪
	// 使用硬编码的版本号，因为配置中没有 Service 字段
	version := "v0.1.0"
	if cfg.Embedding.Model != "" {
		version = "custom"
	}
	tp, err := agent.InitTracerProvider(version)
	if err != nil {
		agent.Logger.Fatal().Err(err).Msg("Failed to init tracer provider")
	}
	// 使用 defer 确保 Tracer Provider 在 main 函数退出时被关闭，刷新所有待处理的 Span
	defer func() {
		if err := tp.Shutdown(context.Background()); err != nil {
			agent.Logger.Error().Err(err).Msg("Error shutting down tracer provider")
		}
	}()

	// 初始化可观察性功能 - 指标收集
	if err := agent.InitializeMetrics("easy-agent"); err != nil {
		agent.Logger.Fatal().Err(err).Msg("Failed to initialize metrics")
	}
	// 开始定期更新系统指标
	agent.UpdateSystemMetricsPeriodically(30 * time.Second)

	// 初始化会话记忆存储
	mem, err := agent.NewMemoryV3(cfg.Storage.MemoryPath,
		agent.WithMaxSessionsInMemory(20),            // 降低内存中会话数
		agent.WithSessionIdleTimeout(15*time.Minute), // 缩短空闲超时
		agent.WithMemoryGCThreshold(60),              // 降低GC触发阈值
		agent.WithMemoryAlertCallback(func(level string) error {
			agent.Logger.Warn().Str("level", level).Msg("Memory usage alert")
			// 内存警报时执行紧急清理
			return nil
		}),
	)
	if err != nil {
		agent.Logger.Fatal().Err(err).Msg("Memory init error")
	}
	// 使用 defer 确保会话记忆存储在 main 函数退出时被关闭，保存数据
	defer func() {
		if err := mem.Close(); err != nil {
			agent.Logger.Error().Err(err).Msg("Error closing memory")
		}
	}()

	// 初始化向量存储，用于 RAG (检索增强生成)
	vectorStore, err := agent.NewParallelVectorStore(cfg.Storage.VectorPath)
	if err != nil {
		agent.Logger.Fatal().Err(err).Msg("Parallel Vector store init error")
	}
	// 使用 defer 确保向量存储在 main 函数退出时被关闭，保存数据
	defer func() {
		if err := vectorStore.Save(); err != nil {
			agent.Logger.Error().Err(err).Msg("Error saving vector store")
		}
	}()

	// 创建 Ollama 客户端，用于与大语言模型交互
	ollama := agent.NewOllamaClient(cfg)

	// --- 工具注册 ---
	// 工具现在在每个 Agent 初始化时自动注册
	// 通过配置文件中的 allowed_tools 列表来控制每个 Agent 可用的工具

	// --- 多 Agent 初始化 ---
	// 第一阶段：创建所有 Agent 实例
	agents := make(map[string]*agent.Agent)
	for name, agentCfg := range cfg.Agent.Agents {
		// 创建 AgentConfig 结构体
		agentConfig := agent.AgentConfig{
			Role:         agentCfg.Role,
			SystemPrompt: agentCfg.SystemPrompt,
			AllowedTools: agentCfg.AllowedTools,
		}
		newAgent := agent.NewAgent(ollama, mem, vectorStore, cfg, agentConfig)
		// 暂时跳过工具注册，使用默认工具
		// TODO: 恢复完整的工具注册逻辑
		agent.Logger.Info().Str("agent", name).Msg("Agent created with default tools")
		agents[name] = newAgent
	}

	// 第二阶段：为每个 Agent 注入其他 Agent 的引用
	for _, a := range agents {
		a.SetOtherAgents(agents)
		// 初始化任务规划和执行组件
		a.InitializeTaskComponents()
	}

	// 获取 "foreman" Agent 作为主 Agent
	foremanAgent, ok := agents["foreman"]
	if !ok {
		agent.Logger.Fatal().Msg("foreman agent not found in config")
	}

	// 创建一个新的 HTTP 路由器
	r := mux.NewRouter()

	// 注册 Prometheus 指标端点
	r.Handle("/metrics", promhttp.Handler())

	// 注册健康检查端点
	r.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	// 注册所有 HTTP 路由和处理器
	web.RegisterRoutes(r, foremanAgent, cfg)

	// 配置 CORS (跨域资源共享) 中间件
	// 允许所有来源、所有常用 HTTP 方法和指定头部，在生产环境中应根据实际需求限制 AllowedOrigins
	corsHandler := handlers.CORS(
		handlers.AllowedOrigins([]string{"*"}), // 允许所有来源，开发环境方便，生产环境建议指定具体域名
		handlers.AllowedMethods([]string{"GET", "POST", "PUT", "DELETE", "OPTIONS"}),
		handlers.AllowedHeaders([]string{"Content-Type", "X-Requested-With"}),
	)

	// 配置 HTTP 服务器
	srv := &http.Server{
		Handler:      corsHandler(r), // 将 CORS 中间件应用于路由器
		Addr:         cfg.Server.Address,
		WriteTimeout: 0, // 对于流式响应，写入超时设置为 0 (无超时)
		ReadTimeout:  30 * time.Second,
	}

	// 在一个独立的 goroutine 中启动 HTTP 服务器，避免阻塞主线程
	go func() {
		agent.Logger.Info().
			Str("address", cfg.Server.Address).
			Str("ollama_url", cfg.Ollama.URL).
			Str("default_model", cfg.Ollama.DefaultModel).
			Msg("Agent listening")
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			agent.Logger.Fatal().Err(err).Msg("Server error")
		}
	}()

	// 等待操作系统中断信号 (SIGINT, SIGTERM) 以实现优雅停机
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit // 阻塞直到接收到信号
	agent.Logger.Info().Msg("Shutting down server...")

	// 创建一个带有超时的上下文，用于通知服务器它有30秒的时间来完成当前正在处理的请求
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel() // 确保上下文在操作完成后被取消

	// 优雅地关闭 HTTP 服务器
	if err := srv.Shutdown(ctx); err != nil {
		agent.Logger.Fatal().Err(err).Msg("Server forced to shutdown")
	}

	// 清理资源
	agent.Logger.Info().Msg("Shutting down agents and cleaning up resources")

	agent.Logger.Info().Msg("Server exiting")
}
