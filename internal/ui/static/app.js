// State
let results = [];
let selectedIndex = -1;
let selectedChannelUrl = '';  // Track by URL instead of index
let scanning = false;
let currentStreamUrl = '';
let hls = null;
let favorites = [];
try {
    const storedFavorites = JSON.parse(localStorage.getItem('m3u-scanner-favorites') || '[]');
    if (Array.isArray(storedFavorites)) favorites = storedFavorites;
} catch (e) {
    console.warn('收藏列表解析失败，已重置', e);
}
let refreshTimer = null;
let refreshInFlight = false;
let refreshQueued = false;
let detailRenderKey = '';

// User Agents
const userAgents = {
    '': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36',
    'okhttp': 'okhttp/3.10.0',
    'okhttp-mod': 'okHttp/Mod-1.5.0.0',
    'android': 'Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36',
    'ios': 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1',
    'windows': 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36'
};

const errorTypeLabels = {
    'ffprobe_not_found': 'FFprobe 未找到',
    'timeout': '请求超时',
    'connection_refused': '连接被拒绝',
    'not_found': '未找到 (404)',
    'forbidden': '禁止访问 (403)',
    'dns_error': 'DNS解析失败',
    'network_error': '网络错误',
    'decode_error': '解码失败',
    'unknown': '未知错误'
};

// Elements
const fileInput = document.getElementById('fileInput');
const urlBtn = document.getElementById('urlBtn');
const scanBtn = document.getElementById('scanBtn');
const stopBtn = document.getElementById('stopBtn');
const rescanFailedBtn = document.getElementById('rescanFailedBtn');
const exportBtn = document.getElementById('exportBtn');
const settingsBtn = document.getElementById('settingsBtn');
const filterInput = document.getElementById('filterInput');
const resolutionFilter = document.getElementById('resolutionFilter');
const showAvailable = document.getElementById('showAvailable');
const hideDuplicates = document.getElementById('hideDuplicates');
const quickCheck = document.getElementById('quickCheck');
const channelList = document.getElementById('channelList');
const detailPanel = document.getElementById('detailPanel');
const statusText = document.getElementById('statusText');
const progressContainer = document.getElementById('progressContainer');
const progressBar = document.getElementById('progressBar');
const ffprobeStatus = document.getElementById('ffprobeStatus');

// Tools Modal Elements
const toolsBtn = document.getElementById('toolsBtn');
const toolsModal = document.getElementById('toolsModal');
const closeToolsModal = document.getElementById('closeToolsModal');
const deduplicateBtn = document.getElementById('deduplicateBtn');
const applyRenameBtn = document.getElementById('applyRenameBtn');
const findText = document.getElementById('findText');
const replaceText = document.getElementById('replaceText');
const useRegex = document.getElementById('useRegex');
const groupFilter = document.getElementById('groupFilter');
const sortBy = document.getElementById('sortBy');

// Initialize
document.addEventListener('DOMContentLoaded', init);

function init() {
    // Initialize theme
    initTheme();
    
    // Check FFprobe
    fetch('/api/status')
        .then(r => r.json())
        .then(data => {
            const status = data.ffprobe ? 'FFprobe: 已安装' : 'FFprobe: 未找到';
            ffprobeStatus.textContent = status;
            ffprobeStatus.style.color = data.ffprobe ? 'var(--success)' : 'var(--warning)';
            if (data.ffprobePath) {
                ffprobeStatus.title = `路径: ${data.ffprobePath}`;
            }
        });

    // Load settings
    fetch('/api/settings')
        .then(r => r.json())
        .then(data => {
            document.getElementById('concurrencyInput').value = data.concurrency;
            document.getElementById('timeoutInput').value = data.timeout;
            quickCheck.checked = data.quickCheck;
            if (data.userAgent) {
                const preset = Object.keys(userAgents).find(key => userAgents[key] === data.userAgent);
                if (preset) {
                    document.getElementById('uaPreset').value = preset;
                } else {
                    document.getElementById('uaPreset').value = 'custom';
                    document.getElementById('customUa').value = data.userAgent;
                    document.getElementById('customUaGroup').style.display = 'block';
                }
            }
        });

    // SSE for real-time updates
    const evtSource = new EventSource('/api/events');
    evtSource.onmessage = (e) => {
        if (e.data === 'progress' || e.data === 'scan_complete') {
            scheduleRefresh();
        }
    };

    // Event listeners
    fileInput.addEventListener('change', handleFileUpload);
    urlBtn.addEventListener('click', () => showModal('urlModal'));
    document.getElementById('loadUrlBtn').addEventListener('click', handleLoadURL);
    scanBtn.addEventListener('click', startScan);
    stopBtn.addEventListener('click', stopScan);
    rescanFailedBtn.addEventListener('click', rescanFailed);
    exportBtn.addEventListener('click', exportResults);
    document.getElementById('exportCsvBtn').addEventListener('click', exportCsvResults);
    settingsBtn.addEventListener('click', () => showModal('settingsModal'));
    document.getElementById('saveSettingsBtn').addEventListener('click', saveSettings);
    document.getElementById('themeBtn').addEventListener('click', toggleTheme);
    filterInput.addEventListener('input', renderChannelList);
    showAvailable.addEventListener('change', renderChannelList);
    if (hideDuplicates) hideDuplicates.addEventListener('change', renderChannelList);
    quickCheck.addEventListener('change', updateQuickCheck);
    groupFilter.addEventListener('change', renderChannelList);
    resolutionFilter.addEventListener('change', renderChannelList);
    sortBy.addEventListener('change', renderChannelList);
    document.getElementById('uaPreset').addEventListener('change', selectUserAgent);

    // Tools Event Listeners
    if (toolsBtn) toolsBtn.addEventListener('click', openToolsModal);
    if (closeToolsModal) closeToolsModal.addEventListener('click', closeToolsModalFn);
    if (deduplicateBtn) deduplicateBtn.addEventListener('click', handleDeduplicate);
    if (applyRenameBtn) applyRenameBtn.addEventListener('click', handleRename);

    // Enter key for URL modal
    document.getElementById('urlInput').addEventListener('keypress', (e) => {
        if (e.key === 'Enter') handleLoadURL();
    });

    // Close modals on background click
    document.querySelectorAll('.modal').forEach(modal => {
        modal.addEventListener('click', (e) => {
            if (e.target === modal) closeModal(modal.id);
        });
    });

    // Event delegation for data-action buttons (static + dynamic)
    document.addEventListener('click', handleAction);

    // Initial sync in case there are existing results on the server.
    refreshResults();
}

