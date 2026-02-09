// agent/memory_v3.go
package agent

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/mattn/go-sqlite3" // 引入 SQLite 驱动
)

// ---------- 可配置常量 ----------
const (
	DefaultFlushInterval           = 1 * time.Second // SQLite 写入可以更频繁，或者依赖事务批量提交
	DefaultBatchSize               = 100             // 批处理大小
	DefaultSessionDirName          = "sessions"      // (已废弃，保留用于迁移)
	DefaultMemoryFileName          = "memory.db"     // SQLite 数据库文件名
	DefaultSessionLoadLimit        = 200             // 启动时每个会话只加载最近 N 条消息到内存
	DefaultWriteQueueCapacity      = 2000            // 写入队列容量
	DefaultMaxPendingWrites        = 10000           // 最大待处理写入数
	DefaultMemoryWarnThreshold     = 80              // 内存使用警告阈值 (%)
	DefaultMemoryCriticalThreshold = 95              // 内存使用危险阈值 (%)

	// 内存管理增强配置
	DefaultSessionCleanupInterval = 3 * time.Minute  // 会话清理间隔
	DefaultMaxSessionsInMemory    = 20               // 内存中最大会话数
	DefaultSessionIdleTimeout     = 15 * time.Minute // 会话空闲超时时间
	DefaultMemoryGCThreshold      = 60               // 内存GC触发阈值 (%)
)

// ---------- 运行时内存结构 ----------
// MemoryV3 是运行时的内存结构，底层使用 SQLite 存储
type MemoryV3 struct {
	// 运行时保护
	mu sync.RWMutex

	// 内存中的数据缓存
	// conversations 和 notes 列表可能很大，这里仅作为最近添加的缓存或全量缓存（视策略而定）
	// 为简化，我们仍保留在内存中，但数据源是 DB
	conversations []string
	notes         []string

	// 会话元数据缓存
	sessions         map[string]*ConversationSession
	currentSessionID string

	// 数据库连接
	db *sql.DB

	// 持久化路径
	baseDir string
	dbPath  string

	// 写入队列和后台 goroutine
	writeQueue    chan func() error
	flushInterval time.Duration
	batchSize     int
	wg            sync.WaitGroup // 用于等待后台写入完成

	// 内存管理增强
	pendingWrites           int64                    // 待处理写入计数
	maxPendingWrites        int64                    // 最大待处理写入数
	memoryMonitorTicker     *time.Ticker             // 内存监控定时器
	memoryWarnThreshold     int                      // 内存警告阈值
	memoryCriticalThreshold int                      // 内存危险阈值
	memoryAlertCallback     func(level string) error // 内存警报回调

	// 智能内存管理
	sessionAccessTimes   map[string]time.Time // 会话最后访问时间
	sessionCleanupTicker *time.Ticker         // 会话清理定时器
	maxSessionsInMemory  int                  // 内存中最大会话数
	sessionIdleTimeout   time.Duration        // 会话空闲超时
	memoryGCTicker       *time.Ticker         // 内存GC定时器
	memoryGCThreshold    int                  // 内存GC触发阈值
	sessionLRU           *SessionLRU          // 会话LRU缓存
	gcManager            *MemoryGCManager     // 内存GC管理器

	// 性能统计
	stats   *MemoryStats // 内存使用统计
	statsMu sync.RWMutex // 统计数据保护锁

	// 标志
	flushing int32

	// 启动配置
	sessionLoadLimit int
	closed           chan struct{}
}

// ConversationSession 是运行时的会话结构
type ConversationSession struct {
	Meta     ConversationSessionMeta `json:"meta"`     // 会话元数据
	Messages []ChatMessage           `json:"messages"` // 会话消息缓存，nil 表示未加载
}

// ConversationSessionMeta 是会话的元数据结构
type ConversationSessionMeta struct {
	ID           string    `json:"id"`             // 会话 ID
	Title        string    `json:"title"`          // 会话标题
	CreatedAt    time.Time `json:"created_at"`     // 创建时间
	LastActiveAt time.Time `json:"last_active_at"` // 最后活动时间
	MessageCount int       `json:"message_count"`  // 消息数量
}

