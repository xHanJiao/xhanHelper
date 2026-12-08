package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

// 只需魔数能被 http.DetectContentType 识别，文件内容不必是真图片。
var (
	fakePNG  = append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 64)...)
	fakeJPEG = append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte{0}, 64)...)
	fakeSVG  = []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"/>`)
)

func setupImageStore(t *testing.T, maxBytes int64) (*ImageStore, *gorm.DB, func()) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	dir := t.TempDir()
	store := NewImageStore(dir, maxBytes, NewImageAssetRepo(db), nil)
	cleanup := func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			sqlDB.Close()
		}
	}
	return store, db, cleanup
}

func TestImageStoreUpload(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	png, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload png: %v", err)
	}
	if png.Ext != "png" || png.Mime != "image/png" {
		t.Errorf("unexpected png detection: ext=%s mime=%s", png.Ext, png.Mime)
	}
	if _, err := os.Stat(store.FilePath(png)); err != nil {
		t.Errorf("file not on disk: %v", err)
	}

	// 同用户同内容去重：返回同一条记录，不重复落盘
	dup, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload dup: %v", err)
	}
	if dup.ID != png.ID {
		t.Errorf("expected dedupe to reuse %s, got %s", png.ID, dup.ID)
	}

	// 不同用户同内容不去重（各自持有）
	other, err := store.Upload(ctx, "u2", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload other user: %v", err)
	}
	if other.ID == png.ID {
		t.Error("different users should not share image records")
	}

	if jpg, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakeJPEG); err != nil || jpg.Ext != "jpg" {
		t.Errorf("jpeg upload: asset=%v err=%v", jpg, err)
	}
}

func TestImageStoreRejectsSVGAndOversize(t *testing.T) {
	ctx := context.Background()

	// svg 是脚本注入风险，魔数不在白名单 → 拒绝
	svgStore, _, svgCleanup := setupImageStore(t, 1<<20)
	defer svgCleanup()
	if _, err := svgStore.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakeSVG); !errors.Is(err, ErrImageUnsupported) {
		t.Errorf("svg should be rejected, got %v", err)
	}

	// 超限图直接拒绝
	smallStore, _, smallCleanup := setupImageStore(t, 32)
	defer smallCleanup()
	if _, err := smallStore.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG); !errors.Is(err, ErrImageTooLarge) {
		t.Errorf("oversize should be rejected, got %v", err)
	}

	// 被拒绝的图不应留下任何记录或文件
	var count int64
	smallStore.Repo().db.Model(&model.ImageAsset{}).Count(&count)
	if count != 0 {
		t.Errorf("expected 0 records, got %d", count)
	}
	entries, _ := os.ReadDir(smallStore.Dir())
	if len(entries) != 0 {
		t.Errorf("expected no files on disk, got %d", len(entries))
	}
}

func TestImageStoreEnsureFileID(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	// 未注入上传器 → 明确报错，而不是静默返回空 id
	if _, err := store.EnsureFileID(ctx, asset); err == nil {
		t.Error("expected error when no uploader configured")
	}

	// 已经有 file_id 时直接返回，不再上传
	asset.DeepSeekFileID = "file-api-abc"
	got, err := store.EnsureFileID(ctx, asset)
	if err != nil || got != "file-api-abc" {
		t.Errorf("expected cached file id, got %q err=%v", got, err)
	}

	// 回填 file_id 必须真正落到列上（列名由 GORM 命名策略决定，
	// 手写列名对不上会每次都静默失败 → 图片反复重复上传）
	if err := store.Repo().SetDeepSeekFileID(ctx, asset.ID, "file-api-xyz"); err != nil {
		t.Fatalf("set file id: %v", err)
	}
	reloaded, err := store.Repo().GetByID(ctx, asset.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.DeepSeekFileID != "file-api-xyz" {
		t.Errorf("file id not persisted: %q", reloaded.DeepSeekFileID)
	}
}

// blockingUploader 卡住第一次上传，供单飞测试观察并发调用次数。
type blockingUploader struct {
	started chan string
	release chan struct{}
	mu      sync.Mutex
	calls   int
	err     error
}

func (u *blockingUploader) Upload(ctx context.Context, filename string, data []byte) (string, error) {
	u.mu.Lock()
	u.calls++
	first := u.calls == 1
	u.mu.Unlock()
	if first {
		u.started <- filename
		<-u.release
	}
	return "fid-single", u.err
}

// 同一张图并发 EnsureFileID：只真正上传一次，其余等同一个结果并完成 DB 回填。
func TestImageStoreEnsureFileIDSingleFlight(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	up := &blockingUploader{started: make(chan string, 1), release: make(chan struct{})}
	store.uploader = up

	const n = 8
	results := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			copied := *asset // 每个调用方持有自己的副本，模拟真实调用路径
			results[i], errs[i] = store.EnsureFileID(ctx, &copied)
		}(i)
	}

	select {
	case <-up.started:
	case <-time.After(2 * time.Second):
		t.Fatal("upload did not start")
	}
	// 给其余调用方一点时间登记成 waiter：否则领导上传已完成后它们会各自再传一次（测试抖动）。
	time.Sleep(50 * time.Millisecond)
	close(up.release)
	wg.Wait()

	up.mu.Lock()
	calls := up.calls
	up.mu.Unlock()
	if calls != 1 {
		t.Errorf("concurrent EnsureFileID should upload once, got %d calls", calls)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil || results[i] != "fid-single" {
			t.Errorf("call %d: got (%q, %v), want (fid-single, nil)", i, results[i], errs[i])
		}
	}
	reloaded, err := store.Repo().GetByID(ctx, asset.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.DeepSeekFileID != "fid-single" {
		t.Errorf("file_id should be backfilled, got %q", reloaded.DeepSeekFileID)
	}
}

