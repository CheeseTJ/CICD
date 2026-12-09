package main

// 鸿蒙包的 tag 自动同步：GitHub Release → 下载 HAP → 重签 → 传蒲公英 → 出链接。
//
// 与 Android 链路（main.go 的 syncRepo）的差异
// -------------------------------------------
// Android 的 release 产物是**已用 release keystore 签好的 APK**，直接转存蒲公英
// 即可。鸿蒙不行：
//
//   - CI 里只能用 OpenHarmony 调试证书签（GitHub Actions 拿不到 AGC 私钥的
//     安全存放点），而蒲公英明确不接受调试证书；
//   - 所以必须用本 App 配置的 AGC 证书**重新签名**，再上传。
//
// 因此这条链路是「下载 → 重签 → 上传」三步，比 Android 多一步重签。
// 重签是幂等的（剥掉旧签名块写新块），不会越签越大。
//
// 触发方式
// --------
// 与 Android 的 AutoSync 一致：定时轮询最新 Release，tag 未变则跳过。
// 只处理关联了 Repo 且开启 AutoSyncTag 的 App。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// errNoHap 最新 Release 里没有 .hap 资产。
var errNoHap = errors.New("最新 Release 没有 .hap 产物")

// hasHapAsset 从 Release 里挑出 .hap 资产。
func hasHapAsset(rel *GHRelease) (bool, []GHAsset) {
	if rel == nil {
		return false, nil
	}
	var haps []GHAsset
	for _, a := range rel.Assets {
		if strings.HasSuffix(strings.ToLower(a.Name), ".hap") {
			haps = append(haps, a)
		}
	}
	return len(haps) > 0, haps
}

