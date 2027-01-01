package opsagent

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"zjpanel/backend/internal/agent"
	"zjpanel/backend/internal/bus"
	"zjpanel/backend/internal/extmcp"
	"zjpanel/backend/internal/i18n"
	"zjpanel/backend/internal/llm"
	"zjpanel/backend/internal/mcp"
	"zjpanel/backend/internal/model"
	"zjpanel/backend/internal/notify"
	"zjpanel/backend/internal/pkg"
	"zjpanel/backend/internal/sftp"
	"zjpanel/backend/internal/ws"
)

// AI 运维智能体控制面：会话在后端 goroutine 运行（前端只是视图），
// 页面刷新/关闭不影响执行；消息逐条落库并经 WS 主题 opsagent 推送。
//
// 工具层复用面板 MCP 注册表（含插件工具），按三级防御模式过滤/拦截处置类操作
// （模式是会话级属性：创建时指定、空闲可切换；事件会话用全局默认，巡检任务各自指定）：
//   observe 仅观察（默认）：工具表剔除处置工具，只能查询+通知+给建议
//   confirm 执行前确认  ：处置调用挂起等待用户确认后执行
//   auto    自动处置    ：直接执行（底层工具自带审计）
// 另有内建工具：长期记忆（跨会话）与 host_exec（确认模式需显式开启）。

// ErrSessionRunning 会话已有 runner 在跑：HTTP 层据此返回稳定错误码，前端改为排队发送，
// 不再依赖中文文案子串匹配（可随语言切换而不失效）。
var ErrSessionRunning = errors.New("会话正在运行中")

const (
	wsTopic                = "opsagent"
	settingLLMKey          = "opsagent.llm"
	settingAgentKey        = "opsagent.config"
	maxConcurrent          = 5      // 并发 runner 上限
	manualReserveSlots     = 2      // 预留给交互式会话的槽位（后台巡检/事件最多用 maxConcurrent-manualReserveSlots）
	maxCtxMessages         = 400    // 送入模型的最大消息条数（安全兜底；常规控制靠上下文压缩）
	maxToolCallsPerTurn    = 20     // 单轮模型响应最多执行的工具调用数（防止一次响应展开成海量工具调用）
	compactionTriggerRows  = 300    // 消息行数达到该值也触发压缩（避免短消息长会话被 400 行硬截断后丢失早期上下文）
	maxCompactionsPerRound = 6      // 单轮最多连续压缩次数（超大历史需要多轮才能降到目标水位）
	defaultContextTokens   = 300000 // 模型上下文窗口默认值（设置页可改）
	eventDedupeEvery       = 10 * time.Minute
	streamFlushWindow      = 100 * time.Millisecond // 流式增量合并窗口（delta 帧节流）
	streamPersistEvery     = 2 * time.Second        // 流式中途落库间隔（断线/重启后可恢复已生成部分）
)

// 后台会话最多占用的并发槽位：给手动会话留出人工干预通道。
const maxBackgroundConcurrent = maxConcurrent - manualReserveSlots

// 交互任务的默认止损预算。事件和巡检使用 guardFor 的独立预算。
// 需要临时限制时可在测试/调试中显式赋值；0 表示跳过对应检查。
var (
	runWallClockLimit  = time.Duration(0)
	runMaxSteps        = 0
	runMaxTokens       = 0
	toolCallTimeout    = 10 * time.Minute
	confirmWaitTimeout = 30 * time.Minute
)

type Service struct {
	db     *gorm.DB
	box    *pkg.SecretBox
	hub    *ws.Hub
	bus    *bus.Bus
	reg    *mcp.Registry
	notify *notify.Service
	llm    *llm.Client
	// agent 目标主机 Agent 控制面：在线主机优先走 Agent 浏览目录/tunnel 能力，避免为
	// agent-only 主机（AuthType=none）强配 SSH 凭据；sftp 是旧主机/离线主机的回退通道。
	agent *agent.Service
	// sftp 指定主机读写文件的传输通道；dataDir 附件落盘根目录（面板数据目录）。
	sftp    *sftp.Manager
	dataDir string

	// ext 外部 MCP 接入（第三方 Server，仅对本 Agent 可见，不进 mcp.Registry）。
	ext *extmcp.Provider

	// summaryBudget 摘要输入预算覆盖（tokens）；0 = 按模型窗口自动取。仅测试/诊断用。
	summaryBudget int

	mu          sync.Mutex
	runs        map[uint]*sessionRun
	queueMu     sync.Mutex     // 排队消息的取用/变更互斥（runner 轮次间出队与 HTTP 入队/删除/提升并发）
	incidentMu  sync.Mutex     // 事件归并与人工结案互斥
	changeLocks [64]sync.Mutex // 同一资源的预检、变更与恢复串行
	sites       siteControl
	checks      siteProbe
	apps        applicationServices
	throttle    sync.Map // 通知节流 key -> time.Time
	// 子代理并发闸门（全局）：子代理不占父会话 runs 槽位，但仍要防止一次批量派发把上游模型打爆。
	subAgentMu      sync.Mutex
	subAgentRunning int
	subAgents       map[uint]*subAgentTask // 子会话 ID -> 运行任务（取消/父会话归属）
	// 完成通知的领取互斥：父会话忙时通知先挂库，由 runner 轮次边界领取落库。
	subAgentNoticeMu  sync.Mutex
	subAgentSweepOnce sync.Once

	// 后台命令任务：运行中的任务只存内存（SSH 句柄/输出缓冲不可序列化），
	// 状态与有界输出落 ops_agent_jobs，面板重启后残留 running 一律标记中断。
	jobMu       sync.Mutex
	jobs        map[uint]*commandJob // 任务 ID -> 运行句柄
	jobNoticeMu sync.Mutex           // 完成通知领取互斥（与子代理通知分开，避免互相阻塞）
	// startProcess 命令进程启动器（默认按通道自动选路：本机 os/exec、Agent exec 流、SSH）；
	// 非 nil 时完全接管，测试替换为内存假进程。
	startProcess func(host model.SshHost, command string) (commandProcess, error)
	// jobOutputPersist 运行中命令输出回写数据库的周期；0 = 默认 1 秒（测试可缩短）。
	jobOutputPersist time.Duration

	sched          CronScheduler // 共享 cron（定时巡检），boot 注入
	inspectMu      sync.Mutex
	inspectCfgMu   sync.Mutex     // 巡检任务的读-改-写与重排串行化（防丢更新）
	inspectEntries map[string]any // 巡检任务 ID -> cron entry

	// 事件处理异步化：bus 是同步分发，事件处理里的多次 DB 查询/建会话不能反向拖慢发布方。
	eventOnce sync.Once
	eventCh   chan eventJob
	stopCh    chan struct{}

	memoryMu sync.Mutex // 记忆 upsert 串行化，避免多会话并发写出重复键

	// 外部 MCP 无会话任务表：host_exec 后台命令与只读子代理（不落会话/消息表，仅进程内）。
	extTaskMu sync.Mutex
	extCmdSeq uint
	extSubSeq uint
	extCmds   map[uint]*extCmdTask
	extSubs   map[uint]*extSubTask
}

type eventJob struct {
	topic   string
	payload map[string]any
}

// subAgentTask 一个后台子代理的运行句柄：父会话停止时按 parentID 级联取消。
type subAgentTask struct {
	parentID uint
	cancel   context.CancelFunc
}

// sessionRun 一个运行中的会话执行器：每次审批使用独立的 pending 与完成信号。
type sessionRun struct {
	cancel     context.CancelFunc
	askCh      chan askReply
	background bool   // 后台会话（巡检/事件），受预留槽位限制
	sourceKey  string // 去重键（事件/巡检），空表示手动会话
	// backgroundNudges 本轮已插入的「后台任务未处理」提醒次数（仅 runLoop 单 goroutine 读写）。
	// 模型连续无视提醒时系统自动等待/终止兜底，避免无限循环。
	backgroundNudges int
	record           model.OpsRun
	guard            runGuard
	deployments      []*ChangePlan
	mu               sync.Mutex
	pending          *pendingAction
	revisionRequest  string // 由审批方在送出 decision 之前写入；runner 收到后消费
	pendingAsk       *pendingAsk
}

// ApprovalCard 只展示当前可领取的操作，不能从历史消息的 pending 标志反推。
type ApprovalCard struct {
	SessionID uint        `json:"sessionId"`
	CallID    string      `json:"callId"`
	MessageID uint        `json:"messageId"`
	ToolName  string      `json:"toolName"`
	ToolArgs  string      `json:"toolArgs"` // 敏感字段脱敏
	Plan      *ChangePlan `json:"plan,omitempty"`
}

type approvalDecision uint8

const (
	approvalDenied approvalDecision = iota
	approvalGranted
	approvalRevised
	approvalExpired
	approvalStopped
)

type pendingAction struct {
	card     ApprovalCard
	ctx      context.Context
	deadline time.Time
	result   chan approvalDecision // 每张卡独立，只写一次，容量 1
}

var ErrApprovalInactive = errors.New("审批卡已失效")

func New(db *gorm.DB, box *pkg.SecretBox, hub *ws.Hub, eventBus *bus.Bus, reg *mcp.Registry, notifySvc *notify.Service, agentSvc *agent.Service, sftpMgr *sftp.Manager, dataDir string) *Service {
	s := &Service{
		db: db, box: box, hub: hub, bus: eventBus, reg: reg, notify: notifySvc,
		agent: agentSvc, sftp: sftpMgr, dataDir: dataDir,
		llm: llm.NewClient(), runs: map[uint]*sessionRun{},
		subAgents:      map[uint]*subAgentTask{},
		jobs:           map[uint]*commandJob{},
		inspectEntries: map[string]any{},
		eventCh:        make(chan eventJob, 256),
		stopCh:         make(chan struct{}),
	}
	s.ext = extmcp.New(db, box, dataDir)
	return s
}

// Start 启动：清理重启残留 + 订阅事件主题（按配置门控，改配置无需重订阅）。
func (s *Service) Start() {
	// 外部 MCP：加载配置 + 磁盘工具快照，预热反向映射。
	// 即使远端 Server 暂时不可达，重启前已同步的工具仍能被 confirm 确认单找回。
	s.ext.Start()
	s.recoverOperations()
	// 先将进程级句柄标为失联，再按持久化证据结算工具行；恢复绝不分派工具。
	if err := s.recoverToolHistory(); err != nil {
		slog.Error("智能体中断历史恢复失败", "err", err)
	}
	s.ensureEventRuntime()
	// 子代理守护：补齐「子代理完成但通知没送达/父会话状态没保持 running」的漏唤醒。
	s.subAgentSweepOnce.Do(func() { go s.subAgentSweeper() })
	// 每个总线主题只订阅一次：目录里同一主题可能有多个细分事件，逐个订阅会重复建会话。
	subscribed := map[string]bool{}
	for _, e := range EventCatalog {
		if subscribed[e.Topic] {
			continue
		}
		subscribed[e.Topic] = true
		topic := e.Topic
		s.bus.Subscribe(topic, func(payload map[string]any) { s.enqueueEvent(topic, payload) })
	}
}

// ensureEventRuntime 启动事件消费协程（New 已初始化通道；测试直接构造 Service 时也能懒初始化）。
func (s *Service) ensureEventRuntime() {
	s.eventOnce.Do(func() {
		if s.eventCh == nil {
			s.eventCh = make(chan eventJob, 256)
		}
		if s.stopCh == nil {
			s.stopCh = make(chan struct{})
		}
		go s.eventWorker()
	})
}

func (s *Service) enqueueEvent(topic string, payload map[string]any) {
	s.ensureEventRuntime()
	// 复制载荷：发布方可能在 Publish 返回后继续复用自己的 map。
	cp := make(map[string]any, len(payload))
	for k, v := range payload {
		cp[k] = v
	}
	select {
	case s.eventCh <- eventJob{topic: topic, payload: cp}:
	case <-s.stopCh:
	default:
		s.notifyThrottled("event-overflow", "事件处理队列已满",
			"运维智能体的事件处理队列已满，部分事件被丢弃；请检查是否发生事件风暴。", 30*time.Minute)
	}
}

func (s *Service) eventWorker() {
	for {
		select {
		case <-s.stopCh:
			return
		case job := <-s.eventCh:
			func() {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("事件处理异常", "topic", job.topic, "panic", r)
					}
				}()
				s.handleEvent(job.topic, job.payload)
			}()
		}
	}
}

// Close 释放外部 MCP 会话/子进程并停止事件协程（进程退出时调用）。
func (s *Service) Close() {
	s.cancelSubAgents(0)
	s.closeExtTasks()
	if s.ext != nil {
		s.ext.CloseAll()
	}
	if s.stopCh != nil {
		select {
		case <-s.stopCh:
		default:
			close(s.stopCh)
		}
	}
}

// ===================== 配置 =====================

// ExtMCP 外部 MCP 接入层（配置/同步/测试由 HTTP 层直接调用）。
func (s *Service) ExtMCP() *extmcp.Provider { return s.ext }