// 同一张图并发 EnsureFileID 失败：只上传一次，所有等待者拿到同一个错误。
func TestImageStoreEnsureFileIDSingleFlightSharesError(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	up := &blockingUploader{started: make(chan string, 1), release: make(chan struct{}), err: errors.New("files api boom")}
	store.uploader = up

	const n = 5
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			copied := *asset
			_, errs[i] = store.EnsureFileID(ctx, &copied)
		}(i)
	}

	select {
	case <-up.started:
	case <-time.After(2 * time.Second):
		t.Fatal("upload did not start")
	}
	time.Sleep(50 * time.Millisecond)
	close(up.release)
	wg.Wait()

	up.mu.Lock()
	calls := up.calls
	up.mu.Unlock()
	if calls != 1 {
		t.Errorf("concurrent EnsureFileID should upload once, got %d calls", calls)
	}
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), "files api boom") {
			t.Errorf("call %d: expected shared upload error, got %v", i, err)
		}
	}
}

func TestImageStoreCleanupTwoTier(t *testing.T) {
	store, db, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	mk := func(name string) *model.ImageAsset {
		a, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, append(fakePNG, []byte(name)...))
		if err != nil {
			t.Fatalf("upload %s: %v", name, err)
		}
		return a
	}
	oldReferenced := mk("a")
	oldOrphan := mk("b")
	freshReferenced := mk("c")

	// 新建记录必须是 NULL 而非零值时间：MySQL 严格模式（NO_ZERO_DATE）会拒绝
	// '0000-00-00' 并让整个 INSERT 失败（Error 1292）
	for _, a := range []*model.ImageAsset{oldReferenced, oldOrphan, freshReferenced} {
		if a.LastUsedAt != nil {
			t.Fatalf("fresh image should have NULL last_used_at, got %v", a.LastUsedAt)
		}
	}

	// 被引用后才写入 last_used_at
	if err := store.Repo().MarkReferenced(ctx, []string{freshReferenced.ID}, "u1"); err != nil {
		t.Fatalf("mark referenced: %v", err)
	}
	if got, err := store.Repo().GetByID(ctx, freshReferenced.ID); err != nil || got.LastUsedAt == nil {
		t.Fatalf("last_used_at should be set after MarkReferenced: err=%v asset=%+v", err, got)
	}

	// last_used_at / created_at 由 DB 决定，测试里直接改造成"过期"
	old := time.Now().AddDate(0, 0, -30)
	db.Model(&model.ImageAsset{}).Where("id = ?", oldReferenced.ID).
		Updates(map[string]interface{}{"referenced": true, "last_used_at": old})
	db.Model(&model.ImageAsset{}).Where("id = ?", oldOrphan.ID).
		Update("created_at", old)
	db.Model(&model.ImageAsset{}).Where("id = ?", freshReferenced.ID).
		Updates(map[string]interface{}{"referenced": true, "last_used_at": time.Now()})

	stats, err := store.Cleanup(ctx, 15, 3)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Referenced != 1 || stats.Orphans != 1 {
		t.Errorf("unexpected stats: %+v", stats)
	}
	if _, err := os.Stat(store.FilePath(oldReferenced)); !os.IsNotExist(err) {
		t.Error("stale referenced file should be deleted from disk")
	}
	if _, err := os.Stat(store.FilePath(oldOrphan)); !os.IsNotExist(err) {
		t.Error("stale orphan file should be deleted from disk")
	}
	if _, err := os.Stat(store.FilePath(freshReferenced)); err != nil {
		t.Errorf("fresh image should survive: %v", err)
	}
}