function updateQuickCheck() {
    fetch('/api/settings')
        .then(r => r.json())
        .then(settings => {
            settings.quickCheck = quickCheck.checked;
            return fetch('/api/settings', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(settings)
            });
        });
}

function scheduleRefresh(delay = 120) {
    if (refreshTimer) {
        clearTimeout(refreshTimer);
    }
    refreshTimer = setTimeout(() => {
        refreshTimer = null;
        refreshResults();
    }, delay);
}

async function handleFileUpload(e) {
    const file = e.target.files[0];
    if (!file) return;

    const formData = new FormData();
    formData.append('file', file);

    statusText.textContent = '加载中...';
    try {
        const res = await fetch('/api/upload', { method: 'POST', body: formData });
        const data = await res.json();
        if (data.error) throw new Error(data.error);
        statusText.textContent = `已加载 ${data.channels} 个频道`;
        refreshResults();
        scanBtn.disabled = false;
    } catch (err) {
        statusText.textContent = '错误: ' + err.message;
    }
    fileInput.value = '';
}

async function handleLoadURL() {
    const url = document.getElementById('urlInput').value.trim();
    if (!url) return;

    closeModal('urlModal');
    statusText.textContent = '加载播放列表...';

    try {
        const res = await fetch('/api/load-url', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ url })
        });
        const data = await res.json();
        if (data.error) throw new Error(data.error);
        statusText.textContent = `已加载 ${data.channels} 个频道`;
        refreshResults();
        scanBtn.disabled = false;
    } catch (err) {
        statusText.textContent = '错误: ' + err.message;
    }
    document.getElementById('urlInput').value = '';
}

async function startScan() {
    try {
        const res = await fetch('/api/scan/start', { method: 'POST' });
        const data = await res.json();
        if (data.error) throw new Error(data.error);
        scanning = true;
        scanBtn.disabled = true;
        rescanFailedBtn.disabled = true;
        stopBtn.disabled = false;
        exportBtn.disabled = true;
        document.getElementById('exportCsvBtn').disabled = true;
        progressContainer.style.display = 'block';
    } catch (err) {
        statusText.textContent = '错误: ' + err.message;
    }
}

async function stopScan() {
    stopBtn.disabled = true;
    statusText.textContent = '正在停止...';
    try {
        await fetch('/api/scan/stop', { method: 'POST' });
        statusText.textContent = '已停止扫描';
    } catch (err) {
        statusText.textContent = '停止失败: ' + err.message;
    }
}

async function rescanFailed() {
    try {
        const res = await fetch('/api/scan/failed', { method: 'POST' });
        const data = await res.json();
        if (data.error) throw new Error(data.error);
        if (data.count === 0) {
            showToast('没有需要重新扫描的频道');
            return;
        }
        scanning = true;
        scanBtn.disabled = true;
        rescanFailedBtn.disabled = true;
        stopBtn.disabled = false;
        exportBtn.disabled = true;
        document.getElementById('exportCsvBtn').disabled = true;
        progressContainer.style.display = 'block';
        statusText.textContent = `重新扫描 ${data.count} 个失败频道...`;
    } catch (err) {
        statusText.textContent = '错误: ' + err.message;
    }
}

async function refreshResults() {
    if (refreshInFlight) {
        refreshQueued = true;
        return;
    }
    refreshInFlight = true;

    try {
        const res = await fetch('/api/results');
        const data = await res.json();
        results = data.results || [];
        scanning = data.scanning;

        // Keep the selected row by its array index. URLs are not unique in
        // many IPTV lists (DUP entries intentionally share a stream URL).
        if (selectedIndex >= results.length) selectedIndex = -1;

        // Update progress
        if (data.progress && data.progress.total > 0) {
            const pct = (data.progress.completed / data.progress.total) * 100;
            progressBar.style.width = pct + '%';
            statusText.textContent = `扫描中: ${data.progress.completed}/${data.progress.total} (可用: ${data.progress.available}, 失败: ${data.progress.failed})`;
        }

        if (!scanning && data.progress && data.progress.completed > 0) {
            progressContainer.style.display = 'none';
            scanBtn.disabled = false;
            rescanFailedBtn.disabled = false;
            stopBtn.disabled = true;
            exportBtn.disabled = false;
            document.getElementById('exportCsvBtn').disabled = false;
            const available = results.filter(r => r.stream_info?.available).length;
            statusText.textContent = `完成: ${available}/${results.length} 可用`;
        }

        updateStalenessIndicator(data.lastScanTime);

        renderChannelList();
        if (selectedIndex >= 0 && selectedIndex < results.length) {
            const selected = results[selectedIndex];
            const nextKey = selected
                ? `${selected.channel.url}|${JSON.stringify(selected.stream_info || null)}`
                : '';
            if (nextKey !== detailRenderKey) {
                detailRenderKey = nextKey;
                renderDetail();
            }
        }
    } catch (err) {
        console.error('刷新失败:', err);
    } finally {
        refreshInFlight = false;
        if (refreshQueued) {
            refreshQueued = false;
            scheduleRefresh(80);
        }
    }
}

