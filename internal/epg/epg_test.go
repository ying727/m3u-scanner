package epg

import (
	"bytes"
	"compress/gzip"
	"strings"
	"testing"
	"time"
)

func sampleEPGXML() string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<tv>
  <channel id="cctv1">
    <display-name>CCTV-1 综合</display-name>
    <icon src="http://example.com/cctv1.png"/>
  </channel>
  <programme start="20240101120000 +0800" stop="20240101130000 +0800" channel="cctv1">
    <title lang="zh">新闻联播</title>
    <desc lang="zh">晚间新闻</desc>
    <category lang="zh">新闻</category>
  </programme>
  <programme start="20240101130000 +0800" stop="20240101140000 +0800" channel="cctv1">
    <title lang="zh">天气预报</title>
  </programme>
  <programme start="20240101150000" stop="20240101160000" channel="cctv2">
    <title lang="zh">其他频道</title>
  </programme>
</tv>`
}

func TestParseEPG(t *testing.T) {
	e, err := parseEPG(strings.NewReader(sampleEPGXML()), "test.xml")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(e.Channels) != 1 {
		t.Fatalf("期望 1 个频道, 实际 %d", len(e.Channels))
	}
	ch := e.Channels[0]
	if ch.ID != "cctv1" {
		t.Errorf("频道 ID = %q, 期望 %q", ch.ID, "cctv1")
	}
	if len(ch.DisplayName) == 0 || ch.DisplayName[0] != "CCTV-1 综合" {
		t.Errorf("频道名解析错误: %v", ch.DisplayName)
	}
	if ch.Icon == nil || ch.Icon.Src != "http://example.com/cctv1.png" {
		t.Errorf("图标解析错误: %v", ch.Icon)
	}
	if len(e.Programmes) != 3 {
		t.Fatalf("期望 3 个节目, 实际 %d", len(e.Programmes))
	}
}

func TestParseEPGGzipBySuffix(t *testing.T) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(sampleEPGXML())); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	e, err := parseEPG(bytes.NewReader(buf.Bytes()), "epg.xml.gz")
	if err != nil {
		t.Fatalf("gzip 解析失败: %v", err)
	}
	if len(e.Programmes) != 3 {
		t.Fatalf("期望 3 个节目, 实际 %d", len(e.Programmes))
	}
}

func TestParseEPGTime(t *testing.T) {
	tests := []struct {
		input string
		valid bool
		year  int
	}{
		{"20240101120000 +0800", true, 2024},
		{"20240101120000", true, 2024},
		{"不是时间", false, 1},
		{"", false, 1},
	}
	for _, tt := range tests {
		got := parseEPGTime(tt.input)
		if got.IsZero() == tt.valid {
			t.Errorf("parseEPGTime(%q) zero=%v, 期望 valid=%v", tt.input, got.IsZero(), tt.valid)
		}
		if tt.valid && got.Year() != tt.year {
			t.Errorf("parseEPGTime(%q).Year() = %d, 期望 %d", tt.input, got.Year(), tt.year)
		}
	}
}

func TestGetChannelEPG(t *testing.T) {
	e, err := parseEPG(strings.NewReader(sampleEPGXML()), "test.xml")
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}

	cep := e.GetChannelEPG("cctv1")
	if cep == nil {
		t.Fatal("期望返回频道节目单")
	}
	if cep.Name != "CCTV-1 综合" {
		t.Errorf("Name = %q, 期望 %q", cep.Name, "CCTV-1 综合")
	}
	if cep.Icon != "http://example.com/cctv1.png" {
		t.Errorf("Icon = %q", cep.Icon)
	}
	if len(cep.Programmes) != 2 {
		t.Fatalf("期望 cctv1 有 2 个节目, 实际 %d", len(cep.Programmes))
	}
	if cep.Programmes[0].Title != "新闻联播" {
		t.Errorf("Title = %q, 期望 %q", cep.Programmes[0].Title, "新闻联播")
	}
	if cep.Programmes[0].Description != "晚间新闻" {
		t.Errorf("Description = %q", cep.Programmes[0].Description)
	}

	if e.GetChannelEPG("不存在") != nil {
		t.Error("未知频道应返回 nil")
	}
}

func TestGetCurrentProgramme(t *testing.T) {
	now := time.Now()
	layout := "20060102150405 -0700"

	e := &EPG{
		Programmes: []EPGProgramme{
			{
				Channel: "cctv1",
				Start:   now.Add(-2 * time.Hour).Format(layout),
				Stop:    now.Add(-1 * time.Hour).Format(layout),
				Title:   []LangText{{Text: "已结束"}},
			},
			{
				Channel: "cctv1",
				Start:   now.Add(-30 * time.Minute).Format(layout),
				Stop:    now.Add(30 * time.Minute).Format(layout),
				Title:   []LangText{{Text: "正在播出"}},
			},
			{
				Channel: "cctv1",
				Start:   now.Add(1 * time.Hour).Format(layout),
				Stop:    now.Add(2 * time.Hour).Format(layout),
				Title:   []LangText{{Text: "还没开始"}},
			},
		},
	}

	cur := e.GetCurrentProgramme("cctv1")
	if cur == nil {
		t.Fatal("期望找到正在播出的节目")
	}
	if cur.Title != "正在播出" {
		t.Errorf("Title = %q, 期望 %q", cur.Title, "正在播出")
	}

	if e.GetCurrentProgramme("cctv2") != nil {
		t.Error("无节目频道应返回 nil")
	}
}
