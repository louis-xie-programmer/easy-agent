package agent

import (
	"fmt"
	"path/filepath"
	"strings"
)

// validatePath 验证文件路径的安全性，防止路径遍历攻击
// 它确保路径在 baseDir 目录下
func validatePath(baseDir, path string) error {
	// 清理路径，解决路径中的 . 和 .. 等相对路径符号
	cleanPath := filepath.Clean(path)

	// 检查清理后的路径是否包含路径遍历元素
	if strings.Contains(cleanPath, "..") {
		return fmt.Errorf("路径遍历检测: 路径包含 '..' 元素")
	}

	// 获取基础目录的绝对路径
	absBaseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return fmt.Errorf("无法获取基础目录的绝对路径: %v", err)
	}

	// 获取目标路径的绝对路径
	var absTarget string
	if filepath.IsAbs(cleanPath) {
		absTarget = cleanPath
	} else {
		absTarget = filepath.Join(absBaseDir, cleanPath)
	}

	// 确保目标路径在基础目录下
	// 使用 Rel 计算相对路径，如果以 .. 开头则说明在基础目录之外
	rel, err := filepath.Rel(absBaseDir, absTarget)
	if err != nil {
		return fmt.Errorf("无法计算相对路径: %v", err)
	}

	if strings.HasPrefix(rel, "..") {
		return fmt.Errorf("路径超出允许的基目录: %s", cleanPath)
	}

	return nil
}

// validateSafeWritePath 验证写操作的路径安全性
// 强制路径必须在 programe/ 或 sandboxes/ 目录下
func validateSafeWritePath(baseDir, path string) error {
	// 首先进行基本的路径遍历检查
	if err := validatePath(baseDir, path); err != nil {
		return err
	}

	// 获取相对路径（相对于项目根目录）
	// 假设 baseDir 是项目根目录 "."
	cleanPath := filepath.Clean(path)

	// 规范化路径分隔符以进行检查
	normalizedPath := filepath.ToSlash(cleanPath)

	// 检查是否在允许的目录中
	// 允许的目录前缀
	allowedPrefixes := []string{
		"programe/",
		"sandboxes/",
		"programe\\",  // Windows 兼容
		"sandboxes\\", // Windows 兼容
	}

	isAllowed := false
	for _, prefix := range allowedPrefixes {
		if strings.HasPrefix(normalizedPath, prefix) || normalizedPath == strings.TrimSuffix(prefix, "/") || normalizedPath == strings.TrimSuffix(prefix, "\\") {
			isAllowed = true
			break
		}
	}

	if !isAllowed {
		return fmt.Errorf("写操作受限: 只能在 'programe/' 或 'sandboxes/' 目录下创建或修改文件。当前路径: %s", path)
	}

	return nil
}

// validateFilePath 验证文件路径，确保它是安全的文件路径 (旧版兼容)
func validateFilePath(path string) error {
	return validatePath(".", path)
}

// validateGitCommand 验证 Git 命令的安全性
func validateGitCommand(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("Git 命令不能为空")
	}

	// 定义允许的 Git 命令白名单
	allowedCommands := map[string]bool{
		"status":    true,
		"log":       true,
		"diff":      true,
		"show":      true,
		"branch":    true,
		"tag":       true,
		"remote":    true,
		"config":    true, // 注意：config 可能需要限制，但在项目局部配置中通常是必要的
		"describe":  true,
		"rev-parse": true,
		"ls-files":  true,
		"add":       true,
		"commit":    true,
		"push":      true,
		"pull":      true,
		"clone":     true,
		"init":      true,
		"checkout":  true,
		"merge":     true,
	}

	command := args[0]
	if !allowedCommands[command] {
		return fmt.Errorf("命令 '%s' 不在允许的 Git 命令白名单中", command)
	}

	// 检查参数中是否包含潜在的恶意字符
	for _, arg := range args {
		if strings.Contains(arg, ";") || strings.Contains(arg, "&") ||
			strings.Contains(arg, "|") || strings.Contains(arg, "`") ||
			strings.Contains(arg, "$(") {
			return fmt.Errorf("参数 '%s' 包含不允许的字符或格式", arg)
		}
	}

	return nil
}