// ---------- 构造函数 / 加载器 ----------
// NewMemoryV3 创建一个新的 MemoryV3 实例
func NewMemoryV3(baseDir string, opts ...MemoryV3Option) (*MemoryV3, error) {
	if baseDir == "" {
		baseDir = "./memory_store"
	}

	// 确保目录存在
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return nil, err
	}

	mem := &MemoryV3{
		conversations:           make([]string, 0),
		notes:                   make([]string, 0),
		sessions:                make(map[string]*ConversationSession),
		sessionAccessTimes:      make(map[string]time.Time),
		baseDir:                 baseDir,
		dbPath:                  filepath.Join(baseDir, DefaultMemoryFileName),
		writeQueue:              make(chan func() error, DefaultWriteQueueCapacity),
		flushInterval:           DefaultFlushInterval,
		batchSize:               DefaultBatchSize,
		sessionLoadLimit:        DefaultSessionLoadLimit,
		maxPendingWrites:        DefaultMaxPendingWrites,
		memoryWarnThreshold:     DefaultMemoryWarnThreshold,
		memoryCriticalThreshold: DefaultMemoryCriticalThreshold,
		maxSessionsInMemory:     DefaultMaxSessionsInMemory,
		sessionIdleTimeout:      DefaultSessionIdleTimeout,
		memoryGCThreshold:       DefaultMemoryGCThreshold,
		sessionLRU:              NewSessionLRU(DefaultMaxSessionsInMemory),
		stats: &MemoryStats{
			MemoryUsageHistory: make([]MemoryUsagePoint, 0, 100),
		},
		closed: make(chan struct{}),
	}

	// 应用选项
	for _, o := range opts {
		o(mem)
	}

	// 初始化数据库
	if err := mem.initDB(); err != nil {
		return nil, fmt.Errorf("failed to init database: %w", err)
	}

	// 初始化gcManager
	mem.gcManager = NewMemoryGCManager(DefaultMemoryGCConfig(), mem)

	// 加载数据
	if err := mem.loadFromDB(); err != nil {
		Logger.Error().Err(err).Msg("Failed to load data from DB")
		// 继续运行，可能是新库
	}

	// 启动后台写入器
	mem.wg.Add(1)
	go mem.writerLoop()

	// 启动监控
	mem.startMemoryMonitoring()
	mem.startSmartMemoryManagement()

	return mem, nil
}

// ---------- 选项 ----------
type MemoryV3Option func(*MemoryV3)

func WithFlushInterval(d time.Duration) MemoryV3Option {
	return func(m *MemoryV3) { m.flushInterval = d }
}

func WithBatchSize(sz int) MemoryV3Option {
	return func(m *MemoryV3) { m.batchSize = sz }
}

func WithSessionLoadLimit(limit int) MemoryV3Option {
	return func(m *MemoryV3) { m.sessionLoadLimit = limit }
}

func WithMaxSessionsInMemory(max int) MemoryV3Option {
	return func(m *MemoryV3) { m.maxSessionsInMemory = max }
}

func WithSessionIdleTimeout(timeout time.Duration) MemoryV3Option {
	return func(m *MemoryV3) { m.sessionIdleTimeout = timeout }
}

func WithMemoryGCThreshold(threshold int) MemoryV3Option {
	return func(m *MemoryV3) { m.memoryGCThreshold = threshold }
}

func WithMemoryAlertCallback(callback func(level string) error) MemoryV3Option {
	return func(m *MemoryV3) { m.memoryAlertCallback = callback }
}

// ---------- 数据库操作 ----------

// initDB 初始化 SQLite 数据库
func (m *MemoryV3) initDB() error {
	var err error
	m.db, err = sql.Open("sqlite3", m.dbPath)
	if err != nil {
		return err
	}

	// 启用 WAL 模式以提高并发性能
	if _, err := m.db.Exec("PRAGMA journal_mode=WAL;"); err != nil {
		return err
	}
	// 启用外键约束
	if _, err := m.db.Exec("PRAGMA foreign_keys=ON;"); err != nil {
		return err
	}

	// 创建表结构
	createTablesSQL := `
	CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		title TEXT,
		created_at DATETIME,
		last_active_at DATETIME,
		message_count INTEGER DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		session_id TEXT,
		role TEXT,
		content TEXT,
		name TEXT,
		tool_calls TEXT,
		images TEXT,
		created_at DATETIME,
		FOREIGN KEY(session_id) REFERENCES sessions(id) ON DELETE CASCADE
	);
	
	CREATE INDEX IF NOT EXISTS idx_messages_session_id ON messages(session_id);

	CREATE TABLE IF NOT EXISTS conversations (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		content TEXT,
		created_at DATETIME
	);

	CREATE TABLE IF NOT EXISTS notes (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		content TEXT,
		created_at DATETIME
	);
	
	CREATE TABLE IF NOT EXISTS kv_store (
		key TEXT PRIMARY KEY,
		value TEXT
	);
	`
	if _, err := m.db.Exec(createTablesSQL); err != nil {
		return err
	}

	return nil
}