// 被作品 pin 的图（image_refs 有一行）即使过期也不能被 TTL 清理；解绑后才回到 TTL。
func TestImageStoreCleanupSkipsPinnedImage(t *testing.T) {
	store, db, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	pinned, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload pinned: %v", err)
	}
	stale, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, append(fakePNG, "stale"...))
	if err != nil {
		t.Fatalf("upload stale: %v", err)
	}
	old := time.Now().AddDate(0, 0, -30)
	db.Model(&model.ImageAsset{}).Where("id IN ?", []string{pinned.ID, stale.ID}).
		Updates(map[string]interface{}{"referenced": true, "last_used_at": old})

	refs := NewImageRefRepo(db)
	if err := refs.Sync(ctx, model.ImageOwnerArtifact, "a1", []string{pinned.ID}); err != nil {
		t.Fatalf("sync refs: %v", err)
	}

	stats, err := store.Cleanup(ctx, 15, 3)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Referenced != 1 {
		t.Fatalf("只应清掉未 pin 的那张，stats=%+v", stats)
	}
	if _, err := os.Stat(store.FilePath(pinned)); err != nil {
		t.Errorf("pinned image should survive: %v", err)
	}
	if _, err := os.Stat(store.FilePath(stale)); !os.IsNotExist(err) {
		t.Error("stale unpinned image should be deleted")
	}

	// 解绑后回到 TTL：下一次清理就该删它
	if err := refs.Unpin(ctx, model.ImageOwnerArtifact, []string{"a1"}); err != nil {
		t.Fatalf("unpin: %v", err)
	}
	if stats, err := store.Cleanup(ctx, 15, 3); err != nil || stats.Referenced != 1 {
		t.Fatalf("解绑后应被清理: stats=%+v err=%v", stats, err)
	}
	if _, err := os.Stat(store.FilePath(pinned)); !os.IsNotExist(err) {
		t.Error("unpinned stale image should be deleted")
	}
}

// source=doc 不再是清理豁免；文档图靠 image_refs 活着，没被引用的同样按 TTL 回收。
func TestImageStoreCleanupDocImageRequiresRef(t *testing.T) {
	store, db, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	pinned, err := store.Upload(ctx, "u1", model.ImageSourceDoc, model.ImageVisibilityPublic, fakePNG)
	if err != nil {
		t.Fatalf("upload pinned doc image: %v", err)
	}
	unpinned, err := store.Upload(ctx, "u1", model.ImageSourceDoc, model.ImageVisibilityPublic, append(fakePNG, "unpinned"...))
	if err != nil {
		t.Fatalf("upload unpinned doc image: %v", err)
	}
	old := time.Now().AddDate(0, 0, -30)
	db.Model(&model.ImageAsset{}).Where("id IN ?", []string{pinned.ID, unpinned.ID}).
		Updates(map[string]interface{}{"referenced": true, "last_used_at": old})

	refs := NewImageRefRepo(db)
	if err := refs.Sync(ctx, model.ImageOwnerDocument, "d1", []string{pinned.ID}); err != nil {
		t.Fatalf("sync refs: %v", err)
	}

	stats, err := store.Cleanup(ctx, 15, 3)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Referenced != 1 {
		t.Errorf("expected only the unpinned doc image cleaned, stats=%+v", stats)
	}
	if _, err := os.Stat(store.FilePath(pinned)); err != nil {
		t.Errorf("pinned doc image should survive: %v", err)
	}
	if _, err := os.Stat(store.FilePath(unpinned)); !os.IsNotExist(err) {
		t.Error("unpinned stale doc image should be deleted")
	}
}

// 记录在、磁盘文件没了（迁移/外部删除遗留）→ Cleanup 应删掉记录，且不误伤文件还在的。
func TestImageStoreCleanupPurgesMissingFile(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	broken, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload broken: %v", err)
	}
	healthy, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, append(fakePNG, "ok"...))
	if err != nil {
		t.Fatalf("upload healthy: %v", err)
	}

	// 模拟文件被外部清掉，只留记录
	if err := os.Remove(store.FilePath(broken)); err != nil {
		t.Fatalf("remove file: %v", err)
	}

	stats, err := store.Cleanup(ctx, 15, 3)
	if err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if stats.Missing != 1 {
		t.Errorf("expected 1 missing purged, got %+v", stats)
	}
	if _, err := store.Repo().GetByID(ctx, broken.ID); err == nil {
		t.Error("broken record should be deleted")
	}
	if _, err := store.Repo().GetByID(ctx, healthy.ID); err != nil {
		t.Errorf("healthy record should survive: %v", err)
	}
	if _, err := os.Stat(store.FilePath(healthy)); err != nil {
		t.Errorf("healthy file should survive: %v", err)
	}
}

// 图片目录整体不可用（未挂载/被改名）→ Cleanup 应放弃本次清理，绝不能把全部记录判为 missing 删光。
func TestImageStoreCleanupSkipsWhenDirMissing(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if err := os.RemoveAll(store.Dir()); err != nil {
		t.Fatalf("remove dir: %v", err)
	}

	stats, err := store.Cleanup(ctx, 15, 3)
	if err == nil {
		t.Error("expected error when image dir unavailable")
	}
	if stats.Missing != 0 || stats.Referenced != 0 || stats.Orphans != 0 {
		t.Errorf("nothing should be purged, got %+v", stats)
	}
	if _, err := store.Repo().GetByID(ctx, asset.ID); err != nil {
		t.Errorf("record should survive missing dir: %v", err)
	}
}

// 描述生成的假实现：file_id 随便给一个，描述由测试指定。
type fakeUploader struct {
	fileID string
	err    error
}

func (f fakeUploader) Upload(ctx context.Context, filename string, data []byte) (string, error) {
	return f.fileID, f.err
}

type fakeDescriber struct {
	desc string
	err  error
}

func (f *fakeDescriber) Describe(ctx context.Context, fileID string) (string, error) {
	return f.desc, f.err
}