function renderChannelList() {
    const filter = filterInput.value.toLowerCase();
    const onlyAvailable = showAvailable.checked;
    const resFilter = resolutionFilter ? resolutionFilter.value : '';
    const groupFilterVal = groupFilter ? groupFilter.value : '';
    const sortByVal = sortBy ? sortBy.value : 'default';

    // 更新分组下拉选项
    updateGroupFilter();

    // Compute duplicates for badge and filtering
    const duplicateUrls = getDuplicateUrls();

    let filtered = results.filter((r, i) => {
        r._index = i;
        if (filter && !r.channel.name.toLowerCase().includes(filter) &&
            !r.channel.group_title?.toLowerCase().includes(filter)) {
            return false;
        }
        if (onlyAvailable && (!r.stream_info || !r.stream_info.available)) {
            return false;
        }
        // 分组筛选
        if (groupFilterVal && r.channel.group_title !== groupFilterVal) {
            return false;
        }
        // Resolution filter
        if (resFilter) {
            const cat = getResolutionCategory(r);
            if (resFilter === 'unscanned') {
                if (r.stream_info) return false;
            } else if (cat !== resFilter) {
                return false;
            }
        }
        // Hide duplicates filter
        if (hideDuplicates && hideDuplicates.checked && duplicateUrls.has(r.channel.url)) {
            return false;
        }
        return true;
    });

    // 排序
    filtered = sortResults(filtered, sortByVal);

    channelList.innerHTML = filtered.map(r => {
        const status = getStatus(r);
        const meta = getMeta(r);
        const isSelected = r._index === selectedIndex;
        const resLabel = getResolutionLabel(r);
        const isFav = favorites.includes(r.channel.url);
        const hdrBadge = getHdrBadge(r);
        const isDupe = duplicateUrls.has(r.channel.url);
        const logo = r.channel.logo;
        return `
            <div class="channel-item ${isSelected ? 'selected' : ''}"
                 data-action="selectChannel" data-index="${r._index}">
                <div class="channel-status ${status}"></div>
                ${logo ? `<img class="channel-logo" src="${escapeHtml(logo)}" onerror="this.style.display='none'" alt="">` : ''}
                <div class="channel-info">
                    <div class="channel-name">
                        ${isFav ? '<span class="fav-star">⭐</span>' : ''}
                        ${escapeHtml(r.channel.name)}
                        ${hdrBadge}
                        ${isDupe ? '<span class="dup-badge" title="重复频道">DUP</span>' : ''}
                    </div>
                    <div class="channel-group">${escapeHtml(r.channel.group_title || '')}${resLabel ? ' • ' + resLabel : ''}</div>
                </div>
                <div class="channel-meta">${meta}</div>
            </div>
        `;
    }).join('');
}

// 更新分组下拉选项
function updateGroupFilter() {
    if (!groupFilter) return;
    
    const groups = [...new Set(results.map(r => r.channel.group_title).filter(g => g))].sort();
    const currentVal = groupFilter.value;
    
    // 只在分组变化时更新
    const existingGroups = [...groupFilter.options].slice(1).map(o => o.value);
    if (JSON.stringify(groups) !== JSON.stringify(existingGroups)) {
        groupFilter.innerHTML = '';

        const allOption = document.createElement('option');
        allOption.value = '';
        allOption.textContent = '全部分组';
        groupFilter.appendChild(allOption);

        groups.forEach(groupName => {
            const option = document.createElement('option');
            option.value = groupName;
            option.textContent = groupName;
            groupFilter.appendChild(option);
        });

        groupFilter.value = groups.includes(currentVal) ? currentVal : '';
    }
}

// 排序结果
function sortResults(arr, sortByVal) {
    // 收藏的总是在前面
    const favSet = new Set(favorites);
    
    const sorted = [...arr].sort((a, b) => {
        // 收藏优先
        const aFav = favSet.has(a.channel.url);
        const bFav = favSet.has(b.channel.url);
        if (aFav && !bFav) return -1;
        if (!aFav && bFav) return 1;
        
        switch (sortByVal) {
            case 'name':
                return a.channel.name.localeCompare(b.channel.name, 'zh-CN');
            case 'response':
                const aTime = a.stream_info?.available ? a.stream_info.response_time : Infinity;
                const bTime = b.stream_info?.available ? b.stream_info.response_time : Infinity;
                return aTime - bTime;
            case 'resolution':
                return getResolutionScore(b) - getResolutionScore(a);
            default:
                return 0;
        }
    });
    return sorted;
}

// 获取分辨率评分（用于排序）
function getResolutionScore(r) {
    if (!r.stream_info?.video_streams?.length) return 0;
    const v = r.stream_info.video_streams[0];
    return v.width * v.height;
}

function getStatus(r) {
    if (!r.stream_info) return 'pending';
    return r.stream_info.available ? 'available' : 'failed';
}

function getMeta(r) {
    if (!r.stream_info) return '待扫描';
    if (r.stream_info.available) {
        return `${Math.round(r.stream_info.response_time / 1000000)}ms`;
    }
    if (r.stream_info.error_type && errorTypeLabels[r.stream_info.error_type]) {
        return errorTypeLabels[r.stream_info.error_type];
    }
    return '不可用';
}

// Compute set of duplicate URLs (URLs that appear more than once)
function getDuplicateUrls() {
    const urlCounts = {};
    results.forEach(r => {
        const url = r.channel.url;
        urlCounts[url] = (urlCounts[url] || 0) + 1;
    });
    const dupes = new Set();
    for (const [url, count] of Object.entries(urlCounts)) {
        if (count > 1) dupes.add(url);
    }
    return dupes;
}

function selectChannel(index) {
    selectedIndex = index;
    if (index >= 0 && index < results.length) {
        selectedChannelUrl = results[index].channel.url;
        detailRenderKey = '';
    } else {
        selectedChannelUrl = '';
        detailRenderKey = '';
    }
    renderChannelList();
    renderDetail();
}

