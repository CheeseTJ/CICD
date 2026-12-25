package main

// 脚本监听：扫描 /home/ubuntu/scripts/ 下的运维脚本目录，读取它们最近一次运行
// 留下的日志，展示「最近一次状态 / 时间 / 摘要 / 日志尾部」。
//
// 为什么直接读宿主机目录
// ----------------------
// 这些脚本挂在 ubuntu 的 crontab 或 systemd timer 上，产物就是各目录里的
// cron.log、logs/run-YYYYMMDD.log、state.json。没有现成的状态接口，也不该
// 为了展示去改每个脚本 —— 直接读它们本来就在写的文件最省事，而且永远是
// 「真实跑出来的」结果。
//
// 目录通过 SCRIPTS_DIR 配置（docker-compose 把宿主机 ~/scripts 只读挂进容器）。
// 未挂载 / 目录不存在时返回 configured=false，前端提示即可，不算错误。

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// defaultScriptsDir 默认扫描根目录，由 SCRIPTS_DIR 覆盖（容器内为挂载点）。
const defaultScriptsDir = "/home/ubuntu/scripts"

// scriptInfo 一个被监听脚本的状态快照。
type scriptInfo struct {
	Name        string `json:"name"`        // 目录名
	Kind        string `json:"kind"`        // watch / monitor / service / docker / script
	Description string `json:"description"` // 优先取 README 首段
	State       string `json:"state"`       // ok / warn / fail / unknown
	LastRunAt   string `json:"last_run_at"` // 2006-01-02 15:04:05
	LastRunUnix int64  `json:"last_run_at_unix"`
	Summary     string `json:"summary"`
	LogFile     string `json:"log_file"` // 相对脚本目录
	LogSize     int64  `json:"log_size"`
	// Stale 最近一次运行距今超过 26 小时（正常应每天/每小时跑一次）
	Stale   bool   `json:"stale"`
	Warning string `json:"warning,omitempty"`
	// Probe 常驻/容器服务的探测结果说明（如 systemd 单元状态、健康接口）
	Probe string `json:"probe,omitempty"`
	// ProbeDetail 探测到的多行明细（如每个 systemd 单元的状态）
	ProbeDetail []string `json:"probe_detail,omitempty"`
}

// scriptLogCandidates 各脚本的日志约定。约定找不到再按 *.log 兜底。
// "run-*.log" 表示按日期命名的运行日志，取最新一份。
var scriptLogCandidates = map[string][]string{
	"qyx-monitor":   {"cron.log"},
	"DividendWatch": {"logs/run-*.log"},
	"SZBaozuWatch":  {"logs/run-*.log"},
}

// serviceProbe 常驻/容器服务的探测方式。与服务目录里的运行日志无关：
// 这类服务不产生「每次运行一行」的日志，只能看进程/单元是否活着。
type serviceProbe struct {
	// HealthURL 健康接口；请求成功返回 2xx 即正常
	HealthURL string
	// SystemdUnits 要查的 systemd 单元（任一 inactive 即告警）
	SystemdUnits []string
	// DockerContainer 容器名（看是否 running）
	DockerContainer string
}

// serviceProbes 已知服务的探测配置。没登记的目录走日志解析。
// 这里只放「怎么探」的通用描述，敏感值（如 token）沿用现有配置。
var serviceProbes = map[string]serviceProbe{
	"Mail-api": {HealthURL: "https://mail.june-t.top/internal/mail/health"},
	"speak-eval": {
		HealthURL:    "http://127.0.0.1:8100/health",
		SystemdUnits: []string{"speak-eval.service"},
	},
	"server-keeper": {
		// 只列「应当常驻」的两个单元：bandwidth_occupier 在 2026-10-20 被手动停用
		// 并 disable，属于有意为之，不该算故障
		SystemdUnits: []string{
			"cpu-limit.service", "memory-limit.service",
		},
	},
}

func scriptsRoot() string {
	if v := strings.TrimSpace(os.Getenv("SCRIPTS_DIR")); v != "" {
		return v
	}
	return defaultScriptsDir
}

