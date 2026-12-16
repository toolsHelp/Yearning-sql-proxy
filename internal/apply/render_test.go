package apply

import (
	"bytes"
	"testing"

	"github.com/go-mysql-org/go-mysql/mysql"

	"github.com/toolsHelp/Yearning-sql-proxy/internal/yearning"
)

type resultsetAlias = mysql.Resultset

// rowBytes 取结果集第 row 行的原始编码数据（RowDatas，文本协议），便于断言内容。
func rowBytes(rs *resultsetAlias, row int) []byte {
	return rs.RowDatas[row]
}

func TestRenderTestResultOK(t *testing.T) {
	recs := []yearning.SQLTestRecord{
		{SQL: "UPDATE t SET a=1", AffectRows: 3, Status: "审核完成", Level: 0, Table: "t", Schema: "db"},
	}
	res, hasFailed, err := RenderTestResult(recs, "db", "src1", 10)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if hasFailed {
		t.Fatal("正常记录不应有失败")
	}
	if res.Resultset == nil {
		t.Fatal("应返回结果集")
	}
	if len(res.Resultset.RowDatas) != 2 { // 1 条记录 + 1 行提示
		t.Fatalf("应有 2 行，实际 %d", len(res.Resultset.RowDatas))
	}
	if !bytes.Contains(rowBytes(res.Resultset, 0), []byte("已检测-未执行")) {
		t.Fatal("记录行状态应为 已检测-未执行")
	}
	if !bytes.Contains(rowBytes(res.Resultset, 1), []byte("逐字相同")) {
		t.Fatal("提示行应含「逐字相同」")
	}
	if !bytes.Contains(rowBytes(res.Resultset, 1), []byte("待提交状态有效期 10 分钟")) {
		t.Fatal("提示行应含有效期")
	}
}

func TestRenderTestResultFailed(t *testing.T) {
	recs := []yearning.SQLTestRecord{
		{SQL: "DROP TABLE x", Error: "无权限删除", Level: 1},
	}
	res, hasFailed, err := RenderTestResult(recs, "db", "src1", 10)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if !hasFailed {
		t.Fatal("应标记失败")
	}
	if !bytes.Contains(rowBytes(res.Resultset, 0), []byte("无权限删除")) {
		t.Fatal("错误信息应进说明列")
	}
	if !bytes.Contains(rowBytes(res.Resultset, 1), []byte("审核失败")) {
		t.Fatal("提示行应说明存在审核失败")
	}
}

func TestRenderTestResultWarn(t *testing.T) {
	recs := []yearning.SQLTestRecord{{SQL: "UPDATE t SET a=1", Level: 2, Status: "警告"}}
	res, hasFailed, err := RenderTestResult(recs, "db", "src1", 10)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if hasFailed {
		t.Fatal("警告不算失败")
	}
	if !bytes.Contains(rowBytes(res.Resultset, 0), []byte("审核警告")) {
		t.Fatal("警告行状态应为 审核警告")
	}
}

func TestRenderTestResultEmpty(t *testing.T) {
	res, hasFailed, err := RenderTestResult(nil, "db", "src1", 10)
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if hasFailed {
		t.Fatal("空结果不应失败")
	}
	if len(res.Resultset.RowDatas) != 1 {
		t.Fatalf("空结果应只剩提示行，实际 %d", len(res.Resultset.RowDatas))
	}
}

func TestRenderSubmitted(t *testing.T) {
	res, err := RenderSubmitted("db", "src1", "工单已提交")
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	if len(res.Resultset.RowDatas) != 1 {
		t.Fatalf("应 1 行，实际 %d", len(res.Resultset.RowDatas))
	}
	if !bytes.Contains(rowBytes(res.Resultset, 0), []byte("工单已提交")) {
		t.Fatal("结果行应含服务端消息")
	}
	if !bytes.Contains(rowBytes(res.Resultset, 0), []byte("我的工单")) {
		t.Fatal("结果行应含工单号查看提示")
	}
}
