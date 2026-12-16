package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/toolsHelp/Yearning-sql-proxy/internal/audit"
	"github.com/toolsHelp/Yearning-sql-proxy/internal/config"
	"github.com/toolsHelp/Yearning-sql-proxy/internal/yearning"
)

// fakeYearning 模拟 apply 链路涉及的 Yearning 接口。
type fakeYearning struct {
	mu          sync.Mutex
	testCalls   int
	orderCalls  int
	orderBodies []map[string]interface{}
	testResp    []map[string]interface{} // fetch/test 的 payload
}

func (f *fakeYearning) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ldap":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 1200, "payload": map[string]string{"token": "tk"},
			})
		case r.URL.Path == "/api/v2/fetch/source" && (r.URL.Query().Get("tp") == "dml" || r.URL.Query().Get("tp") == "ddl"):
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code":    1200,
				"payload": []map[string]interface{}{{"source": "src1", "source_id": "1"}},
			})
		case r.URL.Path == "/api/v2/query/schema":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code":    1200,
				"payload": []map[string]interface{}{{"key": "orders"}},
			})
		case r.URL.Path == "/api/v2/fetch/test" && r.Method == http.MethodPut:
			f.mu.Lock()
			f.testCalls++
			resp := f.testResp
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 1200, "payload": resp})
		case r.URL.Path == "/api/v2/common/post" && r.Method == http.MethodPost:
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.orderCalls++
			f.orderBodies = append(f.orderBodies, body)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 1200, "text": "工单已提交"})
		default:
			t.Errorf("意外请求: %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
	})
}

func newApplyTestHandler(t *testing.T, f *fakeYearning) *Handler {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	cfg := &config.Config{Yearning: config.Yearning{
		BaseURL: srv.URL, LoginUser: "u", LoginPassword: "p", AuthMode: "ldap", IsLDAP: true,
	}}
	cfg.Timeout.Connect = 5 * time.Second
	applyOn := true
	cfg.Apply.Enabled = &applyOn
	cfg.Apply.PendingTTL = time.Minute
	cfg.Apply.MaxPending = 4
	cfg.Apply.MaxDescLen = 200
	return NewHandler(cfg, yearning.NewClient(cfg), nil)
}

const applyUpdate = "/apply#更新订单状态 UPDATE orders SET status=1 WHERE id=100;"

func TestExecApplyTestThenSubmit(t *testing.T) {
	f := &fakeYearning{testResp: []map[string]interface{}{
		{"sql": "UPDATE orders SET status=1 WHERE id=100", "affect_rows": 3, "status": "通过", "level": 2},
	}}
	h := newApplyTestHandler(t, f)
	h.mu.Lock()
	h.schema = "orders"
	h.mu.Unlock()

	// 首次执行：检测，结果集回包，存 pending。
	res, dec, err := h.execApply(applyUpdate)
	if err != nil {
		t.Fatalf("首次执行应成功: %v", err)
	}
	if dec != audit.DecisionApplyTest {
		t.Fatalf("审计路径应为 apply_test，实际 %s", dec)
	}
	if res == nil || res.Resultset == nil || len(res.Resultset.RowDatas) != 2 {
		t.Fatalf("应返回 2 行检测结果集，实际 %+v", res)
	}
	if h.pending.Len() != 1 {
		t.Fatalf("应存 1 条待提交状态，实际 %d", h.pending.Len())
	}
	if f.orderCalls != 0 {
		t.Fatalf("首次执行不应提单，实际 %d", f.orderCalls)
	}

	// 二次执行逐字相同：提交工单，清 pending。
	res, dec, err = h.execApply(applyUpdate)
	if err != nil {
		t.Fatalf("二次执行应成功: %v", err)
	}
	if dec != audit.DecisionApplySubmitted {
		t.Fatalf("审计路径应为 apply_submitted，实际 %s", dec)
	}
	if f.orderCalls != 1 {
		t.Fatalf("应调用提单 1 次，实际 %d", f.orderCalls)
	}
	body := f.orderBodies[0]
	if body["type"].(float64) != 1 || body["data_base"] != "orders" || body["source_id"] != "1" {
		t.Fatalf("提单请求体错误: %+v", body)
	}
	if !strings.Contains(body["sql"].(string), "UPDATE orders") {
		t.Fatalf("工单 SQL 错误: %v", body["sql"])
	}
	if body["text"] != "更新订单状态" {
		t.Fatalf("工单描述错误: %v", body["text"])
	}
	if h.pending.Len() != 0 {
		t.Fatalf("提交后应清空 pending，实际 %d", h.pending.Len())
	}

	// 第三次执行同一 SQL：重新走检测。
	if _, dec, _ := h.execApply(applyUpdate); dec != audit.DecisionApplyTest {
		t.Fatalf("第三次执行应重新检测，实际 %s", dec)
	}
}