// loadFromDB 从数据库加载元数据
func (m *MemoryV3) loadFromDB() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 1. 加载会话元数据
	rows, err := m.db.Query("SELECT id, title, created_at, last_active_at, message_count FROM sessions")
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var meta ConversationSessionMeta
		if err := rows.Scan(&meta.ID, &meta.Title, &meta.CreatedAt, &meta.LastActiveAt, &meta.MessageCount); err != nil {
			Logger.Warn().Err(err).Msg("Failed to scan session row")
			continue
		}
		m.sessions[meta.ID] = &ConversationSession{
			Meta:     meta,
			Messages: nil, // 懒加载
		}
	}

	// 2. 加载当前会话 ID
	var currentSessionID string
	err = m.db.QueryRow("SELECT value FROM kv_store WHERE key = 'current_session_id'").Scan(&currentSessionID)
	if err == nil {
		m.currentSessionID = currentSessionID
	}

	// 3. 加载对话历史 (Conversations)
	cRows, err := m.db.Query("SELECT content FROM conversations ORDER BY id ASC")
	if err == nil {
		defer cRows.Close()
		for cRows.Next() {
			var content string
			if err := cRows.Scan(&content); err == nil {
				m.conversations = append(m.conversations, content)
			}
		}
	}

	// 4. 加载笔记 (Notes)
	nRows, err := m.db.Query("SELECT content FROM notes ORDER BY id ASC")
	if err == nil {
		defer nRows.Close()
		for nRows.Next() {
			var content string
			if err := nRows.Scan(&content); err == nil {
				m.notes = append(m.notes, content)
			}
		}
	}

	return nil
}

// loadSessionMessages 按需加载指定会话的消息
func (m *MemoryV3) loadSessionMessages(sessionID string) error {
	session, ok := m.sessions[sessionID]
	if !ok {
		return fmt.Errorf("session not found: %s", sessionID)
	}

	if session.Messages != nil {
		return nil
	}

	// 查询消息
	// 限制加载数量，避免内存爆炸
	query := `
		SELECT role, content, name, tool_calls, images 
		FROM (
			SELECT * FROM messages 
			WHERE session_id = ? 
			ORDER BY id DESC 
			LIMIT ?
		) 
		ORDER BY id ASC
	`

	rows, err := m.db.Query(query, sessionID, m.sessionLoadLimit)
	if err != nil {
		return err
	}
	defer rows.Close()

	msgs := make([]ChatMessage, 0)
	for rows.Next() {
		var msg ChatMessage
		var toolCallsJSON, imagesJSON string

		if err := rows.Scan(&msg.Role, &msg.Content, &msg.Name, &toolCallsJSON, &imagesJSON); err != nil {
			continue
		}

		// 反序列化 JSON 字段
		if toolCallsJSON != "" {
			_ = json.Unmarshal([]byte(toolCallsJSON), &msg.ToolCalls)
		}
		if imagesJSON != "" {
			_ = json.Unmarshal([]byte(imagesJSON), &msg.Images)
		}

		msgs = append(msgs, msg)
	}

	session.Messages = msgs

	// 更新访问时间
	m.sessionAccessTimes[sessionID] = time.Now()
	m.sessionLRU.Access(sessionID)

	return nil
}

// ---------- 公共 API (线程安全) ----------

