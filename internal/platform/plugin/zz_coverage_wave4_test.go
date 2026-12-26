package plugin

import (
	"context"
	"database/sql"
	"testing"

	pkgplugin "github.com/goatkit/goatflow/pkg/plugin"
)

type wave4FakeStore struct{ calls int }

func (f *wave4FakeStore) ListArticleAttachments(ctx context.Context, db *sql.DB, articleID int64) ([]pkgplugin.ArticleAttachment, error) {
	f.calls++
	return []pkgplugin.ArticleAttachment{{ArticleID: articleID, Filename: "a.txt"}}, nil
}
func (f *wave4FakeStore) ReadArticleAttachment(ctx context.Context, db *sql.DB, articleID, fileID int64) (pkgplugin.ArticleAttachment, []byte, error) {
	f.calls++
	return pkgplugin.ArticleAttachment{ID: fileID, ArticleID: articleID}, []byte("data"), nil
}
func (f *wave4FakeStore) WriteArticleAttachment(ctx context.Context, db *sql.DB, articleID, createdBy int64, filename, contentType string, content []byte) (int64, error) {
	f.calls++
	return 99, nil
}
func (f *wave4FakeStore) DeleteArticleAttachment(ctx context.Context, db *sql.DB, articleID, fileID int64) error {
	f.calls++
	return nil
}

func TestWave4ArticleAttachmentNoDB(t *testing.T) {
	h := NewProdHostAPI()
	if _, err := h.CreateArticleAttachment(context.Background(), 1, 1, "a.txt", "text/plain", []byte("x")); err == nil {
		t.Error("expected no-DB error on create")
	}
	if _, err := h.ListArticleAttachments(context.Background(), 1); err == nil {
		t.Error("expected no-DB error on list")
	}
	if _, _, err := h.ReadArticleAttachment(context.Background(), 1, 1); err == nil {
		t.Error("expected no-DB error on read")
	}
	if err := h.DeleteArticleAttachment(context.Background(), 1, 1); err == nil {
		t.Error("expected no-DB error on delete")
	}
	if got := articleAttachmentSizeLimit(); got <= 0 {
		t.Errorf("size limit = %d", got)
	}
	// Option wires the store into the host.
	fake := &wave4FakeStore{}
	h2 := NewProdHostAPI(WithArticleAttachmentStore(fake))
	if h2.attachments == nil {
		t.Error("store not wired")
	}
	_ = fake
}
