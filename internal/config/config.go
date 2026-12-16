// Package config 负责加载并校验 sql-relay 的本地配置文件。
//
// 代理伪装成 MySQL 服务端，通过 Yearning 后端执行只读查询。
// 本地配置文件只存放 Yearning 的登录口令，
// 后端 MySQL 的真实凭据始终由 Yearning 服务端持有，不落盘在此。
package config

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config 是 config.yaml 的完整结构。
type Config struct {
	// Listen 是本地 MySQL 协议监听地址，通常绑定回环。
	Listen string `yaml:"listen"`
	// ServerVersion 是伪装的 MySQL 服务端版本，
	// 设为 5.7.x 可促使客户端使用 mysql_native_password 认证。
	ServerVersion string `yaml:"server_version"`
	// ProxyPassword 是 DataGrip 里 password 字段填写的本地鉴权口令，
	// 用于防止本机其他进程蹭连。
	ProxyPassword string `yaml:"proxy_password"`

	Yearning Yearning `yaml:"yearning"`

	Timeout Timeout `yaml:"timeout"`

	Audit Audit `yaml:"audit"`

	Apply Apply `yaml:"apply"`
}

// Apply 描述 /apply# 工单提交功能的配置。
type Apply struct {
	// Enabled 是否启用 /apply# 提单功能。指针类型：缺省（未配置）默认开启，
	// 仅显式 enabled: false 时关闭。关闭时前缀不识别，保持只读拦截。
	Enabled *bool `yaml:"enabled"`
	// PendingTTL 是「已检测待提交」状态的有效期，超时后需重新检测。
	PendingTTL time.Duration `yaml:"pending_ttl"`
	// MaxPending 是单连接待确认状态的最大条数，满时最旧淘汰。
	MaxPending int `yaml:"max_pending"`
	// Backup 是否随工单备份（Yearning 的 backup 字段，0=否 1=是）。
	Backup uint `yaml:"backup"`
	// Delay 是工单的定时执行字段，默认 none（立即，审批通过后执行）。
	Delay string `yaml:"delay"`
	// MaxDescLen 是工单描述的最大字符数（按 rune 计），超出截断。
	MaxDescLen int `yaml:"max_desc_len"`
}

// IsEnabled 返回提单功能是否启用（未配置视为开启）。
func (a Apply) IsEnabled() bool {
	return a.Enabled == nil || *a.Enabled
}

// Audit 描述请求审计日志的配置，用于抓取客户端（DataGrip）实际发出的
// metadata 请求并生成「类别 × 处理方式」矩阵。默认关闭。
type Audit struct {
	// Enabled 是否启用审计日志。开启后每条命令会追加一行 JSON 到本地文件。
	Enabled bool `yaml:"enabled"`
	// Path 审计日志文件路径，相对当前工作目录。
	Path string `yaml:"path"`
	// MaxSQL 单条 SQL 记录的最大字符数（按 rune 计），超出截断。
	MaxSQL int `yaml:"max_sql"`
	// KeepLiterals 是否在日志里保留 SQL 字面量原文。
	// 默认 false：长字符串字面量与长数字会被替换成 ?，避免业务数据落盘。
	KeepLiterals bool `yaml:"keep_literals"`
}

// Yearning 描述后端 Yearning 服务的连接信息与登录凭据。
type Yearning struct {
	// BaseURL 形如 http://yearning.example.com 或 https://...，
	// 不带末尾斜杠；http/https 会自动推导出 ws/wss。
	BaseURL string `yaml:"base_url"`
	// LoginUser / LoginPassword 用于调 Yearning 的登录接口换取 JWT。
	LoginUser     string `yaml:"login_user"`
	LoginPassword string `yaml:"login_password"`
	// AuthMode 取值 ldap 或 general，分别对应 POST /ldap 与 POST /login。
	AuthMode string `yaml:"auth_mode"`
	// LDAP / OIDC 标志，与 Yearning /ldap 接口入参一致。
	IsLDAP bool `yaml:"is_ldap"`
	IsOIDC bool `yaml:"is_oidc"`
}