async function renderDetail() {
    if (selectedIndex < 0 || selectedIndex >= results.length) {
        detailRenderKey = '';
        detailPanel.innerHTML = '<div class="empty-state"><p>选择一个频道查看详情</p></div>';
        return;
    }

    const r = results[selectedIndex];
    const ch = r.channel;
    const info = r.stream_info;
    const escapedUrl = escapeHtml(ch.url);

    let html = '';

    // Thumbnail + Action Buttons (横向布局)
    if (info && info.available) {
        const isFav = favorites.includes(ch.url);
        html += `<div class="preview-actions-row">
            <div class="preview-container">
                <img id="channelThumbnail" class="detail-thumbnail" src="" style="display:none" alt="缩略图">
                <div id="thumbnailLoading" class="thumbnail-loading">正在生成缩略图...</div>
            </div>
            <div class="action-buttons-vertical">
                <button class="btn primary action-btn" data-action="showPlayer">▶️ 播放</button>
                <button class="btn action-btn" data-action="copyUrl" data-url="${escapedUrl}">📋 复制URL</button>
                <button class="btn action-btn ${isFav ? 'fav-active' : ''}" data-action="toggleFav" data-url="${escapedUrl}">${isFav ? '⭐ 已收藏' : '☆ 收藏'}</button>
            </div>
        </div>`;
    }

    html += `
        <div class="detail-section">
            <h3>📺 频道信息</h3>
            <div class="detail-row"><span class="detail-label">名称</span><span class="detail-value">${escapeHtml(ch.name)}</span></div>
            <div class="detail-row"><span class="detail-label">分组</span><span class="detail-value">${escapeHtml(ch.group_title || '-')}</span></div>
            <div class="detail-row"><span class="detail-label">URL</span><span class="detail-value url-text">${escapedUrl}</span></div>
            ${ch.tvg_id ? `<div class="detail-row"><span class="detail-label">TVG ID</span><span class="detail-value">${escapeHtml(ch.tvg_id)}</span></div>` : ''}
            ${ch.logo ? `<div class="detail-row"><span class="detail-label">Logo</span><span class="detail-value"><img src="${escapeHtml(ch.logo)}" style="max-height:50px;max-width:100px;" onerror="this.style.display='none'"></span></div>` : ''}
        </div>
    `;

    // EPG section (loaded async)
    html += `<div id="epgSection"></div>`;

    if (info) {
        html += `
            <div class="detail-section">
                <h3>📊 流状态</h3>
                <div class="detail-row">
                    <span class="detail-label">状态</span>
                    <span class="detail-value ${info.available ? 'success' : 'danger'}">${info.available ? '✓ 可用' : '✗ 不可用'}</span>
                </div>
                <div class="detail-row"><span class="detail-label">响应时间</span><span class="detail-value">${Math.round(info.response_time / 1000000)}ms</span></div>
                ${info.error_type ? `<div class="detail-row"><span class="detail-label">错误</span><span class="detail-value danger">${escapeHtml(errorTypeLabels[info.error_type] || info.error_type)}</span></div>` :
                info.error ? `<div class="detail-row"><span class="detail-label">错误</span><span class="detail-value danger">${escapeHtml(info.error)}</span></div>` : ''}
                ${info.used_fallback ? `<div class="detail-row"><span class="detail-label">成功 UA</span><span class="detail-value" style="font-size:0.75rem;word-break:break-all;">${escapeHtml(info.used_fallback)}</span></div>` : ''}
            </div>
        `;

        if (info.format) {
            html += `
                <div class="detail-section">
                    <h3>📦 格式</h3>
                    <div class="detail-row"><span class="detail-label">容器</span><span class="detail-value">${escapeHtml(info.format.name)}</span></div>
                    ${info.format.long_name ? `<div class="detail-row"><span class="detail-label">格式名称</span><span class="detail-value">${escapeHtml(info.format.long_name)}</span></div>` : ''}
                    ${info.format.bit_rate > 0 ? `<div class="detail-row"><span class="detail-label">总码率</span><span class="detail-value">${Math.round(info.format.bit_rate / 1000)} kbps</span></div>` : ''}
                </div>
            `;
        }

        if (info.video_streams?.length > 0) {
            html += `<div class="detail-section"><h3>🎥 视频流</h3>`;
            info.video_streams.forEach((v, i) => {
                const fo = v.field_order?.toLowerCase() || '';
                const isInterlaced = fo === 'tt' || fo === 'bb' || fo === 'tb' || fo === 'bt';
                const scanType = isInterlaced ? '隔行 (i)' : '逐行 (p)';
                const scanBadge = isInterlaced ? '1080i' : (v.height >= 1080 ? '1080p' : '');

                html += `
                    <div class="stream-card">
                        <div class="stream-card-title">
                            视频流 #${i}
                            <span class="stream-badge">${escapeHtml(v.codec).toUpperCase()}</span>
                            ${v.profile ? `<span class="stream-badge">${escapeHtml(v.profile)}</span>` : ''}
                            ${v.height >= 1080 && scanBadge ? `<span class="stream-badge">${scanBadge}</span>` : ''}
                            ${v.bit_rate_mode ? `<span class="stream-badge ${escapeHtml(v.bit_rate_mode).toLowerCase()}">${escapeHtml(v.bit_rate_mode)}</span>` : ''}
                        </div>
                        <div class="detail-row"><span class="detail-label">分辨率</span><span class="detail-value">${v.width}x${v.height}</span></div>
                        <div class="detail-row"><span class="detail-label">扫描方式</span><span class="detail-value">${scanType}${v.field_order ? ` (${escapeHtml(v.field_order)})` : ''}</span></div>
                        ${v.frame_rate > 0 ? `<div class="detail-row"><span class="detail-label">帧率</span><span class="detail-value">${v.frame_rate.toFixed(2)} fps</span></div>` : ''}
                        ${v.bit_rate > 0 ? `<div class="detail-row"><span class="detail-label">码率</span><span class="detail-value">${formatBitrate(v.bit_rate)}${v.bit_rate_mode ? ` (${escapeHtml(v.bit_rate_mode)})` : ''}</span></div>` : ''}
                        ${v.pixel_format ? `<div class="detail-row"><span class="detail-label">像素格式</span><span class="detail-value">${escapeHtml(v.pixel_format)}</span></div>` : ''}
                    </div>
                `;
            });
            html += `</div>`;
        }

        if (info.audio_streams?.length > 0) {
            html += `<div class="detail-section"><h3>🔊 音频流</h3>`;
            info.audio_streams.forEach((a, i) => {
                html += `
                    <div class="stream-card">
                        <div class="stream-card-title">
                            音频流 #${i}
                            <span class="stream-badge">${escapeHtml(a.codec).toUpperCase()}</span>
                            ${a.language ? `<span class="stream-badge">${escapeHtml(a.language)}</span>` : ''}
                            ${a.bit_rate_mode ? `<span class="stream-badge ${escapeHtml(a.bit_rate_mode).toLowerCase()}">${escapeHtml(a.bit_rate_mode)}</span>` : ''}
                        </div>
                        <div class="detail-row"><span class="detail-label">声道</span><span class="detail-value">${a.channels}${a.channel_layout ? ` (${escapeHtml(a.channel_layout)})` : ''}</span></div>
                        ${a.sample_rate > 0 ? `<div class="detail-row"><span class="detail-label">采样率</span><span class="detail-value">${a.sample_rate} Hz</span></div>` : ''}
                        ${a.bit_rate > 0 ? `<div class="detail-row"><span class="detail-label">码率</span><span class="detail-value">${formatBitrate(a.bit_rate)}${a.bit_rate_mode ? ` (${escapeHtml(a.bit_rate_mode)})` : ''}</span></div>` : ''}
                    </div>
                `;
            });
            html += `</div>`;
        }
    }

    // Show single scan button for unscanned or failed channels
    if (!info || !info.available) {
        const btnText = !info ? '<span class="btn-icon">⌕</span> 扫描此频道' : '<span class="btn-icon">⟳</span> 重新扫描';
        html += `<div class="action-buttons">
            <button class="btn primary action-btn" data-action="scanSingle" data-url="${escapedUrl}">${btnText}</button>
            <button class="btn action-btn" data-action="copyUrl" data-url="${escapedUrl}"><span class="btn-icon">⎘</span> 复制 URL</button>
        </div>`;
    }

    detailPanel.innerHTML = html;

    // Load thumbnail asynchronously
    if (info && info.available) {
        loadThumbnail(ch.url);
    }

    // Load EPG data
    if (ch.tvg_id) {
        loadEPG(ch.tvg_id);
    }
}

