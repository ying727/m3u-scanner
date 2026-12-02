package ui

import (
	"context"
	"crypto/md5"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"m3u-scanner/internal/epg"
	"m3u-scanner/internal/ffprobe"
	"m3u-scanner/internal/netutil"
	"m3u-scanner/internal/parser"
	"m3u-scanner/internal/scanner"
)

//go:embed static/*
var staticFiles embed.FS

// Server represents the web UI server
type Server struct {
	playlist     *parser.M3UPlaylist
	results      []scanner.ScanResult
	resultIndex  map[string]int
	resultsMutex sync.RWMutex

	scanning   bool
	scanMutex  sync.Mutex
	cancelFunc context.CancelFunc

	// scanGen 是播放列表代际号：每次 loadPlaylist 递增。扫描启动时记录
	// 自己的代际，写入结果前校验，防止旧列表的扫描结果串写到新列表。
	scanGen uint64

	progress scanner.ScanProgress

	clients      map[chan string]bool
	clientsMutex sync.Mutex

	settings     Settings
	settingsPath string

	resultsPath  string
	lastScanTime time.Time

	thumbnails map[string]string // URL -> base64 thumbnail
	thumbMutex sync.RWMutex
	thumbDir   string

	epgData *epg.EPG
}

// Settings holds scanner settings
type Settings struct {
	Concurrency int    `json:"concurrency"`
	Timeout     int    `json:"timeout"`
	QuickCheck  bool   `json:"quickCheck"`
	UserAgent   string `json:"userAgent"`
}

const (
	maxUploadSize   = 100 << 20 // 100 MiB
	maxPlaylistSize = 10 << 20  // 10 MiB
)

// PersistedScanData holds scan results for disk persistence
type PersistedScanData struct {
	Results   []scanner.ScanResult `json:"results"`
	StartTime time.Time            `json:"start_time"`
	EndTime   time.Time            `json:"end_time"`
	Total     int                  `json:"total"`
	Available int                  `json:"available"`
	Failed    int                  `json:"failed"`
}

// NewServer creates a new web UI server
func NewServer() *Server {
	thumbDir := filepath.Join(os.TempDir(), "m3u-scanner-thumbnails")
	_ = os.MkdirAll(thumbDir, 0755)

	settingsPath := filepath.Join(configDir(), "settings.json")
	s := &Server{
		results:      make([]scanner.ScanResult, 0),
		resultIndex:  make(map[string]int),
		clients:      make(map[chan string]bool),
		settings:     Settings{Concurrency: 20, Timeout: 15, QuickCheck: false},
		settingsPath: settingsPath,
		resultsPath:  filepath.Join(configDir(), "scan_results.json"),
		thumbnails:   make(map[string]string),
		thumbDir:     thumbDir,
	}
	s.loadSettings()
	s.loadResults()
	return s
}

func configDir() string {
	if exePath, err := os.Executable(); err == nil {
		return filepath.Dir(exePath)
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "."
}

func (s *Server) loadSettings() {
	data, err := os.ReadFile(s.settingsPath)
	if err != nil {
		return
	}
	var loaded Settings
	if json.Unmarshal(data, &loaded) == nil {
		s.settings = loaded
	}
}

func (s *Server) saveSettings() {
	s.resultsMutex.RLock()
	settings := s.settings
	s.resultsMutex.RUnlock()
	data, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		log.Printf("save settings: marshal: %v", err)
		return
	}
	if err := atomicWriteFile(s.settingsPath, data, 0644); err != nil {
		log.Printf("save settings: %v", err)
	}
}

// atomicWriteFile writes data via a temporary file and rename, preventing
// partially-written JSON files if the process is interrupted.
func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func (s *Server) saveResults() {
	s.resultsMutex.RLock()
	results := append([]scanner.ScanResult(nil), s.results...)
	persisted := PersistedScanData{
		Results:   results,
		StartTime: s.lastScanTime,
		EndTime:   time.Now(),
	}
	for _, r := range results {
		if r.StreamInfo != nil {
			if r.StreamInfo.Available {
				persisted.Available++
			} else if r.StreamInfo.Error != "" {
				persisted.Failed++
			}
		}
	}
	persisted.Total = len(results)
	s.resultsMutex.RUnlock()

	jsonData, err := json.MarshalIndent(persisted, "", "  ")
	if err != nil {
		log.Printf("save results: marshal: %v", err)
		return
	}
	if err := atomicWriteFile(s.resultsPath, jsonData, 0644); err != nil {
		log.Printf("save results: %v", err)
	}
}

func (s *Server) loadResults() {
	data, err := os.ReadFile(s.resultsPath)
	if err != nil {
		return
	}
	var loaded PersistedScanData
	if json.Unmarshal(data, &loaded) != nil || len(loaded.Results) == 0 {
		return
	}

	s.resultsMutex.Lock()
	s.results = loaded.Results
	s.resultIndex = make(map[string]int, len(loaded.Results))
	for i, r := range loaded.Results {
		// 与 loadPlaylist 一致：重复 URL 只记首个出现位置
		if _, exists := s.resultIndex[r.Channel.URL]; !exists {
			s.resultIndex[r.Channel.URL] = i
		}
	}
	s.lastScanTime = loaded.EndTime
	s.resultsMutex.Unlock()
}

