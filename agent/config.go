package agent

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// AgentRoleConfig defines role-specific configuration for different agent types.
type AgentRoleConfig struct {
	MaxIterations    int           `mapstructure:"max_iterations"`
	ExecutionTimeout time.Duration `mapstructure:"execution_timeout"`
	ToolTimeout      time.Duration `mapstructure:"tool_timeout"`
	RetryAttempts    int           `mapstructure:"retry_attempts"`
	ConcurrencyLimit int           `mapstructure:"concurrency_limit"`
	MemoryLimitMB    int           `mapstructure:"memory_limit_mb"`
}

// AgentConfig defines the specific configuration for a single Agent.
type AgentConfig struct {
	Role         string   `mapstructure:"role"`
	AllowedTools []string `mapstructure:"allowed_tools"`
	SystemPrompt string   `mapstructure:"system_prompt"`
}

// SandboxConfig holds the configuration for the code execution sandbox.
type SandboxConfig struct {
	MaxConcurrency int     `mapstructure:"max_concurrency"`
	DefaultTimeout int     `mapstructure:"default_timeout"`
	MaxTimeout     int     `mapstructure:"max_timeout"`
	MemoryMB       int     `mapstructure:"memory_mb"`
	CpuQuota       float64 `mapstructure:"cpu_quota"`
}

// Config 定义了应用程序的主要配置结构
type Config struct {
	Server struct {
		Address    string `mapstructure:"address"`     // HTTP 服务器监听地址 (例如 ":8080")
		StaticPath string `mapstructure:"static_path"` // 静态文件目录路径
	} `mapstructure:"server"`

	Ollama struct {
		URL          string   `mapstructure:"url"`           // Ollama API 服务地址
		DefaultModel string   `mapstructure:"default_model"` // 默认使用的模型名称
		TimeoutSecs  int      `mapstructure:"timeout_secs"`  // API 调用超时时间（秒）
		Models       []string `mapstructure:"models"`        // 可用模型列表
	} `mapstructure:"ollama"`

	Log struct {
		Level string `mapstructure:"level"` // 日志级别 (DEBUG, INFO, WARN, ERROR)
	} `mapstructure:"log"`

	Storage struct {
		MemoryPath string `mapstructure:"memory_path"` // 内存存储路径
		VectorPath string `mapstructure:"vector_path"` // 向量存储路径
	} `mapstructure:"storage"`

	Embedding struct {
		Model   string `mapstructure:"model"`    // 嵌入模型名称
		APIPath string `mapstructure:"api_path"` // 嵌入API路径
	} `mapstructure:"embedding"`

	Agent struct {
		MaxIterations    int    `mapstructure:"max_iterations"`    // Agent 最大迭代次数
		IterationTimeout string `mapstructure:"iteration_timeout"` // 单次迭代超时时间
		Agents           map[string]struct {
			Role         string   `mapstructure:"role"`
			SystemPrompt string   `mapstructure:"system_prompt"`
			AllowedTools []string `mapstructure:"allowed_tools"`
		} `mapstructure:"agents"`
	} `mapstructure:"agent"`

	Sandbox struct {
		MaxConcurrency int     `mapstructure:"max_concurrency"` // 最大并发沙箱数
		DefaultTimeout int     `mapstructure:"default_timeout"` // 默认超时时间（秒）
		MaxTimeout     int     `mapstructure:"max_timeout"`     // 最大超时时间（秒）
		MemoryMB       int     `mapstructure:"memory_mb"`       // 每个沙箱的内存限制（MB）
		CPUQuota       float64 `mapstructure:"cpu_quota"`       // CPU 配额（0.0-1.0）
	} `mapstructure:"sandbox"`

	ToolValidation struct {
		Keywords map[string][]string `mapstructure:"keywords"` // 工具验证关键词映射
	} `mapstructure:"tool_validation"`
}

