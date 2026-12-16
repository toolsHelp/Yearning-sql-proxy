package yearning

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
)

// APIError 是 Yearning 统一响应包装 {code, text} 中的业务错误。
// code: 1200 成功；5555 权限不足/参数错误；1311 Engine RPC 不可用。
type APIError struct {
	Code int
	Text string
}

func (e *APIError) Error() string {
	if e.Text != "" {
		return fmt.Sprintf("Yearning 返回错误 code=%d: %s", e.Code, e.Text)
	}
	return fmt.Sprintf("Yearning 返回错误 code=%d", e.Code)
}

// SQLTestRecord 对应 Yearning engine.Record（网页「检测」按钮的单条语句结果）。
type SQLTestRecord struct {
	SQL        string `json:"sql"`
	AffectRows uint   `json:"affect_rows"`
	Status     string `json:"status"`
	Error      string `json:"error"`
	Level      uint8  `json:"level"` // 0=错误 1=警告 2=正常
	ExecTime   string `json:"exec_time"`
	Table      string `json:"table"`
	Schema     string `json:"schema"`
	IsOSC      bool   `json:"is_osc"`
}

// OrderRequest 是提交上线工单（POST /api/v2/common/post）的请求体。
// work_id/username/status/assigned 等由 Yearning 服务端生成，不发送。
type OrderRequest struct {
	Type     int    `json:"type"` // 0=DDL 1=DML
	Backup   uint   `json:"backup"`
	IDC      string `json:"idc"`    // 传空，服务端从数据源回填
	Source   string `json:"source"` // 传空，同上
	SourceId string `json:"source_id"`
	DataBase string `json:"data_base"`
	Table    string `json:"table"`
	SQL      string `json:"sql"`
	Text     string `json:"text"` // 工单描述
	Delay    string `json:"delay"`
	Relevant []int  `json:"relevant"`
}

// respWrapper 是 Yearning API 统一响应包装的最小结构。
type respWrapper struct {
	Code    int             `json:"code"`
	Text    string          `json:"text"`
	Payload json.RawMessage `json:"payload"`
}

// doReq 执行带 Bearer token 的任意 method 请求，body 可为 nil。
// 401/403 时清 token 并原样重试一次（登录态过期的常见恢复路径）。
// 响应按 {code, text, payload} 包装解析；code != 1200 且非空 code 时返回 *APIError。
// 空响应体视为成功（与 EnsureQueryOrder 的容错口径一致）。
// 返回完整包装：部分接口（如提单）把业务消息放在 text 而非 payload。
func (c *Client) doReq(method, path string, body []byte, out interface{}) (*respWrapper, error) {
	for attempt := 0; ; attempt++ {
		token, err := c.Token()
		if err != nil {
			return nil, err
		}
		var rd *bytes.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		} else {
			rd = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, c.cfg.BaseURL()+path, rd)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			return nil, fmt.Errorf("请求 %s 失败: %w", path, err)
		}
		failed := resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden
		if failed && attempt == 0 {
			resp.Body.Close()
			c.ClearToken()
			continue
		}
		if failed {
			resp.Body.Close()
			return nil, fmt.Errorf("请求 %s 返回 HTTP %d（鉴权失败）", path, resp.StatusCode)
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, fmt.Errorf("请求 %s 返回 HTTP %d", path, resp.StatusCode)
		}
		var w respWrapper
		dec := json.NewDecoder(resp.Body)
		if err := dec.Decode(&w); err != nil {
			resp.Body.Close()
			// 空 body 视为成功（审核关闭等场景 Yearning 直接 return）。
			log.Printf("%s %s 返回空 body，视为成功: %v", method, path, err)
			return &w, nil
		}
		resp.Body.Close()
		if w.Code != 0 && w.Code != 1200 {
			return &w, &APIError{Code: w.Code, Text: w.Text}
		}
		if out != nil && len(w.Payload) > 0 {
			if err := json.Unmarshal(w.Payload, out); err != nil {
				return &w, fmt.Errorf("解析 %s payload 失败: %w", path, err)
			}
		}
		return &w, nil
	}
}

// TestSQL 调 PUT /api/v2/fetch/test，与 Yearning 网页「检测」按钮同款接口。
// kind: 0=DDL 1=DML。返回每条语句的审核结果（含影响行数）。
func (c *Client) TestSQL(sourceID, database, sql string, kind int) ([]SQLTestRecord, error) {
	body, err := json.Marshal(map[string]interface{}{
		"source_id": sourceID,
		"sql":       sql,
		"data_base": database,
		"kind":      kind,
		"work_id":   "",
	})
	if err != nil {
		return nil, err
	}
	var recs []SQLTestRecord
	if _, err := c.doReq(http.MethodPut, "/api/v2/fetch/test", body, &recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// CreateOrder 提交 DML/DDL 上线工单（POST /api/v2/common/post）。
// 成功返回服务端 text（如「工单已提交」；work_id 由服务端生成，不在响应中）。
func (c *Client) CreateOrder(req *OrderRequest) (string, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	w, err := c.doReq(http.MethodPost, "/api/v2/common/post", body, nil)
	if err != nil {
		return "", err
	}
	return w.Text, nil
}

// applySourcePayload 是 fetch/source?tp=dml|ddl 的 payload 项。
type applySourcePayload = enumPayload

// orderSources 拉取有 DML/DDL 上线权限的数据源列表（tp=dml 或 tp=ddl）。
func (c *Client) orderSources(tp string) ([]Source, error) {
	var p applySourcePayload
	if err := c.doJSON(fmt.Sprintf("/api/v2/fetch/source?tp=%s", tp), &p); err != nil {
		return nil, err
	}
	out := make([]Source, 0, len(p.Payload))
	seen := map[string]bool{}
	for _, it := range p.Payload {
		name, _ := it["source"].(string)
		id, _ := it["source_id"].(string)
		if name == "" || id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, Source{Name: name, ID: id})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// DMLSources 返回有 DML 上线权限的数据源。
func (c *Client) DMLSources() ([]Source, error) { return c.orderSources("dml") }

// DDLSources 返回有 DDL 上线权限的数据源。
func (c *Client) DDLSources() ([]Source, error) { return c.orderSources("ddl") }