type Timeout struct {
	// Query 是单次查询的超时。
	Query time.Duration `yaml:"query"`
	// Connect 是 HTTP/WebSocket 建连超时。
	Connect time.Duration `yaml:"connect"`
	// MetadataCache 是 information_schema 元数据（表结构）本地缓存的 TTL。
	MetadataCache time.Duration `yaml:"metadata_cache"`
}

// Load 从指定路径加载并校验配置。path 为空时尝试同目录 config.yaml。
func Load(path string) (*Config, error) {
	if path == "" {
		path = "config.yaml"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件失败: %w", err)
	}
	cfg := &Config{
		Listen:        "127.0.0.1:3307",
		ServerVersion: "5.7.36",
	}
	if err := yaml.Unmarshal(b, cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件失败: %w", err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Listen == "" {
		c.Listen = "127.0.0.1:3307"
	}
	if c.ServerVersion == "" {
		c.ServerVersion = "5.7.36"
	}
	if c.Yearning.AuthMode == "" {
		c.Yearning.AuthMode = "ldap"
	}
	if !c.Yearning.IsLDAP && !c.Yearning.IsOIDC && c.Yearning.AuthMode == "ldap" {
		c.Yearning.IsLDAP = true
	}
	if c.Timeout.Query == 0 {
		c.Timeout.Query = 60 * time.Second
	}
	if c.Timeout.Connect == 0 {
		c.Timeout.Connect = 10 * time.Second
	}
	if c.Timeout.MetadataCache == 0 {
		c.Timeout.MetadataCache = 5 * time.Minute
	}
	if c.Audit.Path == "" {
		c.Audit.Path = "sql-relay-audit.jsonl"
	}
	if c.Audit.MaxSQL <= 0 {
		c.Audit.MaxSQL = 512
	}
	if c.Apply.PendingTTL == 0 {
		c.Apply.PendingTTL = 10 * time.Minute
	}
	if c.Apply.MaxPending <= 0 {
		c.Apply.MaxPending = 16
	}
	if c.Apply.Delay == "" {
		c.Apply.Delay = "none"
	}
	if c.Apply.MaxDescLen <= 0 {
		c.Apply.MaxDescLen = 200
	}
}

// Validate 检查必填项与取值合法性。
func (c *Config) Validate() error {
	if c.ProxyPassword == "" {
		return fmt.Errorf("proxy_password 不能为空")
	}
	if c.Yearning.BaseURL == "" {
		return fmt.Errorf("yearning.base_url 不能为空")
	}
	if c.Yearning.LoginUser == "" {
		return fmt.Errorf("yearning.login_user 不能为空")
	}
	switch strings.ToLower(c.Yearning.AuthMode) {
	case "ldap", "general":
	default:
		return fmt.Errorf("yearning.auth_mode 必须是 ldap 或 general")
	}
	return nil
}

// BaseURL 归一化去除末尾斜杠。
func (c *Config) BaseURL() string {
	return strings.TrimRight(c.Yearning.BaseURL, "/")
}

// WSBaseURL 由 BaseURL 推导出 WebSocket 地址前缀。
func (c *Config) WSBaseURL() string {
	u := c.BaseURL()
	switch {
	case strings.HasPrefix(u, "https://"):
		return "wss://" + strings.TrimPrefix(u, "https://")
	case strings.HasPrefix(u, "http://"):
		return "ws://" + strings.TrimPrefix(u, "http://")
	default:
		return "ws://" + u
	}
}

// LoginPath 返回登录接口路径。
func (c *Config) LoginPath() string {
	if strings.ToLower(c.Yearning.AuthMode) == "general" {
		return "/login"
	}
	return "/ldap"
}

// LoginBody 构造登录请求体（与 Yearning login 入参一致）。
func (c *Config) LoginBody() map[string]interface{} {
	body := map[string]interface{}{
		"username": c.Yearning.LoginUser,
		"password": c.Yearning.LoginPassword,
	}
	if c.Yearning.AuthMode == "" || strings.EqualFold(c.Yearning.AuthMode, "ldap") {
		body["is_ldap"] = c.Yearning.IsLDAP
		body["is_oidc"] = c.Yearning.IsOIDC
	}
	return body
}