// handleScripts GET /api/scripts
func (s *server) handleScripts(w http.ResponseWriter, r *http.Request) {
	root := scriptsRoot()
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"configured": false,
			"scripts":    []scriptInfo{},
			"warning":    "未配置 SCRIPTS_DIR 或目录不存在：" + root,
		})
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"configured": false,
			"scripts":    []scriptInfo{},
			"warning":    "读取脚本目录失败：" + err.Error(),
		})
		return
	}

	mailToken := ""
	if s.cfg != nil {
		mailToken = s.cfg.MailAPIToken
	}
	out := make([]scriptInfo, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		out = append(out, inspectScript(root, e.Name(), mailToken))
	}
	rank := map[string]int{"fail": 0, "warn": 1, "unknown": 2, "ok": 3}
	sort.Slice(out, func(i, j int) bool {
		if rank[out[i].State] != rank[out[j].State] {
			return rank[out[i].State] < rank[out[j].State]
		}
		return out[i].LastRunUnix > out[j].LastRunUnix
	})
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"configured": true,
		"root":       root,
		"scripts":    out,
	})
}

func inspectScript(root, name, mailToken string) scriptInfo {
	dir := filepath.Join(root, name)
	info := scriptInfo{
		Name:        name,
		Kind:        classifyScript(dir),
		Description: readScriptDescription(dir, name),
		State:       "unknown",
	}

	// 常驻/容器服务没有「每次运行一行」的日志，走专用探测（健康接口 / systemd）。
	// 探测结果就是结论，不再往下走日志解析 —— 否则会把「没有找到运行日志」写到
	// 探测成功的卡片上，看起来像探测没生效。
	if p, ok := serviceProbes[name]; ok {
		probeService(&info, p, mailToken)
		if info.State == "unknown" && info.Warning == "" {
			info.Warning = "无法探测（容器需挂载 cgroup / 服务不可达）"
		}
		return info
	}

	logPath, rel := findScriptLog(dir, name)
	if logPath == "" {
		info.Warning = "没有找到运行日志"
		if ts, ok := newestStateFile(dir); ok {
			info.LastRunAt = ts.Format("2006-01-02 15:04:05")
			info.LastRunUnix = ts.Unix()
		}
		return info
	}
	info.LogFile = rel
	if fi, err := os.Stat(logPath); err == nil {
		info.LogSize = fi.Size()
	}

	st, summary, lastTime, hasExit := parseRunLog(logPath)
	info.State = st
	if summary != "" {
		info.Summary = summary
	}
	if lastTime.IsZero() {
		// 日志里没时间戳（如 Docker 日志、纯脚本输出）：退而用文件修改时间
		if fi, err := os.Stat(logPath); err == nil {
			lastTime = fi.ModTime()
		}
	}
	if !lastTime.IsZero() {
		info.LastRunAt = lastTime.Format("2006-01-02 15:04:05")
		info.LastRunUnix = lastTime.Unix()
	}
	if summary == "" && !hasExit {
		info.Warning = "日志里没有可解析的结论行"
	}
	// 隔太久没跑过也要提示：cron 被删 / 任务停掉时日志会「停在成功那一刻」，
	// 光看状态是全绿，实际已经不再执行了。
	if age := time.Since(lastTime); !lastTime.IsZero() && age > 26*time.Hour {
		info.Stale = true
		if info.State == "ok" {
			info.State = "warn"
		}
		if info.Warning == "" {
			info.Warning = "已 " + humanAge(age) + " 未运行，可能 cron 已停"
		} else {
			info.Warning = info.Warning + "；已 " + humanAge(age) + " 未运行"
		}
	}
	// 常驻服务（systemd 托管）没有运行日志，不会走到这里，因此不套用上面的过期告警
	return info
}

// probeService 探测常驻服务/容器的存活状态。
//
// 这类服务没有「每次运行一行」的日志，判定存活要靠主动探测：
//   - 有健康接口的（Mail-api / speak-eval）直接请求；成功 2xx 即正常
//   - 有 systemd 单元的（speak-eval / server-keeper）读 cgroup 判定进程是否活着
//   - 二者都探不到时保持 unknown 并说明原因，不要伪造「正常」
//
// 探测结果写入 info.State / Summary / Probe / ProbeDetail。
func probeService(info *scriptInfo, p serviceProbe, mailToken string) {
	var notes []string
	anyOk := false
	anyFail := false

	// 1) systemd 单元：读 cgroup.events 的 populated（容器需只读挂载 /sys/fs/cgroup）
	for _, unit := range p.SystemdUnits {
		st, detail := probeSystemdUnit(unit)
		switch st {
		case "active":
			anyOk = true
		case "inactive":
			anyFail = true
		default:
			// unknown：不据此判定服务本身，只记录原因
		}
		notes = append(notes, unit+": "+detail)
	}

	// 2) 健康接口
	if u := p.HealthURL; u != "" {
		// 网关健康接口在 public 模式下要 Bearer token；传给它，避免误判成不可用
		ok, detail := probeHTTPHealth(u, mailToken)
		if ok {
			anyOk = true
			notes = append(notes, "健康接口: "+detail)
		} else {
			anyFail = true
			notes = append(notes, "健康接口: "+detail)
		}
	}

	switch {
	case anyFail:
		info.State = "fail"
	case anyOk:
		info.State = "ok"
	default:
		info.State = "unknown"
	}
	if len(notes) > 0 {
		info.Summary = notes[0]
		info.Probe = notes[0]
		info.ProbeDetail = notes
	}
}