type fakeIndexer struct {
	indexed []string
	removed []string
}

func (f *fakeIndexer) IndexImage(ctx context.Context, userID, imageID, description string) error {
	f.indexed = append(f.indexed, imageID)
	return nil
}

func (f *fakeIndexer) RemoveImages(ctx context.Context, imageIDs []string) error {
	f.removed = append(f.removed, imageIDs...)
	return nil
}

// 描述成功后建向量；删图时清向量（语义搜索的事实来源仍是 DB，这里只保证卫生）。
func TestImageStoreIndexesDescriptionAndRemovesVectors(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	store.uploader = fakeUploader{fileID: "fid-1"}
	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	idx := &fakeIndexer{}
	store.SetIndexer(idx)
	store.SetDescriber(&fakeDescriber{desc: "一只坐着的橘猫"})

	if err := store.describe(ctx, asset); err != nil {
		t.Fatalf("describe: %v", err)
	}
	if len(idx.indexed) != 1 || idx.indexed[0] != asset.ID {
		t.Fatalf("描述成功后应建索引，实际 %+v", idx.indexed)
	}

	if err := store.Delete(ctx, asset); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if len(idx.removed) != 1 || idx.removed[0] != asset.ID {
		t.Fatalf("删图后应清向量，实际 %+v", idx.removed)
	}
}