// handler builds the HTTP handler for the web UI. Tests call this directly
// so they don't need to bind a port (and Run() also reuses it).
func (s *Server) handler() http.Handler {
	mux := http.NewServeMux()

	// API routes
	mux.HandleFunc("/api/upload", s.handleUpload)
	mux.HandleFunc("/api/load-url", s.handleLoadURL)
	mux.HandleFunc("/api/scan/start", s.handleStartScan)
	mux.HandleFunc("/api/scan/stop", s.handleStopScan)
	mux.HandleFunc("/api/results", s.handleResults)
	mux.HandleFunc("/api/export", s.handleExport)
	mux.HandleFunc("/api/export/json", s.handleExportJSON)
	mux.HandleFunc("/api/export/csv", s.handleExportCSV)
	mux.HandleFunc("/api/rename", s.handleRename)
	mux.HandleFunc("/api/deduplicate", s.handleDeduplicate)
	mux.HandleFunc("/api/play", s.handlePlay)
	mux.HandleFunc("/api/settings", s.handleSettings)
	mux.HandleFunc("/api/status", s.handleStatus)
	mux.HandleFunc("/api/events", s.handleSSE)
	mux.HandleFunc("/api/thumbnail", s.handleThumbnail)
	mux.HandleFunc("/api/stream", s.handleStream)
	mux.HandleFunc("/api/scan/single", s.handleScanSingle)
	mux.HandleFunc("/api/scan/failed", s.handleScanFailed)
	mux.HandleFunc("/api/results/clear", s.handleClearResults)
	mux.HandleFunc("/api/epg", s.handleEPG)

	// Static files
	mux.HandleFunc("/", s.handleStatic)

	// Reject cross-origin requests while leaving non-browser requests (no Origin) unaffected.
	return sameOriginGuard(mux)
}