// cgroupRoot 宿主机 system.slice 的挂载点（容器内为 /hostcgroup 之类的只读挂载）。
// 默认 /sys/fs/cgroup/system.slice（直接跑二进制时可用）；容器内由 CGROUP_ROOT 覆盖。
func cgroupRoot() string {
	if v := strings.TrimSpace(os.Getenv("CGROUP_ROOT")); v != "" {
		return v
	}
	return "/sys/fs/cgroup/system.slice"
}

// probeSystemdUnit 判断一个 systemd 单元是否在处理运行态。
//
// 判定依据是 cgroup 是否存在且 populated=1：
//   - service（Type=simple）：主进程在该 cgroup 里 → populated 1
//   - timer 被触发时的瞬时服务同理；timer 本身 inactive 时没有 cgroup 目录，
//     此时看 timers.target.wants 里是否有它的启用链接
//
// 为什么不用 D-Bus：alpine 镜像里没有 dbus-send，自己实现 D-Bus 协议成本过高；
// cgroup 是内核维护的、只读目录即可判定，且不需要任何特权。
func probeSystemdUnit(unit string) (state, detail string) {
	// unit 名不可含路径分隔符（配置写死的常量，这里只是兜底）
	if unit == "" || strings.ContainsAny(unit, "/\\") || strings.Contains(unit, "..") {
		return "unknown", "非法单元名"
	}
	// timer 单独处理：它没有常驻进程，cgroup 目录只会在触发瞬间存在
	if strings.HasSuffix(unit, ".timer") {
		return probeSystemdTimer(unit)
	}
	dir := filepath.Join(cgroupRoot(), unit)
	events := filepath.Join(dir, "cgroup.events")
	f, err := os.Open(events)
	if err != nil {
		if os.IsNotExist(err) {
			// 没有 cgroup 目录：单元未运行（或从未启动）
			return "inactive", "未运行（无 cgroup）"
		}
		return "unknown", "读取失败：" + err.Error()
	}
	defer f.Close()
	raw, err := io.ReadAll(f)
	if err != nil {
		return "unknown", "读取失败：" + err.Error()
	}
	for _, ln := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "populated ") {
			if strings.TrimSpace(ln) == "populated 1" {
				return "active", "运行中"
			}
			return "inactive", "已停止（cgroup 空）"
		}
	}
	return "unknown", "无法解析 cgroup.events"
}

// probeSystemdTimer 判断定时器是否处于启用状态。
//
// timer 本身没有常驻进程，不能靠 cgroup 判活。启用状态的可靠证据是
// /etc/systemd/system/timers.target.wants/ 下的同名链接（enabled）。
// 该目录在容器内只读挂载为 /hostsystemd-wants（见 docker-compose.yml）。
func probeSystemdTimer(unit string) (state, detail string) {
	wants := strings.TrimSpace(os.Getenv("SYSTEMD_WANTS_DIR"))
	if wants == "" {
		wants = "/hostsystemd-wants"
	}
	link := filepath.Join(wants, unit)
	if _, err := os.Lstat(link); err != nil {
		if os.IsNotExist(err) {
			return "inactive", "未启用（timers.target.wants 里没有它）"
		}
		return "unknown", "查询失败：" + err.Error()
	}
	return "active", "已启用（有启用链接）"
}