// 生成图不再识图：prompt 直接当描述落库，并建向量索引。
func TestImageStoreUploadGeneratedUsesPrompt(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	idx := &fakeIndexer{}
	store.SetIndexer(idx)
	store.SetDescriber(&fakeDescriber{desc: "不该被识图"})

	asset, err := store.UploadGenerated(ctx, "u1", model.ImageVisibilityPrivate, fakePNG,
		"  一只坐着的橘猫，窗边逆光  ")
	if err != nil {
		t.Fatalf("upload generated: %v", err)
	}
	if asset.Source != model.ImageSourceGenerated {
		t.Errorf("source = %q, want generated", asset.Source)
	}
	got, err := store.Repo().GetByID(ctx, asset.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Description != "一只坐着的橘猫，窗边逆光" {
		t.Errorf("description = %q", got.Description)
	}
	if got.DescriptionAt == nil {
		t.Error("description_at should be set")
	}
	if len(idx.indexed) != 1 || idx.indexed[0] != asset.ID {
		t.Errorf("indexed = %+v", idx.indexed)
	}
}

// prompt 超过描述列宽时按字截断。
func TestImageStoreUploadGeneratedTruncatesPrompt(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	long := strings.Repeat("猫", model.ImageDescriptionMaxRunes+20)
	asset, err := store.UploadGenerated(ctx, "u1", model.ImageVisibilityPrivate, fakeJPEG, long)
	if err != nil {
		t.Fatalf("upload generated: %v", err)
	}
	got, err := store.Repo().GetByID(ctx, asset.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if n := len([]rune(got.Description)); n != model.ImageDescriptionMaxRunes {
		t.Errorf("description runes = %d, want %d", n, model.ImageDescriptionMaxRunes)
	}
}

// 同一份字节先作为聊天图上传（已有识图描述）：生成图去重命中它时保留原描述。
func TestImageStoreUploadGeneratedKeepsExistingDescription(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	chat, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload chat: %v", err)
	}
	if err := store.Repo().SetDescription(ctx, chat.ID, "聊天图的识图描述"); err != nil {
		t.Fatalf("seed description: %v", err)
	}

	asset, err := store.UploadGenerated(ctx, "u1", model.ImageVisibilityPrivate, fakePNG, "生成 prompt")
	if err != nil {
		t.Fatalf("upload generated: %v", err)
	}
	if asset.ID != chat.ID {
		t.Fatalf("expected dedup hit, got %s want %s", asset.ID, chat.ID)
	}
	got, err := store.Repo().GetByID(ctx, chat.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Source != model.ImageSourceChat {
		t.Errorf("source = %q, want chat", got.Source)
	}
	if got.Description != "聊天图的识图描述" {
		t.Errorf("description = %q, want 聊天图的识图描述", got.Description)
	}
}

// 描述链路（EnsureFileID → 视觉模型 → 回写）成功：描述与 description_at 都落库。
func TestImageStoreDescribeSuccess(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	store.uploader = fakeUploader{fileID: "fid-1"}
	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	// 上传后再接 describer：避免 Upload 起的异步 goroutine 与本次同步调用竞争
	store.SetDescriber(&fakeDescriber{desc: "一只坐着的橘猫"})

	if err := store.describe(ctx, asset); err != nil {
		t.Fatalf("describe: %v", err)
	}
	got, err := store.Repo().GetByID(ctx, asset.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Description != "一只坐着的橘猫" {
		t.Errorf("description = %q, want 一只坐着的橘猫", got.Description)
	}
	if got.DescriptionAt == nil {
		t.Error("description_at should be set on success")
	}
	if got.DeepSeekFileID != "fid-1" {
		t.Errorf("file_id should be backfilled, got %q", got.DeepSeekFileID)
	}
}

// 描述链路失败（上传/识图出错）：只标记 description_at（避免重试），描述留空。
func TestImageStoreDescribeFailureMarksAttempt(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	store.uploader = fakeUploader{err: errors.New("llm upload boom")}
	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	store.SetDescriber(&fakeDescriber{desc: "不该被写进去"})

	if err := store.describe(ctx, asset); err == nil {
		t.Fatal("describe should fail when file_id upload fails")
	}
	got, err := store.Repo().GetByID(ctx, asset.ID)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Description != "" {
		t.Errorf("description should stay empty, got %q", got.Description)
	}
	if got.DescriptionAt == nil {
		t.Error("description_at should be marked on failure to stop retries")
	}
}

// 去重命中但文件丢了（导库只搬了 DB、没搬 images）：重传同一份字节要把文件补回去，
// 否则 DataURI 永远报「图片文件已丢失」，重发多少次都一样。
func TestImageStoreUploadHealsMissingFile(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 32<<20)
	defer cleanup()
	ctx := context.Background()

	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(1, 1, color.RGBA{R: 200, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	data := buf.Bytes()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, data)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	path := store.FilePath(asset)
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove file: %v", err)
	}

	// 文件缺失时读不到（现状：内联会报「图片文件已丢失」）
	if _, err := store.DataURI(ctx, "u1", asset.ID); err == nil {
		t.Fatal("文件缺失时 DataURI 应报错")
	}

	again, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, data)
	if err != nil {
		t.Fatalf("re-upload: %v", err)
	}
	if again.ID != asset.ID {
		t.Fatalf("同内容应复用同一条记录，实际 %s != %s", again.ID, asset.ID)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("重传应把文件补回去: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("补回的文件内容应与上传字节一致")
	}
	if _, err := store.DataURI(ctx, "u1", asset.ID); err != nil {
		t.Fatalf("补回后应能内联: %v", err)
	}
}

// 内联：大图会被压到适合屏幕的尺寸并落盘缓存，第二次直接用缓存（不再压一遍）。
func TestImageStoreDataURIShrinksAndCaches(t *testing.T) {
	store, db, cleanup := setupImageStore(t, 32<<20)
	defer cleanup()
	ctx := context.Background()

	// 真图：3000×2000 的 JPEG（压缩后应显著变小）
	src := image.NewRGBA(image.Rect(0, 0, 3000, 2000))
	for y := 0; y < 2000; y += 7 {
		for x := 0; x < 3000; x += 7 {
			src.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	raw := buf.Bytes()

	a := &model.ImageAsset{
		ID: "big-img", UserID: "u1", Ext: "jpg", Mime: "image/jpeg",
		Bytes: int64(len(raw)), Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat,
	}
	if err := db.Create(a).Error; err != nil {
		t.Fatalf("create record: %v", err)
	}
	if err := os.MkdirAll(store.Dir(), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(store.FilePath(a), raw, 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	uri, err := store.DataURI(ctx, "u1", a.ID)
	if err != nil {
		t.Fatalf("DataURI: %v", err)
	}
	if !strings.HasPrefix(uri, "data:image/jpeg;base64,") {
		t.Fatalf("应以 JPEG data URI 返回，实际前缀 %q", uri[:min(32, len(uri))])
	}
	payload := strings.TrimPrefix(uri, "data:image/jpeg;base64,")
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	if int64(len(decoded)) >= int64(len(raw))/2 {
		t.Fatalf("应压到原图一半以下：%d -> %d", len(raw), len(decoded))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(decoded))
	if err != nil {
		t.Fatalf("decode shrunk: %v", err)
	}
	if cfg.Width > InlineMaxEdge && cfg.Height > InlineMaxEdge {
		t.Fatalf("最长边应 ≤%d，实际 %d×%d", InlineMaxEdge, cfg.Width, cfg.Height)
	}

	// 缓存：第二次不再重压（缓存文件 mtime 不变）
	cache, _, ok := store.inlineCache(a.ID)
	if !ok {
		t.Fatal("应落盘内联缓存")
	}
	before, err := os.Stat(cache)
	if err != nil {
		t.Fatalf("stat cache: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	again, err := store.DataURI(ctx, "u1", a.ID)
	if err != nil {
		t.Fatalf("DataURI 第二次: %v", err)
	}
	if again != uri {
		t.Fatal("缓存命中应返回同一份 URI")
	}
	after, err := os.Stat(cache)
	if err != nil {
		t.Fatalf("stat cache: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("第二次不应重新压缩写盘")
	}

	// 越权读取按「不存在」处理
	if _, err := store.DataURI(ctx, "u2", a.ID); err == nil {
		t.Fatal("越权读取应报错")
	}

	// 删除图片时缓存一并清掉
	if err := store.Delete(ctx, a); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("删除后内联缓存应被清掉，err=%v", err)
	}
}

// 灵阅读路：FitBytes 走 1600/q85 缓存；GIF/WebP 原样返回；DataURI 复用同一份。
func TestImageStoreFitBytes(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 8<<20)
	defer cleanup()
	ctx := context.Background()

	// 2000×100 的 PNG：应缩到最长边 1600，且无透明通道 → JPEG
	img := image.NewRGBA(image.Rect(0, 0, 2000, 100))
	// 先全部涂成不透明，否则未赋值的像素 alpha=0，会被判成带透明通道（输出 PNG）
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	for x := 0; x < 2000; x++ {
		img.Set(x, 50, color.RGBA{R: uint8(x), G: 100, B: 50, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, buf.Bytes())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	data, mime, err := store.FitBytes(ctx, "u1", asset.ID)
	if err != nil {
		t.Fatalf("fit: %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("不透照片应编码成 jpeg，实际 %s", mime)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != InlineMaxEdge {
		t.Fatalf("应缩到最长边 %d，实际 %+v err=%v", InlineMaxEdge, cfg, err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "inline", asset.ID+".jpg")); err != nil {
		t.Fatalf("压缩副本应落盘缓存: %v", err)
	}

	// 第二次命中缓存
	data2, mime2, err := store.FitBytes(ctx, "u1", asset.ID)
	if err != nil || mime2 != mime || !bytes.Equal(data, data2) {
		t.Fatalf("第二次应命中同一份缓存: mime=%s err=%v equal=%v", mime2, err, bytes.Equal(data, data2))
	}
	// 越权取不到
	if _, _, err := store.FitBytes(ctx, "u2", asset.ID); err == nil {
		t.Fatal("别人的图应取不到")
	}
	// DataURI 复用同一份压缩结果
	uri, err := store.DataURI(ctx, "u1", asset.ID)
	if err != nil || !strings.HasPrefix(uri, "data:image/jpeg;base64,") {
		t.Fatalf("DataURI 应复用压缩结果: %q err=%v", uri[:min(len(uri), 30)], err)
	}

	// GIF 原样返回（不重编码、不丢动画）
	gif := []byte("GIF89a" + strings.Repeat("\x00", 32))
	gifAsset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, gif)
	if err != nil {
		t.Fatalf("upload gif: %v", err)
	}
	gifData, gifMime, err := store.FitBytes(ctx, "u1", gifAsset.ID)
	if err != nil || gifMime != "image/gif" || !bytes.Equal(gifData, gif) {
		t.Fatalf("GIF 应原样返回: mime=%s equal=%v err=%v", gifMime, bytes.Equal(gifData, gif), err)
	}
}

// noisePNG 生成一张 w×h 的不透明 PNG（压缩尺寸断言用）。
func noisePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 255
	}
	for x := 0; x < w; x++ {
		img.Set(x, h/2, color.RGBA{R: uint8(x), G: 100, B: 50, A: 255})
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// 图片库缩略图：320/q80 缓存；横/竖图都以最长边为准；GIF 原样；越权取不到。
func TestImageStoreThumbBytes(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 8<<20)
	defer cleanup()
	ctx := context.Background()

	wide, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, noisePNG(t, 2000, 100))
	if err != nil {
		t.Fatalf("upload wide: %v", err)
	}
	data, mime, err := store.ThumbBytes(ctx, "u1", wide.ID)
	if err != nil {
		t.Fatalf("thumb: %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("缩略图应编码成 jpeg，实际 %s", mime)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != ThumbMaxEdge || cfg.Height != 16 {
		t.Fatalf("横图应缩到 %d×16，实际 %+v err=%v", ThumbMaxEdge, cfg, err)
	}
	if _, err := os.Stat(filepath.Join(store.Dir(), "thumbs", wide.ID+".jpg")); err != nil {
		t.Fatalf("缩略图应落盘缓存: %v", err)
	}
	// 第二次命中缓存
	data2, mime2, err := store.ThumbBytes(ctx, "u1", wide.ID)
	if err != nil || mime2 != mime || !bytes.Equal(data, data2) {
		t.Fatalf("第二次应命中同一份缓存: mime=%s err=%v equal=%v", mime2, err, bytes.Equal(data, data2))
	}
	// 越权取不到
	if _, _, err := store.ThumbBytes(ctx, "u2", wide.ID); err == nil {
		t.Fatal("别人的图应取不到")
	}

	// 竖图以高为准
	tall, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, noisePNG(t, 100, 2000))
	if err != nil {
		t.Fatalf("upload tall: %v", err)
	}
	tallData, _, err := store.ThumbBytes(ctx, "u1", tall.ID)
	if err != nil {
		t.Fatalf("thumb tall: %v", err)
	}
	cfg, _, err = image.DecodeConfig(bytes.NewReader(tallData))
	if err != nil || cfg.Height != ThumbMaxEdge || cfg.Width != 16 {
		t.Fatalf("竖图应缩到 16×%d，实际 %+v err=%v", ThumbMaxEdge, cfg, err)
	}

	// GIF 原样返回（不重编码、不丢动画）
	gif := []byte("GIF89a" + strings.Repeat("\x00", 32))
	gifAsset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, gif)
	if err != nil {
		t.Fatalf("upload gif: %v", err)
	}
	gifData, gifMime, err := store.ThumbBytes(ctx, "u1", gifAsset.ID)
	if err != nil || gifMime != "image/gif" || !bytes.Equal(gifData, gif) {
		t.Fatalf("GIF 应原样返回: mime=%s equal=%v err=%v", gifMime, bytes.Equal(gifData, gif), err)
	}
}

// 同一张图并发 ThumbBytes：只解码一次，所有调用方拿到同一份结果。
func TestImageStoreThumbSingleFlight(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakeJPEG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	fs := &fakeShrink{started: make(chan struct{}), release: make(chan struct{})}
	store.shrink = fs.shrink

	const n = 8
	results := make([][]byte, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], _, errs[i] = store.ThumbBytes(ctx, "u1", asset.ID)
		}(i)
	}

	select {
	case <-fs.started:
	case <-time.After(2 * time.Second):
		t.Fatal("thumb did not start")
	}
	time.Sleep(50 * time.Millisecond)
	close(fs.release)
	wg.Wait()

	fs.mu.Lock()
	calls := fs.calls
	fs.mu.Unlock()
	if calls != 1 {
		t.Errorf("并发 ThumbBytes 应只解码一次，实际 %d 次", calls)
	}
	for i := range results {
		if errs[i] != nil || !bytes.Equal(results[i], []byte("fit-bytes")) {
			t.Errorf("call %d: got (%q, %v)", i, results[i], errs[i])
		}
	}
	if _, _, ok := store.thumbCache(asset.ID); !ok {
		t.Error("缩略图应落盘缓存")
	}
}

// 删除图片时一起清掉 inline/thumb 缓存，避免磁盘残留。
func TestImageStoreDeleteRemovesDerivedCaches(t *testing.T) {
	store, db, cleanup := setupImageStore(t, 8<<20)
	defer cleanup()
	ctx := context.Background()
	store.shrink = (&fakeShrink{}).shrink

	a := &model.ImageAsset{
		ID: "delete-cache", UserID: "u1", Ext: "jpg", Mime: "image/jpeg",
		Bytes: int64(len(fakeJPEG)), Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat,
	}
	if err := db.Create(a).Error; err != nil {
		t.Fatalf("create record: %v", err)
	}
	if err := os.WriteFile(store.FilePath(a), fakeJPEG, 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if _, _, err := store.FitBytes(ctx, "u1", a.ID); err != nil {
		t.Fatalf("fit: %v", err)
	}
	if _, _, ok := store.inlineCache(a.ID); !ok {
		t.Fatal("fit 后应有 inline 缓存")
	}
	if _, _, err := store.ThumbBytes(ctx, "u1", a.ID); err != nil {
		t.Fatalf("thumb: %v", err)
	}
	if _, _, ok := store.thumbCache(a.ID); !ok {
		t.Fatal("thumb 后应有缩略图缓存")
	}
	if err := store.Delete(ctx, a); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, _, ok := store.inlineCache(a.ID); ok {
		t.Fatal("删除后 inline 缓存应消失")
	}
	if _, _, ok := store.thumbCache(a.ID); ok {
		t.Fatal("删除后缩略图缓存应消失")
	}
}

// fakeShrink — 可控的缩放实现：单飞/并发上限测试用（不真的解码）。
// started/release 非 nil 时阻塞第一次调用；sleep > 0 时统计同时进行的最大调用数。
type fakeShrink struct {
	started chan struct{}
	release chan struct{}
	sleep   time.Duration

	mu    sync.Mutex
	calls int

	active    int32
	maxActive int32
}

func (f *fakeShrink) shrink(data []byte, maxEdge, quality int) ([]byte, string, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.mu.Unlock()
	if n == 1 && f.started != nil {
		close(f.started)
		<-f.release
	}
	if f.sleep > 0 {
		cur := atomic.AddInt32(&f.active, 1)
		for {
			m := atomic.LoadInt32(&f.maxActive)
			if cur <= m || atomic.CompareAndSwapInt32(&f.maxActive, m, cur) {
				break
			}
		}
		time.Sleep(f.sleep)
		atomic.AddInt32(&f.active, -1)
	}
	return []byte("fit-bytes"), "image/jpeg", nil
}

// 同一张图并发 FitBytes：只解码一次，所有调用方拿到同一份结果（页面首屏与后台预热共用）。
func TestImageStoreFitSingleFlight(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakeJPEG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	fs := &fakeShrink{started: make(chan struct{}), release: make(chan struct{})}
	store.shrink = fs.shrink

	const n = 8
	results := make([][]byte, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], _, errs[i] = store.FitBytes(ctx, "u1", asset.ID)
		}(i)
	}

	select {
	case <-fs.started:
	case <-time.After(2 * time.Second):
		t.Fatal("fit did not start")
	}
	// 给其余调用方一点时间登记成等待者（同 EnsureFileID 单飞测试）。
	time.Sleep(50 * time.Millisecond)
	close(fs.release)
	wg.Wait()

	fs.mu.Lock()
	calls := fs.calls
	fs.mu.Unlock()
	if calls != 1 {
		t.Errorf("并发 FitBytes 应只解码一次，实际 %d 次", calls)
	}
	for i := range results {
		if errs[i] != nil || !bytes.Equal(results[i], []byte("fit-bytes")) {
			t.Errorf("call %d: got (%q, %v)", i, results[i], errs[i])
		}
	}
	if _, _, ok := store.inlineCache(asset.ID); !ok {
		t.Error("解码结果应落盘缓存")
	}
}

// 多张图并发 fit：全局解码并发不超过 imageFitConcurrency（2 vCPU 上 2 个就够）。
func TestImageStoreFitConcurrencyCap(t *testing.T) {
	store, db, cleanup := setupImageStore(t, 8<<20)
	defer cleanup()
	ctx := context.Background()

	fs := &fakeShrink{sleep: 30 * time.Millisecond}
	store.shrink = fs.shrink

	const n = 6
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		a := &model.ImageAsset{
			ID: fmt.Sprintf("fit-cap-%d", i), UserID: "u1", Ext: "jpg", Mime: "image/jpeg",
			Bytes: int64(len(fakeJPEG)), Visibility: model.ImageVisibilityPrivate, Source: model.ImageSourceChat,
		}
		if err := db.Create(a).Error; err != nil {
			t.Fatalf("create record: %v", err)
		}
		if err := os.MkdirAll(store.Dir(), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(store.FilePath(a), fakeJPEG, 0o644); err != nil {
			t.Fatalf("write file: %v", err)
		}
		ids[i] = a.ID
	}

	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			if _, _, err := store.FitBytes(ctx, "u1", id); err != nil {
				t.Errorf("fit %s: %v", id, err)
			}
		}(id)
	}
	wg.Wait()

	if got := atomic.LoadInt32(&fs.maxActive); got > imageFitConcurrency {
		t.Fatalf("fit 解码并发应 ≤%d，实际 %d", imageFitConcurrency, got)
	}
}

// 解码 panic 不能让 inflight 永久悬挂：第一次返回错误，第二次能重新解码成功。
func TestImageStoreFitPanicRecoversInflight(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakeJPEG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	calls := 0
	store.shrink = func(data []byte, maxEdge, quality int) ([]byte, string, error) {
		calls++
		if calls == 1 {
			panic("boom")
		}
		return []byte("fit-bytes"), "image/jpeg", nil
	}

	if _, _, err := store.FitBytes(ctx, "u1", asset.ID); err == nil {
		t.Fatal("解码 panic 应转成错误返回")
	}
	data, mime, err := store.FitBytes(ctx, "u1", asset.ID)
	if err != nil || mime != "image/jpeg" || !bytes.Equal(data, []byte("fit-bytes")) {
		t.Fatalf("panic 后应能重新解码: mime=%s err=%v", mime, err)
	}
	store.fitMu.Lock()
	n := len(store.fitInflight)
	store.fitMu.Unlock()
	if n != 0 {
		t.Fatalf("inflight 应清空，实际 %d", n)
	}
}

// 上传成功后预热 worker 会补出 fit 缓存，打开灵阅/分享时直接命中。
func TestImageStoreUploadWarmsFitCache(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 1<<20)
	defer cleanup()
	ctx := context.Background()

	fs := &fakeShrink{}
	store.shrink = fs.shrink
	store.StartFitWarm()

	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, fakePNG)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, _, ok := store.inlineCache(asset.ID); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("上传后应在后台预热出 fit 缓存")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// 真实解码（不注入 fake shrink）：上传大图后预热出可用的 1600 缓存，二次读取不再重写。