// sameOriginGuard rejects requests that carry an Origin header not matching
// the request Host, mitigating cross-site request forgery against the local
// API. Same-origin requests either omit Origin (GET navigation) or echo the
// request host back.
func sameOriginGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Host == "" || u.Host != r.Host ||
				(u.Scheme != "http" && u.Scheme != "https") {
				http.Error(w, "cross-origin request rejected", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// Run starts the web server
func (s *Server) Run(port int) error {
	// Bind to loopback by default: the UI exposes control and proxy endpoints
	// and should not be reachable from the network without explicit deployment
	// configuration.
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	appURL := fmt.Sprintf("http://localhost:%d", port)

	fmt.Printf("M3U Scanner 启动: %s\n", appURL)
	fmt.Println("按 Ctrl+C 停止服务")

	go func() {
		time.Sleep(500 * time.Millisecond)
		openBrowser(appURL)
	}()

	srv := &http.Server{
		Addr:    addr,
		Handler: s.handler(),
		// 不设 WriteTimeout：SSE (/api/events) 需要无限期保持写连接
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute, // 容纳大文件上传
		IdleTimeout:       2 * time.Minute,
	}
	return srv.ListenAndServe()
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/" {
		path = "/index.html"
	}
	if strings.Contains(path, "..") {
		http.NotFound(w, r)
		return
	}

	content, err := staticFiles.ReadFile("static" + path)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	switch {
	case strings.HasSuffix(path, ".html"):
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	case strings.HasSuffix(path, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(path, ".js"):
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	}

	_, _ = w.Write(content)
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize)
	file, _, err := r.FormFile("file")
	if err != nil {
		jsonError(w, "读取文件失败", http.StatusBadRequest)
		return
	}
	defer file.Close()

	tmp, err := os.CreateTemp("", "m3u-*.m3u")
	if err != nil {
		jsonError(w, "创建临时文件失败", http.StatusInternalServerError)
		return
	}
	defer os.Remove(tmp.Name())

	if _, err := io.Copy(tmp, file); err != nil {
		_ = tmp.Close()
		jsonError(w, "保存上传文件失败", http.StatusBadRequest)
		return
	}
	if err := tmp.Close(); err != nil {
		jsonError(w, "保存上传文件失败", http.StatusBadRequest)
		return
	}

	playlist, err := parser.ParseFile(tmp.Name())
	if err != nil {
		jsonError(w, "解析M3U失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	s.loadPlaylist(playlist)
	jsonResponse(w, map[string]interface{}{
		"success":  true,
		"channels": len(playlist.Channels),
	})
}

func (s *Server) handleLoadURL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "无效请求", http.StatusBadRequest)
		return
	}
	if !netutil.IsAllowedURL(req.URL) {
		jsonError(w, "URL 不合法（仅支持公网 http/https）", http.StatusBadRequest)
		return
	}

	s.resultsMutex.RLock()
	userAgent := s.settings.UserAgent
	s.resultsMutex.RUnlock()

	playlist, err := parser.ParseURLWithUA(req.URL, userAgent)
	if err != nil {
		jsonError(w, "加载URL失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	s.loadPlaylist(playlist)
	jsonResponse(w, map[string]interface{}{
		"success":  true,
		"channels": len(playlist.Channels),
	})
}

func (s *Server) loadPlaylist(playlist *parser.M3UPlaylist) {
	// 换列表意味着旧扫描的结果无处安放：先取消进行中的扫描，
	// runScan 的代际校验会丢弃残留结果。
	s.scanMutex.Lock()
	if s.cancelFunc != nil {
		s.cancelFunc()
	}
	s.scanMutex.Unlock()

	s.resultsMutex.Lock()
	s.scanGen++
	gen := s.scanGen
	s.playlist = playlist
	s.results = make([]scanner.ScanResult, len(playlist.Channels))
	s.resultIndex = make(map[string]int, len(playlist.Channels))
	for i, ch := range playlist.Channels {
		// IPTV 列表存在重复 URL：首个出现者占用索引，与去重“保留首个”一致
		if _, exists := s.resultIndex[ch.URL]; !exists {
			s.resultIndex[ch.URL] = i
		}
		s.results[i] = scanner.ScanResult{Channel: ch}
	}
	s.progress = scanner.ScanProgress{Total: len(playlist.Channels)}
	// 旧列表的 EPG 不能再被新列表的频道查询到
	s.epgData = nil
	s.resultsMutex.Unlock()

	s.thumbMutex.Lock()
	s.thumbnails = make(map[string]string)
	s.thumbMutex.Unlock()

	// Load EPG asynchronously if URL is present
	if playlist.EPGUrl != "" {
		go func() {
			epgData, err := epg.ParseURL(playlist.EPGUrl)
			if err != nil {
				log.Printf("EPG加载失败: %v", err)
				return
			}
			s.resultsMutex.Lock()
			// 期间又换了列表的话，本次结果作废
			if s.scanGen != gen {
				s.resultsMutex.Unlock()
				return
			}
			s.epgData = epgData
			s.resultsMutex.Unlock()
			s.broadcast("epg_loaded")
			log.Printf("EPG加载成功: %d个频道, %d个节目", len(epgData.Channels), len(epgData.Programmes))
		}()
	}
}

func (s *Server) handleEPG(w http.ResponseWriter, r *http.Request) {
	channelID := r.URL.Query().Get("channel_id")
	if channelID == "" {
		jsonError(w, "需要channel_id参数", http.StatusBadRequest)
		return
	}

	s.resultsMutex.RLock()
	epgData := s.epgData
	s.resultsMutex.RUnlock()

	if epgData == nil {
		jsonResponse(w, map[string]interface{}{"available": false})
		return
	}

	channelEPG := epgData.GetChannelEPG(channelID)
	if channelEPG == nil {
		jsonResponse(w, map[string]interface{}{"available": false})
		return
	}

	current := epgData.GetCurrentProgramme(channelID)
	jsonResponse(w, map[string]interface{}{
		"available": true,
		"channel":   channelEPG,
		"current":   current,
	})
}

func (s *Server) handleStartScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.scanMutex.Lock()
	if s.scanning {
		s.scanMutex.Unlock()
		jsonError(w, "扫描正在进行中", http.StatusBadRequest)
		return
	}

	s.resultsMutex.RLock()
	playlist := s.playlist
	s.resultsMutex.RUnlock()
	if playlist == nil {
		s.scanMutex.Unlock()
		jsonError(w, "未加载播放列表", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancelFunc = cancel
	s.scanning = true
	s.scanMutex.Unlock()

	s.resultsMutex.RLock()
	gen := s.scanGen
	s.resultsMutex.RUnlock()

	go s.runScan(ctx, playlist, gen)
	jsonResponse(w, map[string]bool{"success": true})
}

func (s *Server) runScan(ctx context.Context, playlist *parser.M3UPlaylist, gen uint64) {
	defer func() {
		s.scanMutex.Lock()
		s.scanning = false
		s.cancelFunc = nil
		s.scanMutex.Unlock()
		s.broadcast("scan_complete")
	}()

	s.resultsMutex.RLock()
	settings := s.settings
	concurrency := settings.Concurrency
	timeout := settings.Timeout
	quickCheck := settings.QuickCheck
	playlistLen := len(playlist.Channels)
	s.resultsMutex.RUnlock()

	if concurrency <= 0 {
		concurrency = 20
	}
	if concurrency > 100 {
		concurrency = 100
	}
	if timeout <= 0 {
		timeout = 15
	}

	sc := scanner.NewScanner(concurrency, time.Duration(timeout)*time.Second, quickCheck, settings.UserAgent)
	progressCh := make(chan scanner.ScanProgress, 100)
	resultCh := make(chan scanner.ScanResult, playlistLen)
	errCh := make(chan error, 1)

	go func() {
		errCh <- sc.Scan(ctx, playlist, progressCh, resultCh)
	}()

	for progressCh != nil || resultCh != nil {
		select {
		case p, ok := <-progressCh:
			if !ok {
				progressCh = nil
				continue
			}
			s.resultsMutex.Lock()
			// 列表已切换则丢弃过期进度
			if s.scanGen == gen {
				s.progress = p
			}
			s.resultsMutex.Unlock()
			s.broadcast("progress")
		case result, ok := <-resultCh:
			if !ok {
				resultCh = nil
				continue
			}
			s.resultsMutex.Lock()
			// URLs are not unique in IPTV playlists. Prefer the first still
			// unscanned row with the same URL/name, then fall back to the legacy
			// URL index for persisted data.
			if s.scanGen == gen {
				idx := -1
				for i := range s.results {
					if s.results[i].Channel.URL == result.Channel.URL &&
						s.results[i].Channel.Name == result.Channel.Name &&
						s.results[i].StreamInfo == nil {
						idx = i
						break
					}
				}
				if idx < 0 {
					var found bool
					idx, found = s.resultIndex[result.Channel.URL]
					if !found {
						idx = -1
					}
				}
				if idx >= 0 && idx < len(s.results) {
					s.results[idx] = result
				}
			}
			s.resultsMutex.Unlock()
		}
	}

	if err := <-errCh; err != nil && err != context.Canceled {
		log.Printf("scan error: %v", err)
	}

	s.resultsMutex.RLock()
	stale := s.scanGen != gen
	s.resultsMutex.RUnlock()
	if !stale {
		s.resultsMutex.Lock()
		s.lastScanTime = time.Now()
		s.resultsMutex.Unlock()
		s.saveResults()
	}
}

func (s *Server) handleStopScan(w http.ResponseWriter, r *http.Request) {
	s.scanMutex.Lock()
	cancel := s.cancelFunc
	s.scanMutex.Unlock()

	if cancel != nil {
		cancel()
	}
	jsonResponse(w, map[string]bool{"success": true})
}

func (s *Server) handleScanSingle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "无效请求", http.StatusBadRequest)
		return
	}
	if req.URL == "" {
		jsonError(w, "需要URL参数", http.StatusBadRequest)
		return
	}
	// Enforce the same outbound URL check as /api/load-url.
	if !netutil.IsAllowedURL(req.URL) {
		jsonError(w, "URL 不合法（仅支持公网 http/https）", http.StatusBadRequest)
		return
	}

	s.resultsMutex.RLock()
	timeout := s.settings.Timeout
	quickCheck := s.settings.QuickCheck
	userAgent := s.settings.UserAgent
	s.resultsMutex.RUnlock()

	if timeout <= 0 {
		timeout = 15
	}

	var streamInfo *ffprobe.StreamInfo
	if quickCheck {
		ok, responseTime, err := ffprobe.CheckAvailability(req.URL, time.Duration(timeout)*time.Second, userAgent)
		streamInfo = &ffprobe.StreamInfo{
			Available:    ok,
			ResponseTime: responseTime,
		}
		if err != nil {
			streamInfo.Error = err.Error()
			streamInfo.ErrorType = ffprobe.ClassifyError(err)
		}
	} else {
		streamInfo = ffprobe.ProbeWithUA(req.URL, time.Duration(timeout)*time.Second, userAgent)
	}

	s.resultsMutex.Lock()
	// IPTV 列表常有重复 URL：它们指向同一路流，扫描结果应写入所有匹配行
	for i := range s.results {
		if s.results[i].Channel.URL == req.URL {
			s.results[i].StreamInfo = streamInfo
			s.results[i].ScannedAt = time.Now()
		}
	}
	s.resultsMutex.Unlock()

	s.saveResults()
	s.broadcast("progress")
	jsonResponse(w, map[string]interface{}{
		"success":     true,
		"stream_info": streamInfo,
	})
}

