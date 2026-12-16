package classifier

import (
	"strings"
	"testing"
)

func mustParse(t *testing.T, raw string) *ApplyPrefix {
	t.Helper()
	p, err := ParseApplyPrefix(raw)
	if err != nil {
		t.Fatalf("ParseApplyPrefix(%q) 意外报错: %v", raw, err)
	}
	if p == nil {
		t.Fatalf("ParseApplyPrefix(%q) 未命中前缀", raw)
	}
	return p
}

func wantErr(t *testing.T, raw, substr string) {
	t.Helper()
	p, err := ParseApplyPrefix(raw)
	if err == nil {
		t.Fatalf("ParseApplyPrefix(%q) 应报错，实际得到 %+v", raw, p)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("ParseApplyPrefix(%q) 错误信息应含 %q，实际: %v", raw, substr, err)
	}
}

func TestParseApplyPrefixNotApply(t *testing.T) {
	for _, raw := range []string{
		"SELECT 1",
		"UPDATE t SET a=1",
		"/apply UPDATE t SET a=1",     // 缺 #
		"apply#desc UPDATE t SET a=1", // 缺 /
		"x/apply#desc UPDATE t SET a=1",
	} {
		p, err := ParseApplyPrefix(raw)
		if p != nil || err != nil {
			t.Fatalf("ParseApplyPrefix(%q) 应返回 (nil,nil)，实际 (%+v,%v)", raw, p, err)
		}
	}
}

func TestParseApplyPrefixDataGripCommentPrefix(t *testing.T) {
	// DataGrip 会在语句前自动加 ApplicationName 块注释，必须能识别。
	raw := "/* ApplicationName=DataGrip 2026.1.3 */ /apply#把待发送记录置为失败\r\nUPDATE t_memo_notify_email SET send_status=0 WHERE memo_id = '1';"
	if !MatchApplyPrefix(raw) {
		t.Fatal("带 DataGrip 前缀注释的语句应命中前缀")
	}
	p := mustParse(t, raw)
	if p.Desc != "把待发送记录置为失败" {
		t.Fatalf("描述错误: %q", p.Desc)
	}
	if !strings.HasPrefix(p.SQL, "UPDATE t_memo_notify_email") {
		t.Fatalf("SQL 起点错误: %q", p.SQL)
	}
	// \r\n 换行 + 两段式。
	raw2 := "/* ApplicationName=DataGrip 2026.1.3 */ /apply#orders#描述\r\nUPDATE t SET a=1;"
	p2 := mustParse(t, raw2)
	if p2.Database != "orders" || p2.Desc != "描述" {
		t.Fatalf("两段式+注释前缀解析错误: %+v", p2)
	}
	// 先注释后换行再命令。
	raw3 := "/* hint */\n/apply#描述 UPDATE t SET a=1;"
	if p3 := mustParse(t, raw3); p3.Desc != "描述" {
		t.Fatalf("注释后换行解析错误: %+v", p3)
	}
	// 行注释前缀。
	raw4 := "-- x\n/apply#描述 UPDATE t SET a=1;"
	if p4 := mustParse(t, raw4); p4.Desc != "描述" {
		t.Fatalf("行注释前缀解析错误: %+v", p4)
	}
}

func TestParseApplyPrefixSingleSegment(t *testing.T) {
	p := mustParse(t, "/apply#更新订单状态 UPDATE orders SET status=1 WHERE id=100;")
	if p.Database != "" {
		t.Fatalf("单段式不应有库名，得到 %q", p.Database)
	}
	if p.Desc != "更新订单状态" {
		t.Fatalf("描述错误: %q", p.Desc)
	}
	if p.SQL != "UPDATE orders SET status=1 WHERE id=100;" {
		t.Fatalf("SQL 应逐字保留: %q", p.SQL)
	}
}

func TestParseApplyPrefixTwoSegment(t *testing.T) {
	p := mustParse(t, "/apply#orders#更新订单状态 UPDATE orders SET status=1;")
	if p.Database != "orders" || p.Desc != "更新订单状态" {
		t.Fatalf("两段式解析错误: %+v", p)
	}
}

