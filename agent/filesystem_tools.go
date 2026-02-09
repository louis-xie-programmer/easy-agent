// Package agent provides the core functionality for AI agents.
package agent

import (
	"context"
	"encoding/json"
	"go.opentelemetry.io/otel/attribute"
)

// =================================================================================
//
//	文件系统和 Git 工具参数结构体 (Filesystem & Git Tool Argument Structs)
//
// =================================================================================

// ReadFileArgs 定义了 `read_file` 工具所需的参数。
type ReadFileArgs struct {
	Path      string `json:"path"`                 // 要读取的文件的路径。
	ChunkSize int    `json:"chunk_size,omitempty"` // （可选）指定一次读取的块大小（字节）。
	Offset    int64  `json:"offset,omitempty"`     // （可选）指定从文件的哪个位置开始读取。
}

// WriteFileArgs 定义了 `write_file` 工具所需的参数。
type WriteFileArgs struct {
	Path    string `json:"path"`           // 要写入的文件的路径。
	Content string `json:"content"`        // 要写入文件的字符串内容。
	Mode    string `json:"mode,omitempty"` // 写入模式 ('overwrite' 或 'append')。默认为 'overwrite'。
}

// GitCmdArgs 定义了 `git_cmd` 工具所需的参数。
type GitCmdArgs struct {
	Workdir string   `json:"workdir"` // git 命令的工作目录。
	Cmd     []string `json:"cmd"`     // git 命令及其参数的数组 (例如, ["log", "-n", "1"])。
}

// MkdirArgs 定义了 `mkdir` 工具所需的参数。
type MkdirArgs struct {
	Path string `json:"path"` // 要创建的目录路径。
}

// =================================================================================
//
//	文件系统和 Git 工具实现 (Filesystem & Git Tool Implementations)
//
// =================================================================================

// ReadFileTool 实现了读取文件内容的功能。
type ReadFileTool struct{}

func (t *ReadFileTool) Name() string { return "read_file" }
func (t *ReadFileTool) Description() string {
	return "读取文件的内容。当用户要求查看、打开或读取特定文件时使用此工具。"
}
func (t *ReadFileTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "description": "文件的路径。"},
		},
		"required": []string{"path"},
	}
}
func (t *ReadFileTool) IsSensitive() bool { return false }
func (t *ReadFileTool) Run(ctx context.Context, argsJSON string, _ string, _ *Agent, _ chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.ReadFile")
	defer span.End()

	var args ReadFileArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	span.SetAttributes(attribute.String("path", args.Path))

	// 使用安全的路径验证
	// 使用项目根目录作为基础目录
	projectRoot := "." // 可以根据实际情况调整
	if err := validatePath(projectRoot, args.Path); err != nil {
		return "", NewAgentError(ErrCodeValidation, "路径验证失败", err)
	}

	// 调用底层的 ReadFile 函数。
	return ReadFile(args), nil
}

// WriteFileTool 实现了向文件写入内容的功能。
type WriteFileTool struct{}

func (t *WriteFileTool) Name() string { return "write_file" }
func (t *WriteFileTool) Description() string {
	return "将内容写入文件。仅当用户明确要求保存、写入或创建文件时使用此工具。"
}
func (t *WriteFileTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":    map[string]any{"type": "string", "description": "文件的路径。"},
			"content": map[string]any{"type": "string", "description": "要写入的内容。"},
			"mode":    map[string]any{"type": "string", "description": "写入模式: 'overwrite' (覆盖) 或 'append' (追加)。"},
		},
		"required": []string{"path", "content"},
	}
}
func (t *WriteFileTool) IsSensitive() bool { return true } // 这是一个敏感操作。
func (t *WriteFileTool) Run(ctx context.Context, argsJSON string, _ string, _ *Agent, _ chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.WriteFile")
	defer span.End()

	var args WriteFileArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	span.SetAttributes(attribute.String("path", args.Path), attribute.String("mode", args.Mode))

	// 使用更严格的安全路径验证
	// 使用项目根目录作为基础目录
	projectRoot := "." // 可以根据实际情况调整
	if err := validateSafeWritePath(projectRoot, args.Path); err != nil {
		return "", NewAgentError(ErrCodeValidation, "路径验证失败", err)
	}

	// 调用底层的 WriteFile 函数。
	return WriteFile(args), nil
}

// MkdirTool 实现了创建目录的功能。
type MkdirTool struct{}

func (t *MkdirTool) Name() string { return "mkdir" }
func (t *MkdirTool) Description() string {
	return "创建一个新目录。当需要创建目录结构时使用此工具。"
}
func (t *MkdirTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{"type": "string", "description": "要创建的目录路径。"},
		},
		"required": []string{"path"},
	}
}
func (t *MkdirTool) IsSensitive() bool { return true } // 这是一个敏感操作，因为它修改文件系统。
func (t *MkdirTool) Run(ctx context.Context, argsJSON string, _ string, _ *Agent, _ chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.Mkdir")
	defer span.End()

	var args MkdirArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	span.SetAttributes(attribute.String("path", args.Path))

	// 使用更严格的安全路径验证
	// 使用项目根目录作为基础目录
	projectRoot := "." // 可以根据实际情况调整
	if err := validateSafeWritePath(projectRoot, args.Path); err != nil {
		return "", NewAgentError(ErrCodeValidation, "路径验证失败", err)
	}

	// 调用底层的 Mkdir 函数。
	return Mkdir(args), nil
}

// GitCmdTool 实现了执行 Git 命令的功能。
type GitCmdTool struct{}

func (t *GitCmdTool) Name() string { return "git_cmd" }
func (t *GitCmdTool) Description() string {
	return "在工作目录中执行一个 git 命令。只允许执行安全的、只读的命令。"
}
func (t *GitCmdTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"workdir": map[string]any{"type": "string", "description": "git 命令的工作目录。"},
			"cmd":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required": []string{"workdir", "cmd"},
	}
}
func (t *GitCmdTool) IsSensitive() bool { return false } // 通常是安全的，因为有白名单限制。
func (t *GitCmdTool) Run(ctx context.Context, argsJSON string, _ string, a *Agent, _ chan<- StreamEvent) (string, error) {
	_, span := tracer.Start(ctx, "Tool.GitCmd")
	defer span.End()

	var args GitCmdArgs
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", NewAgentError(ErrCodeValidation, "无效的参数", err)
	}
	span.SetAttributes(attribute.String("workdir", args.Workdir), attribute.StringSlice("cmd", args.Cmd))

	// 验证 Git 命令的安全性
	if err := validateGitCommand(args.Cmd); err != nil {
		return "", NewAgentError(ErrCodeValidation, "Git 命令验证失败", err)
	}

	// 验证工作目录的安全性
	if err := validatePath(".", args.Workdir); err != nil {
		return "", NewAgentError(ErrCodeValidation, "工作目录验证失败", err)
	}

	// 调用底层的 GitCmd 函数。
	return GitCmd(args), nil
}
