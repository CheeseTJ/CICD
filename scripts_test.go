package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 构造一个临时的 scripts 根目录，返回路径与清理函数
func mkScriptsRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	return root
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestHandleScriptsNotConfigured(t *testing.T) {
	old := os.Getenv("SCRIPTS_DIR")
	os.Setenv("SCRIPTS_DIR", filepath.Join(t.TempDir(), "does-not-exist"))
	defer os.Setenv("SCRIPTS_DIR", old)

	s := &server{}
	req := httptest.NewRequest(http.MethodGet, "/api/scripts", nil)
	w := httptest.NewRecorder()
	s.handleScripts(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200", w.Code)
	}
	var got map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["configured"] != false {
		t.Errorf("configured = %v，期望 false", got["configured"])
	}
}

func TestHandleScriptsParsesLogs(t *testing.T) {
	root := mkScriptsRoot(t)
	// 1) watch 脚本：run.sh 风格日志，最近一块 exit=0
	writeFile(t, filepath.Join(root, "DividendWatch", "README.md"),
		"# DividendWatch\n\nA 股 + 场内 ETF 的**分红日期**提醒。\n\n## 用法\n")
	writeFile(t, filepath.Join(root, "DividendWatch", "watch.py"), "print(1)")
	writeFile(t, filepath.Join(root, "DividendWatch", "logs", "run-20261225.log"),
		"===== 2026-12-25 01:00:01 UTC =====\n"+
			"[2026-12-25 01:00:01] 开始检查 3 个标的（2026-12-25）\n"+
			"[2026-12-25 01:00:10] 没有需要提醒的新动态\n"+
			"exit=0\n")

	// 2) monitor 脚本：逐行 cron.log，无退出码
	writeFile(t, filepath.Join(root, "qyx-monitor", "monitor.py"), "print(1)")
	writeFile(t, filepath.Join(root, "qyx-monitor", "cron.log"),
		"[2026-12-25 03:00:01] 双星安居A>5F>A503冷水表=6.95, 电表=213.36\n")

	// 3) 只有成功日志、但从没成功过的历史
	// 4) 最近一块 exit=1 的失败脚本
	writeFile(t, filepath.Join(root, "Broken", "run.sh"), "#!/bin/sh\n")
	writeFile(t, filepath.Join(root, "Broken", "logs", "run-20261225.log"),
		"===== 2026-12-25 02:00:00 UTC =====\n"+
			"[2026-12-25 02:00:00] 抓取失败\n"+
			"exit=1\n")

	old := os.Getenv("SCRIPTS_DIR")
	os.Setenv("SCRIPTS_DIR", root)
	defer os.Setenv("SCRIPTS_DIR", old)

	s := &server{}
	req := httptest.NewRequest(http.MethodGet, "/api/scripts", nil)
	w := httptest.NewRecorder()
	s.handleScripts(w, req)

	var payload struct {
		Configured bool         `json:"configured"`
		Scripts    []scriptInfo `json:"scripts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if !payload.Configured {
		t.Fatal("configured 应为 true")
	}
	if len(payload.Scripts) != 3 {
		t.Fatalf("脚本数 = %d，期望 3", len(payload.Scripts))
	}
	byName := map[string]scriptInfo{}
	for _, sc := range payload.Scripts {
		byName[sc.Name] = sc
	}

	dw := byName["DividendWatch"]
	if dw.State != "ok" {
		t.Errorf("DividendWatch state = %q，期望 ok", dw.State)
	}
	if !strings.Contains(dw.Summary, "没有需要提醒") {
		t.Errorf("DividendWatch summary = %q", dw.Summary)
	}
	if dw.Kind != "watch" {
		t.Errorf("DividendWatch kind = %q，期望 watch", dw.Kind)
	}
	// README 的首段应被取到，且去掉了 Markdown 强调符
	if !strings.Contains(dw.Description, "分红日期") || strings.Contains(dw.Description, "**") {
		t.Errorf("DividendWatch description = %q", dw.Description)
	}

	qyx := byName["qyx-monitor"]
	if qyx.State != "ok" {
		t.Errorf("qyx-monitor state = %q，期望 ok", qyx.State)
	}
	if !strings.Contains(qyx.Summary, "冷水表") {
		t.Errorf("qyx-monitor summary = %q", qyx.Summary)
	}
	if qyx.Kind != "monitor" {
		t.Errorf("qyx-monitor kind = %q，期望 monitor", qyx.Kind)
	}

	broken := byName["Broken"]
	if broken.State != "fail" {
		t.Errorf("Broken state = %q，期望 fail", broken.State)
	}
	// 失败的排最前面
	if payload.Scripts[0].Name != "Broken" {
		t.Errorf("首个脚本 = %q，期望失败项 Broken 排在最前", payload.Scripts[0].Name)
	}
}

// 历史报错不能污染当前状态：同一份日志里前面失败、最后一块成功 → 应为 ok
func TestParseRunLogOnlyLastBlock(t *testing.T) {
	p := filepath.Join(t.TempDir(), "run.log")
	content := "===== 2026-12-24 01:00:00 UTC =====\n" +
		"[2026-12-24 01:00:03] [run error] 接口超时\n" +
		"exit=1\n" +
		"===== 2026-12-25 01:00:00 UTC =====\n" +
		"[2026-12-25 01:00:03] 没有需要提醒的新动态\n" +
		"[2026-12-25 01:00:03] 完成\n" +
		"exit=0\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	state, summary, ts, hasExit := parseRunLog(p)
	if state != "ok" {
		t.Errorf("state = %q，期望 ok（只看最后一块）", state)
	}
	if !hasExit {
		t.Error("应识别到 exit= 行")
	}
	if !strings.Contains(summary, "完成") {
		t.Errorf("summary = %q", summary)
	}
	if ts.Format("2006-01-02") != "2026-12-25" {
		t.Errorf("lastTime = %v，期望 2026-12-25", ts)
	}
}

// 重试日志不应被判为失败（带 [retry] 前缀）
func TestParseRunLogIgnoresRetry(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cron.log")
	content := "[2026-12-25 03:00:01] [retry] 第 1/3 次读取失败：接口超时，5 秒后重试\n" +
		"[2026-12-25 03:00:07] 双星安居A>5F>A503冷水表=6.95\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	state, summary, _, _ := parseRunLog(p)
	if state != "ok" {
		t.Errorf("state = %q，期望 ok（重试行不算失败）", state)
	}
	if !strings.Contains(summary, "冷水表") {
		t.Errorf("summary = %q，期望取到最后一条读数", summary)
	}
}

// 日志里没有任何 exit、只有 [run error] → 应为 fail
func TestParseRunLogErrorWithoutExit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cron.log")
	content := "[2026-12-25 03:00:01] [run error] 接口请求异常: timeout\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	state, _, _, hasExit := parseRunLog(p)
	if state != "fail" {
		t.Errorf("state = %q，期望 fail", state)
	}
	if hasExit {
		t.Error("不应识别到 exit= 行")
	}
}

func TestHandleScriptLogRejectsTraversal(t *testing.T) {
	root := mkScriptsRoot(t)
	writeFile(t, filepath.Join(root, "demo", "run.log"), "line1\nline2\n")
	old := os.Getenv("SCRIPTS_DIR")
	os.Setenv("SCRIPTS_DIR", root)
	defer os.Setenv("SCRIPTS_DIR", old)

	s := &server{}
	for _, bad := range []string{"../etc", "a/b", "..", ""} {
		req := httptest.NewRequest(http.MethodGet, "/api/scripts/log?name="+bad, nil)
		w := httptest.NewRecorder()
		s.handleScriptLog(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("name=%q 状态码 = %d，期望 400", bad, w.Code)
		}
	}
}

func TestHandleScriptLogTails(t *testing.T) {
	root := mkScriptsRoot(t)
	writeFile(t, filepath.Join(root, "demo", "run.log"), "l1\nl2\nl3\nl4\nl5\n")
	old := os.Getenv("SCRIPTS_DIR")
	os.Setenv("SCRIPTS_DIR", root)
	defer os.Setenv("SCRIPTS_DIR", old)

	s := &server{}
	req := httptest.NewRequest(http.MethodGet, "/api/scripts/log?name=demo&lines=2", nil)
	w := httptest.NewRecorder()
	s.handleScriptLog(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("状态码 = %d", w.Code)
	}
	var got struct {
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Lines) != 2 || got.Lines[0] != "l4" || got.Lines[1] != "l5" {
		t.Errorf("尾部行 = %v，期望 [l4 l5]", got.Lines)
	}
}

func TestInfoStateNewestStateFileFallback(t *testing.T) {
	root := mkScriptsRoot(t)
	dir := filepath.Join(root, "NoLogs")
	writeFile(t, filepath.Join(dir, "state.json"), "{}")
	// 明确把 mtime 设成过去某个时间，验证用的是文件时间
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "state.json"), past, past); err != nil {
		t.Fatal(err)
	}
	info := inspectScript(root, "NoLogs", "")
	if info.Warning == "" {
		t.Error("没有日志时应给出 warning")
	}
	if info.LastRunUnix == 0 {
		t.Error("应回退到 state.json 的修改时间")
	}
}

// 常驻服务：cgroup populated=1 判为运行中
func TestProbeSystemdUnitActive(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "speak-eval.service", "cgroup.events"),
		"populated 1\nfrozen 0\n")
	old := os.Getenv("CGROUP_ROOT")
	os.Setenv("CGROUP_ROOT", root)
	defer os.Setenv("CGROUP_ROOT", old)

	st, detail := probeSystemdUnit("speak-eval.service")
	if st != "active" {
		t.Errorf("state = %q (%s)，期望 active", st, detail)
	}
}

// 常驻服务：cgroup 为空 = 已停止
func TestProbeSystemdUnitInactive(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "speak-eval.service", "cgroup.events"),
		"populated 0\nfrozen 0\n")
	old := os.Getenv("CGROUP_ROOT")
	os.Setenv("CGROUP_ROOT", root)
	defer os.Setenv("CGROUP_ROOT", old)

	st, _ := probeSystemdUnit("speak-eval.service")
	if st != "inactive" {
		t.Errorf("state = %q，期望 inactive", st)
	}
}

// 单元没有 cgroup 目录 = 未运行
func TestProbeSystemdUnitMissing(t *testing.T) {
	old := os.Getenv("CGROUP_ROOT")
	os.Setenv("CGROUP_ROOT", t.TempDir())
	defer os.Setenv("CGROUP_ROOT", old)

	st, _ := probeSystemdUnit("nope.service")
	if st != "inactive" {
		t.Errorf("state = %q，期望 inactive", st)
	}
}

// timer 走启用链接判定
func TestProbeSystemdTimer(t *testing.T) {
	wants := t.TempDir()
	old := os.Getenv("SYSTEMD_WANTS_DIR")
	os.Setenv("SYSTEMD_WANTS_DIR", wants)
	defer os.Setenv("SYSTEMD_WANTS_DIR", old)

	// 没有链接 → 未启用
	if st, _ := probeSystemdUnit("bandwidth_occupier.timer"); st != "inactive" {
		t.Errorf("无链接时应为 inactive，实际 %q", st)
	}
	// 建上链接 → 已启用
	writeFile(t, filepath.Join(wants, "bandwidth_occupier.timer"), "")
	if st, _ := probeSystemdUnit("bandwidth_occupier.timer"); st != "active" {
		t.Errorf("有链接时应为 active，实际 %q", st)
	}
}

// 健康接口：2xx 正常；404 异常；401 视为在线但需鉴权
func TestProbeHTTPHealth(t *testing.T) {
	cases := []struct {
		code int
		want bool
	}{
		{200, true}, {204, true}, {401, true}, {403, true}, {404, false}, {500, false},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.code)
		}))
		ok, detail := probeHTTPHealth(srv.URL, "")
		if ok != c.want {
			t.Errorf("HTTP %d: ok = %v (%s)，期望 %v", c.code, ok, detail, c.want)
		}
		srv.Close()
	}
}

// 带 token 的健康探测会附带 Authorization
func TestProbeHTTPHealthSendsToken(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		w.WriteHeader(200)
	}))
	defer srv.Close()
	if ok, _ := probeHTTPHealth(srv.URL, "tok-123"); !ok {
		t.Fatal("应返回正常")
	}
	if got != "Bearer tok-123" {
		t.Errorf("Authorization = %q", got)
	}
}

// probeService 聚合：健康接口 200 → 整体 ok
func TestProbeServiceHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()

	info := scriptInfo{Name: "demo"}
	probeService(&info, serviceProbe{HealthURL: srv.URL}, "")
	if info.State != "ok" {
		t.Errorf("state = %q，期望 ok", info.State)
	}
	if len(info.ProbeDetail) == 0 {
		t.Error("应记录探测明细")
	}
}

// probeService 聚合：健康接口 500 → 整体 fail
func TestProbeServiceUnhealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	}))
	defer srv.Close()

	info := scriptInfo{Name: "demo"}
	probeService(&info, serviceProbe{HealthURL: srv.URL}, "")
	if info.State != "fail" {
		t.Errorf("state = %q，期望 fail", info.State)
	}
}

// probeService 聚合：systemd 单元 active → ok
func TestProbeServiceSystemdActive(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "x.service", "cgroup.events"), "populated 1\n")
	old := os.Getenv("CGROUP_ROOT")
	os.Setenv("CGROUP_ROOT", root)
	defer os.Setenv("CGROUP_ROOT", old)

	info := scriptInfo{Name: "demo"}
	probeService(&info, serviceProbe{SystemdUnits: []string{"x.service"}}, "")
	if info.State != "ok" {
		t.Errorf("state = %q，期望 ok", info.State)
	}
}

// 真实目录：三个常驻/容器服务不该再是「没有找到运行日志」
func TestRealScriptsProbe(t *testing.T) {
	old := os.Getenv("SCRIPTS_DIR")
	os.Setenv("SCRIPTS_DIR", "/home/ubuntu/scripts")
	defer os.Setenv("SCRIPTS_DIR", old)

	s := &server{}
	req := httptest.NewRequest(http.MethodGet, "/api/scripts", nil)
	w := httptest.NewRecorder()
	s.handleScripts(w, req)

	var payload struct {
		Scripts []scriptInfo `json:"scripts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	byName := map[string]scriptInfo{}
	for _, sc := range payload.Scripts {
		byName[sc.Name] = sc
	}
	// 这三个应当带上探测结果，而不是「没有找到运行日志」
	for _, name := range []string{"Mail-api", "speak-eval", "server-keeper"} {
		sc, ok := byName[name]
		if !ok {
			t.Fatalf("缺少 %s", name)
		}
		if sc.Warning == "没有找到运行日志" {
			t.Errorf("%s 仍走日志分支（探测未生效）", name)
		}
		if len(sc.ProbeDetail) == 0 {
			t.Errorf("%s 没有 probe_detail", name)
		}
	}
}
