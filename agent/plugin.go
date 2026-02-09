// Package agent provides the core functionality for AI agents.
package agent

import (
	"context"
	"fmt"
)

// Plugin 接口定义了 Agent 插件的契约。
// 任何实现此接口的结构体都可以作为 Agent 系统的插件。
type Plugin interface {
	// Name 返回插件的唯一名称。
	Name() string
	// Version 返回插件的版本。
	Version() string
	// Initialize 在插件加载时被调用，用于执行任何必要的设置或资源初始化。
	// config 参数可以用于传递插件特定的配置。
	Initialize(ctx context.Context, config map[string]interface{}) error
	// RegisterTools 允许插件向 Agent 的 ToolRegistry 注册其提供的工具。
	RegisterTools(registry *ToolRegistry) error
	// Shutdown 在插件卸载时被调用，用于执行任何必要的清理或资源释放。
	Shutdown(ctx context.Context) error
}

// PluginManager 负责管理 Agent 系统中的所有插件。
type PluginManager struct {
	plugins map[string]Plugin // 存储已加载的插件，键为插件名称
	// config  Config            // 应用程序的整体配置，可能需要传递给插件
}

// NewPluginManager 创建并返回一个新的 PluginManager 实例。
func NewPluginManager() *PluginManager {
	return &PluginManager{
		plugins: make(map[string]Plugin),
	}
}

// RegisterPlugin 注册一个插件到管理器中。
func (pm *PluginManager) RegisterPlugin(ctx context.Context, plugin Plugin, config map[string]interface{}) error {
	if _, exists := pm.plugins[plugin.Name()]; exists {
		return fmt.Errorf("插件 '%s' 已经注册", plugin.Name())
	}

	// 初始化插件
	if err := plugin.Initialize(ctx, config); err != nil {
		return fmt.Errorf("初始化插件 '%s' 失败: %w", plugin.Name(), err)
	}

	pm.plugins[plugin.Name()] = plugin
	Logger.Info().Str("plugin", plugin.Name()).Str("version", plugin.Version()).Msg("插件已注册并初始化")
	return nil
}

// GetPlugin 获取指定名称的插件。
func (pm *PluginManager) GetPlugin(name string) (Plugin, bool) {
	plugin, ok := pm.plugins[name]
	return plugin, ok
}

// RegisterPluginTools 遍历所有已注册的插件，并让它们向 Agent 的 ToolRegistry 注册工具。
func (pm *PluginManager) RegisterPluginTools(registry *ToolRegistry) error {
	for _, plugin := range pm.plugins {
		if err := plugin.RegisterTools(registry); err != nil {
			return fmt.Errorf("插件 '%s' 注册工具失败: %w", plugin.Name(), err)
		}
		Logger.Info().Str("plugin", plugin.Name()).Msg("插件工具已注册")
	}
	return nil
}

// ShutdownPlugins 优雅地关闭所有已注册的插件。
func (pm *PluginManager) ShutdownPlugins(ctx context.Context) {
	for _, plugin := range pm.plugins {
		if err := plugin.Shutdown(ctx); err != nil {
			Logger.Error().Err(err).Str("plugin", plugin.Name()).Msg("关闭插件失败")
		} else {
			Logger.Info().Str("plugin", plugin.Name()).Msg("插件已关闭")
		}
	}
}