async function loadThumbnail(url) {
    try {
        const res = await fetch(`/api/thumbnail?url=${encodeURIComponent(url)}`);
        const data = await res.json();
        if (data.thumbnail) {
            const thumb = document.getElementById('channelThumbnail');
            const loading = document.getElementById('thumbnailLoading');
            if (thumb && loading) {
                thumb.src = data.thumbnail;
                thumb.style.display = 'block';
                loading.style.display = 'none';
            }
        }
    } catch (err) {
        const loading = document.getElementById('thumbnailLoading');
        if (loading) {
            loading.textContent = '缩略图生成失败';
            loading.style.color = 'var(--danger)';
        }
    }
}

async function loadEPG(channelId) {
    const section = document.getElementById('epgSection');
    if (!section) return;

    try {
        const res = await fetch(`/api/epg?channel_id=${encodeURIComponent(channelId)}`);
        const data = await res.json();
        if (!data.available || !data.channel) return;

        let html = `<div class="detail-section"><h3>📅 节目表</h3>`;

        if (data.current) {
            const now = new Date();
            const start = new Date(data.current.start);
            const stop = new Date(data.current.stop);
            const progress = Math.min(100, Math.max(0, ((now - start) / (stop - start)) * 100));
            html += `<div class="epg-current">
                <div class="epg-now-label">正在播出</div>
                <div class="epg-title">${escapeHtml(data.current.title)}</div>
                ${data.current.description ? `<div class="epg-desc">${escapeHtml(data.current.description)}</div>` : ''}
                <div class="epg-time">${formatTime(start)} - ${formatTime(stop)}</div>
                <div class="epg-progress-bar"><div class="epg-progress-fill" style="width:${progress}%"></div></div>
            </div>`;
        }

        if (data.channel.programmes?.length > 0) {
            html += `<div class="epg-list">`;
            const now = new Date();
            const upcoming = data.channel.programmes
                .filter(p => new Date(p.stop) > now)
                .slice(0, 8);
            upcoming.forEach(p => {
                const start = new Date(p.start);
                const isCurrent = new Date(p.start) <= now && new Date(p.stop) > now;
                html += `<div class="epg-item ${isCurrent ? 'epg-active' : ''}">
                    <span class="epg-item-time">${formatTime(start)}</span>
                    <span class="epg-item-title">${escapeHtml(p.title)}</span>
                </div>`;
            });
            html += `</div>`;
        }

        html += `</div>`;
        section.innerHTML = html;
    } catch (err) {
        // EPG not available, silently ignore
    }
}

function formatTime(d) {
    return d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
}

async function scanSingleChannel(url) {
    statusText.textContent = '正在扫描频道...';
    try {
        const res = await fetch('/api/scan/single', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ url })
        });
        const data = await res.json();
        if (data.error) throw new Error(data.error);
        
        // Refresh to get updated results
        await refreshResults();
        statusText.textContent = data.stream_info?.available ? '扫描完成: 可用' : '扫描完成: 不可用';
    } catch (err) {
        statusText.textContent = '扫描失败: ' + err.message;
    }
}

function showPlayerModal() {
    if (selectedIndex < 0) return;
    currentStreamUrl = results[selectedIndex].channel.url;
    showModal('playerModal');
}

async function playWith(player) {
    closeModal('playerModal');
    try {
        const res = await fetch(`/api/play?url=${encodeURIComponent(currentStreamUrl)}&player=${player}`);
        const data = await res.json();
        if (data.error) throw new Error(data.error);
    } catch (err) {
        alert('打开播放器失败: ' + err.message);
    }
}

function playInBrowser() {
    closeModal('playerModal');
    const title = selectedIndex >= 0 ? results[selectedIndex].channel.name : '正在播放';
    document.getElementById('playerTitle').textContent = title;

    const video = document.getElementById('webPlayer');
    const isHls = currentStreamUrl.toLowerCase().includes('.m3u8');

    // 先尝试直接播放，失败后走代理
    tryPlayDirect(video, currentStreamUrl, isHls);
    showModal('webPlayerModal');
}