func TestExecApplyModifiedSQLRetest(t *testing.T) {
	f := &fakeYearning{testResp: []map[string]interface{}{
		{"sql": "UPDATE t SET a=1", "affect_rows": 1, "level": 2},
	}}
	h := newApplyTestHandler(t, f)
	h.mu.Lock()
	h.schema = "orders"
	h.mu.Unlock()
	if _, _, err := h.execApply(applyUpdate); err != nil {
		t.Fatal(err)
	}
	// 改一个字符：指纹不匹配，重新检测而不是提单。
	if _, dec, err := h.execApply(applyUpdate + " "); err != nil || dec != audit.DecisionApplyTest {
		t.Fatalf("修改后的 SQL 应重新检测: dec=%s err=%v", dec, err)
	}
	if f.orderCalls != 0 {
		t.Fatal("修改后的 SQL 不应提单")
	}
}

func TestExecApplyRejected(t *testing.T) {
	f := &fakeYearning{}
	h := newApplyTestHandler(t, f)

	// 只读语句带前缀。
	_, dec, err := h.execApply("/apply#查一下 SELECT 1")
	if err == nil || dec != audit.DecisionRejected {
		t.Fatalf("只读语句带前缀应拒绝: dec=%s err=%v", dec, err)
	}
	if !strings.Contains(err.Error(), "未识别到 DML/DDL") {
		t.Fatalf("错误文案错误: %v", err)
	}

	// 混型 DDL+DML。
	_, _, err = h.execApply("/apply#混合 ALTER TABLE t ADD c int; UPDATE t SET a=1;")
	if err == nil || !strings.Contains(err.Error(), "只能是一种类型") {
		t.Fatalf("混型应拒绝: %v", err)
	}

	// 未 USE 且无两段式库名。
	_, _, err = h.execApply(applyUpdate)
	if err == nil || !strings.Contains(err.Error(), "无法确定目标库") {
		t.Fatalf("无目标库应拒绝: %v", err)
	}
	if f.testCalls != 0 {
		t.Fatal("被拒绝的语句不应调用检测")
	}
}

func TestExecApplyMalformedPrefixGivesUsageHint(t *testing.T) {
	h := newApplyTestHandler(t, &fakeYearning{})
	// 前缀合法但格式非法（只读 SQL / 空描述）：应给 apply 用法提示，
	// 而不是落到只读拦截的「不支持的语句类型 /APPLY#DESC」。
	for _, raw := range []string{
		"/apply#desc SELECT 1",
		"/apply#只有描述没有SQL",
		"/apply# 更新订单状态 UPDATE t SET a=1",
	} {
		_, dec, err := h.execQuery(raw, &audit.Event{})
		if err == nil || dec != audit.DecisionRejected {
			t.Fatalf("%q 应拒绝: dec=%s err=%v", raw, dec, err)
		}
		if strings.Contains(err.Error(), "不支持的语句类型") {
			t.Fatalf("%q 应给 apply 用法提示，实际: %v", raw, err)
		}
	}
}