// probeHTTPHealth 请求健康接口。2xx 视为正常；其余（含超时、连接拒绝）视为异常。
//
// token 非空时带 Bearer 头：Mail-api 在 public 模式下健康接口也要鉴权，
// 不带会拿到 401，于是得区分「401 是缺 token」还是「服务真挂了」。
func probeHTTPHealth(url, token string) (bool, string) {
	client := &http.Client{Timeout: 6 * time.Second}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return false, "请求构造失败：" + shortErr(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, "请求失败：" + shortErr(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, "HTTP " + strconv.Itoa(resp.StatusCode)
	}
	// 401/403 说明服务活着、只是鉴权没过（例如 token 未配或过期），
	// 这属于配置问题而不是服务宕机，单独标注。
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return true, "HTTP " + strconv.Itoa(resp.StatusCode) + "（服务在线，接口需鉴权）"
	}
	return false, "HTTP " + strconv.Itoa(resp.StatusCode) + " " + strings.TrimSpace(string(body))
}

// shortErr 去掉冗长的 URL / 类型前缀，只留关键原因。
func shortErr(err error) string {
	msg := err.Error()
	if i := strings.LastIndex(msg, ": "); i >= 0 && i+2 < len(msg) {
		msg = msg[i+2:]
	}
	if r := []rune(msg); len(r) > 90 {
		msg = string(r[:90]) + "…"
	}
	return msg
}

// humanAge 把时长压成「N 天 / N 小时 / N 分钟」，用于提示。
func humanAge(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return strconv.Itoa(int(d/(24*time.Hour))) + " 天"
	case d >= time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + " 小时"
	case d >= time.Minute:
		return strconv.Itoa(int(d/time.Minute)) + " 分钟"
	default:
		return "不足 1 分钟"
	}
}

// classifyScript 按目录特征猜脚本形态（只影响前端图标）。
func classifyScript(dir string) string {
	has := func(n string) bool {
		_, err := os.Stat(filepath.Join(dir, n))
		return err == nil
	}
	switch {
	case has("start.sh") || has("oalive.sh"):
		return "service"
	case has("monitor.py"):
		return "monitor"
	case has("watch.py"):
		return "watch"
	case has("docker-compose.yml"):
		return "docker"
	default:
		return "script"
	}
}

// readScriptDescription 取 README 标题后的第一段正文，没有 README 时用目录名。
func readScriptDescription(dir, name string) string {
	var readme string
	for _, cand := range []string{"README.md", "README", "readme.md"} {
		p := filepath.Join(dir, cand)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			readme = p
			break
		}
	}
	if readme == "" {
		return name
	}
	f, err := os.Open(readme)
	if err != nil {
		return name
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024)
	for sc.Scan() {
		lines = append(lines, strings.TrimSpace(sc.Text()))
		if len(lines) >= 40 {
			break
		}
	}

	// 跳过标题与空行，收集第一段（最多两行）
	i := 0
	for i < len(lines) && (lines[i] == "" || strings.HasPrefix(lines[i], "#")) {
		i++
	}
	var para []string
	for i < len(lines) && lines[i] != "" && !strings.HasPrefix(lines[i], "#") {
		para = append(para, lines[i])
		i++
		if len(para) >= 2 {
			break
		}
	}
	desc := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(strings.Join(para, " ")), ">"))
	desc = strings.ReplaceAll(desc, "**", "")
	if desc == "" {
		return name
	}
	if r := []rune(desc); len(r) > 80 {
		desc = string(r[:80]) + "…"
	}
	return desc
}

// findScriptLog 定位该脚本的主日志，返回绝对路径与相对目录的展示路径。
func findScriptLog(dir, name string) (string, string) {
	if cands, ok := scriptLogCandidates[name]; ok {
		for _, rel := range cands {
			if strings.Contains(rel, "*") {
				if latest := latestGlob(filepath.Join(dir, filepath.FromSlash(rel))); latest != "" {
					return latest, relTo(dir, latest)
				}
				continue
			}
			p := filepath.Join(dir, filepath.FromSlash(rel))
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, filepath.ToSlash(rel)
			}
		}
	}
	if latest := latestGlob(filepath.Join(dir, "*.log")); latest != "" {
		return latest, filepath.Base(latest)
	}
	if latest := latestGlob(filepath.Join(dir, "logs", "*.log")); latest != "" {
		return latest, relTo(dir, latest)
	}
	return "", ""
}

// latestGlob 返回匹配的普通文件里修改时间最新的一个。
func latestGlob(pattern string) string {
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}
	best, bestTime := "", time.Time{}
	for _, m := range matches {
		fi, err := os.Stat(m)
		if err != nil || fi.IsDir() {
			continue
		}
		if fi.ModTime().After(bestTime) {
			best, bestTime = m, fi.ModTime()
		}
	}
	return best
}