// Close 关闭 MemoryV3 实例
func (m *MemoryV3) Close() error {
	if m.memoryMonitorTicker != nil {
		m.memoryMonitorTicker.Stop()
	}
	if m.sessionCleanupTicker != nil {
		m.sessionCleanupTicker.Stop()
	}
	if m.memoryGCTicker != nil {
		m.memoryGCTicker.Stop()
	}

	close(m.closed)
	m.wg.Wait()

	if m.db != nil {
		return m.db.Close()
	}

	Logger.Info().Msg("MemoryV3 closed successfully")
	return nil
}

// AddConversation 添加对话
func (m *MemoryV3) AddConversation(text string) {
	// 更新内存缓存
	m.mu.Lock()
	m.conversations = append(m.conversations, text)
	m.mu.Unlock()

	// 异步写入 DB
	m.enqueueWrite(func() error {
		_, err := m.db.Exec("INSERT INTO conversations (content, created_at) VALUES (?, ?)", text, time.Now())
		return err
	})
}

// AddNote 添加笔记
func (m *MemoryV3) AddNote(text string) {
	m.mu.Lock()
	m.notes = append(m.notes, text)
	m.mu.Unlock()

	m.enqueueWrite(func() error {
		_, err := m.db.Exec("INSERT INTO notes (content, created_at) VALUES (?, ?)", text, time.Now())
		return err
	})
}

// CreateSession 创建会话
func (m *MemoryV3) CreateSession(sessionID, title string) {
	now := time.Now()

	m.mu.Lock()
	m.sessions[sessionID] = &ConversationSession{
		Meta: ConversationSessionMeta{
			ID:           sessionID,
			Title:        title,
			CreatedAt:    now,
			LastActiveAt: now,
			MessageCount: 0,
		},
		Messages: make([]ChatMessage, 0),
	}
	m.currentSessionID = sessionID
	m.mu.Unlock()

	m.enqueueWrite(func() error {
		tx, err := m.db.Begin()
		if err != nil {
			return err
		}

		// 插入会话
		_, err = tx.Exec(
			"INSERT INTO sessions (id, title, created_at, last_active_at, message_count) VALUES (?, ?, ?, ?, 0)",
			sessionID, title, now, now,
		)
		if err != nil {
			tx.Rollback()
			return err
		}

		// 更新当前会话 ID
		_, err = tx.Exec("INSERT OR REPLACE INTO kv_store (key, value) VALUES ('current_session_id', ?)", sessionID)
		if err != nil {
			tx.Rollback()
			return err
		}

		return tx.Commit()
	})
}

// SetCurrentSession 设置当前会话
func (m *MemoryV3) SetCurrentSession(sessionID string) bool {
	m.mu.RLock()
	_, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok {
		return false
	}

	m.mu.Lock()
	m.currentSessionID = sessionID
	if s, ok := m.sessions[sessionID]; ok {
		s.Meta.LastActiveAt = time.Now()
		// 确保消息已加载
		if s.Messages == nil {
			_ = m.loadSessionMessages(sessionID)
		}
	}
	m.mu.Unlock()

	m.enqueueWrite(func() error {
		tx, err := m.db.Begin()
		if err != nil {
			return err
		}

		_, err = tx.Exec("UPDATE sessions SET last_active_at = ? WHERE id = ?", time.Now(), sessionID)
		if err != nil {
			tx.Rollback()
			return err
		}

		_, err = tx.Exec("INSERT OR REPLACE INTO kv_store (key, value) VALUES ('current_session_id', ?)", sessionID)
		if err != nil {
			tx.Rollback()
			return err
		}

		return tx.Commit()
	})
	return true
}

