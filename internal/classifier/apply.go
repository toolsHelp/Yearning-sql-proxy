package classifier

import (
	"errors"
	"regexp"
	"strings"
)

// ApplyPrefix 是 /apply# 前缀的解析结果。
type ApplyPrefix struct {
	Database string // 两段式显式指定的目标库；"" 表示用当前连接的库
	Desc     string // 工单描述（trim 后非空）
	SQL      string // 前缀之后的原始 SQL 文本（逐字保留，不 strip、不 shrink）
}

// reApplyPrefix 匹配 /apply# 前缀：大小写不敏感，命令与 # 之间允许空白。
// 前面允许任意空白与注释——DataGrip 会在语句前自动加
// `/* ApplicationName=DataGrip ... */` 块注释，不带注释容错会全部漏识别。
// 用 [\t ] 而非 \s 匹配 /apply 内部空白，保证命令本身不跨行。
var reApplyPrefix = regexp.MustCompile(
	`(?is)^(?:[\t\r\n ]|--[^\n]*\n|#[^\n]*\n|/\*.*?\*/)*(/[\t ]*apply[\t ]*#)`)

// reApplyDBName 校验两段式中的库名段（合法标识符，内部不得含空白）。
var reApplyDBName = regexp.MustCompile(`^[A-Za-z0-9_$]+$`)

// applySQLVerbs 是可进工单的 DML/DDL 首词，与 classifyWrite 的 KindWriteDDL /
// KindWriteDML 分类保持一致；其余 writeVerbs（FLUSH/KILL 等）不作为工单 SQL 起点。
var applySQLVerbs = map[string]bool{
	"insert": true, "update": true, "delete": true, "replace": true,
	"call": true, "grant": true, "revoke": true, "load": true,
	"create": true, "alter": true, "drop": true, "truncate": true, "rename": true,
}

// MatchApplyPrefix 只做前缀形态识别（不校验格式合法性）。
// 供 execQuery 分流使用：命中即进入 apply 流程，格式错误由 ParseApplyPrefix
// 给出带用法提示的错误，而不是落到只读拦截的笼统报错。
func MatchApplyPrefix(raw string) bool {
	return reApplyPrefix.MatchString(raw)
}

// IsWriteVerb 判断首词是否为写类动词（writeVerbs 全集，含 OPTIMIZE/FLUSH 等
// 不支持提单的维护语句）。工单仅接受 applySQLVerbs 子集。
func IsWriteVerb(verb string) bool {
	return writeVerbs[verb]
}

// ParseApplyPrefix 从原始 COM_QUERY 文本解析 /apply# 前缀。
//
// 未命中前缀返回 (nil, nil)；命中但格式非法返回错误。SQL 起点用引号/注释安全
// 的状态机定位首个 DML/DDL 动词，之前的文本为工单描述，之后的文本逐字保留
// （必须在 stripComments/ShrinkSQL 破坏原文之前调用）。
//
// 用法: /apply#工单描述 SQL 或 /apply#库名#工单描述 SQL。
// 前缀必须写在一行内；「#」与库名段、描述段之间不允许空白。
func ParseApplyPrefix(raw string) (*ApplyPrefix, error) {
	loc := reApplyPrefix.FindStringSubmatchIndex(raw)
	if loc == nil {
		return nil, nil
	}
	// group 1 是 /apply# 标记本身，前面的注释/空白不属于任何段。
	rest := raw[loc[3]:]
	if rest == "" {
		return nil, errors.New("/apply# 后缺少工单描述与 SQL，用法: /apply#工单描述 SQL 或 /apply#库名#工单描述 SQL")
	}
	if isASCIISpace(rest[0]) {
		return nil, errors.New("「#」与工单描述之间不能有空格")
	}
	sqlStart := findApplySQLStart(rest)
	if sqlStart < 0 {
		return nil, errors.New("/apply# 前缀后未识别到 DML/DDL 语句，用法: /apply#工单描述 SQL 或 /apply#库名#工单描述 SQL")
	}
	head := rest[:sqlStart]
	p := &ApplyPrefix{SQL: rest[sqlStart:]}
	if j := strings.IndexByte(head, '#'); j >= 0 {
		cand := head[:j]
		if !reApplyDBName.MatchString(cand) {
			return nil, errors.New("/apply# 库名段格式非法（" + cand + "），用法: /apply#库名#工单描述 SQL")
		}
		p.Database = cand
		head = head[j+1:]
		if head == "" || isASCIISpace(head[0]) {
			return nil, errors.New("「#」与工单描述之间不能有空格")
		}
	}
	p.Desc = strings.TrimSpace(head)
	if p.Desc == "" {
		return nil, errors.New("工单描述不能为空")
	}
	if strings.ContainsAny(p.Desc, "\r\n") {
		return nil, errors.New("命令前缀（/apply#…描述）必须写在一行内")
	}
	return p, nil
}

// findApplySQLStart 返回首个 DML/DDL 动词的起始下标，找不到返回 -1。
// 引号字符串与 -- / /* */ 注释整体跳过（字面量或注释里的动词不算 SQL 起点）。
func findApplySQLStart(s string) int {
	var quote byte
	boundary := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		switch {
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case c == '-' && i+1 < len(s) && s[i+1] == '-' && (i+2 >= len(s) || s[i+2] == ' ' || s[i+2] == '\t'):
			for i < len(s) && s[i] != '\n' {
				i++
			}
			boundary = true
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			if i+1 < len(s) {
				i++
			}
			boundary = true
		case isASCIISpace(c) || c == ';' || c == '(':
			boundary = true
		default:
			if boundary && isApplyWordByte(c) {
				j := i
				for j < len(s) && isApplyWordByte(s[j]) {
					j++
				}
				// 动词后必须跟 SQL 结构字符（空白/括号/注释等），
				// 避免「update工具上线」这类描述文本被误判为语句起点。
				if j < len(s) && applySQLVerbs[strings.ToLower(s[i:j])] && applyVerbFollow(s[j]) {
					return i
				}
				i = j - 1
			}
			boundary = false
		}
	}
	return -1
}

func isASCIISpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

func isApplyWordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$'
}

// applyVerbFollow 判断动词后一字符是否允许（SQL 结构开始）。
func applyVerbFollow(c byte) bool {
	return isASCIISpace(c) || c == '(' || c == ';' || c == '`' || c == '\'' || c == '"' || c == '/' || c == '#'
}