func relTo(base, target string) string {
	if rel, err := filepath.Rel(base, target); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(target)
}

// newestStateFile 无日志时用状态文件的修改时间兜底。
func newestStateFile(dir string) (time.Time, bool) {
	var newest time.Time
	found := false
	for _, name := range []string{"state.json", "dist/latest.json", "data.json"} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
			if fi.ModTime().After(newest) {
				newest, found = fi.ModTime(), true
			}
		}
	}
	return newest, found
}

// parseRunLog 读日志尾部，判定「最近一次运行」的状态并提取摘要。
//
// 支持两种日志形态：
//   - run.sh 风格：以 "===== 时间 =====" 分块，块尾有 "exit=N"（DividendWatch / SZBaozuWatch）
//   - 逐行风格：每行 "[时间] ..."，没有退出码（qyx-monitor 的 cron.log）
//
// 关键点：只看最后一个运行块。日志是累积的，早先的报错不能影响现在的状态
// —— 否则「曾经失败过」会一直显示成失败。
func parseRunLog(path string) (state, summary string, lastTime time.Time, hasExit bool) {
	f, err := os.Open(path)
	if err != nil {
		return "unknown", "", time.Time{}, false
	}
	defer f.Close()

	// 只读尾部 256KB：日志会一直累积，判定只需最近一次运行
	const tail = 256 * 1024
	if fi, err := f.Stat(); err == nil && fi.Size() > tail {
		_, _ = f.Seek(-tail, io.SeekStart)
	}
	raw, _ := io.ReadAll(f)
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	state = "unknown"

	// 截断窗口可能从行中间开始：丢掉第一行（不完整）
	if len(raw) >= tail && len(lines) > 0 {
		lines = lines[1:]
	}

	// 取最后一个运行块。
	// 两类日志的「一次运行」边界不同，分开处理：
	//   1) run.sh 风格：有 "===== 时间 =====" 分隔行 → 取最后一个分隔行之后
	//   2) 逐行 cron 日志（qyx-monitor）：没有分隔行，每次运行只有一段同时间戳的行
	//      → 取最后一个时间戳对应的那些行
	// 关键：历史块里的报错绝不能算到当前状态上。
	blockStart := 0
	hasSeparator := false
	for i, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "=====") {
			blockStart = i
			hasSeparator = true
		}
	}
	if !hasSeparator {
		// 找最后一条带时间戳的行的时刻
		var lastT time.Time
		for _, ln := range lines {
			s := strings.TrimSpace(ln)
			if s == "" {
				continue
			}
			if t, ok := lineTimestamp(s); ok {
				lastT = t
			}
		}
		if !lastT.IsZero() {
			// 向前找这段同时间戳（含无时间戳的续行）的起点
			for i := len(lines) - 1; i >= 0; i-- {
				s := strings.TrimSpace(lines[i])
				if s == "" {
					continue
				}
				t, ok := lineTimestamp(s)
				if ok && !t.Equal(lastT) {
					blockStart = i + 1
					break
				}
				if ok && t.Equal(lastT) {
					blockStart = i
				}
			}
		}
	}
	block := lines[blockStart:]

	for _, ln := range block {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "=====") {
			continue
		}
		if t, ok := lineTimestamp(ln); ok {
			lastTime = t
		}
		if strings.HasPrefix(ln, "exit=") {
			hasExit = true
			switch strings.TrimPrefix(ln, "exit=") {
			case "0":
				state = "ok"
			case "2":
				state = "warn"
			default:
				state = "fail"
			}
			continue
		}
		// 没有退出码时按关键字判定：只认明确的失败标记，避免「读取失败」这类
		// 中间重试日志被误判（带 [retry] 前缀的行一律忽略）
		if !strings.HasPrefix(ln, "[retry]") &&
			(strings.Contains(ln, "[run error]") ||
				strings.Contains(ln, "[error]") ||
				strings.HasPrefix(ln, "Traceback")) {
			if !hasExit {
				state = "fail"
			}
		}
	}

	if !hasExit {
		if state == "unknown" {
			state = "ok"
		}
	}

	summary = extractSummary(block)
	return state, summary, lastTime, hasExit
}