func TestExecApplyMaintenanceVerbMessage(t *testing.T) {
	h := newApplyTestHandler(t, &fakeYearning{})
	h.mu.Lock()
	h.schema = "orders"
	h.mu.Unlock()
	// 单条 OPTIMIZE：解析阶段即拦（不在提单动词表）。
	_, _, err := h.execApply("/apply#维护 OPTIMIZE TABLE logs;")
	if err == nil || !strings.Contains(err.Error(), "未识别到 DML/DDL") {
		t.Fatalf("单条 OPTIMIZE 应在解析阶段拒绝: %v", err)
	}
	// 多语句中的 OPTIMIZE：走分类，给维护语句专属提示。
	_, _, err = h.execApply("/apply#维护 DELETE FROM logs WHERE id<10; OPTIMIZE TABLE logs;")
	if err == nil || !strings.Contains(err.Error(), "不在工单支持范围") {
		t.Fatalf("多语句中的 OPTIMIZE 应给专属提示: %v", err)
	}
}

func TestExecApplyTestFailureNoPending(t *testing.T) {
	f := &fakeYearning{testResp: []map[string]interface{}{
		{"sql": "DROP TABLE x", "level": 0, "error": "无权限"},
	}}
	h := newApplyTestHandler(t, f)
	h.mu.Lock()
	h.schema = "orders"
	h.mu.Unlock()

	res, dec, err := h.execApply(applyUpdate)
	if err != nil {
		t.Fatalf("审核失败也应正常回包: %v", err)
	}
	if dec != audit.DecisionApplyTest {
		t.Fatalf("审计路径错误: %s", dec)
	}
	if h.pending.Len() != 0 {
		t.Fatal("存在审核失败语句不应存 pending")
	}
	if !bytes.Contains(res.Resultset.RowDatas[0], []byte("审核失败")) {
		t.Fatal("结果集应含审核失败状态")
	}
}

func TestExecApplyTwoSegmentRouting(t *testing.T) {
	f := &fakeYearning{testResp: []map[string]interface{}{
		{"sql": "DELETE FROM logs", "affect_rows": 5, "level": 2},
	}}
	h := newApplyTestHandler(t, f)
	raw := "/apply#orders#清理过期数据\nDELETE FROM logs WHERE created_at < '2025-01-01';"
	if _, dec, err := h.execApply(raw); err != nil || dec != audit.DecisionApplyTest {
		t.Fatalf("两段式应检测成功: dec=%s err=%v", dec, err)
	}
	if h.pending.Len() != 1 {
		t.Fatal("应存 pending")
	}
	// 提单时目标库应为两段式指定的 orders（不依赖 h.schema）。
	if _, dec, err := h.execApply(raw); err != nil || dec != audit.DecisionApplySubmitted {
		t.Fatalf("两段式二次执行应提单: dec=%s err=%v", dec, err)
	}
	if body := f.orderBodies[0]; body["data_base"] != "orders" {
		t.Fatalf("目标库应为两段式指定的库名: %v", body["data_base"])
	}
}

func TestExecApplyDDLMixed(t *testing.T) {
	f := &fakeYearning{testResp: []map[string]interface{}{
		{"sql": "CREATE TABLE x(id int)", "level": 2},
	}}
	h := newApplyTestHandler(t, f)
	raw := "/apply#orders#建表 CREATE TABLE x(id int);"
	_, dec, err := h.execApply(raw)
	if err != nil {
		t.Fatalf("DDL 应检测成功: %v", err)
	}
	if dec != audit.DecisionApplyTest {
		t.Fatalf("dec=%s", dec)
	}
	if _, dec, err := h.execApply(raw); err != nil || dec != audit.DecisionApplySubmitted {
		t.Fatalf("DDL 二次执行应提单: %v", err)
	}
	if body := f.orderBodies[0]; body["type"].(float64) != 0 {
		t.Fatalf("DDL 工单 type 应为 0: %v", body["type"])
	}
}

func resJSON(t *testing.T, res interface{}) string {
	t.Helper()
	b, _ := json.Marshal(res)
	return string(b)
}