// Setup HLS.js player with error recovery
function setupHlsPlayer(video, streamUrl, originalUrl, viaProxy) {
    if (hls) {
        hls.destroy();
    }
    hls = new Hls({
        xhrSetup: function(xhr) {
            xhr.withCredentials = false;
        },
        manifestLoadingTimeOut: 8000,
        manifestLoadingMaxRetry: 1,
        levelLoadingTimeOut: 8000,
        levelLoadingMaxRetry: 1,
        fragLoadingTimeOut: 10000,
        fragLoadingMaxRetry: 1
    });
    hls.loadSource(streamUrl);
    hls.attachMedia(video);
    hls.on(Hls.Events.MANIFEST_PARSED, function() {
        video.play().catch(e => console.log("Auto-play prevented:", e));
    });
    hls.on(Hls.Events.ERROR, function (event, data) {
        if (data.fatal) {
            if (data.type === Hls.ErrorTypes.NETWORK_ERROR) {
                if (!viaProxy) {
                    console.log("Direct play network error, trying proxy...");
                    hls.destroy();
                    const proxyUrl = `/api/stream?url=${encodeURIComponent(originalUrl)}`;
                    setupHlsPlayer(video, proxyUrl, originalUrl, true);
                } else {
                    console.log("Proxy also failed, trying direct as last resort...");
                    hls.destroy();
                    setupHlsPlayer(video, originalUrl, originalUrl, false);
                }
            } else if (data.type === Hls.ErrorTypes.MEDIA_ERROR) {
                console.log("Media error, trying to recover...");
                hls.recoverMediaError();
            } else {
                console.log("Unrecoverable HLS error");
                hls.destroy();
            }
        }
    });
}

// Setup native HLS player (Safari)
function setupNativePlayer(video, streamUrl, originalUrl, viaProxy) {
    video.src = streamUrl;
    video.onerror = () => {
        if (!viaProxy) {
            console.log("Direct play failed, trying proxy...");
            const proxyUrl = `/api/stream?url=${encodeURIComponent(originalUrl)}`;
            setupNativePlayer(video, proxyUrl, originalUrl, true);
        }
    };
    video.onloadedmetadata = () => {
        video.play().catch(e => console.log("Auto-play prevented:", e));
    };
}

// Setup basic video player (non-HLS)
function setupBasicPlayer(video, streamUrl, originalUrl, viaProxy) {
    video.src = streamUrl;
    video.onerror = () => {
        if (!viaProxy) {
            console.log("Direct play failed, trying proxy...");
            const proxyUrl = `/api/stream?url=${encodeURIComponent(originalUrl)}`;
            setupBasicPlayer(video, proxyUrl, originalUrl, true);
        }
    };
    video.onloadedmetadata = () => {
        video.play().catch(e => console.log("Auto-play prevented:", e));
    };
}

// 尝试直接播放，失败后回退到代理
function tryPlayDirect(video, url, isHls) {
    if (isHls && Hls.isSupported()) {
        setupHlsPlayer(video, url, url, false);
    } else if (video.canPlayType('application/vnd.apple.mpegurl')) {
        setupNativePlayer(video, url, url, false);
    } else {
        setupBasicPlayer(video, url, url, false);
    }
}

function stopWebPlayer() {
    const video = document.getElementById('webPlayer');
    video.pause();
    video.src = '';
    video.removeAttribute('src');
    if (hls) {
        hls.destroy();
        hls = null;
    }
}

function exportResults() {
    showStatsModal();
}

function exportCsvResults() {
    window.location.href = '/api/export/csv';
}

// Tools functionality
function openToolsModal() {
    showModal('toolsModal');
}

function closeToolsModalFn() {
    closeModal('toolsModal');
}

async function handleRename() {
    const findTextVal = findText.value;
    const replaceTextVal = replaceText.value;
    const useRegexVal = useRegex.checked;

    if (!findTextVal) {
        showToast('请输入查找内容', 'warning');
        return;
    }

    applyRenameBtn.disabled = true;
    try {
        const res = await fetch('/api/rename', {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json'
            },
            body: JSON.stringify({
                find: findTextVal,
                replace: replaceTextVal,
                use_regex: useRegexVal
            })
        });

        const data = await res.json();
        if (data.success) {
            showToast(`成功重命名 ${data.count} 个频道`, 'success');
            closeToolsModalFn();
            scheduleRefresh();
        } else {
            showToast(data.error || '批量重命名失败', 'error');
        }
    } catch (e) {
        showToast('请求失败: ' + e.message, 'error');
    } finally {
        applyRenameBtn.disabled = false;
    }
}

async function handleDeduplicate() {
    deduplicateBtn.disabled = true;
    try {
        const res = await fetch('/api/deduplicate', {
            method: 'POST'
        });
        const data = await res.json();

        if (data.success) {
            showToast(`成功移除 ${data.count} 个重复频道。剩余 ${data.remaining} 个。`, 'success');
            closeToolsModalFn();
            scheduleRefresh();
        } else {
            showToast(data.error || '去重失败', 'error');
        }
    } catch (e) {
        showToast('请求失败: ' + e.message, 'error');
    } finally {
        deduplicateBtn.disabled = false;
    }
}