// LoadConfig loads configuration from file, environment variables, and defaults.
func LoadConfig() (Config, error) {
	var cfg Config
	viper.SetConfigName("config")
	viper.SetConfigType("yaml")
	viper.AddConfigPath(".")

	// --- Set Defaults ---
	viper.SetDefault("service.version", "v0.1.0")
	viper.SetDefault("server.address", ":8080")
	viper.SetDefault("server.static_path", "./client")
	viper.SetDefault("ollama.url", "http://localhost:11434/api/chat")
	viper.SetDefault("ollama.default_model", "qwen2.5-coder:3b")
	viper.SetDefault("ollama.timeout_secs", 600) // 增加到10分钟
	viper.SetDefault("log.level", "INFO")
	viper.SetDefault("storage.memory_path", "./memory_store")
	viper.SetDefault("storage.vector_path", "./memory_store")
	viper.SetDefault("embedding.model", "nomic-embed-text")
	viper.SetDefault("embedding.api_path", "/api/embeddings")
	viper.SetDefault("agent.max_iterations", 200)      // 从600降低到200，避免无限循环
	viper.SetDefault("agent.iteration_timeout", "30s") // 增加单次迭代超时时间
	viper.SetDefault("sandbox.max_concurrency", 5)
	viper.SetDefault("sandbox.default_timeout", 120) // 从60增加到120秒
	viper.SetDefault("sandbox.max_timeout", 600)     // 从300增加到600秒
	viper.SetDefault("sandbox.memory_mb", 256)
	viper.SetDefault("sandbox.cpu_quota", 0.5)

	// ToolValidation Defaults
	viper.SetDefault("tool_validation.keywords.read_file", []string{"file", "read", "write", "save", "open", "path", "tệp", "đọc", "ghi", "lưu", "mở", "đường dẫn", "文件", "读取", "写入", "保存", "路径", "打开"})
	viper.SetDefault("tool_validation.keywords.write_file", []string{"file", "read", "write", "save", "open", "path", "tệp", "đọc", "ghi", "lưu", "mở", "đường dẫn", "文件", "读取", "写入", "保存", "路径", "打开"})
	viper.SetDefault("tool_validation.keywords.run_code", []string{"run", "execute", "code", "script", "chạy", "thực thi", "mã", "运行", "执行", "代码", "开发", "写", "编写", "implement", "develop", "write"})
	viper.SetDefault("tool_validation.keywords.create_session", []string{"session", "conversation", "chat", "topic", "switch", "hội thoại", "chủ đề", "trò chuyện", "chuyển", "会话", "聊天", "主题", "切换"})
	viper.SetDefault("tool_validation.keywords.switch_session", []string{"session", "conversation", "chat", "topic", "switch", "hội thoại", "chủ đề", "trò chuyện", "chuyển", "会话", "聊天", "主题", "切换"})
	viper.SetDefault("tool_validation.keywords.web_search", []string{"search", "find", "what is", "how to", "who is", "tell me about", "tìm", "là gì", "hướng dẫn", "ai là", "kể cho tôi về", "搜索", "查找", "是什么", "如何", "谁是", "告诉我关于"})
	viper.SetDefault("tool_validation.keywords.knowledge_search", []string{"search", "find", "what is", "how to", "who is", "tell me about", "tìm", "là gì", "hướng dẫn", "ai là", "kể cho tôi về", "搜索", "查找", "是什么", "如何", "谁是", "告诉我关于"})
	viper.SetDefault("tool_validation.keywords.mkdir", []string{"mkdir", "make directory", "create folder", "directory", "folder", "路径", "目录", "文件夹", "创建"})
	viper.SetDefault("tool_validation.keywords.git_cmd", []string{"git", "command", "version control", "repository", "commit", "push", "pull", "clone", "branch", "git", "仓库", "提交", "推送", "拉取", "克隆", "分支"})
	viper.SetDefault("tool_validation.keywords.update_knowledge_base", []string{"knowledge", "base", "store", "save", "record", "document", "archive", "记录", "保存", "知识库", "归档"})
	viper.SetDefault("tool_validation.keywords.request_user_feedback", []string{"feedback", "user", "choice", "option", "decision", "input", "opinion", "反馈", "用户", "选择", "选项", "决策", "意见"})

	viper.AutomaticEnv()
	viper.SetEnvPrefix("EASYAGENT")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))

	if err := viper.ReadInConfig(); err != nil {
		if _, ok := err.(viper.ConfigFileNotFoundError); ok {
			log.Println("[WARN] Config file not found, using defaults and environment variables.")
		} else {
			return cfg, fmt.Errorf("failed to read config file: %w", err)
		}
	}

	if err := viper.Unmarshal(&cfg); err != nil {
		return cfg, fmt.Errorf("failed to unmarshal config: %w", err)
	}

	return cfg, nil
}