func (s *Server) handleScanFailed(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.scanMutex.Lock()
	if s.scanning {
		s.scanMutex.Unlock()
		jsonError(w, "扫描正在进行中", http.StatusBadRequest)
		return
	}

	s.resultsMutex.RLock()
	playlist := s.playlist
	var channels []parser.Channel
	for _, result := range s.results {
		if result.StreamInfo == nil || !result.StreamInfo.Available {
			channels = append(channels, result.Channel)
		}
	}
	s.resultsMutex.RUnlock()

	if playlist == nil {
		s.scanMutex.Unlock()
		jsonError(w, "未加载播放列表", http.StatusBadRequest)
		return
	}
	if len(channels) == 0 {
		s.scanMutex.Unlock()
		jsonResponse(w, map[string]interface{}{"success": true, "count": 0})
		return
	}

	filteredPlaylist := &parser.M3UPlaylist{
		Channels: channels,
		EPGUrl:   playlist.EPGUrl,
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancelFunc = cancel
	s.scanning = true
	s.scanMutex.Unlock()

	s.resultsMutex.RLock()
	gen := s.scanGen
	s.resultsMutex.RUnlock()

	go s.runScan(ctx, filteredPlaylist, gen)
	jsonResponse(w, map[string]interface{}{"success": true, "count": len(channels)})
}

func (s *Server) handleClearResults(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.resultsMutex.Lock()
	s.results = make([]scanner.ScanResult, 0)
	s.resultIndex = make(map[string]int)
	s.lastScanTime = time.Time{}
	s.progress = scanner.ScanProgress{}
	s.resultsMutex.Unlock()

	_ = os.Remove(s.resultsPath)
	s.broadcast("progress")
	jsonResponse(w, map[string]bool{"success": true})
}

func (s *Server) handleResults(w http.ResponseWriter, r *http.Request) {
	s.resultsMutex.RLock()
	// Always encode an empty slice as [] rather than null.
	results := append([]scanner.ScanResult{}, s.results...)
	progress := s.progress
	lastScanTime := s.lastScanTime
	s.resultsMutex.RUnlock()

	s.scanMutex.Lock()
	scanning := s.scanning
	s.scanMutex.Unlock()

	jsonResponse(w, map[string]interface{}{
		"results":      results,
		"progress":     progress,
		"scanning":     scanning,
		"lastScanTime": lastScanTime,
	})
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	s.resultsMutex.RLock()
	results := append([]scanner.ScanResult(nil), s.results...)
	s.resultsMutex.RUnlock()

	w.Header().Set("Content-Type", "application/x-mpegurl")
	w.Header().Set("Content-Disposition", "attachment; filename=available_channels.m3u")

	_, _ = w.Write([]byte("#EXTM3U\n"))
	for _, result := range results {
		if result.StreamInfo == nil || !result.StreamInfo.Available {
			continue
		}
		ch := result.Channel
		line := "#EXTINF:-1"
		if ch.TVGId != "" {
			line += fmt.Sprintf(` tvg-id="%s"`, ch.TVGId)
		}
		if ch.Logo != "" {
			line += fmt.Sprintf(` tvg-logo="%s"`, ch.Logo)
		}
		if ch.GroupTitle != "" {
			line += fmt.Sprintf(` group-title="%s"`, ch.GroupTitle)
		}
		line += fmt.Sprintf(",%s\n%s\n", ch.Name, ch.URL)
		_, _ = w.Write([]byte(line))
	}
}

func (s *Server) handleExportJSON(w http.ResponseWriter, r *http.Request) {
	s.resultsMutex.RLock()
	results := append([]scanner.ScanResult{}, s.results...)
	s.resultsMutex.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", "attachment; filename=scan_results.json")
	_ = json.NewEncoder(w).Encode(results)
}

func (s *Server) handleExportCSV(w http.ResponseWriter, r *http.Request) {
	s.resultsMutex.RLock()
	results := append([]scanner.ScanResult(nil), s.results...)
	s.resultsMutex.RUnlock()

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=scan_results.csv")

	_, _ = w.Write([]byte("\xEF\xBB\xBF"))
	_, _ = w.Write([]byte("name,url,available,resolution,codec,bitrate,response_time\n"))

	for _, result := range results {
		ch := result.Channel
		info := result.StreamInfo

		available := "false"
		resolution := ""
		codec := ""
		bitrate := "0"
		responseTime := "0"

		if info != nil {
			if info.Available {
				available = "true"
				responseTime = fmt.Sprintf("%d", info.ResponseTime/1000000)
			}

			if len(info.VideoStreams) > 0 {
				v := info.VideoStreams[0]
				fo := strings.ToLower(v.FieldOrder)
				isInterlaced := fo == "tt" || fo == "bb" || fo == "tb" || fo == "bt"
				if isInterlaced {
					resolution = fmt.Sprintf("%dx%di", v.Width, v.Height)
				} else {
					resolution = fmt.Sprintf("%dx%dp", v.Width, v.Height)
				}
				codec = v.Codec
				bitrate = fmt.Sprintf("%d", v.BitRate)
			}
		}

		line := fmt.Sprintf("%s,%s,%s,%s,%s,%s,%s\n",
			escapeCSV(ch.Name),
			escapeCSV(ch.URL),
			available,
			resolution,
			codec,
			bitrate,
			responseTime,
		)
		_, _ = w.Write([]byte(line))
	}
}

func escapeCSV(s string) string {
	if containsAny(s, ",\"\n\r") {
		return fmt.Sprintf("\"%s\"", strings.ReplaceAll(s, "\"", "\"\""))
	}
	return s
}

func containsAny(s, chars string) bool {
	for i := 0; i < len(s); i++ {
		for j := 0; j < len(chars); j++ {
			if s[i] == chars[j] {
				return true
			}
		}
	}
	return false
}

func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Find     string `json:"find"`
		Replace  string `json:"replace"`
		UseRegex bool   `json:"use_regex"`
	}

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		jsonError(w, "Invalid request body", http.StatusBadRequest)
		return
	}

	s.resultsMutex.Lock()

	if s.playlist == nil {
		s.resultsMutex.Unlock()
		jsonError(w, "没有加载播放列表", http.StatusBadRequest)
		return
	}

	count := 0
	var re *regexp.Regexp
	var err error

	if req.UseRegex {
		re, err = regexp.Compile(req.Find)
		if err != nil {
			s.resultsMutex.Unlock()
			jsonError(w, "Invalid regex pattern: "+err.Error(), http.StatusBadRequest)
			return
		}
	}

	for i := range s.playlist.Channels {
		oldName := s.playlist.Channels[i].Name
		newName := oldName

		if req.UseRegex {
			newName = re.ReplaceAllString(oldName, req.Replace)
		} else {
			newName = strings.ReplaceAll(oldName, req.Find, req.Replace)
		}

		if oldName != newName {
			s.playlist.Channels[i].Name = newName
			// results[i] 与 playlist.Channels[i] 索引对齐（loadPlaylist/handleDeduplicate
			// 都按索引重建），改名按索引同步，不会把同 URL 其他频道的名字覆盖掉
			if i < len(s.results) {
				s.results[i].Channel.Name = newName
			}
			count++
		}
	}
	s.resultsMutex.Unlock()

	s.saveResults()

	jsonResponse(w, map[string]interface{}{
		"success": true,
		"count":   count,
	})
}

