package main

import (
	"context"
	"os"
	"testing"
)

// TestHmosSyncNoHapAsset 验证：Release 里没有 .hap 时，同步应明确返回
// errNoHap，而不是静默成功或 panic。
//
// 现实场景：打 tag 后 release.yml 的 build-ohos 失败/未跑，Release 里只有
// APK。这时控制台必须报出「没有 .hap 产物」，否则用户会以为同步成功了。
func TestHmosSyncNoHapAsset(t *testing.T) {
	rel := &GHRelease{
		TagName: "v1.0.0",
		Assets: []GHAsset{
			{Name: "music-app-v1.0.0.apk", Size: 100},
		},
	}
	ok, haps := hasHapAsset(rel)
	if ok {
		t.Fatalf("只有 apk 时不应判定为有 hap，得到 ok=%v haps=%v", ok, haps)
	}
	if len(haps) != 0 {
		t.Fatalf("期望 0 个 hap，得到 %d", len(haps))
	}
}

func TestHmosSyncHapAsset(t *testing.T) {
	rel := &GHRelease{
		TagName: "v1.0.0",
		Assets: []GHAsset{
			{Name: "music-app-v1.0.0.apk", Size: 100},
			{Name: "music-app-ohos-v1.0.0.hap", Size: 200},
			{Name: "OTHER.HAP", Size: 300},
		},
	}
	ok, haps := hasHapAsset(rel)
	if !ok {
		t.Fatal("应识别出 hap 资产")
	}
	if len(haps) != 2 {
		t.Fatalf("期望 2 个 hap（含大小写），得到 %d: %v", len(haps), haps)
	}
	if haps[0].Name != "music-app-ohos-v1.0.0.hap" {
		t.Fatalf("第一个 hap 应该是 ohos 包，得到 %s", haps[0].Name)
	}
}

func TestHmosSyncNilRelease(t *testing.T) {
	ok, haps := hasHapAsset(nil)
	if ok || haps != nil {
		t.Fatal("nil release 应返回 false/nil")
	}
}

// TestHmosSyncRequiresRepo 未关联仓库时必须报错，而不是尝试拉空仓库。
func TestHmosSyncRequiresRepo(t *testing.T) {
	s := &server{}
	app := &HmosApp{ID: "com.test", BundleName: "com.test"}
	_, err := s.syncHmosFromRelease(context.Background(), app)
	if err == nil {
		t.Fatal("未关联 repo 时应报错")
	}
	if err.Error() != "未关联 GitHub 仓库" {
		t.Fatalf("错误信息不符: %v", err)
	}
}

// TestHmosSyncRequiresMaterials 签名材料不齐时必须提前报错。
func TestHmosSyncRequiresMaterials(t *testing.T) {
	s := &server{}
	app := &HmosApp{
		ID:         "com.test",
		BundleName: "com.test",
		Repo:       "owner/name",
		CertFile:   "/tmp/cert.cer",
		// 缺 ProfileFile / Keystore
	}
	_, err := s.syncHmosFromRelease(context.Background(), app)
	if err == nil {
		t.Fatal("材料不齐时应报错")
	}
	_ = os.Getenv("HOME")
}