func TestParseApplyPrefixNewlineSeparated(t *testing.T) {
	raw := "/apply#更新订单状态\nUPDATE orders SET status=1 WHERE id=100;\n"
	p := mustParse(t, raw)
	if p.Desc != "更新订单状态" {
		t.Fatalf("描述错误: %q", p.Desc)
	}
	if p.SQL != "UPDATE orders SET status=1 WHERE id=100;\n" {
		t.Fatalf("SQL 应逐字保留含换行: %q", p.SQL)
	}

	raw2 := "/apply#orders#清理过期数据\nDELETE FROM logs WHERE created_at < '2025-01-01';\nOPTIMIZE TABLE logs;\n"
	p2 := mustParse(t, raw2)
	if p2.Database != "orders" || p2.Desc != "清理过期数据" {
		t.Fatalf("两段式换行解析错误: %+v", p2)
	}
	if !strings.HasPrefix(p2.SQL, "DELETE FROM logs") {
		t.Fatalf("SQL 起点错误: %q", p2.SQL)
	}
}

func TestParseApplyPrefixMultiLineMultiStatement(t *testing.T) {
	raw := "/apply#清理过期数据\nDELETE FROM logs\nWHERE created_at < '2025-01-01';\nALTER TABLE logs DROP PARTITION p0;\n"
	p := mustParse(t, raw)
	if p.SQL != "DELETE FROM logs\nWHERE created_at < '2025-01-01';\nALTER TABLE logs DROP PARTITION p0;\n" {
		t.Fatalf("多行多语句应逐字保留: %q", p.SQL)
	}
}

func TestParseApplyPrefixCaseInsensitive(t *testing.T) {
	for _, raw := range []string{
		"/APPLY#desc UPDATE t SET a=1",
		"/Apply #desc UPDATE t SET a=1",
		"\t/apply#desc UPDATE t SET a=1",
	} {
		p := mustParse(t, raw)
		if p.Desc != "desc" {
			t.Fatalf("大小写/空白变体解析错误: %q -> %+v", raw, p)
		}
	}
}

func TestParseApplyPrefixVerbInLiteralOrComment(t *testing.T) {
	// 描述里的引号内容不算语句起点。
	p := mustParse(t, "/apply#把'update'改为'insert'\nDELETE FROM t WHERE id=1;")
	if p.Desc != "把'update'改为'insert'" {
		t.Fatalf("描述错误: %q", p.Desc)
	}
	if !strings.HasPrefix(p.SQL, "DELETE FROM t") {
		t.Fatalf("SQL 起点错误: %q", p.SQL)
	}

	p2 := mustParse(t, "/apply#同步 insert_log 表数据 DELETE FROM t WHERE id=1;")
	if p2.Desc != "同步 insert_log 表数据" {
		t.Fatalf("带下划线的 insert_log 不应命中动词: %q", p2.Desc)
	}
}

func TestParseApplyPrefixDescContainsHash(t *testing.T) {
	// 库名段非法（含中文/空白）→ 报错（文档化限制：描述不能含 #）。
	wantErr(t, "/apply#工单#2 说明 UPDATE t SET a=1", "库名段格式非法")
	wantErr(t, "/apply##说明 UPDATE t SET a=1", "库名段格式非法")
	// 「#」后有空格。
	wantErr(t, "/apply#orders# 更新订单状态 UPDATE t SET a=1", "不能有空格")
	wantErr(t, "/apply# 更新订单状态 UPDATE t SET a=1", "不能有空格")
}

func TestParseApplyPrefixInvalidFormats(t *testing.T) {
	wantErr(t, "/apply#", "缺少工单描述")
	wantErr(t, "/apply#只有描述没有SQL", "未识别到 DML/DDL")
	wantErr(t, "/apply#desc\nSELECT 1", "未识别到 DML/DDL")
	wantErr(t, "/apply#desc SELECT 1", "未识别到 DML/DDL")
	// 描述跨行。
	wantErr(t, "/apply#描述\n第二行\nUPDATE t SET a=1", "一行内")
}