func (s *Server) handleDeduplicate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.resultsMutex.Lock()

	if s.playlist == nil {
		s.resultsMutex.Unlock()
		jsonError(w, "没有加载播放列表", http.StatusBadRequest)
		return
	}

	duplicates := s.playlist.DeduplicateChannels()

	// If we had results, we should re-sync the results array to match the new playlist
	if len(s.results) > 0 {
		newResults := make([]scanner.ScanResult, len(s.playlist.Channels))
		newIndex := make(map[string]int, len(s.playlist.Channels))

		for i, ch := range s.playlist.Channels {
			if oldIdx, ok := s.resultIndex[ch.URL]; ok {
				newResults[i] = s.results[oldIdx]
			} else {
				newResults[i] = scanner.ScanResult{Channel: ch}
			}
			newIndex[ch.URL] = i
		}

		s.results = newResults
		s.resultIndex = newIndex

		// Update progress total
		s.progress.Total = len(s.playlist.Channels)
	}
	s.resultsMutex.Unlock()

	// 与单次扫描/清空结果保持一致：内存变更落盘
	s.saveResults()

	jsonResponse(w, map[string]interface{}{
		"success":   true,
		"count":     duplicates,
		"remaining": len(s.playlist.Channels),
	})
}

func (s *Server) handlePlay(w http.ResponseWriter, r *http.Request) {
	streamURL := r.URL.Query().Get("url")
	player := r.URL.Query().Get("player")

	if streamURL == "" {
		jsonError(w, "需要URL参数", http.StatusBadRequest)
		return
	}
	// 仅允许公网 http/https：该地址会被交给外部播放器或系统默认处理程序，
	// 限制协议可避免 file:// 等任意 scheme 被拉起
	if !netutil.IsAllowedURL(streamURL) {
		jsonError(w, "URL 不合法（仅支持公网 http/https）", http.StatusBadRequest)
		return
	}

	var cmd *exec.Cmd
	var err error

	switch player {
	case "potplayer":
		if runtime.GOOS == "windows" {
			// 用 rundll32 的 FileProtocolHandler 调起自定义 scheme，
			// 不经过 cmd.exe 解析，URL 中的元字符无法注入命令行
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", "potplayer://"+streamURL)
		}
	case "vlc":
		if runtime.GOOS == "windows" {
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", "vlc://"+streamURL)
		} else if runtime.GOOS == "darwin" {
			cmd = exec.Command("open", "-a", "VLC", streamURL)
		} else {
			cmd = exec.Command("vlc", streamURL)
		}
	case "iina":
		if runtime.GOOS == "darwin" {
			cmd = exec.Command("open", "-a", "IINA", "--args", "--url="+streamURL)
		}
	case "mpv":
		cmd = exec.Command("mpv", streamURL)
	case "nplayer":
		cmd = exec.Command("open", "nplayer-"+streamURL)
	case "infuse":
		cmd = exec.Command("open", "infuse://x-callback-url/play?url="+streamURL)
	case "mxplayer":
		if runtime.GOOS == "windows" {
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler",
				"intent://"+streamURL+"#Intent;package=com.mxtech.videoplayer.ad;end")
		}
	case "kodi":
		if runtime.GOOS == "windows" {
			cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", "kodi://"+streamURL)
		} else {
			cmd = exec.Command("kodi", streamURL)
		}
	default:
		switch runtime.GOOS {
		case "windows":
			for _, p := range []string{"vlc", "mpv", "ffplay"} {
				if _, err := exec.LookPath(p); err == nil {
					cmd = exec.Command(p, streamURL)
					break
				}
			}
			if cmd == nil {
				cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", streamURL)
			}
		case "darwin":
			cmd = exec.Command("open", streamURL)
		default:
			cmd = exec.Command("xdg-open", streamURL)
		}
	}

	if cmd == nil {
		jsonError(w, "不支持此播放器", http.StatusBadRequest)
		return
	}

	err = cmd.Start()
	if err != nil {
		jsonError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	jsonResponse(w, map[string]bool{"success": true})
}

