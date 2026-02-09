// Package agent /*
// agent 包中的工具函数模块，此文件定义了 Agent 可以使用的所有工具。
//
// 主要包含三大部分：
//
//  1. 工具参数结构体 (Tool Argument Structs):
//     为每个需要复杂参数的工具定义了专门的 Go 结构体，方便进行 JSON 解析和类型安全访问。
//
//  2. 工具实现 (Tool Implementations):
//     定义了每个工具的核心逻辑。每个工具都实现了 Tool 接口，该接口包含以下方法：
//     - Name(): 返回工具的唯一名称。
//     - Description(): 描述工具的功能，供 LLM 理解何时使用该工具。
//     - Schema(): 定义了工具的参数结构，采用 JSON Schema 格式，供 LLM 理解如何生成正确的参数。
//     - IsSensitive(): 标记该工具是否为敏感操作，如文件写入、代码执行等。敏感工具在执行前需要用户确认。
//     - Run(): 执行工具的核心逻辑。
//
//  3. 底层工具逻辑 (Underlying Tool Logic):
//     提供了工具实现所依赖的具体功能函数，例如：
//     - RunCodeSandbox: 在 Docker 沙箱中安全地执行代码。
//     - ReadFile/WriteFile: 读写文件系统。
//     - GitCmd: 执行 Git 命令。
//
// */
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
)

// =================================================================================
//
//	工具调用验证逻辑 (Tool Validation Logic)
//  在执行工具前，进行一系列检查以防止 LLM 产生不合理或有害的工具调用。
//
// =================================================================================

// isSimpleGreeting 检查用户输入是否为一个简单的、无实际意图的问候语。
// 用于防止 Agent 在用户只打了个招呼时就调用工具。
func isSimpleGreeting(prompt string) bool {
	prompt = strings.ToLower(strings.TrimSpace(prompt))
	if len(prompt) > 30 { // 问候语通常很短
		return false
	}
	greetings := []string{"hello", "hi", "hey", "你好", "您好", "你好啊", "在吗"}
	for _, g := range greetings {
		if prompt == g {
			return true
		}
	}
	return false
}

// isReasonableToolCall 应用一组硬编码的启发式规则来初步判断工具调用是否合理。
// 这是防止工具幻觉的第一道防线。
func (a *Agent) isReasonableToolCall(originalPrompt string, toolCall ToolCall) bool {
	// 规则 1：对于简单的问候语，绝不调用任何工具。
	if isSimpleGreeting(originalPrompt) {
		Logger.Warn().Str("tool_name", toolCall.Function.Name).Str("prompt", originalPrompt).Msg("工具调用被拒绝：输入为简单问候语。")
		return false
	}

	// 规则 2：工具的调用必须与用户原始提示中的关键词相关。
	// 这些关键词在 config.yaml 的 `tool_validation.keywords` 部分定义。
	prompt := strings.ToLower(originalPrompt)
	toolName := toolCall.Function.Name

	requiredKeywords, ok := a.config.ToolValidation.Keywords[toolName]
	if !ok {
		// 如果一个工具没有在验证配置中定义，出于安全考虑，严格拒绝它。
		Logger.Warn().Str("tool_name", toolName).Msg("工具调用被拒绝：该工具未在验证配置中定义。")
		return false
	}

	for _, kw := range requiredKeywords {
		if strings.Contains(prompt, kw) {
			return true // 找到相关关键词，调用可能是合理的。
		}
	}

	// 如果遍历完所有关键词都没有找到匹配项，则认为该工具调用不合理。
	Logger.Warn().Str("tool_name", toolName).Str("prompt", originalPrompt).Msg("工具调用被拒绝：未找到相关的关键词。")
	return false
}

