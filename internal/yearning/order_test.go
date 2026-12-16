package yearning

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/toolsHelp/Yearning-sql-proxy/internal/config"
)

// newTestClient 构造指向 httptest 服务端的 Client。
func newTestClient(t *testing.T, h http.Handler) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg := &config.Config{Yearning: config.Yearning{
		BaseURL:       srv.URL,
		LoginUser:     "u",
		LoginPassword: "p",
		AuthMode:      "ldap",
		IsLDAP:        true,
	}}
	cfg.Timeout.Query = 5 * time.Second
	cfg.Timeout.Connect = 5 * time.Second
	return NewClient(cfg), srv
}

func TestDoReqRetryOn401(t *testing.T) {
	count := 0
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ldap" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 1200, "payload": map[string]string{"token": "t2"},
			})
			return
		}
		count++
		if count == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"code": 1200, "payload": map[string]string{"ok": "yes"},
		})
	}))
	var out map[string]string
	if _, err := c.doReq(http.MethodGet, "/api/v2/x", nil, &out); err != nil {
		t.Fatalf("401 后重试应成功: %v", err)
	}
	if out["ok"] != "yes" {
		t.Fatalf("payload 未解析: %+v", out)
	}
	if count != 2 { // 首次 401 + 重试成功（登录请求不计数）
		t.Fatalf("业务请求次数应为 2，实际 %d", count)
	}
}

func TestDoReqAPIError(t *testing.T) {
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ldap" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 1200, "payload": map[string]string{"token": "t"},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"code": 1311, "text": "RPC call failed！"})
	}))
	_, err := c.doReq(http.MethodGet, "/api/v2/x", nil, nil)
	apiErr, ok := err.(*APIError)
	if !ok {
		t.Fatalf("应返回 *APIError，实际 %T: %v", err, err)
	}
	if apiErr.Code != 1311 || apiErr.Text != "RPC call failed！" {
		t.Fatalf("APIError 字段错误: %+v", apiErr)
	}
}

func TestDoReqEmptyBodyOK(t *testing.T) {
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ldap" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 1200, "payload": map[string]string{"token": "t"},
			})
			return
		}
		// 空 body：审核关闭等场景 Yearning 直接 return。
	}))
	if _, err := c.doReq(http.MethodGet, "/api/v2/x", nil, nil); err != nil {
		t.Fatalf("空 body 应视为成功: %v", err)
	}
}

func TestOrderSources(t *testing.T) {
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ldap" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"code": 1200, "payload": map[string]string{"token": "t"},
			})
			return
		}
		if r.URL.Query().Get("tp") != "dml" {
			t.Errorf("tp 参数应为 dml，实际 %q", r.URL.Query().Get("tp"))
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"code": 1200,
			"payload": []map[string]interface{}{
				{"source": "s2", "source_id": "2"},
				{"source": "s1", "source_id": "1"},
				{"source": "s1", "source_id": "1"}, // 重复项应去重
			},
		})
	}))
	srcs, err := c.DMLSources()
	if err != nil {
		t.Fatalf("DMLSources 失败: %v", err)
	}
	if len(srcs) != 2 || srcs[0].Name != "s1" || srcs[1].Name != "s2" {
		t.Fatalf("去重/排序错误: %+v", srcs)
	}
}