// handleThumbnail generates and returns a thumbnail for a stream
func (s *Server) handleThumbnail(w http.ResponseWriter, r *http.Request) {
	streamURL := r.URL.Query().Get("url")
	if streamURL == "" {
		jsonError(w, "需要URL参数", http.StatusBadRequest)
		return
	}
	if !netutil.IsAllowedURL(streamURL) {
		jsonError(w, "URL 不合法", http.StatusBadRequest)
		return
	}

	s.thumbMutex.RLock()
	if thumb, ok := s.thumbnails[streamURL]; ok {
		s.thumbMutex.RUnlock()
		jsonResponse(w, map[string]string{"thumbnail": thumb})
		return
	}
	s.thumbMutex.RUnlock()

	thumb, err := s.generateThumbnail(streamURL)
	if err != nil {
		jsonError(w, "生成缩略图失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.thumbMutex.Lock()
	s.thumbnails[streamURL] = thumb
	s.thumbMutex.Unlock()

	jsonResponse(w, map[string]string{"thumbnail": thumb})
}

func (s *Server) generateThumbnail(streamURL string) (string, error) {
	hash := md5.Sum([]byte(streamURL))
	filename := fmt.Sprintf("%x.jpg", hash)
	outputPath := filepath.Join(s.thumbDir, filename)

	if _, err := os.Stat(outputPath); err == nil {
		data, err := os.ReadFile(outputPath)
		if err == nil {
			return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data), nil
		}
	}

	ffmpegPath := getFFmpegPath()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	release, ok := ffprobe.AcquireSemaphore(ctx)
	if !ok {
		return "", ctx.Err()
	}
	defer release()

	cmd := exec.CommandContext(ctx, ffmpegPath,
		"-i", streamURL,
		"-ss", "00:00:02",
		"-vframes", "1",
		"-vf", "scale=1280:-1",
		"-q:v", "2",
		"-y",
		outputPath,
	)

	if err := cmd.Run(); err != nil {
		return "", err
	}

	data, err := os.ReadFile(outputPath)
	if err != nil {
		return "", err
	}

	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(data), nil
}

// handleStream proxies the stream for web playback
func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	streamURL := r.URL.Query().Get("url")
	if streamURL == "" {
		http.Error(w, "需要URL参数", http.StatusBadRequest)
		return
	}
	if !netutil.IsAllowedURL(streamURL) {
		http.Error(w, "URL 不合法", http.StatusBadRequest)
		return
	}

	// Use configured User-Agent, fallback to a common one
	s.resultsMutex.RLock()
	ua := s.settings.UserAgent
	s.resultsMutex.RUnlock()
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}

	// Retry logic for transient failures
	var resp *http.Response
	var err error
	maxRetries := 2
	for attempt := 0; attempt <= maxRetries; attempt++ {
		// 拨号时固定本次解析的 IP 并拒绝私网地址，防止 DNS 重绑定绕过校验
		client := netutil.NewSafeClient(30 * time.Second)
		req, reqErr := http.NewRequest("GET", streamURL, nil)
		if reqErr != nil {
			http.Error(w, reqErr.Error(), http.StatusInternalServerError)
			return
		}

		req.Header.Set("User-Agent", ua)
		// Forward Referer to satisfy CDN restrictions
		if ref := r.Header.Get("Referer"); ref != "" {
			req.Header.Set("Referer", ref)
		} else {
			req.Header.Set("Referer", streamURL)
		}

		resp, err = client.Do(req)
		if err == nil && resp.StatusCode < 500 {
			break
		}
		if resp != nil {
			resp.Body.Close()
			resp = nil
		}
		if attempt < maxRetries {
			time.Sleep(time.Duration(500*(attempt+1)) * time.Millisecond)
		}
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if resp == nil {
		http.Error(w, "upstream returned error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		http.Error(w, fmt.Sprintf("upstream returned status: %s", resp.Status), http.StatusBadGateway)
		return
	}

	isM3U8 := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "mpegurl") ||
		strings.HasSuffix(strings.ToLower(streamURL), ".m3u8")

	if isM3U8 {
		body, err := io.ReadAll(io.LimitReader(resp.Body, maxPlaylistSize+1))
		if err != nil {
			http.Error(w, "failed to read upstream playlist", http.StatusBadGateway)
			return
		}
		if len(body) > maxPlaylistSize {
			http.Error(w, "upstream playlist too large", http.StatusBadGateway)
			return
		}
		rewritten := rewriteM3U8Segments(string(body), streamURL)

		for k, v := range resp.Header {
			if strings.ToLower(k) == "content-length" {
				continue
			}
			for _, vv := range v {
				w.Header().Add(k, vv)
			}
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(rewritten)))
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write([]byte(rewritten))
	} else {
		for k, v := range resp.Header {
			for _, vv := range v {
				w.Header().Add(k, vv)
			}
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}
}