func TestImageStoreUploadWarmsRealFitCache(t *testing.T) {
	store, _, cleanup := setupImageStore(t, 32<<20)
	defer cleanup()
	ctx := context.Background()
	store.StartFitWarm()

	// 3000×2000 真 JPEG：必须走完整解码 + CatmullRom + 重编码，不能 passthrough
	src := image.NewRGBA(image.Rect(0, 0, 3000, 2000))
	for y := 0; y < 2000; y += 7 {
		for x := 0; x < 3000; x += 7 {
			src.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 90, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatalf("encode: %v", err)
	}
	asset, err := store.Upload(ctx, "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, buf.Bytes())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	var cachePath string
	for {
		if p, _, ok := store.inlineCache(asset.ID); ok {
			cachePath = p
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("上传后应预热出 fit 缓存")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cached, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(cached))
	if err != nil {
		t.Fatalf("decode cached: %v", err)
	}
	if cfg.Width != InlineMaxEdge || cfg.Height > InlineMaxEdge {
		t.Fatalf("缓存最长边应 ≤%d，实际 %d×%d", InlineMaxEdge, cfg.Width, cfg.Height)
	}

	before, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("stat cache: %v", err)
	}
	time.Sleep(10 * time.Millisecond)
	data, mime, err := store.FitBytes(ctx, "u1", asset.ID)
	if err != nil || mime != "image/jpeg" || !bytes.Equal(data, cached) {
		t.Fatalf("二次读取应命中缓存: mime=%s equal=%v err=%v", mime, bytes.Equal(data, cached), err)
	}
	after, err := os.Stat(cachePath)
	if err != nil {
		t.Fatalf("stat cache: %v", err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("命中缓存不应重新解码写盘")
	}
}