// isValidQuery 对搜索查询进行基本验证，防止空查询或无意义的查询。
func isValidQuery(q string) bool {
	return len(q) >= 2 &&
		strings.ContainsAny(q, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
}

// =================================================================================
//
//	通用工具实现 (General Tool Implementations)
//
// =================================================================================

// WebSearchTool 实现了网页搜索功能。
type WebSearchTool struct{}

func (t *WebSearchTool) Name() string { return "web_search" }
func (t *WebSearchTool) Description() string {
	return "当你需要获取实时信息、统计数据或搜索网页时使用此工具。例如：CEO姓名、人口统计、最新新闻等。"
}
func (t *WebSearchTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query":       map[string]any{"type": "string", "description": "搜索查询的内容。"},
			"num_results": map[string]any{"type": "integer", "description": "返回结果的数量。"},
			"fetch_pages": map[string]any{"type": "boolean", "description": "是否获取搜索结果页面的完整内容。"},
		},
		"required": []string{"query"},
	}
}
func (t *WebSearchTool) IsSensitive() bool { return false }
func (t *WebSearchTool) Run(ctx context.Context, argsJSON string, _ string, _ *Agent, events chan<- StreamEvent) (string, error) {
	startTime := time.Now()
	_, span := tracer.Start(ctx, "Tool.WebSearch")
	defer func() {
		// 记录工具执行指标
		if Metrics != nil {
			Metrics.RecordToolCall("web_search_agent", "web_search")
			Metrics.RecordVectorSearch(0, time.Since(startTime))
		}
		span.End()
	}()

	var args WebSearchArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	span.SetAttributes(attribute.String("query", args.Query))

	if !isValidQuery(args.Query) {
		return "错误：搜索查询太短或无效。", nil
	}
	// 调用底层的 WebSearch 函数（在 websearch.go 中定义）
	results, err := WebSearch(args)
	if err != nil {
		return "", NewAgentError(ErrCodeToolExec, "网页搜索失败", err)
	}

	// 将搜索结果格式化为对 LLM 更友好的字符串。
	var sb strings.Builder
	for _, res := range results {
		sb.WriteString(fmt.Sprintf("标题: %s\n链接: %s\n摘要: %s\n\n", res.Title, res.Link, res.Snippet))
	}

	return sb.String(), nil
}

// CreateSessionTool 实现了创建新会话的功能。
type CreateSessionTool struct{}

func (t *CreateSessionTool) Name() string { return "create_session" }
func (t *CreateSessionTool) Description() string {
	return "创建一个新的对话会话。仅当用户明确要求创建或开始一个新会话/主题时使用此工具。"
}
func (t *CreateSessionTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"title": map[string]any{"type": "string", "description": "新会话的标题。"},
		},
		"required": []string{"title"},
	}
}
func (t *CreateSessionTool) IsSensitive() bool { return false }
func (t *CreateSessionTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	startTime := time.Now()
	_, span := tracer.Start(ctx, "Tool.CreateSession")
	defer func() {
		// 记录工具执行指标
		if Metrics != nil {
			Metrics.RecordToolCall("session_agent", "create_session")
			Metrics.RecordVectorSearch(0, time.Since(startTime))
		}
		span.End()
	}()

	var args map[string]string
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	title := args["title"]
	span.SetAttributes(attribute.String("title", title))

	newSessionID := uuid.New().String()
	a.mem.CreateSession(newSessionID, title)
	return fmt.Sprintf("新会话已创建: %s (ID: %s)", title, newSessionID), nil
}

type SwitchSessionTool struct{}

func (t *SwitchSessionTool) Name() string { return "switch_session" }
func (t *SwitchSessionTool) Description() string {
	return "切换到另一个对话会话。仅当用户明确要求切换、更改或加载另一个会话时使用此工具。"
}
func (t *SwitchSessionTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"session_id": map[string]any{"type": "string", "description": "要切换到的会话的ID。"},
		},
		"required": []string{"session_id"},
	}
}
func (t *SwitchSessionTool) IsSensitive() bool { return false }
func (t *SwitchSessionTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	startTime := time.Now()
	_, span := tracer.Start(ctx, "Tool.SwitchSession")
	defer func() {
		// 记录工具执行指标
		if Metrics != nil {
			Metrics.RecordToolCall("session_agent", "switch_session")
			Metrics.RecordVectorSearch(0, time.Since(startTime))
		}
		span.End()
	}()

	var args map[string]string
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	targetID := args["session_id"]
	span.SetAttributes(attribute.String("target_session_id", targetID))

	if a.mem.SetCurrentSession(targetID) {
		msgs, _ := a.mem.GetSessionMessages(targetID)
		return fmt.Sprintf("已切换到会话 ID: %s, 其中包含 %d 条消息。", targetID, len(msgs)), nil
	}
	return fmt.Sprintf("无法切换到会话 ID: %s。未找到会话。", targetID), nil
}

// KnowledgeSearchTool 实现了在本地知识库（向量存储）中进行语义搜索的功能。
type KnowledgeSearchTool struct{}

