package ui

// Offline HTTP handler tests via httptest.

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"m3u-scanner/internal/epg"
	"m3u-scanner/internal/ffprobe"
)

const testM3U = `#EXTM3U
#EXTINF:-1 group-title="测试" tvg-logo="http://example.com/logo.png",频道一
http://example.com/stream1.m3u8
#EXTINF:-1 group-title="测试",频道二
http://example.com/stream2.m3u8
`

func doAPI(t *testing.T, s *Server, method, path string, body *bytes.Buffer, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != nil {
		req = httptest.NewRequest(method, path, body)
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rr := httptest.NewRecorder()
	s.handler().ServeHTTP(rr, req)
	return rr
}

func postJSON(t *testing.T, s *Server, path, payload string) *httptest.ResponseRecorder {
	t.Helper()
	return doAPI(t, s, http.MethodPost, path, bytes.NewBufferString(payload), "application/json")
}

func decodeBody(t *testing.T, rr *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var m map[string]interface{}
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatalf("响应不是合法 JSON: %v, body=%q", err, rr.Body.String())
	}
	return m
}

func uploadFile(t *testing.T, s *Server, filename, content string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	fw, err := w.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return doAPI(t, s, http.MethodPost, "/api/upload", &buf, w.FormDataContentType())
}

// 上传一个能解析的 m3u，看返回的频道数对不对
func TestUploadValidM3U(t *testing.T) {
	s := NewServer()
	rr := uploadFile(t, s, "test.m3u", testM3U)

	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d, body=%q", rr.Code, rr.Body.String())
	}
	m := decodeBody(t, rr)
	if m["success"] != true {
		t.Errorf("期望 success=true, 实际 %v", m["success"])
	}
	if m["channels"] != float64(2) {
		t.Errorf("期望 channels=2, 实际 %v", m["channels"])
	}
}

// 上传时不带文件，应该 400 而不是 500
func TestUploadNoFile(t *testing.T) {
	s := NewServer()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("note", "no file here")
	_ = w.Close()
	rr := doAPI(t, s, http.MethodPost, "/api/upload", &buf, w.FormDataContentType())

	if rr.Code != http.StatusBadRequest {
		t.Fatalf("期望 400, 实际 %d", rr.Code)
	}
	if decodeBody(t, rr)["error"] == nil {
		t.Error("期望返回里带 error 字段")
	}
}

// upload 只接受 POST
func TestUploadMethodNotAllowed(t *testing.T) {
	s := NewServer()
	rr := doAPI(t, s, http.MethodGet, "/api/upload", nil, "")
	if rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("期望 405, 实际 %d", rr.Code)
	}
}

// 传非法 JSON，应该 400
func TestLoadURLBadJSON(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/load-url", "this is not json")
	if rr.Code != http.StatusBadRequest {
		t.Errorf("期望 400, 实际 %d", rr.Code)
	}
}

// 内网 IP / 非 http(s) 协议的 URL 直接拦掉，不真发请求
func TestLoadURLRejected(t *testing.T) {
	s := NewServer()
	for _, u := range []string{
		"http://192.168.1.1/list.m3u",
		"http://127.0.0.1:8080/x.m3u",
		"ftp://example.com/list.m3u",
		"not a url",
		"",
	} {
		payload, _ := json.Marshal(map[string]string{"url": u})
		rr := postJSON(t, s, "/api/load-url", string(payload))
		if rr.Code != http.StatusBadRequest {
			t.Errorf("url=%q 期望 400, 实际 %d", u, rr.Code)
		}
	}
}

// 没加载播放列表就点开始扫描，应该 400
func TestScanStartWithoutPlaylist(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/scan/start", "{}")
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("期望 400, 实际 %d", rr.Code)
	}
	m := decodeBody(t, rr)
	if !strings.Contains(m["error"].(string), "未加载播放列表") {
		t.Errorf("错误信息不对: %v", m["error"])
	}
}

// 没在扫描时点停止，应该 200（幂等）
func TestScanStopWhenIdle(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/scan/stop", "{}")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	if decodeBody(t, rr)["success"] != true {
		t.Error("期望 success=true")
	}
}