// rewriteM3U8Segments rewrites relative segment URLs in an m3u8 playlist
// to use the /api/stream proxy, so the browser can fetch them without CORS issues.
func rewriteM3U8Segments(content string, baseURL string) string {
	parsed, err := url.Parse(baseURL)
	if err != nil {
		return content
	}
	baseDir := parsed.Scheme + "://" + parsed.Host
	if idx := strings.LastIndex(parsed.Path, "/"); idx >= 0 {
		baseDir += parsed.Path[:idx+1]
	}

	resolveURL := func(raw string) string {
		raw = strings.TrimSpace(raw)
		raw = strings.Trim(raw, "\"'")
		if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
			return "/api/stream?url=" + url.QueryEscape(raw)
		}
		return "/api/stream?url=" + url.QueryEscape(baseDir+raw)
	}

	var result strings.Builder
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			result.WriteString(line)
			result.WriteString("\n")
			continue
		}

		// Handle #EXT-X-KEY and similar directives with URI attributes
		if strings.HasPrefix(trimmed, "#") && strings.Contains(trimmed, "URI=") {
			rewritten := rewriteURIAttribute(trimmed, resolveURL)
			result.WriteString(rewritten)
			result.WriteString("\n")
			continue
		}

		if strings.HasPrefix(trimmed, "#") {
			result.WriteString(line)
			result.WriteString("\n")
			continue
		}

		// This is a URL line (segment or sub-playlist)
		result.WriteString(resolveURL(trimmed))
		result.WriteString("\n")
	}
	return result.String()
}

