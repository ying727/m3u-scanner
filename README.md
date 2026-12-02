# M3U Scanner

[![CI](https://github.com/ying727/m3u-scanner/actions/workflows/ci.yml/badge.svg)](https://github.com/ying727/m3u-scanner/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/ying727/m3u-scanner?display_name=tag)](https://github.com/ying727/m3u-scanner/releases)

一个用 Go 写的 IPTV（M3U / M3U8）播放列表检测工具，前端静态资源通过 `embed` 打进单个可执行文件，运行时在本地起一个 Web 界面操作。

网上找的直播源列表通常大半播不了，一个个扔播放器里试太慢，所以写了这个工具批量过一遍：看哪些能连、分辨率和编码是什么、顺带查 EPG 节目单，最后把能用的导出来。

## 功能

- 从本地文件或 URL 导入 M3U / M3U8 列表
- 并发检测可用性，可调并发数、超时时间、User-Agent，支持快速检测和失败重扫
- 调用 `ffprobe` / `ffmpeg` 提取编码、分辨率、帧率、HDR / Atmos 标识，采样估算码率，并截取预览图
- 内置网页播放器（`hls.js`），直连失败自动走本地 `/api/stream` 代理；也可直接拉起 PotPlayer、VLC、MPV、IINA 等本地播放器
- 支持按分组、分辨率、名称筛选，批量正则重命名、URL 去重，导出 M3U / JSON / CSV
- 支持 XMLTV（`.xml` / `.gz`）EPG 节目单

## 使用

可以直接从 [Releases](https://github.com/ying727/m3u-scanner/releases) 下载对应平台的可执行文件，或者自己编译（Go 1.21+，纯 Go 无 CGO 依赖）：

```bash
go build -o m3u-scanner .
./m3u-scanner            # 默认监听 127.0.0.1:8080 并打开浏览器
./m3u-scanner -port 9000
```

### FFmpeg / FFprobe（可选）

不装 `ffprobe` / `ffmpeg` 时，列表解析、导出和网页代理播放都能用；需要探流信息和截图时需要安装 FFmpeg。

```bash
brew install ffmpeg       # macOS
sudo apt install ffmpeg   # Debian / Ubuntu
scoop install ffmpeg      # Windows
```

查找顺序：`M3U_SCANNER_FFPROBE` 环境变量 → 程序所在目录 → 当前工作目录 → 系统 `PATH`（`ffmpeg` 查找逻辑相同，不含环境变量）。

## 实现细节

- 并发与子进程控制：扫描器与 `ffprobe` / `ffmpeg` 共用信号量限制并发进程数，避免大列表一次性拉起过多外部进程；调整并发度重建信号量时，已获取的令牌通过闭包归还到原 channel。每次探测用 `exec.CommandContext` 绑定超时，并加上 `-analyzeduration 1000000 -probesize 1000000` 防止直播流挂死。
- 码率采样与 UA 回退：部分直播流头部没有 `bit_rate`，会在探测后额外采样一段视频 packet（`-read_intervals %+2`），根据总字节数与 PTS 跨度估算码率，并用包大小变异系数（`stdDev / mean`）区分 CBR / ABR / VBR。未指定 User-Agent 且默认探测失败时，会依次用内置浏览器和播放器 UA 重试。
- HLS 代理重写：`/api/stream` 转发上游流并补上 `Access-Control-Allow-Origin: *`，遇到 `.m3u8` 会逐行把分片地址和 `#EXT-X-KEY` 中的 `URI` 改写成 `/api/stream?url=...`，并剥掉上游 `Content-Length` 按重写后的正文重算长度，避免播放器按原长度截断。
- 安全边界：HTTP 服务默认只绑 `127.0.0.1`，并通过 `Origin` 校验拒绝跨站请求；所有出站端点先由 `netutil.IsAllowedURL` 过滤非 `http/https` 协议及私网、回环、链路本地地址，实际发请求走 `netutil.NewSafeClient` 在拨号阶段二次解析校验并直连该 IP，避免 DNS 重绑定；Windows 调起外部播放器使用 `rundll32 url.dll,FileProtocolHandler`，不经由 `cmd.exe`。

## 目录说明

```text
main.go                  程序入口
internal/parser/         M3U / M3U8 解析与去重
internal/scanner/        并发扫描调度
internal/ffprobe/        ffprobe / ffmpeg 调用与流信息解析
internal/epg/            XMLTV 节目单解析
internal/netutil/        出站 URL 校验与拨号期 SSRF 防护客户端
internal/ui/             HTTP 服务、HLS 代理、embed 静态页面 (static/)
example.m3u              测试用列表样例
```

## 测试

```bash
go test ./...
go test -race ./...
```

## 协议

[MIT](LICENSE)
