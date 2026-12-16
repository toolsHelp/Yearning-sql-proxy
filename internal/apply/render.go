package apply

import (
	"fmt"
	"strings"
	"time"

	"github.com/go-mysql-org/go-mysql/mysql"

	"github.com/toolsHelp/Yearning-sql-proxy/internal/yearning"
)

// RenderTestResult 把「检测」结果渲染为回给客户端的结果集。
// hasFailed 记录是否存在审核失败语句（调用方据此决定是否存 pending）。
// ttlMinutes 用于提示待提交状态的有效期。
//
// Yearning v3.1.9 实测口径：level=0 且 error="" 时 status 为「审核完成」，
// 即 level 是错误等级（0=无错误），审核结论以 status/error 文本为准。
func RenderTestResult(recs []yearning.SQLTestRecord, targetDB, sourceName string, ttlMinutes int) (*mysql.Result, bool, error) {
	hasFailed := false
	hasWarn := false
	rows := make([][]string, 0, len(recs)+1)
	for _, r := range recs {
		status := "已检测-未执行"
		note := r.Status
		// 失败：error 有内容，或 status 文本带错误/失败字样（error 为空时以服务端文本为准）。
		switch {
		case r.Error != "" || strings.Contains(r.Status, "错误") || strings.Contains(r.Status, "失败"):
			status = "审核失败"
			note = firstNonEmpty(r.Error, r.Status)
			hasFailed = true
		case r.Level != 0:
			status = "审核警告"
			note = firstNonEmpty(r.Status, fmt.Sprintf("level=%d", r.Level))
			hasWarn = true
		}
		rows = append(rows, []string{
			status, firstNonEmpty(r.Schema, targetDB), r.Table,
			fmt.Sprintf("%d", r.AffectRows), note, r.ExecTime, truncateSQL(r.SQL),
		})
	}
	var tip string
	switch {
	case hasFailed:
		tip = "存在审核失败语句，未进入待提交状态。请修改 SQL 后重新以 /apply# 执行"
	case hasWarn:
		tip = fmt.Sprintf("检测完成（存在审核警告）。再次执行【逐字相同】的 SQL 将向 Yearning 提交上线工单（目标库: %s，数据源: %s），本次未执行任何语句。待提交状态有效期 %d 分钟", targetDB, sourceName, ttlMinutes)
	default:
		tip = fmt.Sprintf("检测完成。再次执行【逐字相同】的 SQL 将向 Yearning 提交上线工单（目标库: %s，数据源: %s），本次未执行任何语句。待提交状态有效期 %d 分钟", targetDB, sourceName, ttlMinutes)
	}
	rows = append(rows, []string{tip, "-", "-", "-", "-", "-", "-"})

	rs, err := mysql.BuildSimpleTextResultset(
		[]string{"状态", "库", "表", "影响行数", "审核结果", "耗时", "说明"},
		stringsToRows(rows))
	if err != nil {
		return nil, hasFailed, err
	}
	return &mysql.Result{Status: 0x0002, Resultset: rs}, hasFailed, nil
}

// RenderSubmitted 把提单成功结果渲染为结果集。
func RenderSubmitted(targetDB, sourceName, serverText string) (*mysql.Result, error) {
	rows := [][]string{{
		"工单已提交-待审批",
		targetDB,
		sourceName,
		strings.TrimSpace(serverText),
		"工单号请到 Yearning「我的工单」查看",
		time.Now().Format("2006-01-02 15:04:05"),
	}}
	rs, err := mysql.BuildSimpleTextResultset(
		[]string{"结果", "库", "数据源", "服务端消息", "说明", "提交时间"},
		stringsToRows(rows))
	if err != nil {
		return nil, err
	}
	return &mysql.Result{Status: 0x0002, Resultset: rs}, nil
}

func stringsToRows(rows [][]string) [][]interface{} {
	out := make([][]interface{}, 0, len(rows))
	for _, r := range rows {
		cells := make([]interface{}, len(r))
		for i, v := range r {
			cells[i] = v
		}
		out = append(out, cells)
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func truncateSQL(s string) string {
	const max = 200
	s = strings.TrimSpace(s)
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}
