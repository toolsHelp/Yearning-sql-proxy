package proxy

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/go-mysql-org/go-mysql/mysql"

	"github.com/toolsHelp/Yearning-sql-proxy/internal/apply"
	"github.com/toolsHelp/Yearning-sql-proxy/internal/audit"
	"github.com/toolsHelp/Yearning-sql-proxy/internal/classifier"
	"github.com/toolsHelp/Yearning-sql-proxy/internal/yearning"
)

// execApply 处理带 /apply# 前缀的语句：首次执行走检测，二次执行（逐字相同）
// 提交 Yearning 上线工单。返回 (结果集, 审计路径, 客户端错误)。
// err 非 nil 时 go-mysql 会发 ERR 包；否则 res（可能带 Resultset）正常回包。
func (h *Handler) execApply(rawQuery string) (*mysql.Result, audit.Decision, error) {
	p, err := classifier.ParseApplyPrefix(rawQuery)
	if err != nil {
		return nil, audit.DecisionRejected, myError(1064, err.Error())
	}
	if p == nil {
		return nil, audit.DecisionRejected, myError(1064, "内部错误：apply 分流未命中前缀")
	}

	// 二次执行：指纹为原始 query 全文（逐字）。
	if _, ok := h.pending.Get(rawQuery); ok {
		return h.submitApplyOrder(rawQuery, p)
	}
	return h.testApplySQL(rawQuery, p)
}

// testApplySQL 首次执行：调 Yearning 网页同款检测接口，回显影响行数并存待提交状态。
func (h *Handler) testApplySQL(rawQuery string, p *classifier.ApplyPrefix) (*mysql.Result, audit.Decision, error) {
	// 分类：拆句逐一判定，混型/只读直接拒绝。
	orderType, err := applyOrderType(p.SQL)
	if err != nil {
		return nil, audit.DecisionRejected, err
	}

	targetDB := p.Database
	if targetDB == "" {
		h.mu.Lock()
		targetDB = h.schema
		h.mu.Unlock()
	}
	if targetDB == "" {
		return nil, audit.DecisionRejected, myError(1046,
			"无法确定目标库：请先 USE 目标库，或使用两段式 /apply#库名#工单描述")
	}

	src, err := h.resolveApplySource(targetDB, orderType)
	if err != nil {
		return nil, audit.DecisionRejected, err
	}

	desc := p.Desc
	if runes := []rune(desc); len(runes) > h.cfg.Apply.MaxDescLen {
		desc = string(runes[:h.cfg.Apply.MaxDescLen])
	}
	recs, err := h.yc.TestSQL(src.ID, targetDB, p.SQL, orderType)
	if err != nil {
		return nil, audit.DecisionError, applyCallError("检测", err, false)
	}
	log.Printf("/apply# 检测: user=%s 库=%s 数据源=%s(%s) 类型=%d 语句数=%d",
		h.user, targetDB, src.Name, src.ID, orderType, len(recs))

	res, hasFailed, err := apply.RenderTestResult(recs, targetDB, src.Name, pendingTTLMinutes(&h.cfg.Apply.PendingTTL))
	if err != nil {
		return nil, audit.DecisionError, myError(1105, "渲染检测结果失败: "+err.Error())
	}
	if hasFailed {
		return res, audit.DecisionApplyTest, nil
	}

	h.pending.Put(&apply.Pending{
		RawQuery:   rawQuery,
		SourceID:   src.ID,
		SourceName: src.Name,
		Database:   targetDB,
		Type:       orderType,
		Desc:       desc,
		SQL:        p.SQL,
	})
	return res, audit.DecisionApplyTest, nil
}

// submitApplyOrder 二次执行：提交上线工单。失败保留待提交状态以便重试。
func (h *Handler) submitApplyOrder(rawQuery string, p *classifier.ApplyPrefix) (*mysql.Result, audit.Decision, error) {
	pend, _ := h.pending.Get(rawQuery)
	if pend == nil {
		// 理论不可达（execApply 刚 Get 过），防御并发淘汰。
		return nil, audit.DecisionRejected, myError(1105, "待提交状态已失效，请重新执行以检测")
	}

	serverText, err := h.yc.CreateOrder(&yearning.OrderRequest{
		Type:     pend.Type,
		Backup:   h.cfg.Apply.Backup,
		SourceId: pend.SourceID,
		DataBase: pend.Database,
		SQL:      pend.SQL,
		Text:     pend.Desc,
		Delay:    h.cfg.Apply.Delay,
		Relevant: []int{},
	})
	if err != nil {
		// 失败保留 pending：登录态过期/网络抖动/审批模板缺失等可修复后直接重试。
		return nil, audit.DecisionError, applyCallError("提交工单", err, true)
	}
	h.pending.Delete(rawQuery)
	log.Printf("/apply# 提交工单成功: user=%s 库=%s 数据源=%s(%s) 类型=%d",
		h.user, pend.Database, pend.SourceName, pend.SourceID, pend.Type)

	res, err := apply.RenderSubmitted(pend.Database, pend.SourceName, serverText)
	if err != nil {
		return nil, audit.DecisionError, myError(1105, "渲染提交结果失败: "+err.Error())
	}
	return res, audit.DecisionApplySubmitted, nil
}