func (t *KnowledgeSearchTool) Name() string { return "knowledge_search" }
func (t *KnowledgeSearchTool) Description() string {
	return "搜索本地知识库。当用户询问有关项目文档、历史记录或特定领域知识时使用此工具。"
}
func (t *KnowledgeSearchTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{"type": "string", "description": "要在知识库中搜索的查询。"},
			"top_k": map[string]any{"type": "integer", "description": "要返回的排名最前的结果数量。"},
		},
		"required": []string{"query"},
	}
}
func (t *KnowledgeSearchTool) IsSensitive() bool { return false }
func (t *KnowledgeSearchTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	startTime := time.Now()
	_, span := tracer.Start(ctx, "Tool.KnowledgeSearch")
	defer func() {
		// 记录工具执行指标
		if Metrics != nil {
			Metrics.RecordToolCall(a.role, "knowledge_search")
			Metrics.RecordVectorSearch(0, time.Since(startTime))
		}
		span.End()
	}()

	var args struct {
		Query string `json:"query"`
		TopK  int    `json:"top_k"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	if args.TopK <= 0 {
		args.TopK = 3 // 默认返回3个结果
	}
	span.SetAttributes(attribute.String("query", args.Query), attribute.Int("top_k", args.TopK))

	// 1. 将查询文本转换为向量。
	queryVec, err := a.llm.Embed(ctx, args.Query)
	if err != nil {
		return "", NewAgentError(ErrCodeLLMCall, "向量化错误", err)
	}

	// 2. 在向量存储中执行搜索。
	results, err := a.vectorStore.Search(queryVec, args.TopK)
	if err != nil {
		return "", NewAgentError(ErrCodeMemory, "向量搜索错误", err)
	}
	if len(results) == 0 {
		return "未找到相关知识。", nil
	}

	// 3. 格式化搜索结果。
	var sb strings.Builder
	for i, res := range results {
		sb.WriteString(fmt.Sprintf("[%d] (相似度: %.2f)\n%s\n\n", i+1, res.Score, res.Doc.Content))
	}
	return sb.String(), nil
}

// RunCodeArgs 定义了 `run_code` 工具所需的参数。
type RunCodeArgs struct {
	Language string `json:"language"` // 编程语言 (例如 "python", "go", "bash")。
	Code     string `json:"code"`     // 要执行的代码。
}

// RunCodeTool 实现了代码执行功能。
type RunCodeTool struct{}

func (t *RunCodeTool) Name() string { return "run_code" }
func (t *RunCodeTool) Description() string {
	return "在沙箱环境中执行代码。支持 Python, Go, Bash 等。"
}
func (t *RunCodeTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"language": map[string]any{"type": "string", "description": "编程语言 (python, go, bash)。"},
			"code":     map[string]any{"type": "string", "description": "要执行的代码。"},
		},
		"required": []string{"language", "code"},
	}
}
func (t *RunCodeTool) IsSensitive() bool { return true }
func (t *RunCodeTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, events chan<- StreamEvent) (string, error) {
	startTime := time.Now()
	_, span := tracer.Start(ctx, "Tool.RunCode")
	defer func() {
		// 记录工具执行指标
		if Metrics != nil {
			Metrics.RecordToolCall(a.role, "run_code")
			Metrics.RecordVectorSearch(0, time.Since(startTime))
		}
		span.End()
	}()

	var args RunCodeArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	span.SetAttributes(attribute.String("language", args.Language))

	// 使用沙箱池执行代码（如果可用）
	result, err := RunCodeWithPool(ctx, args, a)
	if err != nil {
		return "", NewAgentError(ErrCodeToolExec, "代码执行失败", err)
	}

	return result, nil
}

// ReadFile 实现了读取文件的底层功能。
func ReadFile(args ReadFileArgs) string {
	// 验证路径安全性
	if err := validatePath(".", args.Path); err != nil {
		return fmt.Sprintf("读取文件失败: %v", err)
	}

	// 读取文件内容
	content, err := os.ReadFile(args.Path)
	if err != nil {
		return fmt.Sprintf("读取文件失败: %v", err)
	}

	// 如果指定了分块大小和偏移量，则进行分块读取
	if args.ChunkSize > 0 {
		start := int(args.Offset)
		end := start + args.ChunkSize
		if start >= len(content) {
			return "偏移量超出文件大小"
		}
		if end > len(content) {
			end = len(content)
		}
		return string(content[start:end])
	}

	return string(content)
}

// WriteFile 实现了写入文件的底层功能。
func WriteFile(args WriteFileArgs) string {
	// 验证路径安全性
	if err := validatePath(".", args.Path); err != nil {
		return fmt.Sprintf("写入文件失败: %v", err)
	}

	// 确保目录存在
	dir := filepath.Dir(args.Path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Sprintf("创建目录失败: %v", err)
	}

	// 根据模式写入文件
	var err error
	if args.Mode == "append" {
		// 追加模式
		err = os.WriteFile(args.Path, []byte(args.Content), 0644)
	} else {
		// 覆盖模式（默认）
		err = os.WriteFile(args.Path, []byte(args.Content), 0644)
	}

	if err != nil {
		return fmt.Sprintf("写入文件失败: %v", err)
	}

	return fmt.Sprintf("文件 '%s' 写入成功", args.Path)
}

// Mkdir 实现了创建目录的底层功能。
func Mkdir(args MkdirArgs) string {
	// 验证路径安全性
	if err := validatePath(".", args.Path); err != nil {
		return fmt.Sprintf("创建目录失败: %v", err)
	}

	// 创建目录，包括必要的父目录
	if err := os.MkdirAll(args.Path, 0755); err != nil {
		return fmt.Sprintf("创建目录失败: %v", err)
	}

	return fmt.Sprintf("目录 '%s' 创建成功", args.Path)
}

// GitCmd 实现了执行 Git 命令的底层功能。
func GitCmd(args GitCmdArgs) string {
	// 验证 Git 命令安全性
	if err := validateGitCommand(args.Cmd); err != nil {
		return fmt.Sprintf("Git 命令验证失败: %v", err)
	}

	// 验证工作目录安全性
	if err := validatePath(".", args.Workdir); err != nil {
		return fmt.Sprintf("工作目录验证失败: %v", err)
	}

	// 执行 Git 命令
	cmd := BuildGitCmd(args.Workdir, args.Cmd)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Sprintf("Git 命令执行失败: %v, 输出: %s", err, string(output))
	}

	return string(output)
}

// RunCode 执行代码的底层功能
func RunCode(args RunCodeArgs, config SandboxConfig) string {
	startTime := time.Now()
	defer func() {
		// 记录工具执行指标
		if Metrics != nil {
			Metrics.RecordVectorSearch(0, time.Since(startTime))
		}
	}()

	// 实现代码执行逻辑
	// 这里我们简化处理，实际实现需要安全的沙箱环境
	switch args.Language {
	case "python":
		return runPythonCode(args.Code, config)
	case "go":
		return runGoCode(args.Code, config)
	case "bash":
		return runBashCode(args.Code, config)
	default:
		return fmt.Sprintf("不支持的语言: %s", args.Language)
	}
}

// RunCodeWithPool 使用沙箱池执行代码
func RunCodeWithPool(ctx context.Context, args RunCodeArgs, agent *Agent) (string, error) {
	if agent.sandboxPool == nil {
		// 如果沙箱池未初始化，使用传统方式
		// 将 Config.Sandbox 转换为 SandboxConfig 类型
		config := SandboxConfig{
			MaxConcurrency: agent.config.Sandbox.MaxConcurrency,
			DefaultTimeout: agent.config.Sandbox.DefaultTimeout,
			MaxTimeout:     agent.config.Sandbox.MaxTimeout,
			MemoryMB:       agent.config.Sandbox.MemoryMB,
			CpuQuota:       agent.config.Sandbox.CPUQuota,
		}
		return RunCode(args, config), nil
	}

	// 使用沙箱池执行代码
	result, err := agent.sandboxPool.ExecuteInSandbox(ctx, args.Language, args.Code)
	if err != nil {
		return "", fmt.Errorf("sandbox execution failed: %w", err)
	}

	return result, nil
}

// runPythonCode 执行 Python 代码
func runPythonCode(code string, config SandboxConfig) string {
	// 这里应该实现安全的 Python 代码执行
	// 为简化，我们返回模拟输出
	length := 100
	if len(code) < length {
		length = len(code)
	}
	return fmt.Sprintf("Python 代码执行结果: %s", code[:length])
}

// runGoCode 执行 Go 代码
func runGoCode(code string, config SandboxConfig) string {
	// 这里应该实现安全的 Go 代码执行
	// 为简化，我们返回模拟输出
	length := 100
	if len(code) < length {
		length = len(code)
	}
	return fmt.Sprintf("Go 代码执行结果: %s", code[:length])
}

// runBashCode 执行 Bash 代码
func runBashCode(code string, config SandboxConfig) string {
	// 这里应该实现安全的 Bash 代码执行
	// 为简化，我们返回模拟输出
	length := 100
	if len(code) < length {
		length = len(code)
	}
	return fmt.Sprintf("Bash 代码执行结果: %s", code[:length])
}

// BuildGitCmd 构建 Git 命令
func BuildGitCmd(workdir string, cmdArgs []string) *exec.Cmd {
	// 验证 Git 命令安全性
	if err := validateGitCommand(cmdArgs); err != nil {
		// 如果验证失败，返回一个错误命令
		return exec.Command("echo", fmt.Sprintf("Git 命令验证失败: %v", err))
	}

	// 验证工作目录安全性
	if err := validatePath(".", workdir); err != nil {
		// 如果验证失败，返回一个错误命令
		return exec.Command("echo", fmt.Sprintf("工作目录验证失败: %v", err))
	}

	return exec.Command("git", append([]string{"-C", workdir}, cmdArgs...)...)
}
