package tool

import (
	"context"
	"fmt"
	"sync"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

// fakeRawStore — 内存版 RawContentStore/RawContentReader，供 wrapper/projector/raw_content.read 测试共用。
type fakeRawStore struct {
	mu        sync.Mutex
	rows      map[string]*model.RawContent
	seq       int
	failStore error
	failGet   error
	storeCall int
}

func newFakeRawStore() *fakeRawStore {
	return &fakeRawStore{rows: make(map[string]*model.RawContent)}
}

func (f *fakeRawStore) Store(_ context.Context, userID, mimeType, content, refType, refID string, untrusted bool) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.storeCall++
	if f.failStore != nil {
		return "", f.failStore
	}
	f.seq++
	id := fmt.Sprintf("raw-%d", f.seq)
	f.rows[id] = &model.RawContent{
		ID:        id,
		UserID:    userID,
		MimeType:  mimeType,
		Content:   content,
		SizeBytes: int64(len(content)),
		RefType:   refType,
		RefID:     refID,
		Untrusted: untrusted,
	}
	return id, nil
}

func (f *fakeRawStore) Get(_ context.Context, rawID, userID string) (*model.RawContent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failGet != nil {
		return nil, f.failGet
	}
	row, ok := f.rows[rawID]
	if !ok || row.UserID != userID || row.DeletedAt.Valid {
		return nil, gorm.ErrRecordNotFound
	}
	cp := *row
	return &cp, nil
}