// extractSummary 从（最后一块）日志里挑一条能当「结论」的行。
//
// 优先级：明确的结论句子 > 最后一条带时间的输出。
// 剔掉噪音：空行、分隔行、exit=N、重试行、纯缩进的明细。
func extractSummary(lines []string) string {
	// 明确结论：「完成」「没有需要提醒」「已推送」「命中」「没有新的」
	conclusionKeys := []string{
		"没有需要提醒", "没有新的", "已推送", "产生 ", "命中", "完成",
		"扫描 ", "开始检查",
	}
	var lastAny string
	var lastConclusion string
	for _, ln := range lines {
		s := strings.TrimSpace(ln)
		if s == "" || strings.HasPrefix(s, "=====") || strings.HasPrefix(s, "exit=") ||
			strings.HasPrefix(s, "[retry]") {
			continue
		}
		body := stripLeadingTimestamp(s)
		if body == "" {
			continue
		}
		lastAny = body
		for _, k := range conclusionKeys {
			if strings.Contains(body, k) {
				lastConclusion = body
				break
			}
		}
	}
	pick := lastConclusion
	if pick == "" {
		pick = lastAny
	}
	if r := []rune(pick); len(r) > 120 {
		pick = string(r[:120]) + "…"
	}
	return pick
}

// lineTimestamp 从一行里解析时间，兼容三种写法：
//
//	[2026-12-25 03:00:01] xxx
//	===== 2026-12-25 03:00:01 UTC =====
//	2026-12-25 03:00:01 xxx
func lineTimestamp(ln string) (time.Time, bool) {
	var s string
	switch {
	case strings.HasPrefix(ln, "====="):
		s = strings.Trim(strings.TrimPrefix(ln, "====="), " =")
		s = strings.TrimSuffix(s, " UTC")
	case strings.HasPrefix(ln, "["):
		if i := strings.Index(ln, "]"); i > 1 {
			s = ln[1:i]
		}
	case len(ln) >= 19 && ln[4] == '-' && ln[7] == '-' && ln[10] == ' ':
		s = ln[:19]
	}
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func stripLeadingTimestamp(ln string) string {
	if strings.HasPrefix(ln, "[") {
		if i := strings.Index(ln, "]"); i > 0 && i < 24 {
			return strings.TrimSpace(ln[i+1:])
		}
	}
	// 裸时间开头：「2026-12-25 03:00:01 xxx」
	if ts, ok := lineTimestamp(ln); ok && ts.Year() > 2000 {
		if len(ln) > 19 {
			return strings.TrimSpace(ln[19:])
		}
		return ""
	}
	return ln
}

// handleScriptLog GET /api/scripts/log?name=xxx&lines=N
//
// 查看某个脚本最近的日志尾部。name 必须是一级目录名（防目录穿越）。
func (s *server) handleScriptLog(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") ||
		strings.HasPrefix(name, ".") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法脚本名"})
		return
	}
	root := scriptsRoot()
	dir := filepath.Join(root, name)
	// 二次确认解析后的路径仍在 root 之内（name 已排除穿越字符，这里兜底）
	if absRoot, err := filepath.Abs(root); err == nil {
		if absDir, err := filepath.Abs(dir); err == nil &&
			absDir != absRoot && !strings.HasPrefix(absDir, absRoot+string(filepath.Separator)) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "非法脚本名"})
			return
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "脚本目录不存在"})
		return
	}

	logPath, rel := findScriptLog(dir, name)
	if logPath == "" {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"name": name, "log_file": "", "lines": []string{},
		})
		return
	}

	n := 60
	if v := strings.TrimSpace(r.URL.Query().Get("lines")); v != "" {
		if parsed, ok := parseClampedInt(v, 1, 500); ok {
			n = parsed
		}
	}
	lines, err := tailLines(logPath, n)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"name": name, "log_file": rel, "lines": lines,
	})
}

// tailLines 读文件最后 n 行（按字节 seek，不整文件读入）。
func tailLines(path string, n int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	const window = 512 * 1024
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	start := int64(0)
	if fi.Size() > window {
		start = fi.Size() - window
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if start > 0 && len(lines) > 0 {
		lines = lines[1:] // 窗口从行中间开始，首行不完整
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if lines == nil {
		lines = []string{}
	}
	return lines, nil
}

// parseClampedInt 解析十进制整数并夹到 [min,max]。
func parseClampedInt(v string, min, max int) (int, bool) {
	if v == "" {
		return min, false
	}
	n := 0
	for _, ch := range v {
		if ch < '0' || ch > '9' {
			return min, false
		}
		n = n*10 + int(ch-'0')
		if n > max {
			n = max
			break
		}
	}
	if n < min {
		n = min
	}
	return n, true
}