// GetDefaultRoleConfig returns the default configuration for a given agent role.
func GetDefaultRoleConfig(role string) AgentRoleConfig {
	roleConfigs := map[string]AgentRoleConfig{
		"foreman": {
			MaxIterations:    100,
			ExecutionTimeout: 5 * time.Minute,
			ToolTimeout:      30 * time.Second,
			RetryAttempts:    3,
			ConcurrencyLimit: 5,
			MemoryLimitMB:    512,
		},
		"coder_general": {
			MaxIterations:    50,
			ExecutionTimeout: 15 * time.Minute,
			ToolTimeout:      5 * time.Minute,
			RetryAttempts:    2,
			ConcurrencyLimit: 3,
			MemoryLimitMB:    1024,
		},
		"coder_go": {
			MaxIterations:    50,
			ExecutionTimeout: 15 * time.Minute,
			ToolTimeout:      5 * time.Minute,
			RetryAttempts:    2,
			ConcurrencyLimit: 3,
			MemoryLimitMB:    1024,
		},
		"coder_python": {
			MaxIterations:    50,
			ExecutionTimeout: 15 * time.Minute,
			ToolTimeout:      5 * time.Minute,
			RetryAttempts:    2,
			ConcurrencyLimit: 3,
			MemoryLimitMB:    1024,
		},
		"researcher": {
			MaxIterations:    30,
			ExecutionTimeout: 10 * time.Minute,
			ToolTimeout:      2 * time.Minute,
			RetryAttempts:    3,
			ConcurrencyLimit: 5,
			MemoryLimitMB:    256,
		},
		"architect": {
			MaxIterations:    40,
			ExecutionTimeout: 12 * time.Minute,
			ToolTimeout:      3 * time.Minute,
			RetryAttempts:    2,
			ConcurrencyLimit: 2,
			MemoryLimitMB:    512,
		},
		"reviewer": {
			MaxIterations:    25,
			ExecutionTimeout: 8 * time.Minute,
			ToolTimeout:      2 * time.Minute,
			RetryAttempts:    1,
			ConcurrencyLimit: 2,
			MemoryLimitMB:    256,
		},
		"requirement_analyst": {
			MaxIterations:    35,
			ExecutionTimeout: 10 * time.Minute,
			ToolTimeout:      2 * time.Minute,
			RetryAttempts:    2,
			ConcurrencyLimit: 3,
			MemoryLimitMB:    256,
		},
		"tester": {
			MaxIterations:    45,
			ExecutionTimeout: 12 * time.Minute,
			ToolTimeout:      4 * time.Minute,
			RetryAttempts:    2,
			ConcurrencyLimit: 4,
			MemoryLimitMB:    512,
		},
	}

	if config, exists := roleConfigs[role]; exists {
		return config
	}

	// Return conservative defaults for unknown roles
	return AgentRoleConfig{
		MaxIterations:    30,
		ExecutionTimeout: 5 * time.Minute,
		ToolTimeout:      1 * time.Minute,
		RetryAttempts:    1,
		ConcurrencyLimit: 2,
		MemoryLimitMB:    256,
	}
}

// GetRoleConfig returns the configuration for a specific agent role.
// It combines default values with any role-specific overrides from the config.
func (cfg *Config) GetRoleConfig(role string) AgentRoleConfig {
	defaultConfig := GetDefaultRoleConfig(role)

	// Check if there are role-specific overrides in the configuration
	if agentCfg, exists := cfg.Agent.Agents[role]; exists {
		// Here we could merge with agent-specific config if needed
		// For now, we use the defaults but this allows for future extension
		_ = agentCfg
	}

	return defaultConfig
}

// ValidateRoleConfig validates the configuration for a given role.
func (cfg *Config) ValidateRoleConfig(role string) error {
	roleConfig := cfg.GetRoleConfig(role)

	if roleConfig.MaxIterations <= 0 {
		return fmt.Errorf("invalid max_iterations for role %s: must be positive", role)
	}

	if roleConfig.ExecutionTimeout <= 0 {
		return fmt.Errorf("invalid execution_timeout for role %s: must be positive", role)
	}

	if roleConfig.ToolTimeout <= 0 {
		return fmt.Errorf("invalid tool_timeout for role %s: must be positive", role)
	}

	if roleConfig.RetryAttempts < 0 {
		return fmt.Errorf("invalid retry_attempts for role %s: cannot be negative", role)
	}

	if roleConfig.ConcurrencyLimit <= 0 {
		return fmt.Errorf("invalid concurrency_limit for role %s: must be positive", role)
	}

	if roleConfig.MemoryLimitMB <= 0 {
		return fmt.Errorf("invalid memory_limit_mb for role %s: must be positive", role)
	}

	return nil
}

// ConfigWithDefaults represents configuration with all default values applied.
type ConfigWithDefaults struct {
	Config
	RoleConfigs map[string]AgentRoleConfig
}

// NewConfigWithDefaults creates a new configuration with all defaults applied.
func NewConfigWithDefaults(cfg Config) *ConfigWithDefaults {
	roleConfigs := make(map[string]AgentRoleConfig)

	// Pre-populate all role configurations
	for roleName := range cfg.Agent.Agents {
		roleConfigs[roleName] = cfg.GetRoleConfig(roleName)
	}

	return &ConfigWithDefaults{
		Config:      cfg,
		RoleConfigs: roleConfigs,
	}
}

// GetRoleConfigSafe returns the role configuration with validation.
func (cwd *ConfigWithDefaults) GetRoleConfigSafe(role string) (AgentRoleConfig, error) {
	config, exists := cwd.RoleConfigs[role]
	if !exists {
		// Fallback to dynamic generation
		config = cwd.Config.GetRoleConfig(role)
		cwd.RoleConfigs[role] = config
	}

	if err := cwd.Config.ValidateRoleConfig(role); err != nil {
		return AgentRoleConfig{}, fmt.Errorf("invalid configuration for role %s: %w", role, err)
	}

	return config, nil
}