// llmProvider 单个模型提供商配置（多提供商列表的一项）。
type llmProvider struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"baseURL"`
	APIKey  string `json:"apiKey"` // SecretBox 密文，明文不落盘
	Model   string `json:"model"`
	// ContextTokens 模型上下文窗口（tokens）：用于估算上下文占用与压缩触发，默认 300k。
	ContextTokens int `json:"contextTokens"`
}

// LLMProviderInput 保存模型提供商列表的入参（API Key 为明文；空 = 沿用旧密文）。
type LLMProviderInput struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	BaseURL       string `json:"baseURL"`
	APIKey        string `json:"apiKey"`
	Model         string `json:"model"`
	ContextTokens int    `json:"contextTokens"`
}

type llmSetting struct {
	// Providers 模型提供商列表；ActiveID 为当前通过「使用」选中的提供商。
	Providers []llmProvider `json:"providers"`
	ActiveID  string        `json:"activeId"`
	// 旧版单模型字段：仅用于兼容读取旧配置（加载时迁移为提供商列表），保存时清空不再落盘。
	BaseURL       string `json:"baseURL,omitempty"`
	APIKey        string `json:"apiKey,omitempty"` // SecretBox 密文，明文不落盘
	Model         string `json:"model,omitempty"`
	ContextTokens int    `json:"contextTokens,omitempty"`
	// ReasoningEfforts 可选思考强度（OpenAI reasoning_effort 取值，按强度升序）。
	// 首次安装为 none/minimal/low/medium/high/xhigh/max 七档，用户可在设置页增删。
	ReasoningEfforts []string `json:"reasoningEfforts"`
	// DefaultReasoningEffort 默认思考强度（新会话/事件/巡检/子代理默认使用）。
	// 可取 EffortModelDefault（不发送 reasoning_effort，由模型/网关自身默认决定）；
	// 该值被用户从列表移除时，加载/保存时自动回落到「更高」档，没有更高再回落到「更低」档。
	DefaultReasoningEffort string `json:"defaultReasoningEffort"`
	// EffortVersion 思考强度配置版本：0/缺省 = v1.3.0 的旧四档（加载时升级到新预设），
	// >=2 = 用户保存过（含首次保存默认值），加载时完全尊重现状不再迁移。
	EffortVersion int `json:"effortVersion,omitempty"`
}

// 思考强度预设：按强度升序（none < minimal < low < medium < high < xhigh < max）。
// 用户可在此基础上增删，也可添加网关支持的自定义值。
var defaultReasoningEfforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// EffortModelDefault 思考强度的特殊档位：不发送 reasoning_effort，
// 由模型/网关自身配置的默认思考强度决定（面板不预设档位）。会话快照与默认值都可取它。
const EffortModelDefault = "default"

// 首次安装（配置里没有该字段）的默认档位：跟随模型自身默认（不发送 effort），
// 避免面板一刀切指定 high 覆盖用户模型网关的默认配置。
const defaultReasoningEffort = EffortModelDefault

// presetEffortRank 预设强度的固定排名；自定义值按列表位置排在预设之后（越靠后越强）。
var presetEffortRank = map[string]int{"none": -1, "minimal": 0, "low": 1, "medium": 2, "high": 3, "xhigh": 4, "max": 5}

// normalizeEfforts 归一化思考强度列表：去空白、去重（忽略大小写）、限长限量。
// 返回空列表视为非法——至少保留一档，否则会话无法确定发送值。
func normalizeEfforts(in []string) ([]string, error) {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if utf8.RuneCountInString(v) > 32 {
			return nil, fmt.Errorf("思考强度名称过长（≤32 字符）: %s", trunc(v, 32))
		}
		if strings.ContainsAny(v, " \t\r\n") {
			return nil, fmt.Errorf("思考强度名称不能包含空白: %s", v)
		}
		if strings.EqualFold(v, EffortModelDefault) {
			return nil, fmt.Errorf("%s 是保留值（表示模型默认、不发送 reasoning_effort），不能作为强度名", EffortModelDefault)
		}
		lk := strings.ToLower(v)
		if seen[lk] {
			continue
		}
		seen[lk] = true
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("至少保留一个思考强度")
	}
	if len(out) > 20 {
		return nil, fmt.Errorf("思考强度最多 20 个")
	}
	return out, nil
}

// effortRank 强度的相对排名：预设用固定档位，自定义值按列表位置排在预设之后；
// 不在列表里的未知值按「最强」处理（回落时若没有更高档，会落到当前最高档）。
func effortRank(name string, list []string) int {
	if r, ok := presetEffortRank[name]; ok {
		return r
	}
	for i, e := range list {
		if e == name {
			return 10 + i
		}
	}
	return 1000
}

// resolveEffort 从可用列表里解析一个有效强度：
//   - EffortModelDefault 是合法特殊值：表示不发送 reasoning_effort、由模型自身默认决定；
//   - want 在列表内直接用；
//   - want 不在列表时（例如被用户移除）：先回落到比它「更高」的最近一档；
//     没有更高档再回落到「更低」的最近一档；
//   - want 为空时用 def；def 也不可用时同样按上述规则回落。
func resolveEffort(list []string, want, def string) string {
	if want == EffortModelDefault {
		return EffortModelDefault
	}
	if len(list) == 0 {
		return ""
	}
	contains := func(v string) bool {
		if v == "" {
			return false
		}
		for _, e := range list {
			if e == v {
				return true
			}
		}
		return false
	}
	if contains(want) {
		return want
	}
	if want == "" {
		want = def
	}
	if want == EffortModelDefault {
		return EffortModelDefault
	}
	if contains(want) {
		return want
	}
	if want == "" {
		return list[len(list)-1]
	}
	wantRank := effortRank(want, list)
	bestHigher, bestHigherRank := "", 0
	bestLower, bestLowerRank := "", 0
	for _, e := range list {
		r := effortRank(e, list)
		if r > wantRank && (bestHigher == "" || r < bestHigherRank) {
			bestHigher, bestHigherRank = e, r
		}
		if r < wantRank && (bestLower == "" || r > bestLowerRank) {
			bestLower, bestLowerRank = e, r
		}
	}
	if bestHigher != "" {
		return bestHigher
	}
	if bestLower != "" {
		return bestLower
	}
	return list[len(list)-1]
}

// effortForRequest 把内部思考强度快照转成请求值：模型默认 = 不发送（空字符串 + omitempty）。
// 仅用于构造 llm.Config；会话/配置里保留 EffortModelDefault 以便前端回显。
func effortForRequest(v string) string {
	if v == EffortModelDefault {
		return ""
	}
	return v
}

// AgentConfig 全局配置：事件订阅 + SSH 执行总开关 + 事件会话的防御模式。
// 防御模式是会话级属性（会话创建时确定、可在空闲时切换）：
//   - 手动会话：工作台创建时选择（SettingsAiTab 不再提供全局模式开关）
//   - 巡检会话：由巡检任务自带的 defenseMode 决定
//   - 事件会话：自动创建、无法逐个选择——普通事件沿用 DefenseMode，
//     目录里标记 Attack 的攻击事件时效性强，单独取 AttackMode 默认
type AgentConfig struct {
	DefenseMode string `json:"defenseMode"` // 普通事件会话默认防御模式：observe | confirm | auto
	// AttackMode 攻击事件会话默认防御模式（独立于 DefenseMode：攻击响应要求及时性，默认 auto）
	AttackMode   string          `json:"attackMode"`
	EventEnabled bool            `json:"eventEnabled"`
	Events       map[string]bool `json:"events"`
	AllowSSHExec bool            `json:"allowSSHExec"`
	// AllowDestructive 仅控制对外 MCP 的危险动作；内置 auto 已获完整授权。
	AllowDestructive bool `json:"allowDestructive"`
	// ReasoningEffort 事件会话思考强度（事件自动创建的会话使用，含攻击事件）。
	// 空 = 跟随模型配置默认；EffortModelDefault = 模型默认（不发送 reasoning_effort）；
	// 其他值须在模型配置的可选列表内，不在列表时按「先高后低」回落到有效档。
	ReasoningEffort string `json:"reasoningEffort"`
	// ReasoningEffortSet 请求体是否显式携带了 reasoningEffort（json 标记为 -，仅服务端局部保存用）：
	// 只有显式携带才允许把值清空回「跟随模型配置默认」。
	ReasoningEffortSet bool `json:"-"`
	// CustomEffort 自定义（手动）会话思考强度：工作台新建会话未显式选档时使用。
	// 空 = 跟随模型配置默认；EffortModelDefault = 模型默认；其余值同 ReasoningEffort 归一规则。
	// 与事件会话分开配置的原因：事件是无人值守的自动响应（通常要更稳/更省），
	// 手动会话是人在盯着的排查场景，思考档位诉求不同。
	CustomEffort string `json:"customEffort"`
	// CustomEffortSet 请求体是否显式携带了 customEffort（局部保存用，同 ReasoningEffortSet）。
	CustomEffortSet bool `json:"-"`
	// SessionRetentionDays 会话保留天数：到期会话由全局定时清理任务删除（含消息），0=永久。
	// 新安装/旧配置未带该字段时默认保留 30 天，避免默认永久把库撑大。
	SessionRetentionDays int `json:"sessionRetentionDays"`
	// SessionRetentionSet 请求体是否显式携带了 sessionRetentionDays（json 标记为 -，仅服务端局部保存用）。
	SessionRetentionSet bool `json:"-"`
}

const defaultSessionRetentionDays = 30

// 防御模式取值。
const (
	ModeObserve = "observe" // 仅观察：剔除/拦截处置类工具
	ModeConfirm = "confirm" // 执行前确认：处置类调用挂起等待人工放行
	ModeAuto    = "auto"    // 自动处置：直接执行（底层工具自带审计）
)

func validMode(mode string) bool {
	switch mode {
	case ModeObserve, ModeConfirm, ModeAuto:
		return true
	}
	return false
}

// resolveMode 归一化会话防御模式：显式合法值优先；空值回落到全局默认（事件会话默认）；
// 非法值按最保守的「仅观察」处理，避免畸形参数意外拿到更高授权。
func (s *Service) resolveMode(mode string) string {
	if validMode(mode) {
		return mode
	}
	if mode != "" {
		return ModeObserve
	}
	return s.AgentConfig().DefenseMode
}

func (s *Service) loadLLMSetting() llmSetting {
	var st llmSetting
	var rec model.Setting
	if err := s.db.Where("key = ?", settingLLMKey).First(&rec).Error; err == nil {
		_ = json.Unmarshal([]byte(rec.Value), &st)
	}
	// 旧版单模型配置（没有 providers 列表）：迁移为一个提供商并设为当前使用。
	// 只在内存里迁移，用户下次保存配置时自然落成新结构（读取路径不做写库）。
	if len(st.Providers) == 0 && (st.BaseURL != "" || st.Model != "" || st.APIKey != "") {
		name := strings.TrimSpace(st.Model)
		if name == "" {
			name = "默认"
		}
		st.Providers = []llmProvider{{
			ID: "default", Name: name, BaseURL: st.BaseURL, APIKey: st.APIKey, Model: st.Model, ContextTokens: st.ContextTokens,
		}}
		st.ActiveID = "default"
	}
	for i := range st.Providers {
		if st.Providers[i].ContextTokens <= 0 {
			st.Providers[i].ContextTokens = defaultContextTokens
		}
		if strings.TrimSpace(st.Providers[i].Name) == "" {
			st.Providers[i].Name = st.Providers[i].Model
		}
	}
	// 当前使用项必须指向存在的提供商；缺失/失效时回落到第一个。
	if len(st.Providers) > 0 && st.activeIndex() < 0 {
		st.ActiveID = st.Providers[0].ID
	}
	if len(st.Providers) == 0 {
		st.ActiveID = ""
	}
	if st.ContextTokens <= 0 {
		st.ContextTokens = defaultContextTokens
	}
	// 旧配置没有思考强度字段：补全预设档位；默认值即使被移除也能解析到有效档位。
	if len(st.ReasoningEfforts) == 0 {
		st.ReasoningEfforts = append([]string(nil), defaultReasoningEfforts...)
	}
	// 保留值 default 不能作为强度名（早期版本可能误存为自定义档）：加载时剔除，
	// 避免与「模型默认」在 UI/菜单里重复；只剩它时回落到预设列表。
	if len(st.ReasoningEfforts) > 0 {
		kept := st.ReasoningEfforts[:0]
		for _, e := range st.ReasoningEfforts {
			if !strings.EqualFold(e, EffortModelDefault) {
				kept = append(kept, e)
			}
		}
		if len(kept) == 0 {
			kept = append([]string(nil), defaultReasoningEfforts...)
		}
		st.ReasoningEfforts = kept
	}
	// v1.3.0 发过的默认是「四档 + medium」：只有配置版本仍为旧版时才升级到新预设
	// （补 none/xhigh/max、默认改为「模型默认」＝不发送 effort，跟随模型自身配置）。
	// 用户保存过配置（EffortVersion>=2）后一律尊重现状，
	// 即使他刻意保存了与旧默认完全相同的列表也不会被再次改写。
	if st.EffortVersion < 2 && isLegacyDefaultEffortConfig(st.ReasoningEfforts, st.DefaultReasoningEffort) {
		st.ReasoningEfforts = append([]string(nil), defaultReasoningEfforts...)
		st.DefaultReasoningEffort = defaultReasoningEffort
	}
	st.DefaultReasoningEffort = resolveEffort(st.ReasoningEfforts, st.DefaultReasoningEffort, defaultReasoningEffort)
	return st
}

// legacyDefaultEfforts 旧版本（v1.3.0）首次安装写入的四档预设。
var legacyDefaultEfforts = []string{"minimal", "low", "medium", "high"}

// isLegacyDefaultEffortConfig 判断配置是否仍是旧版「未改动」的默认值。
func isLegacyDefaultEffortConfig(list []string, def string) bool {
	if def != "medium" || len(list) != len(legacyDefaultEfforts) {
		return false
	}
	for i := range list {
		if list[i] != legacyDefaultEfforts[i] {
			return false
		}
	}
	return true
}

// activeIndex 当前使用提供商在列表中的下标；找不到返回 -1。
func (st llmSetting) activeIndex() int {
	for i := range st.Providers {
		if st.Providers[i].ID == st.ActiveID {
			return i
		}
	}
	return -1
}

// providerConfig 解密单个提供商的运行时配置（APIKey 解密失败按空处理，连通性测试会报错提示）。
func (s *Service) providerConfig(p llmProvider) llm.Config {
	plain := ""
	if p.APIKey != "" {
		if v, err := s.box.OpenCtx(pkg.CtxLLMApiKey, p.APIKey); err == nil {
			plain = v
		}
	}
	return llm.Config{BaseURL: p.BaseURL, APIKey: plain, Model: p.Model}
}

// LLMDetail 解密后的当前使用提供商配置（仅服务端使用）。
func (s *Service) LLMDetail() (llm.Config, error) {
	st := s.loadLLMSetting()
	idx := st.activeIndex()
	if idx < 0 {
		return llm.Config{}, fmt.Errorf("请先添加模型提供商并点击「使用」")
	}
	cfg := s.providerConfig(st.Providers[idx])
	if err := cfg.Check(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// LLMProviderConfig 按 ID 取某个提供商的解密配置（连通性测试用），不做必填校验。
func (s *Service) LLMProviderConfig(id string) (llm.Config, bool) {
	st := s.loadLLMSetting()
	for _, p := range st.Providers {
		if p.ID == id {
			return s.providerConfig(p), true
		}
	}
	return llm.Config{}, false
}

// LLMView 脱敏视图：providers 列表（每项含 ready/hint/active）+ 顶层兼容字段取当前使用提供商。
func (s *Service) LLMView() map[string]any {
	st := s.loadLLMSetting()
	providers := make([]map[string]any, 0, len(st.Providers))
	for _, p := range st.Providers {
		cfg := s.providerConfig(p)
		err := cfg.Check()
		providers = append(providers, map[string]any{
			"id": p.ID, "name": p.Name, "baseURL": p.BaseURL, "model": p.Model,
			"apiKeySet": p.APIKey != "", "contextTokens": p.ContextTokens,
			"active": p.ID == st.ActiveID, "ready": err == nil, "hint": readyHint(err),
		})
	}
	view := map[string]any{
		"providers": providers, "activeId": st.ActiveID,
		"baseURL": "", "model": "", "apiKeySet": false, "contextTokens": defaultContextTokens,
		"ready": false, "hint": "",
		"reasoningEfforts": st.ReasoningEfforts, "defaultReasoningEffort": st.DefaultReasoningEffort,
	}
	if idx := st.activeIndex(); idx >= 0 {
		p := st.Providers[idx]
		cfg := s.providerConfig(p)
		err := cfg.Check()
		view["baseURL"], view["model"], view["apiKeySet"], view["contextTokens"] = p.BaseURL, p.Model, p.APIKey != "", p.ContextTokens
		view["ready"], view["hint"] = err == nil, readyHint(err)
	}
	return view
}

func readyHint(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// saveLLMSetting 落盘模型配置：兼容旧字段只在读取迁移时使用，不再写入。
func (s *Service) saveLLMSetting(st llmSetting) error {
	st.BaseURL, st.APIKey, st.Model, st.ContextTokens = "", "", "", 0
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.db.Save(&model.Setting{Key: settingLLMKey, Value: string(b)}).Error
}

// newLLMProviderID 生成提供商 ID（前端未提供时使用）。
func newLLMProviderID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("p%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// applyEffortConfig 归一化并写入思考强度配置（nil 列表 = 保留旧列表；空切片非法）。
func applyEffortConfig(st *llmSetting, reasoningEfforts []string, defaultEffort string) error {
	if reasoningEfforts != nil {
		list, err := normalizeEfforts(reasoningEfforts)
		if err != nil {
			return err
		}
		st.ReasoningEfforts = list
	}
	// 任何一次保存（含只改默认值）都把配置标记为新版：此后不再自动迁移预设列表。
	st.EffortVersion = 2
	// 默认强度按（可能已变的）新列表解析：被移除时先落到更高档，没有更高再落到更低档。
	want := strings.TrimSpace(defaultEffort)
	if want == "" {
		want = st.DefaultReasoningEffort
	}
	st.DefaultReasoningEffort = resolveEffort(st.ReasoningEfforts, want, defaultReasoningEffort)
	return nil
}

// SaveLLMProviders 保存模型提供商列表、当前使用项与全局思考强度配置。
//   - inputs 为 nil 表示请求未携带提供商列表（只改思考强度），保留现有提供商与当前使用项；
//   - 空切片表示删除全部提供商；
//   - 每项 apiKey 留空 = 沿用同 ID 旧密文（前端密码框不回显明文的惯例），新提供商则留空；
//   - activeID 为空或不在列表中时：保留原使用项（若仍存在），否则回落到第一个提供商。
func (s *Service) SaveLLMProviders(inputs []LLMProviderInput, activeID string, reasoningEfforts []string, defaultEffort string) error {
	st := s.loadLLMSetting()
	if inputs != nil {
		oldKeys := make(map[string]string, len(st.Providers))
		for _, p := range st.Providers {
			oldKeys[p.ID] = p.APIKey
		}
		seen := make(map[string]bool, len(inputs))
		list := make([]llmProvider, 0, len(inputs))
		for i, in := range inputs {
			id := strings.TrimSpace(in.ID)
			if id == "" {
				for id == "" || seen[id] {
					id = newLLMProviderID()
				}
			} else if seen[id] {
				return fmt.Errorf("提供商 ID 重复: %s", id)
			}
			seen[id] = true
			baseURL, modelName, name := strings.TrimSpace(in.BaseURL), strings.TrimSpace(in.Model), strings.TrimSpace(in.Name)
			if baseURL == "" || modelName == "" {
				return fmt.Errorf("第 %d 个提供商的 BaseURL 与模型名必填", i+1)
			}
			if name == "" {
				name = modelName
			}
			ctxTokens := in.ContextTokens
			if ctxTokens <= 0 {
				ctxTokens = defaultContextTokens
			}
			if ctxTokens < 4096 {
				ctxTokens = 4096
			}
			sealed := oldKeys[id]
			if key := strings.TrimSpace(in.APIKey); key != "" {
				v, err := s.box.SealECtx(pkg.CtxLLMApiKey, key)
				if err != nil {
					return err
				}
				sealed = v
			}
			list = append(list, llmProvider{ID: id, Name: name, BaseURL: baseURL, APIKey: sealed, Model: modelName, ContextTokens: ctxTokens})
		}
		st.Providers = list
		activeID = strings.TrimSpace(activeID)
		if !seen[activeID] {
			activeID = ""
			if old := st.ActiveID; old != "" && providerIDInInputs(inputs, old) {
				activeID = old
			} else if len(list) > 0 {
				activeID = list[0].ID
			}
		}
		st.ActiveID = activeID
	}
	if err := applyEffortConfig(&st, reasoningEfforts, defaultEffort); err != nil {
		return err
	}
	return s.saveLLMSetting(st)
}

// providerIDInInputs 判断旧的使用项 ID 是否仍在新列表中（用于删除/编辑后保持当前使用项稳定）。
func providerIDInInputs(inputs []LLMProviderInput, id string) bool {
	for _, in := range inputs {
		if strings.TrimSpace(in.ID) == id {
			return true
		}
	}
	return false
}

// UseLLMProvider 切换当前使用的模型提供商（设置页列表「使用」按钮）。
func (s *Service) UseLLMProvider(id string) error {
	st := s.loadLLMSetting()
	id = strings.TrimSpace(id)
	found := false
	for _, p := range st.Providers {
		if p.ID == id {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("模型提供商不存在: %s", id)
	}
	if st.ActiveID == id {
		return nil
	}
	st.ActiveID = id
	return s.saveLLMSetting(st)
}

// SaveLLM 兼容旧的单模型保存入口（内部调用/测试）：更新当前使用提供商；没有提供商时新建一个默认提供商。
// apiKey 明文为空 = 沿用旧密文；reasoningEfforts 为 nil 表示请求未携带该字段（保留旧列表）；空切片视为非法（删空不允许）。
func (s *Service) SaveLLM(baseURL, apiKeyPlain, modelName string, contextTokens int, reasoningEfforts []string, defaultEffort string) error {
	baseURL, modelName = strings.TrimSpace(baseURL), strings.TrimSpace(modelName)
	if baseURL == "" || modelName == "" {
		return fmt.Errorf("BaseURL 与模型名必填")
	}
	st := s.loadLLMSetting()
	idx := st.activeIndex()
	if idx < 0 {
		st.Providers = append(st.Providers, llmProvider{ID: "default"})
		st.ActiveID = "default"
		idx = len(st.Providers) - 1
	}
	inputs := make([]LLMProviderInput, 0, len(st.Providers))
	for i, p := range st.Providers {
		in := LLMProviderInput{ID: p.ID, Name: p.Name, BaseURL: p.BaseURL, Model: p.Model, ContextTokens: p.ContextTokens}
		if i == idx {
			in.BaseURL, in.Model, in.APIKey = baseURL, modelName, apiKeyPlain
			if contextTokens > 0 {
				in.ContextTokens = contextTokens
			}
			if strings.TrimSpace(in.Name) == "" {
				in.Name = modelName
			}
		}
		inputs = append(inputs, in)
	}
	return s.SaveLLMProviders(inputs, st.ActiveID, reasoningEfforts, defaultEffort)
}

// AgentConfig 载入智能体配置（带默认值：事件会话仅观察 + 攻击事件自动处置 + 事件全关 + SSH 执行关闭）。
func (s *Service) AgentConfig() AgentConfig {
	cfg := AgentConfig{DefenseMode: ModeObserve, AttackMode: ModeAuto, Events: map[string]bool{},
		SessionRetentionDays: defaultSessionRetentionDays}
	var rec model.Setting
	if err := s.db.Where("key = ?", settingAgentKey).First(&rec).Error; err == nil {
		// 反序列化不会覆盖缺失字段：旧配置没有 sessionRetentionDays 时保留默认 30 天。
		_ = json.Unmarshal([]byte(rec.Value), &cfg)
	}
	if !validMode(cfg.DefenseMode) {
		cfg.DefenseMode = ModeObserve
	}
	if !validMode(cfg.AttackMode) {
		cfg.AttackMode = ModeAuto
	}
	if cfg.Events == nil {
		cfg.Events = map[string]bool{}
	}
	// 旧版配置按大类（host.security/security.attack）订阅：展开为细分事件，避免升级后
	// 界面显示未勾选、后台却仍按旧键触发（或反之丢失订阅）。幂等，保存后落库为新键。
	expandLegacyEventKeys(cfg.Events)
	return cfg
}

func (s *Service) SaveAgentConfig(cfg AgentConfig) error {
	if !validMode(cfg.DefenseMode) {
		return fmt.Errorf("非法防御模式: %s", cfg.DefenseMode)
	}
	if cfg.AttackMode == "" {
		// 未提供攻击事件模式（不感知该字段的客户端）→ 沿用现值：既不拒绝保存，也不静默重置
		cfg.AttackMode = s.AgentConfig().AttackMode
	} else if !validMode(cfg.AttackMode) {
		return fmt.Errorf("非法攻击事件防御模式: %s", cfg.AttackMode)
	}
	if cfg.Events == nil {
		cfg.Events = map[string]bool{}
	}
	// 兼容旧版前端/旧配置提交的大类键：落库前统一展开为细分事件 Key。
	expandLegacyEventKeys(cfg.Events)
	// 局部保存：未显式携带保留天数字段时沿用现值（0 只有在 SessionRetentionSet=true 时才表示"永久"）。
	if cfg.SessionRetentionDays == 0 && !cfg.SessionRetentionSet {
		cfg.SessionRetentionDays = s.AgentConfig().SessionRetentionDays
	}
	cfg.SessionRetentionSet = false
	// 事件会话思考强度：未显式携带时沿用现值；显式空串表示回到「跟随模型配置默认」。
	// 显式值按当前候选列表归一（不在列表时先高后低回落），避免落库一个永远解析不到的档位。
	if !cfg.ReasoningEffortSet {
		cfg.ReasoningEffort = s.AgentConfig().ReasoningEffort
	} else {
		want := strings.TrimSpace(cfg.ReasoningEffort)
		if want == "" || want == EffortModelDefault {
			cfg.ReasoningEffort = want
		} else {
			cfg.ReasoningEffort = s.resolveEffortForSession(want)
		}
	}
	cfg.ReasoningEffortSet = false
	// 自定义（手动）会话思考强度：与事件会话同一套「显式携带才覆盖、空串即清空」规则。
	if !cfg.CustomEffortSet {
		cfg.CustomEffort = s.AgentConfig().CustomEffort
	} else {
		want := strings.TrimSpace(cfg.CustomEffort)
		if want == "" || want == EffortModelDefault {
			cfg.CustomEffort = want
		} else {
			cfg.CustomEffort = s.resolveEffortForSession(want)
		}
	}
	cfg.CustomEffortSet = false
	b, _ := json.Marshal(cfg)
	return s.db.Save(&model.Setting{Key: settingAgentKey, Value: string(b)}).Error
}

// ===================== 会话 =====================

// ListSessions 分页列出会话，三组排序（组内按 updated_at 倒序）：
//
//	0 = 进行中（running/waiting_confirm，需要用户关注）
//	1 = 已结束未查看（终态且 viewed_at 为空或早于 updated_at，即"跑完还没看过"）
//	2 = 已结束已查看
//
// query 非空时按标题或「用户发送内容」模糊匹配——只匹配标题常搜不到；放开到全部消息
// 又会被助手长篇分析文本（动辄提到"排查/检查"）打穿成全量，这里限定 role=user。
func (s *Service) ListSessions(limit, offset int, query string) ([]model.OpsAgentSession, int64) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	q := strings.TrimSpace(query)
	filter := func(tx *gorm.DB) *gorm.DB {
		if q != "" {
			like := "%" + q + "%"
			return tx.Where("title LIKE ? OR EXISTS (SELECT 1 FROM ops_agent_messages m WHERE m.session_id = ops_agent_sessions.id AND m.role = 'user' AND m.content LIKE ?)", like, like)
		}
		return tx
	}
	var total int64
	if err := s.db.Model(&model.OpsAgentSession{}).Where("parent_id IS NULL").Scopes(filter).Count(&total).Error; err != nil {
		slog.Warn("会话总数统计失败", "err", err)
	}
	list := []model.OpsAgentSession{}
	_ = s.db.Where("parent_id IS NULL").Scopes(filter).Order(sessionListOrder).Offset(offset).Limit(limit).Find(&list).Error
	return list, total
}

// sessionListOrder 三组排序的 ORDER BY（与 ListSessions 的注释保持一致）。
const sessionListOrder = `CASE WHEN status IN ('running','waiting_confirm') THEN 0
	WHEN viewed_at IS NULL OR viewed_at < updated_at THEN 1
	ELSE 2 END, updated_at DESC`

// MarkSessionViewed 标记会话已查看（前端打开会话、或正查看的会话收到终态帧时调用）。
// 用 UpdateColumn 只写 viewed_at：GORM 的 Update 会顺带把 updated_at 刷成稍晚的当前时间，
// 反而让 viewed_at < updated_at 永远成立、会话永远判为未读；且标记已读也不应改变会话在已读组内的位置。
// 返回写入的时间：前端拿服务端时钟回写本地状态——浏览器自己 new Date() 是 UTC「Z」格式，
// 与服务端「+08:00」偏移格式的 updatedAt 做字符串比较必错，会造成「打开了仍显示未读」。
func (s *Service) MarkSessionViewed(id uint) (time.Time, error) {
	now := time.Now()
	err := s.db.Model(&model.OpsAgentSession{}).Where("id = ?", id).UpdateColumn("viewed_at", now).Error
	return now, err
}

// MarkAllSessionsViewed 一键把全部未读会话标为已查看（左栏菜单「全部标记已读」）。
// 只写 viewed_at、不碰 updated_at：后者决定已读组内的排序，批量标记不应打乱「最近活动」顺序；
// 条件限定未读行，已读会话的 viewedAt 保持原值（避免把「上次查看时间」都刷成现在）。
func (s *Service) MarkAllSessionsViewed() (time.Time, error) {
	now := time.Now()
	err := s.db.Model(&model.OpsAgentSession{}).
		Where("viewed_at IS NULL OR viewed_at < updated_at").
		UpdateColumn("viewed_at", now).Error
	if err == nil {
		// 广播：其他标签页同步回写本地 viewedAt，避免各自看到的未读角标不一致。
		s.broadcast(map[string]any{"type": "read-all", "viewedAt": now})
	}
	return now, err
}

func (s *Service) GetSession(id uint) (*model.OpsAgentSession, error) {
	var sess model.OpsAgentSession
	if err := s.db.First(&sess, id).Error; err != nil {
		return nil, fmt.Errorf("会话不存在")
	}
	return &sess, nil
}

// Messages 会话消息：afterID>0 时返回其后的增量（前端补帧）；beforeID>0 时返回其前的更早一页；
// 都为 0 时返回最近 limit 条（按 id 升序），避免长会话只拿到最早的一页、新消息在刷新后被挤出可视范围。
func (s *Service) Messages(sessionID, afterID, beforeID uint, limit int) []model.OpsAgentMessage {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	var rows []model.OpsAgentMessage
	q := s.db.Where("session_id = ?", sessionID)
	if afterID > 0 {
		q = q.Where("id > ?", afterID)
		q.Order("id asc").Limit(limit).Find(&rows)
		return rows
	}
	if beforeID > 0 {
		q = q.Where("id < ?", beforeID)
		q.Order("id desc").Limit(limit).Find(&rows)
		for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
			rows[i], rows[j] = rows[j], rows[i]
		}
		return rows
	}
	// 全量（首屏/重连回补）：取最新一页后反转成时间正序。
	q.Order("id desc").Limit(limit).Find(&rows)
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

// CreateSession 建会话并写入首条消息（manual 或 event），随后由调用方 startRunner。
// defenseMode 为会话级授权级别快照：非法/为空时回落到全局默认（事件会话默认）。
func (s *Service) CreateSession(title, source string, hostID *uint, firstRole, firstContent, defenseMode string) (*model.OpsAgentSession, error) {
	return s.CreateSessionWithAttachments(title, source, hostID, firstRole, firstContent, defenseMode, "", nil)
}

// CreateSessionWithAttachments 建会话 + 首条消息附件（用户先选图再开新会话）。
// reasoningEffort 为会话级思考强度：空 = 用配置默认；不在可选列表时按「先高后低」回落到有效档。
func (s *Service) CreateSessionWithAttachments(title, source string, hostID *uint, firstRole, firstContent, defenseMode, reasoningEffort string, attachmentIDs []uint) (*model.OpsAgentSession, error) {
	return s.CreateSessionWithRefs(title, source, hostID, firstRole, firstContent, defenseMode, reasoningEffort, attachmentIDs, nil)
}

// CreateSessionWithRefs 建会话 + 首条消息附件/资源引用（composer @ 选择器）。
// 资源引用在写入首条消息前解析成事实快照，避免每轮重建上下文时重复查询主机目录。
func (s *Service) CreateSessionWithRefs(title, source string, hostID *uint, firstRole, firstContent, defenseMode, reasoningEffort string, attachmentIDs []uint, references []model.OpsAgentRef) (*model.OpsAgentSession, error) {
	sess := model.OpsAgentSession{
		Title: trunc(title, 80), Source: source, Status: "idle",
		DefenseMode: s.resolveMode(defenseMode), HostID: hostID,
		ReasoningEffort: s.resolveEffortForSession(reasoningEffort),
	}
	if err := s.db.Create(&sess).Error; err != nil {
		return nil, err
	}
	var refs []model.OpsAgentAttachmentRef
	if len(attachmentIDs) > 0 {
		list, err := s.ValidateAttachments(sess.ID, attachmentIDs)
		if err != nil {
			_ = s.db.Delete(&model.OpsAgentSession{}, sess.ID).Error
			return nil, err
		}
		refs = attachmentRefs(list)
	}
	cleanRefs, refCtx := s.ResolveReferences(references)
	if firstContent != "" || len(refs) > 0 || len(cleanRefs) > 0 {
		row := s.addMessageWithAttachments(sess.ID, firstRole, firstContent, "", "", "", "", refs, cleanRefs, refCtx)
		if row.ID == 0 {
			_ = s.db.Delete(&model.OpsAgentSession{}, sess.ID).Error
			return nil, fmt.Errorf("首条消息落库失败")
		}
	}
	return &sess, nil
}

// resolveEffortForSession 把会话请求的思考强度解析为有效值：
// 空 → 配置默认；EffortModelDefault 原样保留（请求期不发送）；不在可选列表 → 先回落到更高档，没有更高再回落更低档。
func (s *Service) resolveEffortForSession(want string) string {
	st := s.loadLLMSetting()
	return resolveEffort(st.ReasoningEfforts, strings.TrimSpace(want), st.DefaultReasoningEffort)
}

// ManualSessionEffort 手动会话未显式选档时的默认思考强度（「事件与防御 → 自定义会话思考强度」）。
// 返回原始配置值（可能是空 = 跟随模型配置默认，或 default = 模型默认），由 CreateSession 统一归一。
func (s *Service) ManualSessionEffort() string {
	return strings.TrimSpace(s.AgentConfig().CustomEffort)
}

// SetReasoningEffort 切换会话思考强度（会话级；运行中/待确认不可切换，避免一轮内变化）。
// 返回实际生效的值（请求值不在可选列表时会回落）。
func (s *Service) SetReasoningEffort(sessionID uint, effort string) (string, error) {
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return "", err
	}
	if sess.Status == "running" || sess.Status == "waiting_confirm" {
		return "", fmt.Errorf("会话正在运行，请停止后再切换思考强度")
	}
	effective := s.resolveEffortForSession(effort)
	if effective == "" {
		return "", fmt.Errorf("未配置可用的思考强度")
	}
	if sess.ReasoningEffort != effective {
		if err := s.db.Model(sess).Update("reasoning_effort", effective).Error; err != nil {
			return "", err
		}
		s.audit("opsagent.session.effort", fmt.Sprintf("session=%d effort=%s", sessionID, effective))
		s.broadcast(map[string]any{"type": "effort", "sessionId": sessionID, "reasoningEffort": effective})
	}
	return effective, nil
}

// SetDefenseMode 切换会话防御模式（会话级；运行中/待确认不可切换，避免跑一半改授权级别）。
func (s *Service) SetDefenseMode(sessionID uint, mode string) error {
	if !validMode(mode) {
		return fmt.Errorf("非法防御模式: %s", mode)
	}
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return err
	}
	if sess.Status == "running" || sess.Status == "waiting_confirm" {
		return fmt.Errorf("会话正在运行，请停止后再切换防御模式")
	}
	if sess.DefenseMode == mode {
		return nil
	}
	if err := s.db.Model(sess).Update("defense_mode", mode).Error; err != nil {
		return err
	}
	s.audit("opsagent.session.mode", fmt.Sprintf("session=%d mode=%s", sessionID, mode))
	s.broadcast(map[string]any{"type": "mode", "sessionId": sessionID, "defenseMode": mode})
	return nil
}

// SendMessage 用户追加消息并唤醒循环（idle/interrupted/error 会话）。
func (s *Service) SendMessage(sessionID uint, content string) error {
	return s.SendMessageWithAttachments(sessionID, content, nil)
}

// SendMessageWithAttachments 发送消息并携带附件（附件先认领到当前会话）。
func (s *Service) SendMessageWithAttachments(sessionID uint, content string, attachmentIDs []uint) error {
	return s.SendMessageWithRefs(sessionID, content, attachmentIDs, nil)
}

// SendMessageWithRefs 发送消息并携带附件与资源引用；引用在落库前解析成模型上下文快照。
func (s *Service) SendMessageWithRefs(sessionID uint, content string, attachmentIDs []uint, references []model.OpsAgentRef) error {
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return err
	}
	if sess.Status == "running" {
		return fmt.Errorf("%w，请选择排队发送或立即发送（打断当前任务）", ErrSessionRunning)
	}
	if sess.Status == "waiting_confirm" {
		return fmt.Errorf("有操作等待确认，请先确认或拒绝")
	}
	content = strings.TrimSpace(content)
	if content == "" && len(attachmentIDs) == 0 {
		return fmt.Errorf("消息不能为空")
	}
	list, err := s.ValidateAttachments(sessionID, attachmentIDs)
	if err != nil {
		return err
	}
	cleanRefs, refCtx := s.ResolveReferences(references)
	row := s.addMessageWithAttachments(sessionID, "user", content, "", "", "", "", attachmentRefs(list), cleanRefs, refCtx)
	if row.ID == 0 {
		return fmt.Errorf("消息落库失败，请重试")
	}
	if sess.Status == "interrupted" || sess.Status == "error" {
		s.db.Model(sess).Updates(map[string]any{"error": ""})
	}
	if err := s.StartRunner(sess); err != nil {
		s.finish(sessionID, "error", err.Error())
		return err
	}
	return nil
}

// StartRunner 启动交互式会话（不占用后台预留槽位）。
func (s *Service) StartRunner(sess *model.OpsAgentSession) error {
	return s.startRunner(sess, false)
}

// startRunner 启动会话执行器（并发上限保护 + 后台槽位预留）。
func (s *Service) startRunner(sess *model.OpsAgentSession, background bool) error {
	s.mu.Lock()
	if _, ok := s.runs[sess.ID]; ok {
		s.mu.Unlock()
		return ErrSessionRunning
	}
	if background {
		n := 0
		for _, r := range s.runs {
			if r.background {
				n++
			}
		}
		if n >= maxBackgroundConcurrent {
			s.mu.Unlock()
			return fmt.Errorf("后台会话已达上限（%d），请稍后再试", maxBackgroundConcurrent)
		}
	} else if len(s.runs) >= maxConcurrent {
		s.mu.Unlock()
		return fmt.Errorf("并发会话已达上限（%d），请稍后再试", maxConcurrent)
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &sessionRun{cancel: cancel, askCh: make(chan askReply, 1), background: background, sourceKey: sess.SourceKey}
	s.runs[sess.ID] = run
	s.mu.Unlock()
	s.setStatus(sess.ID, "running", "")
	go s.runLoop(sess.ID, ctx, run)
	return nil
}

// backgroundRunCount 当前后台 runner 数（事件/巡检限流用，与 StartRunner 的预留槽位口径一致）。
func (s *Service) backgroundRunCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.runs {
		if r.background {
			n++
		}
	}
	return n
}

// ===================== 排队消息 =====================

// 排队语义（对应前端 composer 的「排队 / 立即发送」两种动作）：
//   - 会话运行中发送 → 消息落库进队，不打断当前任务；当前一轮正常完成后 runner 只取队首一条
//     转成用户消息继续下一轮（逐条发送，绝不把整队一次性灌给模型）；
//   - 页面刷新/关闭、切后台都不影响：队列在 SQLite 里，出队由后端 runner 驱动；
//   - 「立即发送」→ 运行中打断当前一轮，消息以 Priority 优先项入队，runner 退出时立即下发；
//   - 手动停止/出错/面板重启后队列保持暂停（不自动执行），用户可对单条点「立即发送」继续。
const maxQueuedMessages = 20

// queueOrder 优先项排最前，同级按入队顺序 FIFO。
const queueOrder = "priority DESC, id ASC"

// ListQueue 会话排队消息（当前待发送项）。
func (s *Service) ListQueue(sessionID uint) []model.OpsAgentQueueItem {
	items := []model.OpsAgentQueueItem{}
	s.db.Where("session_id = ?", sessionID).Order(queueOrder).Limit(200).Find(&items)
	return items
}

func (s *Service) broadcastQueue(sessionID uint) {
	s.broadcast(map[string]any{"type": "queue", "sessionId": sessionID, "items": s.ListQueue(sessionID)})
}

// EnqueueMessage 排队发送：消息落库后立即广播；若当前没有 runner（请求与轮次结束竞态），
// 顺手触发一次出队，保证消息不会滞留在队列里等下次用户操作。
func (s *Service) EnqueueMessage(sessionID uint, content string) error {
	return s.EnqueueMessageWithAttachments(sessionID, content, nil)
}

// EnqueueMessageWithAttachments 排队发送（可带附件），附件一并持久化，刷新/后台不丢。
func (s *Service) EnqueueMessageWithAttachments(sessionID uint, content string, attachmentIDs []uint) error {
	return s.EnqueueMessageWithRefs(sessionID, content, attachmentIDs, nil)
}

// EnqueueMessageWithRefs 排队发送（可带附件与资源引用）；引用随队列入库，
// 真正出队转成消息时再解析目录内容（排队期间目录可能变化，模型应看到发送时的现状）。
func (s *Service) EnqueueMessageWithRefs(sessionID uint, content string, attachmentIDs []uint, references []model.OpsAgentRef) error {
	if _, err := s.GetSession(sessionID); err != nil {
		return err
	}
	content = strings.TrimSpace(content)
	if content == "" && len(attachmentIDs) == 0 {
		return fmt.Errorf("消息不能为空")
	}
	list, err := s.ValidateAttachments(sessionID, attachmentIDs)
	if err != nil {
		return err
	}
	refs := attachmentRefs(list)
	cleanRefs, refCtx := s.ResolveReferences(references)
	s.queueMu.Lock()
	var n int64
	s.db.Model(&model.OpsAgentQueueItem{}).Where("session_id = ?", sessionID).Count(&n)
	if n >= maxQueuedMessages {
		s.queueMu.Unlock()
		return fmt.Errorf("排队已达上限（%d 条），请等当前任务完成或删除部分排队消息", maxQueuedMessages)
	}
	err = s.db.Create(&model.OpsAgentQueueItem{SessionID: sessionID, Content: content, Attachments: refs, References: cleanRefs, ReferenceContext: refCtx}).Error
	s.queueMu.Unlock()
	if err != nil {
		return err
	}
	s.broadcastQueue(sessionID)
	s.drainQueue(sessionID, false)
	return nil
}

// InterruptSend「立即发送」：空闲时等同 SendMessage；运行中/待确认时打断当前一轮，
// 把消息以优先项入队，runner 退出时由 drainQueue 立即下发（只发这一条）。
// 返回 interrupted=true 表示确实打断了一个正在运行的会话。
func (s *Service) InterruptSend(sessionID uint, content string) (bool, error) {
	return s.InterruptSendWithAttachments(sessionID, content, nil)
}

func (s *Service) InterruptSendWithAttachments(sessionID uint, content string, attachmentIDs []uint) (bool, error) {
	return s.InterruptSendWithRefs(sessionID, content, attachmentIDs, nil)
}

func (s *Service) InterruptSendWithRefs(sessionID uint, content string, attachmentIDs []uint, references []model.OpsAgentRef) (bool, error) {
	content = strings.TrimSpace(content)
	if content == "" && len(attachmentIDs) == 0 {
		return false, fmt.Errorf("消息不能为空")
	}
	list, err := s.ValidateAttachments(sessionID, attachmentIDs)
	if err != nil {
		return false, err
	}
	refs := attachmentRefs(list)
	s.mu.Lock()
	run := s.runs[sessionID]
	s.mu.Unlock()
	if run == nil {
		return false, s.SendMessageWithRefs(sessionID, content, attachmentIDs, references)
	}
	cleanRefs, refCtx := s.ResolveReferences(references)
	s.queueMu.Lock()
	var n int64
	s.db.Model(&model.OpsAgentQueueItem{}).Where("session_id = ?", sessionID).Count(&n)
	if n >= maxQueuedMessages {
		s.queueMu.Unlock()
		return false, fmt.Errorf("排队已达上限（%d 条），请稍后再试", maxQueuedMessages)
	}
	err = s.db.Create(&model.OpsAgentQueueItem{SessionID: sessionID, Content: content, Priority: true, Attachments: refs, References: cleanRefs, ReferenceContext: refCtx}).Error
	s.queueMu.Unlock()
	if err != nil {
		return false, err
	}
	s.broadcastQueue(sessionID)
	run.cancel() // 打断当前一轮；runLoop 退出后 drainQueue 因优先项而立即下发
	return true, nil
}

// PromoteQueued 把某条排队消息改为「立即发送」：运行中打断当前一轮并置为优先项
// （当前正在执行的工具调用会先跑完）；空闲则直接取出这条开跑，其余排队保持原顺序。
// 返回值表示是否打断了一个运行中的会话。
func (s *Service) PromoteQueued(sessionID, itemID uint) (bool, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	var item model.OpsAgentQueueItem
	if err := s.db.Where("id = ? AND session_id = ?", itemID, sessionID).First(&item).Error; err != nil {
		return false, fmt.Errorf("排队消息不存在或已发送")
	}
	s.mu.Lock()
	run := s.runs[sessionID]
	s.mu.Unlock()
	if run != nil {
		// 重新插入为优先项（id 递增 + 优先排序 ⇒ 排在所有同级项之前）
		if err := s.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Delete(&model.OpsAgentQueueItem{}, item.ID).Error; err != nil {
				return err
			}
			return tx.Create(&model.OpsAgentQueueItem{SessionID: sessionID, Content: item.Content, Priority: true, Attachments: item.Attachments, References: item.References, ReferenceContext: item.ReferenceContext}).Error
		}); err != nil {
			return false, err
		}
		s.broadcastQueue(sessionID)
		run.cancel()
		return true, nil
	}
	var row model.OpsAgentMessage
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		row = model.OpsAgentMessage{SessionID: sessionID, Role: "user", Content: item.Content, Attachments: item.Attachments, References: item.References, ReferenceContext: item.ReferenceContext}
		if err := tx.Create(&row).Error; err != nil {
			return err
		}
		return tx.Delete(&model.OpsAgentQueueItem{}, item.ID).Error
	}); err != nil {
		return false, fmt.Errorf("排队消息落库失败: %w", err)
	}
	s.broadcastMessage(&row)
	s.broadcastQueue(sessionID)
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return false, err
	}
	if err := s.StartRunner(sess); err != nil {
		s.finish(sessionID, "error", err.Error())
		return false, err
	}
	return false, nil
}

// RemoveQueued 取消一条排队消息（已出队的项会返回「不存在或已发送」）。
func (s *Service) RemoveQueued(sessionID, itemID uint) error {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	res := s.db.Where("id = ? AND session_id = ?", itemID, sessionID).Delete(&model.OpsAgentQueueItem{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("排队消息不存在或已发送")
	}
	s.broadcastQueue(sessionID)
	return nil
}

// takeQueueItem 取队首完整行并把内容转成用户消息（同一事务：消息落库 + 出队）。
// 事务失败时排队项保留，避免"删了队列却没写成消息"的静默丢失。
func (s *Service) takeQueueItem(sessionID uint) (*model.OpsAgentQueueItem, bool, error) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	return s.takeQueueItemLocked(sessionID)
}

// takeQueueItemLocked 调用方必须持 queueMu。
func (s *Service) takeQueueItemLocked(sessionID uint) (*model.OpsAgentQueueItem, bool, error) {
	var head model.OpsAgentQueueItem
	var msg model.OpsAgentMessage
	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("session_id = ?", sessionID).Order(queueOrder).First(&head).Error; err != nil {
			return err
		}
		msg = model.OpsAgentMessage{
			SessionID: sessionID, Role: "user", Content: head.Content, Attachments: head.Attachments,
			References: head.References, ReferenceContext: head.ReferenceContext,
		}
		if err := tx.Create(&msg).Error; err != nil {
			return err
		}
		return tx.Delete(&model.OpsAgentQueueItem{}, head.ID).Error
	})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	s.broadcastMessage(&msg)
	s.broadcastQueue(sessionID)
	return &head, true, nil
}

// drainQueue 无 runner 时取出队首一条转为用户消息并启动新一轮；已有 runner 则由它轮次间消费。
// allowPaused=false 时 interrupted/error 会话保持排队（手动停止/出错后不自动执行）；
// allowPaused=true 时优先项（用户点了「立即发送」）即使会话刚被中断也继续下发。
func (s *Service) drainQueue(sessionID uint, allowPaused bool) {
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	s.mu.Lock()
	_, running := s.runs[sessionID]
	s.mu.Unlock()
	if running {
		return
	}
	var head model.OpsAgentQueueItem
	if err := s.db.Where("session_id = ?", sessionID).Order(queueOrder).First(&head).Error; err != nil {
		return
	}
	sess, err := s.GetSession(sessionID)
	if err != nil {
		return
	}
	if (sess.Status == "interrupted" || sess.Status == "error") && !(allowPaused && head.Priority) {
		return
	}
	if _, ok, err := s.takeQueueItemLocked(sessionID); err != nil {
		s.finish(sessionID, "error", "排队消息落库失败: "+err.Error())
		return
	} else if !ok {
		return
	}
	if err := s.StartRunner(sess); err != nil {
		s.finish(sessionID, "error", err.Error())
	}
}

// 审批卡与工具行使用同一套脱敏：凭据字段变 ***，命令/路径/参数仍可见；
// 无法解析的输入不回显。
// 不能只保留白名单字段，否则 host_exec 的 command 也成了 ***，用户无法判断要批准什么。
func approvalArgs(raw string) string {
	var probe map[string]any
	if json.Unmarshal([]byte(raw), &probe) != nil || probe == nil {
		return "…"
	}
	// 审批展示完整参数，历史工具行仍然只留脱敏摘要。
	data, _ := json.Marshal(sanitizeArgMap(probe, len(raw), false))
	return string(data)
}

// ActiveApproval 返回当前可领取卡片的副本，不依赖会话状态或历史消息。
func (s *Service) ActiveApproval(sessionID uint) *ApprovalCard {
	s.mu.Lock()
	run := s.runs[sessionID]
	s.mu.Unlock()
	if run == nil {
		return nil
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	p := run.pending
	if p == nil || p.ctx.Err() != nil || !time.Now().Before(p.deadline) {
		return nil
	}
	card := p.card
	return &card
}

// Confirm 只接受客户端实际展示的卡片身份；模型可复用 callID，故还须比对持久化消息 ID。
func (s *Service) Confirm(sessionID uint, callID string, messageID uint, approve bool) error {
	return s.ConfirmWithFeedback(sessionID, callID, messageID, approve, "")
}

func (s *Service) ConfirmWithFeedback(sessionID uint, callID string, messageID uint, approve bool, feedback string) error {
	feedback = strings.TrimSpace(feedback)
	if feedback != "" && (approve || utf8.RuneCountInString(feedback) > 2000) {
		return gorm.ErrInvalidData
	}
	s.mu.Lock()
	run := s.runs[sessionID]
	s.mu.Unlock()
	if run == nil || strings.TrimSpace(callID) == "" || messageID == 0 {
		return ErrApprovalInactive
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	p := run.pending
	if p == nil || p.card.CallID != callID || p.card.MessageID != messageID {
		return ErrApprovalInactive
	}
	decision := approvalDenied
	if approve {
		decision = approvalGranted
	} else if feedback != "" {
		decision = approvalRevised
		run.revisionRequest = feedback
	}
	if run.resolveApprovalLocked(p, decision) != decision {
		return ErrApprovalInactive
	}
	return nil
}

// 调用方持有 run.mu 且已核对 pending == p；领取、撤卡与通知等待方只有一个赢家。
func (run *sessionRun) resolveApprovalLocked(p *pendingAction, decision approvalDecision) approvalDecision {
	if p.ctx.Err() != nil {
		decision = approvalStopped
	} else if !time.Now().Before(p.deadline) {
		decision = approvalExpired
	}
	run.pending = nil
	p.result <- decision
	return decision
}

func (s *Service) waitForApproval(ctx context.Context, run *sessionRun, card ApprovalCard, timeout time.Duration) approvalDecision {
	if ctx.Err() != nil {
		return approvalStopped
	}
	p := &pendingAction{card: card, ctx: ctx, deadline: time.Now().Add(timeout), result: make(chan approvalDecision, 1)}
	run.mu.Lock()
	run.pending = p
	run.mu.Unlock()
	// 开卡、撤卡均由同一 runner 顺序广播，下一张卡不会被上一张的迟到撤卡覆盖。
	s.broadcast(map[string]any{"type": "approval", "sessionId": card.SessionID, "activeApproval": card})
	defer s.broadcast(map[string]any{"type": "approval", "sessionId": card.SessionID, "activeApproval": nil})
	s.setStatus(card.SessionID, "waiting_confirm", "")
	timer := time.NewTimer(time.Until(p.deadline))
	defer timer.Stop()
	var decision approvalDecision
	select {
	case decision = <-p.result:
		return decision
	case <-timer.C:
		decision = approvalExpired
	case <-ctx.Done():
		decision = approvalStopped
	}
	run.mu.Lock()
	if run.pending == p {
		run.resolveApprovalLocked(p, decision)
	}
	run.mu.Unlock()
	return <-p.result // 若客户端已先领取，则沿用其决策，不覆盖成超时。
}

// Stop 停止运行中的会话（含后台子代理与后台命令）。父轮次已结束但后台任务仍在跑时也允许停止。
func (s *Service) Stop(sessionID uint) error {
	// 与 startRunner 互斥：收尾旧会话时不能碰到优先消息刚启动的新批次。
	s.mu.Lock()
	defer s.mu.Unlock()
	run := s.runs[sessionID]
	canceledChildren := s.cancelSubAgents(sessionID)
	canceledJobs := s.cancelSessionJobs(sessionID, "会话已停止")
	if run == nil {
		if canceledChildren == 0 && canceledJobs == 0 {
			var n int64
			if err := s.db.Model(&model.OpsAgentSession{}).Where("id = ? AND status IN ?", sessionID, []string{"running", "waiting_confirm"}).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("会话不在运行中")
			}
		}
		if err := s.settleToolBatch(sessionID, 0); err != nil {
			return err
		}
	} else {
		run.cancel() // 活跃 runner 自己在退出时结算其批次。
	}
	s.setStatus(sessionID, "interrupted", "已手动停止")
	return nil
}

func (s *Service) DeleteSession(sessionID uint) error {
	s.mu.Lock()
	running := s.runs[sessionID] != nil
	s.mu.Unlock()
	if running {
		return fmt.Errorf("会话正在运行，请先停止")
	}
	// 子代理会话是父会话的附属记录：随父会话一起删除（消息/附件/队列都不保留）。
	// 有子代理仍在后台跑时拒绝删除，避免 goroutine 与级联删除竞争。
	var liveChildren int64
	s.db.Model(&model.OpsAgentSession{}).Where("parent_id = ? AND status = ?", sessionID, "running").Count(&liveChildren)
	if liveChildren > 0 || s.hasRunningSubAgents(sessionID) || s.hasRunningCommandJobs(sessionID) {
		return fmt.Errorf("会话有后台任务正在运行，请先停止")
	}
	var children []model.OpsAgentSession
	s.db.Where("parent_id = ?", sessionID).Find(&children)
	for _, c := range children {
		s.db.Where("session_id = ?", c.ID).Delete(&model.OpsAgentMessage{})
		s.db.Where("session_id = ?", c.ID).Delete(&model.OpsAgentQueueItem{})
		s.db.Where("session_id = ?", c.ID).Delete(&model.OpsAgentDraft{})
		s.db.Where("session_id = ?", c.ID).Delete(&model.OpsAgentFileChange{})
		s.db.Where("session_id = ?", c.ID).Delete(&model.OpsAgentJob{})
		s.DeleteSessionAttachments(c.ID)
		s.db.Delete(&model.OpsAgentSession{}, c.ID)
	}
	s.db.Where("session_id = ?", sessionID).Delete(&model.OpsAgentMessage{})
	s.db.Where("session_id = ?", sessionID).Delete(&model.OpsAgentQueueItem{})
	s.db.Where("session_id = ?", sessionID).Delete(&model.OpsAgentDraft{})
	s.db.Where("session_id = ?", sessionID).Delete(&model.OpsAgentFileChange{})
	s.db.Where("session_id = ?", sessionID).Delete(&model.OpsAgentJob{})
	s.DeleteSessionAttachments(sessionID)
	return s.db.Delete(&model.OpsAgentSession{}, sessionID).Error
}

// RunningCount 运行中/待确认的会话数（顶栏角标）。子代理会话不计入（它们属于父会话的运行）。
func (s *Service) RunningCount() int64 {
	var n int64
	s.db.Model(&model.OpsAgentSession{}).Where("status IN ? AND parent_id IS NULL", []string{"running", "waiting_confirm"}).Count(&n)
	return n
}

// SessionContext 会话上下文用量估算（工作台显示）。
// 口径与实际请求一致：按 buildContext 输出（压缩摘要已替代对应原始段）估算，limit 为窗口配置。
func (s *Service) SessionContext(id uint) (int, int) {
	limit := s.contextLimit()
	sess, err := s.GetSession(id)
	if err != nil {
		return 0, limit
	}
	hosts, domains, _ := s.panelContext()
	msgs := s.buildContext(sess, hosts, domains)
	var tools []llm.Tool
	if s.reg != nil {
		tools = toLLMTools(s.buildToolset(sess.DefenseMode, s.AgentConfig().AllowSSHExec, isBackgroundSession(sess)))
	}
	// 与实际请求同口径：消息 + 工具表。
	return estimateMessagesTokens(msgs) + estimateToolsTokens(tools), limit
}

// ===================== 执行循环 =====================

// runLoop agentic 主循环：模型 ↔ 工具，逐轮落库推送；confirm 模式下处置调用挂起等待确认。
func (s *Service) runLoop(id uint, ctx context.Context, run *sessionRun) {
	started := time.Now()
	steps := 0
	usageTotal := 0
	var activeBatch uint
	defer func() {
		slog.Info("智能体会话结束", "session", id, "status", "loop-exit",
			"elapsed", time.Since(started).Round(time.Second), "steps", steps, "tokens", usageTotal)
	}()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("智能体会话异常退出", "session", id, "panic", r)
			s.finish(id, "error", fmt.Sprintf("内部异常: %v", r))
		}
		// 优先消息可能马上启动下一个 runner，先结算上一批没有走完的调用。
		s.settleOnExit(id, activeBatch)
		// 兜底终态：runLoop 任何 return 路径都必须离开 running/waiting_confirm，
		// 否则前端会把已停止的会话一直显示为「正在思考」。
		// 例外：仍有后台子代理在跑——父会话有意保持 running（无 runner），
		// 由子代理完成通知重新拉起（见 subagent.go 的 wakeSubAgentParent）。
		var stillRunning int64
		s.db.Model(&model.OpsAgentSession{}).
			Where("id = ? AND status IN ?", id, []string{"running", "waiting_confirm"}).
			Count(&stillRunning)
		if stillRunning > 0 && !s.hasRunningSubAgents(id) && !s.hasRunningCommandJobs(id) {
			s.finish(id, "error", "会话执行器异常退出")
		}
		s.finishRun(ctx, run, started, steps, usageTotal)
		s.mu.Lock()
		delete(s.runs, id)
		s.mu.Unlock()
		// 出队兜底：正常完成后的竞态入队由这里补发；手动停止/出错只发优先项（其余保持排队）
		s.drainQueue(id, true)
	}()
	initial, err := s.GetSession(id)
	if err != nil {
		s.batchFailed(id, err)
		return
	}
	run.record = model.OpsRun{SessionID: id, Source: initial.Source, Mode: initial.DefenseMode, Status: "running"}
	if err := s.db.Create(&run.record).Error; err != nil {
		s.batchFailed(id, err)
		return
	}
	run.guard = guardFor(initial)
	if run.guard.duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, run.guard.duration)
		defer cancel()
	}
	for {
		if ctx.Err() != nil {
			s.finish(id, "interrupted", "已手动停止")
			return
		}
		if run.guard.steps > 0 && steps >= run.guard.steps {
			s.stopBudget(id)
			return
		}
		// 轮次边界领取已完成子代理/后台命令的通知（写成 event 消息）；只在工具协议完整时插入，
		// 不会出现在 tool_calls 与工具结果之间。
		s.drainSubAgentNotices(id)
		s.drainCommandNotices(id)
		if _, err := s.settleDeployments(ctx, run, false); err != nil {
			if errors.Is(err, errDeploymentHalted) {
				s.haltChange(id)
				return
			}
			s.batchFailed(id, err)
			return
		}
		sess, err := s.GetSession(id)
		if err != nil {
			return
		}
		cfg, err := s.LLMDetail()
		if err != nil {
			s.fail(id, err)
			return
		}
		// 思考强度只用于本轮对话调用；上下文压缩（摘要）保持服务端默认，避免摘要也烧高思考。
		chatCfg := cfg
		chatCfg.ReasoningEffort = effortForRequest(s.resolveEffortForSession(sess.ReasoningEffort))
		hosts, siteDomains, _ := s.panelContext()
		var rows []model.OpsAgentMessage
		var messages []llm.Message
		loadHistory := func() bool {
			var readErr error
			rows, readErr = s.prepareWindow(ctx, sess, cfg)
			if readErr != nil {
				s.historyReadFailed(id, ctx, readErr)
				return false
			}
			messages = s.buildContextFromRows(sess, hosts, siteDomains, rows)
			return true
		}
		if !loadHistory() {
			return
		}
		limit := s.contextLimit()
		threshold := compactionThresholdTokens(limit)
		target := compactionTargetTokens(limit)
		tools := toLLMTools(s.buildToolset(sess.DefenseMode, s.AgentConfig().AllowSSHExec, isBackgroundSession(sess)))
		// 真实请求 = 消息 + 工具表；工具表能占几万 token，漏算会让压缩总是慢半拍。
		toolsTokens := estimateToolsTokens(tools)
		requestTokens := func() int {
			return estimateMessagesTokens(messages) + toolsTokens
		}

		// 触发：行数兜底（防止 400 行窗口硬截断丢早期上下文）或 token 越过分级阈值。
		needCompact := len(rows) > compactionTriggerRows
		if threshold > 0 && requestTokens() > threshold {
			needCompact = true
		}
		if needCompact {
			// 一次压缩只消掉一段；超出窗口很多时必须连续压到目标水位以下，
			// 否则下一轮请求注定被模型拒绝，白等一次超时。
			for i := 0; i < maxCompactionsPerRound; i++ {
				ok, cerr := s.compactContext(sess, ctx, cfg, rows)
				if !ok {
					if cerr != nil {
						slog.Warn("上下文压缩失败，保持原上下文继续", "session", id, "err", cerr)
					}
					break
				}
				if !loadHistory() {
					return
				}
				// 目标水位（阈值的75%）而不是刚好卡在阈值上：否则下一轮立刻再次触发，
				// 形成「压完就压」的抖动。
				if len(rows) <= compactionTriggerRows && (target <= 0 || requestTokens() <= target) {
					break
				}
			}
		}

		// 流式调用：正文/思考增量经 sink 合并广播（delta 帧），定稿在调用结束后统一落库。
		// 自愈重试（最多 3 轮，不退避），保证"卡住"总能恢复：
		//   - 流式空闲挂死（ErrStreamIdle）：先定稿已流出的半截内容为独立一行，立即重试重新生成；
		//   - 上下文超限（ErrContextLength）：压缩后重试，每轮重新估计，压到能放下为止；
		// 3 轮仍失败才真正终止会话（fail）——宁可明确失败可续聊，不再无限卡住。
		var resp llm.Message
		var sink *streamSink
		callErr := error(nil)
		callOK := false
		for attempt := 0; attempt < 3; attempt++ {
			sink = newStreamSink(s, id)
			var err error
			resp, err = s.llm.ChatStream(ctx, chatCfg, messages, tools, sink.delta)
			if err == nil {
				callOK = true
				break
			}
			if ctx.Err() != nil {
				sink.finish("")
				s.finish(id, "interrupted", "已手动停止")
				return
			}
			if errors.Is(err, llm.ErrStreamIdle) {
				sink.finish("") // 半截内容定稿保留；重试走新行重新生成，不会向前端重复推送
				slog.Warn("模型流式响应空闲超时，定稿半截内容后自动重试", "session", id, "attempt", attempt+1)
				callErr = err // 三次都空闲时不能让 callErr 保持 nil（fail 需要明确错误）
				continue
			}
			if errors.Is(err, llm.ErrContextLength) {
				ok, cerr := s.compactContext(sess, ctx, cfg, rows)
				if ctx.Err() != nil {
					s.finish(id, "interrupted", "已手动停止")
					return
				}
				if ok {
					if !loadHistory() {
						return
					}
					slog.Warn("模型报上下文超限，已压缩上下文后重试", "session", id, "attempt", attempt+1)
					continue
				}
				if cerr != nil {
					err = fmt.Errorf("上下文超限且自动压缩失败（%v），请手动精简会话或调大模型上下文窗口", cerr)
				}
				callErr = err
				break
			}
			callErr = err
			break
		}
		if !callOK {
			// 已流出的部分内容先定稿保留（无增量时为空操作），再走失败收尾
			sink.finish("")
			s.fail(id, callErr)
			return
		}
		// 广播当前上下文用量（composer 实时显示）
		s.broadcast(map[string]any{"type": "context", "sessionId": id,
			"tokens": requestTokens(), "limit": limit})
		steps++ // 一次成功的模型调用算一步
		used := resp.Usage.TotalTokens
		if used <= 0 {
			used = requestTokens() + estimateMessagesTokens([]llm.Message{resp})
		}
		usageTotal += used

		// 助手消息（可能带工具调用请求）定稿推送：流式行整行替换；纯工具调用（无正文增量）时补建行
		if len(resp.ToolCalls) > maxToolCallsPerTurn {
			slog.Warn("单轮工具调用过多，已截断", "session", id, "calls", len(resp.ToolCalls), "limit", maxToolCallsPerTurn)
			resp.ToolCalls = resp.ToolCalls[:maxToolCallsPerTurn]
		}
		var batch []registeredCall
		if len(resp.ToolCalls) == 0 {
			sink.finish("")
		} else {
			batch, err = sink.register(resp.ToolCalls)
			if err != nil {
				sink.finish("") // 只保留流出的正文，不留下未登记的工具声明
				s.batchFailed(id, err)
				return
			}
			activeBatch = batch[0].BatchID
		}
		if run.guard.tokens > 0 && usageTotal > run.guard.tokens {
			s.stopBudget(id)
			return
		}
		if len(resp.ToolCalls) == 0 {
			// 本轮正常完成：先领取子代理/后台命令完成通知（有通知就让模型继续下一轮看到结果）；
			// 若还有排队消息，只取队首一条继续。
			if ctx.Err() != nil { // 恰好此刻被停止/打断：不要消费排队消息，交给 defer 的优先项逻辑
				s.finish(id, "interrupted", "已手动停止")
				return
			}
			if n := s.drainSubAgentNotices(id); n > 0 {
				continue
			}
			if n := s.drainCommandNotices(id); n > 0 {
				continue
			}
			if _, ok, err := s.takeQueueItem(id); err != nil {
				s.fail(id, fmt.Errorf("排队消息落库失败: %w", err))
				return
			} else if ok {
				continue
			}
			// 仍有后台命令/子代理在跑时不允许直接收尾：先插系统提醒，让模型 await 或 cancel。
			// 连续无视提醒（例如模型只回文本不调用工具）则系统自动等待兜底，避免无限循环。
			if pending := s.pendingBackgroundTasks(id); len(pending) > 0 {
				if run.backgroundNudges < maxBackgroundNudges {
					run.backgroundNudges++
					s.addMessage(id, "event", formatBackgroundNudge(pending), metaBackgroundNoticeJSON(backgroundNoticeUnfinished), "", "")
					continue
				}
				s.addMessage(id, "event",
					fmt.Sprintf("【系统】检测到仍有 %d 个后台任务在运行，模型连续 %d 次未调用 await/cancel；系统将自动等待（最长 %s），仍未完成则终止剩余任务。",
						len(pending), maxBackgroundNudges, backgroundAutoWait),
					metaBackgroundNoticeJSON(backgroundNoticeWaiting), "", "")
				text, noticeKind, ok := s.autoWaitPending(ctx, id, backgroundAutoWait)
				if !ok {
					s.finish(id, "interrupted", "已手动停止")
					return
				}
				s.addMessage(id, "event", text, metaBackgroundNoticeJSON(noticeKind), "", "")
				continue
			}
			run.backgroundNudges = 0
			// 收尾前再领一次：后台任务可能恰好在「检查运行中」与 idle 之间完成，避免漏唤醒。
			if n := s.drainSubAgentNotices(id); n > 0 {
				continue
			}
			if n := s.drainCommandNotices(id); n > 0 {
				continue
			}
			if changed, err := s.settleDeployments(ctx, run, true); err != nil {
				if errors.Is(err, errDeploymentHalted) {
					s.haltChange(id)
					return
				}
				s.batchFailed(id, err)
				return
			} else if changed {
				s.addMessage(id, "event", "部署任务已有新验收证据。请依据后端记录更新结论，不要重复提交任务。", "", "", "")
				continue
			}
			if ctx.Err() != nil {
				continue
			}
			s.finish(id, "idle", "")
			return
		}
		for _, call := range batch {
			steps++
			if run.guard.steps > 0 && steps > run.guard.steps {
				s.stopBudget(id)
				return
			}
			if stop := s.execCall(id, sess, ctx, run, call); stop {
				return
			}
			if run.revisionRequest != "" {
				// 旧计划中尚未分派的同批调用全部作废，再把用户意见交给模型重新规划。
				if err := s.settleToolBatch(id, activeBatch); err != nil {
					s.batchFailed(id, err)
					return
				}
				if row := s.addMessage(id, "user", run.revisionRequest, "", "", ""); row == nil || row.ID == 0 {
					s.batchFailed(id, gorm.ErrInvalidData)
					return
				}
				run.revisionRequest = ""
				break
			}
		}
		activeBatch = 0
	}
}

// contextLimit 当前使用提供商的上下文窗口（tokens），未配置时默认 300k。
func (s *Service) contextLimit() int {
	st := s.loadLLMSetting()
	if idx := st.activeIndex(); idx >= 0 {
		if limit := st.Providers[idx].ContextTokens; limit > 0 {
			return limit
		}
	}
	return defaultContextTokens
}

// execCall 执行一次工具调用（含 confirm 门控）。返回 true 表示会话已终止（停止/异常）。
func (s *Service) execCall(id uint, sess *model.OpsAgentSession, ctx context.Context, run *sessionRun, call registeredCall) bool {
	if ctx.Err() != nil {
		s.finish(id, "interrupted", "已手动停止")
		return true
	}
	t := lookupTool(s, call.Name)
	if call.Name == "host_exec" && sess.DefenseMode == ModeAuto {
		hostTool := hostExecTool()
		t = &hostTool
	}
	if t == nil {
		if err := s.writeCall(call, "工具不存在: "+call.Name, metaToolJSON(call.ID)); err != nil {
			return s.batchFailed(id, err)
		}
		return false
	}
	// 插件工具已收纳：工具表里不存在这些名字，直调只可能是模型幻觉或历史消息。
	// 在执行/确认之前直接返回引导，避免让用户为一个注定失败的调用点确认。
	if t.Group != "" {
		msg := "该工具属于收纳组 " + t.Group + "，请先调用 " + mcp.ExpandToolsName +
			" 展开，再用 " + mcp.CallToolName + " 调用。"
		if err := s.writeCall(call, msg, metaToolJSON(call.ID)); err != nil {
			return s.batchFailed(id, err)
		}
		return false
	}
	// call_tool 的确认门控必须看内层目标工具与目标 action：外层入口是非处置工具，
	// 但目标可能是删除/恢复/防火墙应用等危险动作。
	confirmTool, confirmAction, confirmLabel := *t, callAction(call.Arguments), call.Name
	var args map[string]any
	if call.Arguments != "" && json.Unmarshal([]byte(call.Arguments), &args) != nil {
		return s.writeCallOrStop(call, i18n.L("opsagent.ops.invalid", nil), metaToolJSON(call.ID))
	}
	if call.Name == mcp.CallToolName {
		if target, innerArgs, err := mcp.ResolveNested(s.reg, args); err == nil {
			confirmTool = agentToolOf(target)
			confirmAction = target.ActionName(innerArgs)
			confirmLabel = target.Name
			args = innerArgs
		}
	}
	spec, known := mcp.ResolveToolActionSpec(confirmTool.Actions, confirmTool.Mutating, confirmTool.Destructive, confirmAction)
	write := known && (spec.Mutating || spec.Destructive) && sess.DefenseMode != ModeObserve
	if isBackgroundSession(sess) && !run.guard.allow(call, write) {
		s.stopBudget(id)
		return true
	}
	var plan *ChangePlan
	if write {
		var err error
		plan, err = s.planChange(sess, run, call, confirmTool, confirmAction, spec, args)
		if err != nil {
			return s.batchFailed(id, err)
		}
		// 异常/停止不能让审批或派发阶段永远挂起；后台命令由其任务句柄结算。
		defer func() {
			if plan.Status == "planned" {
				plan.Approval = "stopped"
				if err := s.transition(plan, "rejected"); err != nil {
					slog.Warn("取消变更计划失败", "err", err)
				}
			}
		}()
	}
	if needsConfirm(sess.DefenseMode, confirmTool, confirmAction) {
		// 只有本批次尚未分派的原行才能开卡；不另建审批行，也不重新领取历史结果。
		r := call.query(s.db).Where("meta = ?", metaPhaseJSON(call.ID, "declared", false)).
			Update("meta", metaPhaseJSON(call.ID, "approval", true))
		if err := updatedOne(r); err != nil {
			return s.batchFailed(id, err)
		}
		s.broadcastCall(call)
		card := ApprovalCard{SessionID: id, CallID: call.ID, MessageID: call.RowID, ToolName: confirmLabel, ToolArgs: approvalArgs(call.Arguments)}
		if plan != nil {
			preview := *plan
			card.Plan = &preview
		}
		decision := s.waitForApproval(ctx, run, card, confirmWaitTimeout)
		if decision != approvalGranted {
			key := "opsagent.approval_denied"
			switch decision {
			case approvalRevised:
				key = "opsagent.approval_revised"
			case approvalExpired:
				key = "opsagent.approval_expired"
			case approvalStopped:
				key = "opsagent.approval_stopped"
			}
			if plan != nil {
				plan.Approval = strings.TrimPrefix(key, "opsagent.approval_")
				if err := s.transition(plan, "rejected"); err != nil {
					return s.batchFailed(id, err)
				}
			}
			if err := s.writeCall(call, i18n.L(key, nil), metaToolJSON(call.ID)); err != nil {
				return s.batchFailed(id, err)
			}
			if decision != approvalRevised {
				run.revisionRequest = ""
			}
			if decision == approvalStopped {
				s.finish(id, "interrupted", i18n.L(key, nil))
				return true
			}
		}
		s.setStatus(id, "running", "")
		if decision != approvalGranted {
			return false
		}
	}
	if ctx.Err() != nil {
		s.finish(id, "interrupted", "已手动停止")
		return true
	}
	if err := s.dispatchCall(call); err != nil {
		return s.batchFailed(id, err)
	}
	if plan != nil {
		if err := s.transition(plan, "executing"); err != nil {
			return s.batchFailed(id, err)
		}
	}
	switch call.Name {
	case "ask_user":
		return s.execAsk(id, sess, ctx, run, call)
	case "subagent":
		return s.execSubAgent(id, sess, ctx, call)
	case "await", "subagent_wait":
		return s.execAwait(id, sess, ctx, call)
	case "host_exec":
		if plan != nil && (!s.stillCurrent(plan) || sess.DefenseMode != ModeAuto && !s.AgentConfig().AllowSSHExec) {
			if err := s.transition(plan, "conflict"); err != nil {
				return s.batchFailed(id, err)
			}
			return s.writeCallOrStop(call, i18n.L("opsagent.ops.conflict", nil), metaToolJSON(call.ID))
		}
		stop := s.execHostExec(id, sess, ctx, call)
		if !stop && plan != nil && isBackgroundSession(sess) {
			var result model.OpsChange
			if err := s.db.Select("status,evidence").First(&result, plan.ID).Error; err != nil {
				return s.batchFailed(id, err)
			}
			if result.Status != "executing" {
				run.guard.observe(toolOutcome{Text: result.Evidence, Failed: result.Status == "failed", Unknown: result.Status == "unknown"})
			}
		}
		return stop
	}
	out, err := s.executeChange(ctx, sess, call, plan)
	if err != nil {
		return s.batchFailed(id, err)
	}
	if plan != nil && plan.app != nil && plan.app.pending && plan.Status == "unverified" {
		run.deployments = append(run.deployments, plan)
	}
	if isBackgroundSession(sess) {
		run.guard.observe(out)
	}
	if err := s.writeOutcome(call, out); err != nil {
		return s.batchFailed(id, err)
	}
	if plan != nil && plan.haltsRun() {
		s.haltChange(id)
		return true
	}
	return false
}

// isFileMutatingTool 产生文件变更的工具名。
func isFileMutatingTool(name string) bool {
	return name == "write_file" || name == "edit_file"
}

// fileChangeSucceeded 判断工具结果是否代表真正写盘成功。
// 工具成功时统一返回紧凑 JSON {"ok":true,...}；错误分支是「错误: …」文本或 {"ok":false}。
func fileChangeSucceeded(text string) bool {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "{") {
		return false
	}
	var out struct {
		OK bool `json:"ok"`
	}
	if json.Unmarshal([]byte(text), &out) != nil {
		return false
	}
	return out.OK
}

// fail 模型调用失败：助手消息留痕 + 会话置 error。
func (s *Service) fail(id uint, err error) {
	slog.Warn("智能体会话失败", "session", id, "err", err)
	// 模型不可用时继续跑后台子代理/命令没有意义（还会占资源），随失败一并取消。
	s.cancelSubAgents(id)
	s.cancelSessionJobs(id, "模型调用失败，会话已终止")
	s.addMessage(id, "assistant", "⚠ 调用模型失败："+err.Error(), "", "", "")
	s.finish(id, "error", err.Error())
}

// finish 终态转移并广播。
func (s *Service) finish(id uint, status, errMsg string) {
	s.db.Model(&model.OpsAgentSession{}).Where("id = ?", id).
		Updates(map[string]any{"status": status, "error": errMsg})
	s.broadcast(map[string]any{"type": "status", "sessionId": id, "status": status, "error": errMsg})
	// 终态校准上下文用量：本轮助手回复（若有）已经落库，按实际会话上下文重算一次再推送，
	// 避免 composer 的占用环停在「本轮请求发出前」的旧值，也与重新打开会话时的详情报文一致。
	if tokens, lim := s.SessionContext(id); tokens > 0 && lim > 0 {
		s.broadcast(map[string]any{"type": "context", "sessionId": id, "tokens": tokens, "limit": lim})
	}
}

func (s *Service) setStatus(id uint, status, errMsg string) {
	updates := map[string]any{"status": status}
	if errMsg == "" {
		updates["error"] = ""
	} else {
		updates["error"] = errMsg
	}
	s.db.Model(&model.OpsAgentSession{}).Where("id = ?", id).Updates(updates)
	s.broadcast(map[string]any{"type": "status", "sessionId": id, "status": status, "error": errMsg})
}

// ===================== 消息持久化 =====================

func (s *Service) addMessage(sessionID uint, role, content, meta, toolName, toolArgs string) *model.OpsAgentMessage {
	return s.addMessageFull(sessionID, role, content, "", meta, toolName, toolArgs)
}

func (s *Service) addMessageFull(sessionID uint, role, content, reasoning, meta, toolName, toolArgs string) *model.OpsAgentMessage {
	return s.addMessageWithAttachments(sessionID, role, content, reasoning, meta, toolName, toolArgs, nil, nil, "")
}

func (s *Service) addMessageWithAttachments(sessionID uint, role, content, reasoning, meta, toolName, toolArgs string, attachments []model.OpsAgentAttachmentRef, references []model.OpsAgentRef, referenceContext string) *model.OpsAgentMessage {
	row := model.OpsAgentMessage{
		SessionID: sessionID, Role: role, Content: content, Reasoning: reasoning, Meta: meta,
		ToolName: trunc(toolName, 128), ToolArgs: trunc(sanitizeToolArgs(toolArgs), 2000),
		Attachments: attachments, References: references, ReferenceContext: referenceContext,
	}
	if err := s.createMessageWithRetry(&row); err != nil {
		slog.Error("智能体会话消息写入失败", "session", sessionID, "err", err)
		return &row
	}
	s.broadcastMessage(&row)
	return &row
}

// createMessageWithRetry 消息落库带短暂重试：SQLite busy/lock 等瞬时错误不应直接把消息丢掉。
func (s *Service) createMessageWithRetry(row *model.OpsAgentMessage) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = s.db.Create(row).Error; err == nil {
			return nil
		}
		if attempt < 2 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	return err
}

func (s *Service) broadcastMessage(row *model.OpsAgentMessage) {
	if row == nil || row.ID == 0 {
		return
	}
	s.broadcast(map[string]any{"type": "message", "sessionId": row.SessionID, "message": row})
}

func (s *Service) updateMessage(id uint, content, meta string) {
	s.db.Model(&model.OpsAgentMessage{}).Where("id = ?", id).Updates(map[string]any{"content": content, "meta": meta})
	var row model.OpsAgentMessage
	if err := s.db.First(&row, id).Error; err == nil {
		s.broadcast(map[string]any{"type": "message", "sessionId": row.SessionID, "message": row})
	}
}

// updateAssistant 定稿流式助手行：完整正文/推理/工具调用 meta 一次性落库并广播整行替换。
func (s *Service) updateAssistant(id uint, content, reasoning, meta string) {
	s.db.Model(&model.OpsAgentMessage{}).Where("id = ?", id).
		Updates(map[string]any{"content": content, "reasoning": reasoning, "meta": meta})
	var row model.OpsAgentMessage
	if err := s.db.First(&row, id).Error; err == nil {
		s.broadcast(map[string]any{"type": "message", "sessionId": row.SessionID, "message": row})
	}
}

// streamSink 一轮流式模型响应的落库/广播聚合器（每个 LLM 轮一个）。
// 首个增量到达时才建 assistant 行（此前失败不留垃圾行），正文首段随行落库保证中途刷新可见；
// 增量按 streamFlushWindow 合并成 WS delta 帧广播，并按 streamPersistEvery 静默落库；
// finish 定稿：完整 content/reasoning/meta 一次性落库并广播 message 帧（整行替换语义）。
type streamSink struct {
	svc         *Service
	sessionID   uint
	mu          sync.Mutex
	rowID       uint
	content     strings.Builder
	reasoning   strings.Builder
	pendC       strings.Builder
	pendR       strings.Builder
	timer       *time.Timer
	lastPersist time.Time
}

func newStreamSink(svc *Service, sessionID uint) *streamSink {
	return &streamSink{svc: svc, sessionID: sessionID, lastPersist: time.Now()}
}

// delta 实现 llm.ChatStream 的增量回调；返回 nil 表示继续流式。
func (k *streamSink) delta(d llm.StreamDelta) error {
	kind, text := d.Kind, d.Text
	if text == "" {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.rowID == 0 {
		// 首个增量：建行（meta 带 streaming 标记供前端识别流式行）
		if kind == "content" {
			k.content.WriteString(text)
			if row := k.svc.addMessage(k.sessionID, "assistant", text, metaStreamingJSON(), "", ""); row.ID > 0 {
				k.rowID = row.ID
			}
			return nil
		}
		k.reasoning.WriteString(text)
		k.pendR.WriteString(text)
		if row := k.svc.addMessage(k.sessionID, "assistant", "", metaStreamingJSON(), "", ""); row.ID > 0 {
			k.rowID = row.ID
			k.timer = time.AfterFunc(streamFlushWindow, k.flush)
		}
		return nil
	}
	if kind == "content" {
		k.content.WriteString(text)
		k.pendC.WriteString(text)
	} else {
		k.reasoning.WriteString(text)
		k.pendR.WriteString(text)
	}
	if k.timer == nil {
		k.timer = time.AfterFunc(streamFlushWindow, k.flush)
	}
	return nil
}

// flush 把缓冲中的增量广播为 delta 帧；顺带按间隔静默落库（重启/断线后可恢复已生成部分）。
func (k *streamSink) flush() {
	k.mu.Lock()
	c, r := k.pendC.String(), k.pendR.String()
	k.pendC.Reset()
	k.pendR.Reset()
	if k.timer != nil {
		k.timer.Stop()
		k.timer = nil
	}
	rowID := k.rowID
	content := k.content.String()
	reasoning := k.reasoning.String()
	persist := rowID > 0 && time.Since(k.lastPersist) >= streamPersistEvery && (c != "" || r != "")
	if persist {
		k.lastPersist = time.Now()
	}
	// 定稿必须等在途 flush 的落库与广播完成，不能让旧增量覆盖最终行。
	defer k.mu.Unlock()
	if rowID == 0 {
		return
	}
	if r != "" {
		k.svc.broadcast(map[string]any{"type": "delta", "sessionId": k.sessionID, "messageId": rowID, "path": "reasoning", "append": r})
	}
	if c != "" {
		k.svc.broadcast(map[string]any{"type": "delta", "sessionId": k.sessionID, "messageId": rowID, "path": "content", "append": c})
	}
	if persist {
		k.svc.db.Model(&model.OpsAgentMessage{}).Where("id = ?", rowID).
			Updates(map[string]any{"content": content, "reasoning": reasoning})
	}
}

// finish 定稿本轮流式行。rowID 为 0（未收到任何增量）时：有 meta（纯工具调用）或正文则补建行，否则空操作。
func (k *streamSink) finish(meta string) {
	k.flush()
	k.mu.Lock()
	rowID := k.rowID
	content := k.content.String()
	reasoning := k.reasoning.String()
	k.mu.Unlock()
	if rowID == 0 {
		if content != "" || meta != "" {
			k.svc.addMessageFull(k.sessionID, "assistant", content, reasoning, meta, "", "")
		}
		return
	}
	k.svc.updateAssistant(rowID, content, reasoning, meta)
}

func metaStreamingJSON() string { return `{"streaming":true}` }

func metaToolCallsJSON(calls []llm.ToolCall) string {
	safe := make([]llm.ToolCall, len(calls))
	for i, c := range calls {
		safe[i] = llm.ToolCall{ID: c.ID, Name: c.Name, Arguments: sanitizeToolArgs(c.Arguments)}
	}
	b, _ := json.Marshal(map[string]any{"toolCalls": safe})
	return string(b)
}

// metaToolCalls 解析 assistant 行 Meta 里的工具调用列表。
func metaToolCalls(meta string) []llm.ToolCall {
	var m struct {
		ToolCalls []llm.ToolCall `json:"toolCalls"`
	}
	if json.Unmarshal([]byte(meta), &m) != nil {
		return nil
	}
	return m.ToolCalls
}

// metaInt 读 Meta 里的数值字段（json 数字 → float64）。
func metaInt(meta, key string) uint {
	var m map[string]any
	if json.Unmarshal([]byte(meta), &m) != nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return uint(v)
	}
	return 0
}

func metaToolJSON(callID string) string {
	m, _ := json.Marshal(map[string]any{"callId": callID})
	return string(m)
}
func metaPendingJSON(callID string) string {
	m, _ := json.Marshal(map[string]any{"callId": callID, "pending": true})
	return string(m)
}

func metaString(meta, key string) string {
	var m map[string]any
	if json.Unmarshal([]byte(meta), &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// buildContext 从 DB 行重建模型对话上下文。
// 摘要边界与窗口截取由 sessionRows 统一处理，配对仅影响模型视图。
func (s *Service) buildContext(sess *model.OpsAgentSession, hosts []model.SshHost, siteDomains []string) []llm.Message {
	return s.buildContextFromRows(sess, hosts, siteDomains, s.sessionRows(sess.ID))
}

func (s *Service) buildContextFromRows(sess *model.OpsAgentSession, hosts []model.SshHost, siteDomains []string, rawRows []model.OpsAgentMessage) []llm.Message {
	rows := projectToolHistory(rawRows)
	// Prune 是请求视图层的可逆裁剪：只裁较旧的工具输出，库里原文、界面与导出都不变。
	// 占用达到触发阈值的 90% 才启用，平时无感。
	limit := s.contextLimit()
	rows = pruneRequestView(rows, limit)
	memories := s.relatedMemories(sess)
	out := []llm.Message{{Role: "system", Content: buildSystemPrompt(sess, hosts, siteDomains, memories, s.persistentKnowledge(), mcp.BuildGroupPromptLocalized(s.reg, i18n.LastSeen())) + s.verificationContext(sess.ID)}}
	// 工具返回的图片不塞进 tool 消息（部分 OpenAI 兼容网关不接受 tool 角色带 image_url），
	// 先收集，等这一批 tool 结果全部结束后补一条 user 图片消息，兼容性更好。
	var pendingToolImages []llm.Part
	// 单条消息预算只读一次配置：400 条消息逐条查 Setting 会把每轮上下文构建变成几百次 SQL。
	inlineBudget := inlineMessageBudgetFor(limit)
	flushToolImages := func() {
		if len(pendingToolImages) == 0 {
			return
		}
		out = append(out, llm.Message{Role: "user", Content: "（以上工具调用返回的图片）", Parts: pendingToolImages})
		pendingToolImages = nil
	}
	for i := range rows {
		r := &rows[i]
		if r.Role != "tool" {
			flushToolImages()
		}
		switch r.Role {
		case "summary":
			out = append(out, llm.Message{Role: "system", Content: fmt.Sprintf("【早期上下文摘要】以下摘自本会话更早的 %d 条消息（原始记录已归档）：\n%s", metaInt(r.Meta, "count"), r.Content)})
		case "user", "event":
			content := r.Content
			if strings.TrimSpace(content) == "" {
				if len(r.Attachments) > 0 {
					content = "（用户发送了附件，请查看）"
				} else if len(r.References) > 0 {
					content = "（用户引用了面板资源，请结合引用内容处理）"
				}
			}
			// 资源引用事实快照在发送时生成，直接内联进消息（不重复查询主机目录）。
			if r.ReferenceContext != "" {
				content = strings.TrimRight(content, "\n") + r.ReferenceContext
			}
			// 文本附件内联到消息正文；图片仍走多模态 Parts；二进制只给元数据提示。
			if texts := s.attachmentTexts(r.Attachments); texts != "" {
				content = strings.TrimRight(content, "\n") + texts
			}
			// 单条消息自己就超过窗口时压缩永远救不了（最新一条不可压），在这里按预算截断。
			content = clampInlinedContent(content, inlineBudget)
			out = append(out, llm.Message{Role: "user", Content: content, Parts: s.attachmentParts(r.Attachments)})
		case "assistant":
			out = append(out, llm.Message{Role: "assistant", Content: r.Content, ToolCalls: metaToolCalls(r.Meta)})
		case "tool":
			out = append(out, llm.Message{Role: "tool", ToolCallID: metaString(r.Meta, "callId"), Content: r.Content})
			pendingToolImages = append(pendingToolImages, s.attachmentParts(r.Attachments)...)
		}
	}
	flushToolImages()
	return out
}

// attachmentParts 把消息里的图片附件读成 OpenAI 多模态片段（文本/二进制附件不在此处理，
// 见 attachmentTexts）。文件缺失/超限时跳过（不阻断主流程），
// 每张图片压缩后 ≤1.6MB，base64 后约 2.1MB；宽度/高度只供上下文估算。
func (s *Service) attachmentParts(refs []model.OpsAgentAttachmentRef) []llm.Part {
	if len(refs) == 0 {
		return nil
	}
	parts := make([]llm.Part, 0, len(refs))
	for _, ref := range refs {
		// SVG/BMP 等未走图片压缩通道的格式不作为多模态图片发送（多数网关不识别）。
		if !isRasterImageMime(ref.MimeType) {
			continue
		}
		var a model.OpsAgentAttachment
		if err := s.db.First(&a, ref.ID).Error; err != nil || a.Path == "" {
			continue
		}
		data, err := os.ReadFile(a.Path)
		if err != nil || len(data) == 0 || len(data) > MaxImageInputBytes {
			continue
		}
		parts = append(parts, llm.Part{
			Type:     "image_url",
			ImageURL: "data:" + a.MimeType + ";base64," + base64.StdEncoding.EncodeToString(data),
			Width:    a.Width, Height: a.Height,
		})
	}
	return parts
}

// relatedMemories 注入系统提示的记忆：全局 + 会话绑定主机作用域，最多 20 条。
func (s *Service) relatedMemories(sess *model.OpsAgentSession) []model.OpsAgentMemory {
	ref := ""
	if sess.HostID != nil {
		ref = strconv.FormatUint(uint64(*sess.HostID), 10)
	}
	var list []model.OpsAgentMemory
	// 主机规程和依赖不能被新写入的全局故障线索挤掉。全局用户偏好也优先于普通事实。
	s.db.Where("(scope = ? OR (scope = ? AND ref_id = ?))", "global", "host", ref).
		Where("expires_at IS NULL OR expires_at > ?", time.Now()).
		Order("CASE WHEN kind IN ('procedure','dependency','preference') THEN 0 ELSE 1 END, scope DESC, updated_at DESC, id DESC").Limit(20).Find(&list)
	return list
}

// panelContext 面板上下文数据（主机清单 + 站点域名清单）。
func (s *Service) panelContext() ([]model.SshHost, []string, int64) {
	var hosts []model.SshHost
	s.db.Order("local desc, id").Limit(30).Find(&hosts)
	var domains []string
	var total int64
	s.db.Model(&model.Site{}).Count(&total)
	s.db.Model(&model.Site{}).Order("id").Limit(30).Pluck("domain", &domains)
	return hosts, domains, total
}

// ===================== 事件触发 =====================

// hasActiveSource 是否存在同源活跃会话（事件/巡检跨进程重启也有效，因为落库）。
func (s *Service) hasActiveSource(sourceKey string) bool {
	if sourceKey == "" {
		return false
	}
	var n int64
	s.db.Model(&model.OpsAgentSession{}).
		Where("source_key = ? AND status IN ?", sourceKey, []string{"running", "waiting_confirm"}).
		Count(&n)
	return n > 0
}

// MarkError 无 runner 可启动时的错误落库（如并发上限），供 HTTP 层调用。
func (s *Service) MarkError(sessionID uint, msg string) {
	s.finish(sessionID, "error", msg)
}

// TestLLM 模型连通性测试（设置页「测试连通」按钮）。
func (s *Service) TestLLM(ctx context.Context, cfg llm.Config) error {
	return s.llm.Ping(ctx, cfg)
}

// ===================== 记忆管理（API 用） =====================

func (s *Service) ListMemories(query string, limit int) []model.OpsAgentMemory {
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	tx := s.db.Model(&model.OpsAgentMemory{})
	if q := strings.TrimSpace(query); q != "" {
		like := "%" + q + "%"
		tx = tx.Where("key LIKE ? OR content LIKE ?", like, like)
	}
	var list []model.OpsAgentMemory
	tx.Order("updated_at desc").Limit(limit).Find(&list)
	return list
}

func (s *Service) DeleteMemory(id uint) error {
	return s.db.Delete(&model.OpsAgentMemory{}, id).Error
}

// ===================== WS 广播 =====================

func (s *Service) broadcast(v map[string]any) {
	if s.hub == nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.hub.Broadcast(wsTopic, b)
}
