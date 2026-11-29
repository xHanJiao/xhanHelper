package controller

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// fakeAttachmentUploader 记录 Files API 调用次数与峰值并发；返回的 file_id 带上文件名，
// 方便断言保序（filename 是 "<image id>.<ext>"）。
type fakeAttachmentUploader struct {
	mu          sync.Mutex
	calls       int
	inflight    int
	maxInflight int
	delay       time.Duration
}

func (u *fakeAttachmentUploader) Upload(ctx context.Context, filename string, data []byte) (string, error) {
	u.mu.Lock()
	u.calls++
	u.inflight++
	if u.inflight > u.maxInflight {
		u.maxInflight = u.inflight
	}
	u.mu.Unlock()

	if u.delay > 0 {
		time.Sleep(u.delay)
	}

	u.mu.Lock()
	u.inflight--
	u.mu.Unlock()
	return "file-" + filename, nil
}

func (u *fakeAttachmentUploader) stats() (calls, maxInflight int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls, u.maxInflight
}

func setupAttachmentStore(t *testing.T, uploader service.FileUploader) *service.ImageStore {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "t.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return service.NewImageStore(t.TempDir(), 1<<20, service.NewImageAssetRepo(db), uploader)
}

func uploadAttachment(t *testing.T, store *service.ImageStore, name string) *model.ImageAsset {
	t.Helper()
	data := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte(name), 8)...)
	a, err := store.Upload(context.Background(), "u1", model.ImageSourceChat, model.ImageVisibilityPrivate, data)
	if err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	return a
}

func newAttachmentContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/chat", nil)
	return c, w
}

// 有界并行 + 保序 + 单张失败跳过 + 重复 id 只解析一次。
func TestResolveAttachmentsParallelKeepsOrderAndSkipsFailures(t *testing.T) {
	up := &fakeAttachmentUploader{}
	store := setupAttachmentStore(t, up)
	a1 := uploadAttachment(t, store, "a1")
	a2 := uploadAttachment(t, store, "a2")
	a3 := uploadAttachment(t, store, "a3")
	a4 := uploadAttachment(t, store, "a4")

	if err := os.Remove(store.FilePath(a3)); err != nil {
		t.Fatalf("remove a3 file: %v", err)
	}

	ids := []string{a2.ID, a1.ID, a3.ID, a2.ID, a4.ID}
	c, w := newAttachmentContext()
	refs, ordered, ok := resolveAttachments(c, store, "u1", ids)
	if !ok {
		t.Fatalf("resolve failed: status=%d body=%s", w.Code, w.Body.String())
	}

	wantIDs := []string{a2.ID, a1.ID, a2.ID, a4.ID}
	if len(ordered) != len(wantIDs) {
		t.Fatalf("ordered = %v, want %v", ordered, wantIDs)
	}
	for i := range wantIDs {
		if ordered[i] != wantIDs[i] {
			t.Fatalf("ordered = %v, want %v", ordered, wantIDs)
		}
		wantFileID := "file-" + wantIDs[i] + "." + storeExt(t, store, wantIDs[i])
		if refs[i].FileID != wantFileID {
			t.Errorf("refs[%d] = %q, want %q", i, refs[i].FileID, wantFileID)
		}
	}

	calls, _ := up.stats()
	if calls != 3 {
		t.Errorf("upload calls = %d, want 3 (a3 fails before upload)", calls)
	}
}

func storeExt(t *testing.T, store *service.ImageStore, id string) string {
	t.Helper()
	a, err := store.Repo().GetByID(context.Background(), id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return a.Ext
}

// 有任一无权/不存在的 id 时先整体 400，不能先把前面的图传上去再失败。
func TestResolveAttachmentsValidatesAllBeforeUploading(t *testing.T) {
	up := &fakeAttachmentUploader{}
	store := setupAttachmentStore(t, up)
	a := uploadAttachment(t, store, "a")

	c, w := newAttachmentContext()
	refs, ordered, ok := resolveAttachments(c, store, "u1", []string{a.ID, "missing"})
	if ok || refs != nil || ordered != nil {
		t.Fatalf("expected failure, got refs=%v ordered=%v", refs, ordered)
	}
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body=%s", w.Code, w.Body.String())
	}
	if calls, _ := up.stats(); calls != 0 {
		t.Errorf("no image should be uploaded before ownership check, got %d calls", calls)
	}
}

// 并发上限必须压住，且确实并行（不是串行）。
func TestResolveAttachmentsConcurrencyBound(t *testing.T) {
	up := &fakeAttachmentUploader{delay: 20 * time.Millisecond}
	store := setupAttachmentStore(t, up)
	ids := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		ids = append(ids, uploadAttachment(t, store, string(rune('a'+i))).ID)
	}

	c, w := newAttachmentContext()
	refs, ordered, ok := resolveAttachments(c, store, "u1", ids)
	if !ok {
		t.Fatalf("resolve failed: status=%d body=%s", w.Code, w.Body.String())
	}
	if len(refs) != len(ids) || len(ordered) != len(ids) {
		t.Fatalf("got %d refs / %d ordered, want %d", len(refs), len(ordered), len(ids))
	}
	calls, maxInflight := up.stats()
	if calls != len(ids) {
		t.Errorf("upload calls = %d, want %d", calls, len(ids))
	}
	if maxInflight > service.ImageFileIDConcurrency {
		t.Errorf("max inflight = %d, want <= %d", maxInflight, service.ImageFileIDConcurrency)
	}
	if maxInflight < 2 {
		t.Errorf("expected parallel uploads, max inflight = %d", maxInflight)
	}
}