function showStatsModal() {
    const total = results.length;
    const scanned = results.filter(r => r.stream_info).length;
    const available = results.filter(r => r.stream_info?.available).length;
    const failed = results.filter(r => r.stream_info && !r.stream_info.available).length;
    const unscanned = total - scanned;
    const safeAvailable = Math.max(available, 1);

    // Resolution distribution
    const resolutions = {};
    const codecs = {};
    
    results.forEach(r => {
        if (r.stream_info?.video_streams?.length > 0) {
            const v = r.stream_info.video_streams[0];
            const fo = v.field_order?.toLowerCase() || '';
            const isInterlaced = fo === 'tt' || fo === 'bb' || fo === 'tb' || fo === 'bt';
            const resKey = isInterlaced ? `${v.width}x${v.height}i` : `${v.width}x${v.height}p`;
            resolutions[resKey] = (resolutions[resKey] || 0) + 1;
            
            if (v.codec) {
                const codecKey = v.codec.toUpperCase();
                codecs[codecKey] = (codecs[codecKey] || 0) + 1;
            }
        }
    });

    // Sort resolutions by count
    const sortedRes = Object.entries(resolutions)
        .sort((a, b) => b[1] - a[1])
        .slice(0, 10);
    
    const sortedCodecs = Object.entries(codecs)
        .sort((a, b) => b[1] - a[1])
        .slice(0, 5);

    let html = `
        <div class="stats-grid">
            <div class="stat-card">
                <div class="stat-value">${total}</div>
                <div class="stat-label">总频道数</div>
            </div>
            <div class="stat-card success">
                <div class="stat-value">${available}</div>
                <div class="stat-label">可用</div>
            </div>
            <div class="stat-card danger">
                <div class="stat-value">${failed}</div>
                <div class="stat-label">不可用</div>
            </div>
            <div class="stat-card">
                <div class="stat-value">${unscanned}</div>
                <div class="stat-label">未扫描</div>
            </div>
        </div>
    `;

    if (sortedRes.length > 0) {
        html += `<div class="stats-section">
            <h4>分辨率分布</h4>
            <div class="stats-bars">
                ${sortedRes.map(([res, count]) => {
                    const pct = (count / safeAvailable * 100).toFixed(1);
                    return `<div class="stats-bar-row">
                        <span class="stats-bar-label">${escapeHtml(res)}</span>
                        <div class="stats-bar-container">
                            <div class="stats-bar-fill" style="width: ${pct}%"></div>
                        </div>
                        <span class="stats-bar-value">${count} (${pct}%)</span>
                    </div>`;
                }).join('')}
            </div>
        </div>`;
    }

    if (sortedCodecs.length > 0) {
        html += `<div class="stats-section">
            <h4>视频编码分布</h4>
            <div class="stats-bars">
                ${sortedCodecs.map(([codec, count]) => {
                    const pct = (count / safeAvailable * 100).toFixed(1);
                    return `<div class="stats-bar-row">
                        <span class="stats-bar-label">${escapeHtml(codec)}</span>
                        <div class="stats-bar-container">
                            <div class="stats-bar-fill" style="width: ${pct}%"></div>
                        </div>
                        <span class="stats-bar-value">${count} (${pct}%)</span>
                    </div>`;
                }).join('')}
            </div>
        </div>`;
    }

    document.getElementById('statsContent').innerHTML = html;
    showModal('statsModal');
}

function selectUserAgent() {
    const preset = document.getElementById('uaPreset').value;
    const customGroup = document.getElementById('customUaGroup');
    
    if (preset === 'custom') {
        customGroup.style.display = 'block';
    } else {
        customGroup.style.display = 'none';
    }
}

async function saveSettings() {
    const preset = document.getElementById('uaPreset').value;
    let userAgent = userAgents[preset] || userAgents[''];
    
    if (preset === 'custom') {
        userAgent = document.getElementById('customUa').value.trim() || userAgents[''];
    }

    const settings = {
        concurrency: parseInt(document.getElementById('concurrencyInput').value) || 20,
        timeout: parseInt(document.getElementById('timeoutInput').value) || 15,
        quickCheck: quickCheck.checked,
        userAgent: userAgent
    };

    try {
        const res = await fetch('/api/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(settings)
        });
        const data = await res.json();
        if (data.error) throw new Error(data.error);
        closeModal('settingsModal');
    } catch (err) {
        alert('保存设置失败: ' + err.message);
    }
}

function showModal(id) {
    document.getElementById(id).classList.add('active');
}

function closeModal(id) {
    document.getElementById(id).classList.remove('active');
}

function escapeHtml(str) {
    if (!str) return '';
    return str
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
}

// Event delegation handler for all data-action buttons
function handleAction(e) {
    const btn = e.target.closest('[data-action]');
    if (!btn) return;
    const action = btn.dataset.action;

    switch (action) {
        case 'closeModal':
            closeModal(btn.dataset.modal);
            break;
        case 'closeWebPlayer':
            closeModal('webPlayerModal');
            stopWebPlayer();
            break;
        case 'playWith':
            playWith(btn.dataset.player);
            break;
        case 'playInBrowser':
            playInBrowser();
            break;
        case 'exportFile':
            exportFile(btn.dataset.format);
            break;
        case 'copyUrl':
            copyStreamUrl(btn.dataset.url);
            break;
        case 'toggleFav':
            toggleFavorite(btn.dataset.url);
            break;
        case 'scanSingle':
            scanSingleChannel(btn.dataset.url);
            break;
        case 'showPlayer':
            showPlayerModal();
            break;
        case 'selectChannel':
            selectChannel(parseInt(btn.dataset.index));
            break;
    }
}

function exportFile(format) {
    const urls = { m3u: '/api/export', json: '/api/export/json', csv: '/api/export/csv' };
    window.location.href = urls[format] || '/api/export';
}

// 格式化码率显示
function formatBitrate(bps) {
    if (bps >= 1000000) {
        return (bps / 1000000).toFixed(2) + ' Mbps';
    }
    return Math.round(bps / 1000) + ' kbps';
}

function getResolutionCategory(r) {
    if (!r.stream_info || !r.stream_info.video_streams?.length) {
        return 'unscanned';
    }
    const v = r.stream_info.video_streams[0];
    const h = v.height;
    if (h >= 2160) return '4k';
    if (h >= 1080) {
        // Check field_order for interlaced detection
        // tt=top field first, bb=bottom field first, tb/bt=mixed
        const fo = v.field_order?.toLowerCase() || '';
        const isInterlaced = fo === 'tt' || fo === 'bb' || fo === 'tb' || fo === 'bt';
        return isInterlaced ? '1080i' : '1080p';
    }
    if (h >= 720) return '720p';
    if (h >= 576) return '576';
    if (h >= 480) return '480';
    if (h > 0) return 'other';
    return 'unscanned';
}

function getResolutionLabel(r) {
    if (!r.stream_info || !r.stream_info.video_streams?.length) {
        return '';
    }
    const v = r.stream_info.video_streams[0];
    return `${v.width}x${v.height}`;
}