// 读默认设置
func TestGetSettings(t *testing.T) {
	s := NewServer()
	rr := doAPI(t, s, http.MethodGet, "/api/settings", nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	m := decodeBody(t, rr)
	if m["concurrency"] != float64(20) {
		t.Errorf("默认并发期望 20, 实际 %v", m["concurrency"])
	}
	if m["timeout"] != float64(15) {
		t.Errorf("默认超时期望 15, 实际 %v", m["timeout"])
	}
}

// 改设置，正常值原样存
func TestPostSettingsValid(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/settings", `{"concurrency":30,"timeout":20,"quickCheck":true,"userAgent":"test-agent"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	m := decodeBody(t, rr)
	if m["concurrency"] != float64(30) || m["timeout"] != float64(20) {
		t.Errorf("设置没存进去: %v", m)
	}
	if m["quickCheck"] != true || m["userAgent"] != "test-agent" {
		t.Errorf("字段不对: %v", m)
	}
}

// 超限的值要被 clamp，不能让前端传个 9999 把机器打爆
func TestPostSettingsClamped(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/settings", `{"concurrency":500,"timeout":500}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	m := decodeBody(t, rr)
	if m["concurrency"] != float64(100) {
		t.Errorf("并发期望被 clamp 到 100, 实际 %v", m["concurrency"])
	}
	if m["timeout"] != float64(120) {
		t.Errorf("超时期望被 clamp 到 120, 实际 %v", m["timeout"])
	}
}

// 设置接口传非法 JSON，应该 400
func TestPostSettingsBadJSON(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/settings", "{bad json")
	if rr.Code != http.StatusBadRequest {
		t.Errorf("期望 400, 实际 %d", rr.Code)
	}
}

// 空状态下拉结果列表
func TestGetResultsEmpty(t *testing.T) {
	s := NewServer()
	rr := doAPI(t, s, http.MethodGet, "/api/results", nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	m := decodeBody(t, rr)
	if m["scanning"] != false {
		t.Errorf("期望 scanning=false, 实际 %v", m["scanning"])
	}
	if _, ok := m["results"]; !ok {
		t.Error("期望返回里带 results 字段")
	}
}

// 一条龙：上传 -> 查结果里能看到两个频道
func TestUploadThenResults(t *testing.T) {
	s := NewServer()
	uploadFile(t, s, "test.m3u", testM3U)

	rr := doAPI(t, s, http.MethodGet, "/api/results", nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	m := decodeBody(t, rr)
	results, ok := m["results"].([]interface{})
	if !ok {
		t.Fatalf("results 不是数组: %v", m["results"])
	}
	if len(results) != 2 {
		t.Fatalf("期望 2 条结果, 实际 %d", len(results))
	}
	first := results[0].(map[string]interface{})["channel"].(map[string]interface{})
	if first["name"] != "频道一" {
		t.Errorf("第一个频道名不对: %v", first["name"])
	}
}

// 清空结果
func TestClearResults(t *testing.T) {
	s := NewServer()
	uploadFile(t, s, "test.m3u", testM3U)
	rr := postJSON(t, s, "/api/results/clear", "{}")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	rr = doAPI(t, s, http.MethodGet, "/api/results", nil, "")
	if n := len(decodeBody(t, rr)["results"].([]interface{})); n != 0 {
		t.Errorf("清空后期望 0 条, 实际 %d", n)
	}
}

// 没加载列表就重命名，应该 400
func TestRenameWithoutPlaylist(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/rename", `{"find":"a","replace":"b"}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("期望 400, 实际 %d", rr.Code)
	}
}

// 没加载列表就去重，应该 400
func TestDeduplicateWithoutPlaylist(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/deduplicate", "{}")
	if rr.Code != http.StatusBadRequest {
		t.Errorf("期望 400, 实际 %d", rr.Code)
	}
}

// 状态接口，至少能通
func TestStatus(t *testing.T) {
	s := NewServer()
	rr := doAPI(t, s, http.MethodGet, "/api/status", nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	if _, ok := decodeBody(t, rr)["ffprobe"]; !ok {
		t.Error("期望返回里带 ffprobe 字段")
	}
}

// 导出接口，空结果时也该 200 且是 m3u 格式头
func TestExportEmpty(t *testing.T) {
	s := NewServer()
	rr := doAPI(t, s, http.MethodGet, "/api/export", nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "application/x-mpegurl" {
		t.Errorf("Content-Type 期望 application/x-mpegurl, 实际 %s", ct)
	}
	if !strings.HasPrefix(rr.Body.String(), "#EXTM3U") {
		t.Errorf("body 应该以 #EXTM3U 开头, 实际 %q", rr.Body.String())
	}
}

// Security & Origin checks

func TestScanSingleRejectsPrivateURL(t *testing.T) {
	s := NewServer()
	rr := postJSON(t, s, "/api/scan/single", `{"url":"http://127.0.0.1:9999/live"}`)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("期望 400, 实际 %d, body=%q", rr.Code, rr.Body.String())
	}
}

func TestScanSingleRejectsNonHTTP(t *testing.T) {
	s := NewServer()
	for _, raw := range []string{"ftp://example.com/live", "file:///C:/Windows/system.ini"} {
		payload, _ := json.Marshal(map[string]string{"url": raw})
		rr := postJSON(t, s, "/api/scan/single", string(payload))
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("url=%q 期望 400, 实际 %d", raw, rr.Code)
		}
	}
}

// /api/play 只放行公网 http/https（只测被拒路径，避免真的拉起播放器）。
func TestPlayRejectsPrivateAndNonHTTP(t *testing.T) {
	s := NewServer()
	for _, raw := range []string{
		"http://127.0.0.1/live",
		"http://192.168.1.1/live",
		"file:///C:/Windows/system.ini",
		"ftp://example.com/live",
	} {
		q := "http://example.com/api/play?url=" + url.QueryEscape(raw)
		rr := doAPI(t, s, http.MethodGet, q, nil, "")
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("url=%q 期望 400, 实际 %d", raw, rr.Code)
		}
	}
}

// 跨站 Origin 请求应返回 403
func TestCrossOriginRejected(t *testing.T) {
	s := NewServer()
	req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{"concurrency":5}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://evil.example.com")
	rr := httptest.NewRecorder()
	s.handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("期望 403, 实际 %d, body=%q", rr.Code, rr.Body.String())
	}
}

// Origin: null 同样返回 403
func TestNullOriginRejected(t *testing.T) {
	s := NewServer()
	req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{"concurrency":5}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "null")
	rr := httptest.NewRecorder()
	s.handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("期望 403, 实际 %d", rr.Code)
	}
}