// AddMessageToSession 向会话添加消息
func (m *MemoryV3) AddMessageToSession(sessionID string, msg ChatMessage) bool {
	m.mu.RLock()
	session, ok := m.sessions[sessionID]
	m.mu.RUnlock()
	if !ok {
		return false
	}

	m.mu.Lock()
	// 确保消息已加载
	if session.Messages == nil {
		_ = m.loadSessionMessages(sessionID)
		if session.Messages == nil {
			session.Messages = make([]ChatMessage, 0)
		}
	}

	session.Messages = append(session.Messages, msg)
	session.Meta.LastActiveAt = time.Now()
	session.Meta.MessageCount++

	m.sessionAccessTimes[sessionID] = time.Now()
	m.sessionLRU.Access(sessionID)

	if len(m.sessions) > m.maxSessionsInMemory*2 {
		go m.performSessionCleanup()
	}
	m.mu.Unlock()

	// 异步写入 DB
	m.enqueueWrite(func() error {
		toolCallsJSON, _ := json.Marshal(msg.ToolCalls)
		imagesJSON, _ := json.Marshal(msg.Images)

		tx, err := m.db.Begin()
		if err != nil {
			return err
		}

		// 插入消息
		_, err = tx.Exec(`
			INSERT INTO messages (session_id, role, content, name, tool_calls, images, created_at) 
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			sessionID, msg.Role, msg.Content, msg.Name, string(toolCallsJSON), string(imagesJSON), time.Now(),
		)
		if err != nil {
			tx.Rollback()
			return err
		}

		// 更新会话元数据
		_, err = tx.Exec(`
			UPDATE sessions 
			SET last_active_at = ?, message_count = message_count + 1 
			WHERE id = ?`,
			time.Now(), sessionID,
		)
		if err != nil {
			tx.Rollback()
			return err
		}

		return tx.Commit()
	})
	return true
}

// GetSessionMessages 获取会话消息
func (m *MemoryV3) GetSessionMessages(sessionID string) ([]ChatMessage, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s, ok := m.sessions[sessionID]
	if !ok {
		return nil, false
	}

	if s.Messages == nil {
		if err := m.loadSessionMessages(sessionID); err != nil {
			Logger.Error().Err(err).Str("session_id", sessionID).Msg("Failed to load session messages")
			return nil, false
		}
	}

	m.sessionAccessTimes[sessionID] = time.Now()
	m.sessionLRU.Access(sessionID)

	out := make([]ChatMessage, len(s.Messages))
	copy(out, s.Messages)
	return out, true
}

// GetCurrentSessionID 获取当前会话 ID
func (m *MemoryV3) GetCurrentSessionID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.currentSessionID
}

// GetAllSessions 获取所有会话
func (m *MemoryV3) GetAllSessions() map[string]map[string]interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()
	ret := make(map[string]map[string]interface{}, len(m.sessions))
	for id, s := range m.sessions {
		ret[id] = map[string]interface{}{
			"title":          s.Meta.Title,
			"created_at":     s.Meta.CreatedAt,
			"last_active_at": s.Meta.LastActiveAt,
			"message_count":  s.Meta.MessageCount,
		}
	}
	return ret
}

// GetConversations 获取所有对话
func (m *MemoryV3) GetConversations() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, len(m.conversations))
	copy(out, m.conversations)
	return out
}

// GetNotes 获取所有笔记
func (m *MemoryV3) GetNotes() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, len(m.notes))
	copy(out, m.notes)
	return out
}

// ---------- 写入队列管理 ----------

func (m *MemoryV3) enqueueWrite(task func() error) error {
	if atomic.LoadInt64(&m.pendingWrites) >= m.maxPendingWrites {
		return fmt.Errorf("write queue overloaded")
	}

	select {
	case m.writeQueue <- task:
		atomic.AddInt64(&m.pendingWrites, 1)
		return nil
	default:
		go func() {
			_ = task()
			atomic.AddInt64(&m.pendingWrites, -1)
		}()
		return nil
	}
}

func (m *MemoryV3) writerLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(m.flushInterval)
	defer ticker.Stop()

	bufferTasks := make([]func() error, 0, m.batchSize)

	for {
		select {
		case <-m.closed:
			// 处理剩余任务
			for {
				select {
				case t := <-m.writeQueue:
					_ = t()
				default:
					return
				}
			}

		case <-ticker.C:
			// 批量处理
			n := 0
			for n < m.batchSize {
				select {
				case t := <-m.writeQueue:
					bufferTasks = append(bufferTasks, t)
					n++
				default:
					n = m.batchSize
				}
			}
			if len(bufferTasks) > 0 {
				m.runTasks(bufferTasks)
				bufferTasks = bufferTasks[:0]
			}

		case t := <-m.writeQueue:
			bufferTasks = append(bufferTasks, t)
			atomic.AddInt64(&m.pendingWrites, -1)
			if len(bufferTasks) >= m.batchSize {
				m.runTasks(bufferTasks)
				bufferTasks = bufferTasks[:0]
			}
		}
	}
}

func (m *MemoryV3) runTasks(tasks []func() error) {
	if len(tasks) == 0 {
		return
	}
	// 简单地顺序执行，因为每个 task 内部已经包含了事务逻辑
	// 如果需要更高的性能，可以将多个 task 合并到一个事务中
	// 但这需要重构 task 的定义，使其返回 SQL 语句而非执行
	for _, t := range tasks {
		if err := t(); err != nil {
			Logger.Error().Err(err).Msg("Failed to execute DB task")
		}
	}
}

// ---------- 内存管理 ----------

func (m *MemoryV3) startMemoryMonitoring() {
	m.memoryMonitorTicker = time.NewTicker(30 * time.Second)
	go func() {
		for {
			select {
			case <-m.memoryMonitorTicker.C:
				m.checkMemoryUsage()
			case <-m.closed:
				return
			}
		}
	}()
}

func (m *MemoryV3) checkMemoryUsage() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	usedPercent := int(float64(ms.Alloc) / float64(ms.Sys) * 100)
	if usedPercent >= m.memoryCriticalThreshold {
		m.triggerMemoryAlert("critical", usedPercent)
	} else if usedPercent >= m.memoryWarnThreshold {
		m.triggerMemoryAlert("warning", usedPercent)
	}
}

func (m *MemoryV3) triggerMemoryAlert(level string, usage int) {
	Logger.Warn().Str("level", level).Int("usage", usage).Msg("Memory usage alert")
	if m.memoryAlertCallback != nil {
		_ = m.memoryAlertCallback(level)
	}
}

func (m *MemoryV3) startSmartMemoryManagement() {
	m.sessionCleanupTicker = time.NewTicker(DefaultSessionCleanupInterval)
	go func() {
		for {
			select {
			case <-m.sessionCleanupTicker.C:
				m.performSessionCleanup()
			case <-m.closed:
				return
			}
		}
	}()

	m.memoryGCTicker = time.NewTicker(2 * time.Minute)
	go func() {
		for {
			select {
			case <-m.memoryGCTicker.C:
				m.performMemoryGC()
			case <-m.closed:
				return
			}
		}
	}()
}

func (m *MemoryV3) performSessionCleanup() {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	sessionsToUnload := make([]string, 0)
	lruSessions := m.sessionLRU.GetLeastRecentlyUsed()

	for sessionID, session := range m.sessions {
		if session.Messages == nil {
			continue
		}
		lastAccess, exists := m.sessionAccessTimes[sessionID]
		if !exists {
			lastAccess = session.Meta.LastActiveAt
		}
		if now.Sub(lastAccess) > m.sessionIdleTimeout {
			sessionsToUnload = append(sessionsToUnload, sessionID)
		}
	}

	loadedCount := 0
	for _, s := range m.sessions {
		if s.Messages != nil {
			loadedCount++
		}
	}

	if loadedCount-len(sessionsToUnload) > m.maxSessionsInMemory {
		neededRemovals := loadedCount - len(sessionsToUnload) - m.maxSessionsInMemory
		for _, sessionID := range lruSessions {
			if neededRemovals <= 0 {
				break
			}
			alreadyRemoving := false
			for _, removingID := range sessionsToUnload {
				if removingID == sessionID {
					alreadyRemoving = true
					break
				}
			}
			if m.sessions[sessionID].Messages == nil {
				continue
			}
			if !alreadyRemoving && sessionID != m.currentSessionID {
				sessionsToUnload = append(sessionsToUnload, sessionID)
				neededRemovals--
			}
		}
	}

	for _, sessionID := range sessionsToUnload {
		m.sessions[sessionID].Messages = nil
		delete(m.sessionAccessTimes, sessionID)
		Logger.Debug().Str("session_id", sessionID).Msg("Session unloaded from memory")
	}

	m.updateMemoryStats()
}

func (m *MemoryV3) performMemoryGC() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	usagePercent := int(float64(ms.Alloc) / float64(ms.Sys) * 100)
	if usagePercent >= m.memoryGCThreshold {
		runtime.GC()
		m.updateMemoryStats()
	}
}

func (m *MemoryV3) updateMemoryStats() {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	m.statsMu.Lock()
	defer m.statsMu.Unlock()

	m.stats.AllocBytes = ms.Alloc
	m.stats.SysBytes = ms.Sys
	m.stats.Goroutines = runtime.NumGoroutine()
	m.stats.PendingWrites = atomic.LoadInt64(&m.pendingWrites)

	m.mu.RLock()
	m.stats.TotalSessions = len(m.sessions)
	loadedCount := 0
	for _, s := range m.sessions {
		if s.Messages != nil {
			loadedCount++
		}
	}
	m.stats.LoadedSessions = loadedCount
	m.mu.RUnlock()
}

// GetMemoryStats 获取内存使用统计信息
func (m *MemoryV3) GetMemoryStats() map[string]interface{} {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return map[string]interface{}{
		"alloc_bytes": ms.Alloc,
		"goroutines":  runtime.NumGoroutine(),
	}
}

// GetDetailedMemoryStats 获取详细的内存统计信息
func (m *MemoryV3) GetDetailedMemoryStats() *MemoryStats {
	m.statsMu.RLock()
	defer m.statsMu.RUnlock()
	stats := *m.stats // 浅拷贝
	return &stats
}

// 辅助结构体定义 (保持与之前一致)
type MemoryStats struct {
	AllocBytes         uint64
	SysBytes           uint64
	GCPauseTotalNs     uint64
	GCCycles           uint32
	Goroutines         int
	PendingWrites      int64
	MaxPendingWrites   int64
	WriteQueueCapacity int
	WriteQueueLength   int
	TotalSessions      int
	LoadedSessions     int
	ActiveSessions     int
	MemoryUsagePercent int
	LastGC             time.Time
	NextGC             uint64
	LastMemoryCheck    time.Time
	MemoryUsageHistory []MemoryUsagePoint
	LastCleanupTime    time.Time
}

type MemoryUsagePoint struct {
	Timestamp  time.Time
	UsageMB    int64
	Goroutines int
}

type SessionLRU struct {
	accessOrder map[string]int64
	maxSize     int
	currentSize int
	mu          sync.RWMutex
}

func NewSessionLRU(maxSize int) *SessionLRU {
	return &SessionLRU{
		accessOrder: make(map[string]int64),
		maxSize:     maxSize,
		currentSize: 0,
	}
}

func (slru *SessionLRU) Access(sessionID string) {
	slru.mu.Lock()
	defer slru.mu.Unlock()
	slru.accessOrder[sessionID] = time.Now().UnixNano()
	slru.currentSize++
	if slru.currentSize > slru.maxSize {
		slru.evictLeastRecentlyUsed()
	}
}

func (slru *SessionLRU) evictLeastRecentlyUsed() {
	if len(slru.accessOrder) == 0 {
		return
	}
	var oldestSession string
	var oldestTime int64 = math.MaxInt64
	for sessionID, timestamp := range slru.accessOrder {
		if timestamp < oldestTime {
			oldestTime = timestamp
			oldestSession = sessionID
		}
	}
	if oldestSession != "" {
		delete(slru.accessOrder, oldestSession)
		slru.currentSize--
	}
}

func (slru *SessionLRU) GetLeastRecentlyUsed() []string {
	slru.mu.RLock()
	defer slru.mu.RUnlock()
	type sessionAccess struct {
		sessionID string
		timestamp int64
	}
	accessList := make([]sessionAccess, 0, len(slru.accessOrder))
	for sessionID, timestamp := range slru.accessOrder {
		accessList = append(accessList, sessionAccess{sessionID, timestamp})
	}
	sort.Slice(accessList, func(i, j int) bool {
		return accessList[i].timestamp < accessList[j].timestamp
	})
	result := make([]string, len(accessList))
	for i, sa := range accessList {
		result[i] = sa.sessionID
	}
	return result
}

// MemoryGCManager 内存垃圾回收管理器 (保持简化版)
type MemoryGCManager struct {
	config   *MemoryGCConfig
	memoryV3 *MemoryV3
}

type MemoryGCConfig struct {
	EnableAutoGC bool
}

func DefaultMemoryGCConfig() *MemoryGCConfig {
	return &MemoryGCConfig{EnableAutoGC: true}
}

func NewMemoryGCManager(config *MemoryGCConfig, memoryV3 *MemoryV3) *MemoryGCManager {
	return &MemoryGCManager{config: config, memoryV3: memoryV3}
}