// 获取HDR/杜比标识
function getHdrBadge(r) {
    if (!r.stream_info?.video_streams?.length) return '';
    
    const v = r.stream_info.video_streams[0];
    const badges = [];
    
    // 检测HDR (通过color_transfer或color_primaries)
    const colorTransfer = v.color_transfer?.toLowerCase() || '';
    const colorPrimaries = v.color_primaries?.toLowerCase() || '';
    const colorSpace = v.color_space?.toLowerCase() || '';
    const profile = v.profile?.toLowerCase() || '';
    
    // HDR10
    if (colorTransfer.includes('smpte2084') || colorTransfer.includes('st2084') || 
        colorPrimaries.includes('bt2020') || profile.includes('main 10')) {
        badges.push('<span class="hdr-badge hdr">HDR</span>');
    }
    
    // 杜比视界 (通过profile检测)
    if (profile.includes('dvhe') || profile.includes('dovi') || profile.includes('dolby')) {
        badges.push('<span class="hdr-badge dv">DV</span>');
    }
    
    // HLG
    if (colorTransfer.includes('hlg') || colorTransfer.includes('arib-std-b67')) {
        badges.push('<span class="hdr-badge hlg">HLG</span>');
    }
    
    // 检测音频 Atmos
    if (r.stream_info?.audio_streams?.length) {
        for (const a of r.stream_info.audio_streams) {
            const codec = a.codec?.toLowerCase() || '';
            const layout = a.channel_layout?.toLowerCase() || '';
            if (codec.includes('truehd') || codec.includes('atmos') || 
                layout.includes('atmos') || a.channels > 6) {
                badges.push('<span class="hdr-badge atmos">Atmos</span>');
                break;
            }
        }
    }
    
    return badges.join('');
}

function updateStalenessIndicator(lastScanTime) {
    const el = document.getElementById('stalenessIndicator');
    if (!el) return;

    if (!lastScanTime || lastScanTime === '0001-01-01T00:00:00Z') {
        el.textContent = '';
        el.className = 'staleness-indicator';
        return;
    }

    const scanDate = new Date(lastScanTime);
    const now = new Date();
    const diffMs = now - scanDate;
    const diffMin = Math.floor(diffMs / 60000);
    const diffHours = Math.floor(diffMs / 3600000);
    const diffDays = Math.floor(diffMs / 86400000);

    let text;
    if (diffMin < 1) {
        text = '刚刚扫描';
    } else if (diffMin < 60) {
        text = `${diffMin}分钟前扫描`;
    } else if (diffHours < 24) {
        text = `${diffHours}小时前扫描`;
    } else {
        text = `${diffDays}天前扫描`;
    }

    el.textContent = text;
    el.className = 'staleness-indicator' + (diffHours >= 24 ? ' stale' : '');
}

function initTheme() {
    const savedTheme = localStorage.getItem('m3u-scanner-theme') || 'dark';
    document.documentElement.setAttribute('data-theme', savedTheme);
    updateThemeButton(savedTheme);
}

function toggleTheme() {
    const currentTheme = document.documentElement.getAttribute('data-theme') || 'dark';
    const newTheme = currentTheme === 'dark' ? 'light' : 'dark';
    document.documentElement.setAttribute('data-theme', newTheme);
    localStorage.setItem('m3u-scanner-theme', newTheme);
    updateThemeButton(newTheme);
}

function updateThemeButton(theme) {
    const btn = document.getElementById('themeBtn');
    if (btn) {
        btn.textContent = theme === 'dark' ? '☀️' : '🌙';
        btn.title = theme === 'dark' ? '切换到亮色主题' : '切换到暗色主题';
    }
}

// 复制URL到剪贴板
function copyStreamUrl(url) {
    navigator.clipboard.writeText(url).then(() => {
        showToast('已复制到剪贴板');
    }).catch(err => {
        // Fallback for older browsers
        const textarea = document.createElement('textarea');
        textarea.value = url;
        document.body.appendChild(textarea);
        textarea.select();
        document.execCommand('copy');
        document.body.removeChild(textarea);
        showToast('已复制到剪贴板');
    });
}

// Toast提示
function showToast(message) {
    let toast = document.getElementById('toast');
    if (!toast) {
        toast = document.createElement('div');
        toast.id = 'toast';
        document.body.appendChild(toast);
    }
    toast.textContent = message;
    toast.classList.add('show');
    setTimeout(() => toast.classList.remove('show'), 2000);
}

// 收藏/取消收藏
function toggleFavorite(url) {
    const index = favorites.indexOf(url);
    if (index > -1) {
        favorites.splice(index, 1);
        showToast('已取消收藏');
    } else {
        favorites.push(url);
        showToast('已添加收藏');
    }
    localStorage.setItem('m3u-scanner-favorites', JSON.stringify(favorites));
    renderChannelList();
    renderDetail();
}

// 键盘导航
document.addEventListener('keydown', (e) => {
    // 如果在输入框中，不处理
    if (e.target.tagName === 'INPUT' || e.target.tagName === 'TEXTAREA' || e.target.tagName === 'SELECT') {
        return;
    }
    
    const items = document.querySelectorAll('.channel-item');
    if (items.length === 0) return;
    
    switch (e.key) {
        case 'ArrowUp':
            e.preventDefault();
            navigateChannel(-1, items);
            break;
        case 'ArrowDown':
            e.preventDefault();
            navigateChannel(1, items);
            break;
        case 'Enter':
            if (selectedIndex >= 0 && results[selectedIndex]?.stream_info?.available) {
                showPlayerModal();
            }
            break;
        case 'f':
        case 'F':
            if (selectedIndex >= 0) {
                toggleFavorite(results[selectedIndex].channel.url);
            }
            break;
        case 'c':
        case 'C':
            if (selectedIndex >= 0) {
                copyStreamUrl(results[selectedIndex].channel.url);
            }
            break;
    }
});

function navigateChannel(direction, items) {
    // 找到当前选中项在可见列表中的位置
    let currentVisibleIndex = -1;
    items.forEach((item, i) => {
        if (parseInt(item.dataset.index) === selectedIndex) {
            currentVisibleIndex = i;
        }
    });
    
    let newVisibleIndex = currentVisibleIndex + direction;
    if (newVisibleIndex < 0) newVisibleIndex = 0;
    if (newVisibleIndex >= items.length) newVisibleIndex = items.length - 1;
    
    const newIndex = parseInt(items[newVisibleIndex].dataset.index);
    selectChannel(newIndex);
    
    // 滚动到可见区域
    items[newVisibleIndex].scrollIntoView({ block: 'nearest', behavior: 'smooth' });
}