// rewriteURIAttribute rewrites URI="..." values in HLS directives like #EXT-X-KEY
func rewriteURIAttribute(line string, resolveURL func(string) string) string {
	idx := strings.Index(line, "URI=")
	if idx < 0 {
		return line
	}

	// Find the URI value (quoted or unquoted)
	uriStart := idx + 4
	if uriStart >= len(line) {
		return line
	}

	quote := byte(0)
	if line[uriStart] == '"' || line[uriStart] == '\'' {
		quote = line[uriStart]
		uriStart++
	}

	// Find end of URI value
	uriEnd := uriStart
	for uriEnd < len(line) {
		if quote != 0 && line[uriEnd] == quote {
			break
		}
		if quote == 0 && (line[uriEnd] == ',' || line[uriEnd] == ' ' || line[uriEnd] == '\n') {
			break
		}
		uriEnd++
	}

	uriValue := line[uriStart:uriEnd]
	proxied := resolveURL(uriValue)

	// Reconstruct the line
	var b strings.Builder
	b.WriteString(line[:idx+4])
	if quote != 0 {
		b.WriteByte(quote)
	}
	b.WriteString(proxied)
	if quote != 0 {
		b.WriteByte(quote)
	}
	b.WriteString(line[uriEnd:])
	return b.String()
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.resultsMutex.RLock()
		settings := s.settings
		s.resultsMutex.RUnlock()
		jsonResponse(w, settings)
		return
	}

	if r.Method == http.MethodPost {
		var newSettings Settings
		if err := json.NewDecoder(r.Body).Decode(&newSettings); err != nil {
			jsonError(w, "无效设置", http.StatusBadRequest)
			return
		}

		if newSettings.Concurrency <= 0 {
			newSettings.Concurrency = 20
		}
		if newSettings.Concurrency > 100 {
			newSettings.Concurrency = 100
		}
		if newSettings.Timeout <= 0 {
			newSettings.Timeout = 15
		}
		if newSettings.Timeout > 120 {
			newSettings.Timeout = 120
		}

		s.resultsMutex.Lock()
		s.settings = newSettings
		s.resultsMutex.Unlock()
		s.saveSettings()

		jsonResponse(w, newSettings)
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	jsonResponse(w, map[string]interface{}{
		"ffprobe":     ffprobe.IsFFprobeAvailable(),
		"ffprobePath": ffprobe.GetFFprobePath(),
	})
}

// SSE for real-time updates
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := make(chan string, 10)
	s.clientsMutex.Lock()
	s.clients[ch] = true
	s.clientsMutex.Unlock()

	defer func() {
		s.clientsMutex.Lock()
		delete(s.clients, ch)
		s.clientsMutex.Unlock()
		close(ch)
	}()

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "SSE not supported", http.StatusInternalServerError)
		return
	}

	for {
		select {
		case msg := <-ch:
			_, _ = fmt.Fprintf(w, "data: %s\n\n", msg)
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (s *Server) broadcast(event string) {
	s.clientsMutex.Lock()
	defer s.clientsMutex.Unlock()
	for ch := range s.clients {
		select {
		case ch <- event:
		default:
		}
	}
}

func jsonResponse(w http.ResponseWriter, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(data); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func jsonError(w http.ResponseWriter, message string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": message}); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func openBrowser(appURL string) {
	var err error
	switch runtime.GOOS {
	case "windows":
		err = exec.Command("rundll32", "url.dll,FileProtocolHandler", appURL).Start()
	case "darwin":
		err = exec.Command("open", appURL).Start()
	default:
		err = exec.Command("xdg-open", appURL).Start()
	}
	if err != nil {
		log.Printf("打开浏览器失败: %v", err)
	}
}

// getFFmpegPath finds ffmpeg executable
func getFFmpegPath() string {
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name = "ffmpeg.exe"
	}

	if exePath, err := os.Executable(); err == nil {
		localPath := filepath.Join(filepath.Dir(exePath), name)
		if _, err := os.Stat(localPath); err == nil {
			return localPath
		}
	}

	if cwd, err := os.Getwd(); err == nil {
		localPath := filepath.Join(cwd, name)
		if _, err := os.Stat(localPath); err == nil {
			return localPath
		}
	}

	if path, err := exec.LookPath(name); err == nil {
		return path
	}

	return name
}
