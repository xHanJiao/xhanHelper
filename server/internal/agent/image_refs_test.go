package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type replayUploader struct {
	mu          sync.Mutex
	calls       int
	inflight    int
	maxInflight int
	delay       time.Duration
}

func (u *replayUploader) Upload(ctx context.Context, filename string, data []byte) (string, error) {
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

func (u *replayUploader) stats() (calls, maxInflight int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls, u.maxInflight
}

func setupReplayStore(t *testing.T, uploader service.FileUploader) *service.ImageStore {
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

func uploadReplayImage(t *testing.T, store *service.ImageStore, user, name string) *model.ImageAsset {
	t.Helper()
	data := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte(name), 8)...)
	a, err := store.Upload(context.Background(), user, model.ImageSourceChat, model.ImageVisibilityPrivate, data)
	if err != nil {
		t.Fatalf("upload %s: %v", name, err)
	}
	return a
}

func TestAttachReplayImagesParallelKeepsOrderAndSkipsFailures(t *testing.T) {
	up := &replayUploader{}
	store := setupReplayStore(t, up)
	a1 := uploadReplayImage(t, store, "u1", "a1")
	a2 := uploadReplayImage(t, store, "u1", "a2")
	a3 := uploadReplayImage(t, store, "u1", "a3")
	foreign := uploadReplayImage(t, store, "u2", "foreign")

	if err := os.Remove(store.FilePath(a2)); err != nil {
		t.Fatalf("remove a2 file: %v", err)
	}

	msgs := []llm.Message{
		{Role: "user", ImageIDs: []string{a1.ID, a2.ID, foreign.ID}},
		{Role: "assistant"},
		{Role: "user", ImageIDs: []string{a1.ID, a3.ID}},
	}
	AttachReplayImages(context.Background(), store, msgs, "u1", 2)

	want0 := []string{"file-" + a1.ID + "." + a1.Ext}
	if len(msgs[0].Images) != len(want0) || msgs[0].Images[0].FileID != want0[0] {
		t.Errorf("msg0 images = %+v, want %v", msgs[0].Images, want0)
	}
	want2 := []string{
		"file-" + a1.ID + "." + a1.Ext,
		"file-" + a3.ID + "." + a3.Ext,
	}
	if len(msgs[2].Images) != len(want2) {
		t.Fatalf("msg2 images = %+v, want %v", msgs[2].Images, want2)
	}
	for i := range want2 {
		if msgs[2].Images[i].FileID != want2[i] {
			t.Errorf("msg2 images = %+v, want %v", msgs[2].Images, want2)
		}
	}
	if len(msgs[1].Images) != 0 {
		t.Errorf("assistant message should have no images, got %+v", msgs[1].Images)
	}

	calls, _ := up.stats()
	if calls != 2 {
		t.Errorf("upload calls = %d, want 2 (dedupe + skip unreadable/foreign)", calls)
	}
}

func TestAttachReplayImagesConcurrencyBound(t *testing.T) {
	up := &replayUploader{delay: 20 * time.Millisecond}
	store := setupReplayStore(t, up)
	ids := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		ids = append(ids, uploadReplayImage(t, store, "u1", string(rune('a'+i))).ID)
	}
	msgs := []llm.Message{{Role: "user", ImageIDs: ids}}

	AttachReplayImages(context.Background(), store, msgs, "u1", 1)
	if len(msgs[0].Images) != len(ids) {
		t.Fatalf("attached %d images, want %d", len(msgs[0].Images), len(ids))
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