// applyOrderType 拆分并逐句分类工单 SQL：全 DML→1，全 DDL→0，混型/只读/未识别→错误。
func applyOrderType(sql string) (int, error) {
	stmts := classifier.SplitStatements(sql)
	if len(stmts) == 0 {
		return 0, myError(1064, "/apply# 前缀后未识别到语句")
	}
	kind := classifier.Kind("")
	for i, stmt := range stmts {
		k := classifier.Classify(stmt, "")
		switch k {
		case classifier.KindWriteDML, classifier.KindWriteDDL:
			if kind != "" && k != kind {
				return 0, myError(1227, fmt.Sprintf(
					"Yearning 一个工单只能是一种类型（DML 或 DDL），请把第 %d 条语句拆分后分别提交", i+1))
			}
			kind = k
		default:
			if classifier.IsWriteVerb(classifier.FirstWord(stmt)) {
				return 0, myError(1227, fmt.Sprintf(
					"第 %d 条语句（%s）不在工单支持范围，仅支持 DML/DDL（INSERT/UPDATE/DELETE/REPLACE/CREATE/ALTER/DROP/TRUNCATE/RENAME 等），请移除后重试",
					i+1, strings.ToUpper(classifier.FirstWord(stmt))))
			}
			return 0, myError(1227, fmt.Sprintf(
				"/apply# 前缀仅用于 DML/DDL 上线工单；第 %d 条语句不是写语句（%s），请去掉前缀直接执行或移除", i+1, k))
		}
	}
	if kind == classifier.KindWriteDML {
		return 1, nil
	}
	return 0, nil
}

// resolveApplySource 在有 DML/DDL 上线权限的数据源中找出包含目标库的数据源。
func (h *Handler) resolveApplySource(targetDB string, orderType int) (yearning.Source, error) {
	var srcs []yearning.Source
	var err error
	if orderType == 1 {
		srcs, err = h.yc.DMLSources()
	} else {
		srcs, err = h.yc.DDLSources()
	}
	if err != nil {
		return yearning.Source{}, applyCallError("拉取上线数据源", err, false)
	}
	if len(srcs) == 0 {
		return yearning.Source{}, myError(1227, "当前 Yearning 账号没有 DML/DDL 上线权限的数据源")
	}
	lowerDB := strings.ToLower(targetDB)
	for _, s := range srcs {
		schemas, err := h.yc.Schemas(s.ID)
		if err != nil {
			log.Printf("/apply# 拉取数据源 %s 的库列表失败: %v", s.Name, err)
			continue
		}
		for _, sc := range schemas {
			if strings.ToLower(sc) == lowerDB {
				return s, nil
			}
		}
	}
	return yearning.Source{}, myError(1049,
		fmt.Sprintf("目标库 %q 不在任何有上线权限的数据源上，请确认库名与 Yearning 数据源权限", targetDB))
}

// applyCallError 把 Yearning 调用错误转成给客户端的可读 ERR 包。
// keepPending 表示调用方在失败后是否保留了待提交状态（检测阶段为 false）。
func applyCallError(action string, err error, keepPending bool) error {
	if apiErr, ok := err.(*yearning.APIError); ok {
		switch apiErr.Code {
		case 1311:
			return myError(1105,
				"Yearning 审核引擎不可用（Engine RPC 未启动或断连），无法完成"+action+"，请稍后重试")
		case 5555:
			// 权限不足或数据源审批模板缺失；模板缺失时 text 是 JSON 解析错误，给专门文案。
			if apiErr.Text == "" || strings.Contains(apiErr.Text, "JSON") || strings.Contains(apiErr.Text, "json") {
				return myError(1105,
					"该数据源未配置审批流程（Yearning 要求审批模板至少 2 个步骤），请联系管理员配置；待提交状态已保留，配置后再次执行同一 SQL 即可提交")
			}
			return myError(1227, "Yearning "+action+"被拒绝: "+apiErr.Text)
		default:
			return myError(1105, fmt.Sprintf("Yearning %s失败 code=%d: %s", action, apiErr.Code, apiErr.Text))
		}
	}
	if keepPending {
		return myError(1105, fmt.Sprintf("Yearning %s请求失败: %v（待提交状态已保留，可重试）", action, err))
	}
	return myError(1105, fmt.Sprintf("Yearning %s请求失败: %v", action, err))
}

func pendingTTLMinutes(d *time.Duration) int {
	m := int(*d / time.Minute)
	if m <= 0 {
		m = 1
	}
	return m
}