// 同源 Origin 应放行（httptest.NewRequest 默认 Host=example.com）。
func TestSameOriginAllowed(t *testing.T) {
	s := NewServer()
	req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(`{"concurrency":5}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	rr := httptest.NewRecorder()
	s.handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d, body=%q", rr.Code, rr.Body.String())
	}
}

// 不带 Origin 的请求正常放行
func TestNoOriginAllowed(t *testing.T) {
	s := NewServer()
	rr := doAPI(t, s, http.MethodGet, "/api/status", nil, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
}

// Duplicate URL & state reset

const dupURLM3U = `#EXTM3U
#EXTINF:-1,频道甲
http://example.com/same.m3u8
#EXTINF:-1,频道乙
http://example.com/same.m3u8
`

// results 与 playlist 按索引对齐，改第二个同名 URL 频道只更新它自己
func TestRenameUpdatesOwnDuplicateURLRow(t *testing.T) {
	s := NewServer()
	if rr := uploadFile(t, s, "dup.m3u", dupURLM3U); rr.Code != http.StatusOK {
		t.Fatalf("上传失败: %d, body=%q", rr.Code, rr.Body.String())
	}

	// 只改第二个频道的名字（“频道乙”是“频道乙”独有的子串，不会命中“频道甲”）
	rr := postJSON(t, s, "/api/rename", `{"find":"乙","replace":"二"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d, body=%q", rr.Code, rr.Body.String())
	}
	if m := decodeBody(t, rr); m["count"] != float64(1) {
		t.Fatalf("期望改名 1 条, 实际 %v", m["count"])
	}

	rr = doAPI(t, s, http.MethodGet, "/api/results", nil, "")
	results, ok := decodeBody(t, rr)["results"].([]interface{})
	if !ok || len(results) != 2 {
		t.Fatalf("期望 2 行结果, 实际 %v", results)
	}
	row0 := results[0].(map[string]interface{})["channel"].(map[string]interface{})["name"]
	row1 := results[1].(map[string]interface{})["channel"].(map[string]interface{})["name"]
	if row0 != "频道甲" {
		t.Errorf("第 0 行不应被波及, 实际 %v", row0)
	}
	if row1 != "频道二" {
		t.Errorf("第 1 行应改名为 频道二, 实际 %v", row1)
	}
}

// 同名子串出现在两个频道时，两行的名字都要同步。
func TestRenameBothDuplicateURLRows(t *testing.T) {
	s := NewServer()
	if rr := uploadFile(t, s, "dup.m3u", dupURLM3U); rr.Code != http.StatusOK {
		t.Fatalf("上传失败: %d, body=%q", rr.Code, rr.Body.String())
	}

	rr := postJSON(t, s, "/api/rename", `{"find":"频道","replace":"电视"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d", rr.Code)
	}
	if m := decodeBody(t, rr); m["count"] != float64(2) {
		t.Fatalf("期望改名 2 条, 实际 %v", m["count"])
	}

	rr = doAPI(t, s, http.MethodGet, "/api/results", nil, "")
	results := decodeBody(t, rr)["results"].([]interface{})
	for i, row := range results {
		name := row.(map[string]interface{})["channel"].(map[string]interface{})["name"]
		if name != "电视甲" && name != "电视乙" {
			t.Errorf("第 %d 行应改名为 电视甲/电视乙, 实际 %v", i, name)
		}
	}
}

// 去重保留首个结果行，扫描状态跟着保留。
func TestDeduplicateKeepsFirstScanResult(t *testing.T) {
	s := NewServer()
	if rr := uploadFile(t, s, "dup.m3u", dupURLM3U); rr.Code != http.StatusOK {
		t.Fatalf("上传失败: %d", rr.Code)
	}

	// 标记首行已有扫描结果
	s.resultsMutex.Lock()
	s.results[0].StreamInfo = &ffprobe.StreamInfo{Available: true}
	s.resultsMutex.Unlock()

	rr := postJSON(t, s, "/api/deduplicate", `{}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("期望 200, 实际 %d, body=%q", rr.Code, rr.Body.String())
	}
	m := decodeBody(t, rr)
	if m["count"] != float64(1) || m["remaining"] != float64(1) {
		t.Fatalf("期望去重 1 条、剩 1 条, 实际 %v", m)
	}

	rr = doAPI(t, s, http.MethodGet, "/api/results", nil, "")
	results := decodeBody(t, rr)["results"].([]interface{})
	if len(results) != 1 {
		t.Fatalf("期望剩 1 行, 实际 %d", len(results))
	}
	si := results[0].(map[string]interface{})["stream_info"]
	if si == nil || !si.(map[string]interface{})["available"].(bool) {
		t.Error("去重应保留首个结果的扫描状态")
	}
}

// 换播放列表后旧 EPG 不应继续生效。
func TestLoadPlaylistResetsEPG(t *testing.T) {
	s := NewServer()
	s.resultsMutex.Lock()
	s.epgData = &epg.EPG{}
	s.resultsMutex.Unlock()

	if rr := uploadFile(t, s, "new.m3u", testM3U); rr.Code != http.StatusOK {
		t.Fatalf("上传失败: %d", rr.Code)
	}

	s.resultsMutex.RLock()
	hasEPG := s.epgData != nil
	s.resultsMutex.RUnlock()
	if hasEPG {
		t.Error("换列表后应清空旧 EPG")
	}
}