// syncHmosFromRelease 下载 release 里的 HAP、重签、上传蒲公英。
//
// 成功时回写 LastSyncedTag / PgyerShortcutUrl 等字段。
func (s *server) syncHmosFromRelease(ctx context.Context, app *HmosApp) (*buildInfoData, error) {
	if app.Repo == "" {
		return nil, errors.New("未关联 GitHub 仓库")
	}
	if app.CertFile == "" || app.ProfileFile == "" || app.Keystore == "" {
		return nil, errors.New("签名材料不完整（证书/Profile/Keystore 三者必须齐备）")
	}

	owner, name := splitFullName(app.Repo)
	if owner == "" {
		return nil, fmt.Errorf("repo 格式应为 owner/name，收到 %q", app.Repo)
	}

	rel, err := s.gh.getLatestRelease(ctx, owner, name)
	if errors.Is(err, errNotFound) {
		return nil, errNoRelease
	}
	if err != nil {
		return nil, fmt.Errorf("获取最新 Release 失败: %w", err)
	}

	ok, haps := hasHapAsset(rel)
	if !ok {
		return nil, errNoHap
	}
	asset := haps[0]

	// 下载到临时文件。HAP 几十 MB，不占内存。
	tmp, err := os.CreateTemp("", "cicd-hmos-*.hap")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	log.Printf("[hmos] %s 下载 %s@%s (%d 字节)", app.ID, rel.TagName, asset.Name, asset.Size)
	if err := s.gh.downloadAsset(ctx, asset, tmp, nil); err != nil {
		return nil, fmt.Errorf("下载 hap 失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}

	// 重签：CI 产物是调试证书，必须换成 AGC 发布证书才能蒲公英分发。
	// 重签后写到 App 的 hap_file（固定路径），与手动上传的产物同一位置。
	cert := hmosCertFile{
		CertFile:    app.CertFile,
		ProfileFile: app.ProfileFile,
		Keystore:    app.Keystore,
		KeyAlias:    app.KeyAlias,
	}
	cfg := resignConfig{
		SignTool: os.Getenv("HMOS_SIGN_TOOL"),
		Java:     s.cfg.HmosJava,
	}
	resigned := app.HapFile + ".synced"
	res, err := resignHap(ctx, cfg, tmp.Name(), resigned, cert)
	if err != nil {
		return nil, fmt.Errorf("重签失败: %w", err)
	}
	if res.BundleName != app.BundleName {
		os.Remove(resigned)
		return nil, fmt.Errorf("Release 里的包 bundleName 是 %s，与本 App 的 %s 不一致",
			res.BundleName, app.BundleName)
	}
	if err := os.Rename(resigned, app.HapFile); err != nil {
		os.Remove(resigned)
		return nil, fmt.Errorf("替换源包失败: %w", err)
	}
	log.Printf("[hmos] %s 重签完成：%s %s", app.ID, res.BundleName, res.Version)

	// 上传蒲公英
	if s.cfg.PGYERKey == "" {
		return nil, errors.New("未配置 PGYER_API_KEY，无法上传蒲公英")
	}
	s.hmos.Patch(app.ID, func(a *HmosApp) { a.HapFile = app.HapFile })
	info, err := s.uploadHapToPgyer(ctx, app)
	if err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	s.hmos.Patch(app.ID, func(a *HmosApp) {
		a.LastSyncedTag = rel.TagName
		a.LastSyncedAt = now.Format(time.RFC3339)
		a.LastError = ""
	})
	if err := s.hmos.Save(); err != nil {
		log.Printf("[hmos] 保存同步结果失败: %v", err)
	}
	return info, nil
}

// handleHmosSync POST /api/hmos/sync
//
// 手动触发一次「拉最新 Release → 重签 → 传蒲公英」。
// 与定时任务走同一条 syncHmosFromRelease，只是不看 LastSyncedTag（强制重跑）。
func (s *server) handleHmosSync(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	app, ok := s.hmos.Get(req.ID)
	if !ok {
		writeErr(w, http.StatusNotFound, errors.New("应用不存在"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Minute)
	defer cancel()

	info, err := s.syncHmosFromRelease(ctx, app)
	if err != nil {
		s.hmos.Patch(app.ID, func(a *HmosApp) { a.LastError = err.Error() })
		_ = s.hmos.Save()
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	saved, _ := s.hmos.Get(app.ID)
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"app":        buildHmosViewWithKey(saved, s.cfg.HmosWarnDays, s.cfg.HmosUploadDir, os.Getenv("HMOS_KEYSTORE_PWD"), s.cfg.HmosJava),
		"build_key":  info.BuildKey,
		"page_url":   shortcutPage(info.BuildShortcutUrl),
		"qr_code":    info.BuildQRCodeURL,
		"version":    info.BuildVersion,
		"identifier": info.BuildIdentifier,
	})
}

// autoSyncHmosOnce 轮询所有开启 AutoSyncTag 的 App。
func (s *server) autoSyncHmosOnce() {
	apps := s.hmos.List()
	for _, app := range apps {
		if !app.AutoSyncTag || app.Repo == "" {
			continue
		}
		owner, name := splitFullName(app.Repo)
		if owner == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)

		rel, err := s.gh.getLatestRelease(ctx, owner, name)
		if err != nil {
			cancel()
			// 没有 Release 属正常状态（还没打过 tag），不刷错误
			if !errors.Is(err, errNotFound) {
				log.Printf("[hmos] %s 检查 Release 失败: %v", app.ID, err)
			}
			continue
		}
		if app.LastSyncedTag == rel.TagName {
			cancel()
			continue // 已同步过该 tag
		}

		log.Printf("[hmos] %s 发现新 tag %s，开始同步", app.ID, rel.TagName)
		if _, err := s.syncHmosFromRelease(ctx, app); err != nil {
			cancel()
			log.Printf("[hmos] %s 同步 %s 失败: %v", app.ID, rel.TagName, err)
			s.hmos.Patch(app.ID, func(a *HmosApp) { a.LastError = err.Error() })
			_ = s.hmos.Save()
			continue
		}
		cancel()
		log.Printf("[hmos] %s 同步 %s 完成", app.ID, rel.TagName)
	}
}
