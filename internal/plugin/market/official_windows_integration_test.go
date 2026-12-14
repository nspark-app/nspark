//go:build windows && integration

package market_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// 仅在显式指定公开目录中的 ID 时联网。使用正式宿主策略预览，绝不确认安装或运行包内代码。
func TestOfficialReleasePreview(test *testing.T) {
	id := os.Getenv("NSPARK_TEST_OFFICIAL_PLUGIN_ID")
	if id == "" {
		test.Skip("未指定要核对的公开插件 ID")
	}
	ctx, cancel := context.WithTimeout(test.Context(), 90*time.Second)
	defer cancel()
	client := &market.Client{CatalogURL: market.DefaultCatalogURL}
	snapshot, err := client.Refresh(ctx)
	if err != nil {
		test.Fatal(err)
	}
	entry, found := snapshot.EntryByID(id)
	if !found || entry.Source != market.SourceOfficial || !entry.SupportsPlatform("windows") {
		test.Fatal("官方目录中没有指定的 Windows 插件")
	}
	filename, err := client.Download(ctx, entry, test.TempDir())
	if err != nil {
		test.Fatal(err)
	}
	store, err := installflow.OpenLocalStore(ctx, test.TempDir())
	if err != nil {
		test.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			test.Error(err)
		}
	}()
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = capability.Supported()
	policy.Source = catalog.Source{Kind: catalog.SourceOfficial, Name: entry.Repository}
	session, err := install.PrepareSession(ctx, store, filename, policy)
	if session != nil {
		defer func() {
			if err := session.Close(); err != nil {
				test.Error(err)
			}
		}()
	}
	if err != nil {
		test.Fatal(err)
	}
	preview := session.Preview()
	if preview.Manifest.ID != entry.ID || preview.Manifest.Version != entry.Version || preview.Source != policy.Source {
		test.Fatal("预览中的插件身份、版本或来源与目录不一致")
	}
	if preview.Current != nil || len(store.Snapshot()) != 0 {
		test.Fatal("只读预览意外创建了安装记录")
	}
	test.Logf("已核对 %s %s，发布标签 %s，资产 %s", entry.ID, entry.Version, entry.Release.Tag, entry.Release.Asset)
}
