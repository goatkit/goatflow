package storage

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/platform/database"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	if os.Getenv("GOATFLOW_TEST_DB_READY") != "1" {
		t.Skip("needs the test database (GOATFLOW_TEST_DB_READY=1)")
	}
	if err := database.InitTestDB(); err != nil {
		t.Fatalf("init test db: %v", err)
	}
	db, err := database.GetDB()
	if err != nil || db == nil {
		t.Fatalf("get test db: %v", err)
	}
	return db
}

// createArticle inserts a ticket and an article created at created; when
// contentPath is non-empty an article_data_mime row carries it.
func createArticle(t *testing.T, db *sql.DB, created time.Time, contentPath string) int64 {
	t.Helper()
	now := time.Now()
	tn := fmt.Sprintf("st%d", now.UnixNano())
	ticketID, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO ticket (tn, title, queue_id, ticket_lock_id, user_id, responsible_user_id,
			ticket_priority_id, ticket_state_id, timeout, until_time, escalation_time,
			escalation_update_time, escalation_response_time, escalation_solution_time,
			archive_flag, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 1, 1, 1, 1, 3, 1, 0, 0, 0, 0, 0, 0, 0, ?, 1, ?, 1) RETURNING id`), tn, "storage test", now, now)
	if err != nil {
		t.Fatalf("insert ticket: %v", err)
	}
	articleID, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO article (ticket_id, article_sender_type_id, communication_channel_id,
			is_visible_for_customer, create_time, create_by, change_time, change_by)
		VALUES (?, 1, 1, 1, ?, 1, ?, 1) RETURNING id`), ticketID, created, now)
	if err != nil {
		t.Fatalf("insert article: %v", err)
	}
	if contentPath != "" {
		if _, err := db.Exec(database.ConvertPlaceholders(`
			INSERT INTO article_data_mime (article_id, a_subject, a_body, a_content_type, incoming_time,
				content_path, create_time, create_by, change_time, change_by)
			VALUES (?, 'subject', 'body', 'text/plain', 0, ?, ?, 1, ?, 1)`), articleID, contentPath, created, now); err != nil {
			t.Fatalf("insert article_data_mime: %v", err)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{
			"DELETE FROM article_data_mime_attachment WHERE article_id = ?",
			"DELETE FROM article_data_mime_plain WHERE article_id = ?",
			"DELETE FROM article_data_mime WHERE article_id = ?",
			"DELETE FROM article WHERE id = ?",
		} {
			_, _ = db.Exec(database.ConvertPlaceholders(q), articleID)
		}
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM ticket WHERE id = ?"), ticketID)
	})
	return articleID
}

func stores(t *testing.T, db *sql.DB) map[string]ArticleStore {
	return map[string]ArticleStore{
		BackendDB: NewDatabaseStore(db),
		BackendFS: NewFilesystemStore(t.TempDir(), db),
	}
}

func TestAttachmentLifecycle(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	for name, store := range stores(t, db) {
		t.Run(name, func(t *testing.T) {
			articleID := createArticle(t, db, time.Date(2024, 2, 29, 23, 30, 0, 0, time.UTC), "")

			pdf := []byte("%PDF-1.4 report\x00\xff")
			first, err := store.WriteAttachment(ctx, articleID, NewAttachment{
				Filename: "report.pdf", ContentType: "application/pdf", Disposition: "attachment; filename=report.pdf",
				Content: pdf, CreateBy: 1,
			})
			if err != nil {
				t.Fatalf("write first: %v", err)
			}
			png := []byte("\x89PNG second")
			second, err := store.WriteAttachment(ctx, articleID, NewAttachment{
				Filename: "report.pdf", ContentType: "image/png", ContentID: "img1@x", Content: png,
			})
			if err != nil {
				t.Fatalf("write second: %v", err)
			}
			if first.Filename != "report.pdf" || second.Filename != "report-1.pdf" {
				t.Fatalf("filenames = %q, %q; want report.pdf, report-1.pdf", first.Filename, second.Filename)
			}
			if second.ContentID != "<img1@x>" || second.Disposition != "inline" || first.Disposition != "attachment" {
				t.Fatalf("normalisation: second cid=%q disp=%q, first disp=%q", second.ContentID, second.Disposition, first.Disposition)
			}

			list, err := store.ListAttachments(ctx, articleID)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(list) != 2 {
				t.Fatalf("list has %d entries, want 2: %+v", len(list), list)
			}
			byName := map[string]Attachment{}
			for _, a := range list {
				byName[a.Filename] = a
			}
			if a := byName["report.pdf"]; a.Size != int64(len(pdf)) || a.ContentType != "application/pdf" {
				t.Fatalf("report.pdf listed as %+v", a)
			}
			if a := byName["report-1.pdf"]; a.Size != int64(len(png)) || a.ContentID != "<img1@x>" || a.Disposition != "inline" {
				t.Fatalf("report-1.pdf listed as %+v", a)
			}

			got, content, err := store.GetAttachment(ctx, articleID, byName["report-1.pdf"].FileID)
			if err != nil {
				t.Fatalf("get: %v", err)
			}
			if !bytes.Equal(content, png) || got.ContentType != "image/png" {
				t.Fatalf("get returned %+v %q", got, content)
			}

			if err := store.DeleteAttachment(ctx, articleID, byName["report.pdf"].FileID); err != nil {
				t.Fatalf("delete: %v", err)
			}
			list, err = store.ListAttachments(ctx, articleID)
			if err != nil || len(list) != 1 || list[0].Filename != "report-1.pdf" {
				t.Fatalf("after delete: %+v, %v", list, err)
			}
			if _, _, err := store.GetAttachment(ctx, articleID, 999999); !errors.Is(err, ErrNotFound) {
				t.Fatalf("get unknown: %v, want ErrNotFound", err)
			}
			if err := store.DeleteAttachment(ctx, articleID, 999999); !errors.Is(err, ErrNotFound) {
				t.Fatalf("delete unknown: %v, want ErrNotFound", err)
			}

			if _, err := store.ReadPlain(ctx, articleID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("read missing plain: %v", err)
			}
			if err := store.WritePlain(ctx, articleID, []byte("From: a\r\n\r\nold"), 1); err != nil {
				t.Fatalf("write plain: %v", err)
			}
			if err := store.WritePlain(ctx, articleID, []byte("From: a\r\n\r\nnew"), 1); err != nil {
				t.Fatalf("rewrite plain: %v", err)
			}
			if raw, err := store.ReadPlain(ctx, articleID); err != nil || string(raw) != "From: a\r\n\r\nnew" {
				t.Fatalf("read plain = %q, %v", raw, err)
			}
			if list, _ := store.ListAttachments(ctx, articleID); len(list) != 1 {
				t.Fatalf("plain email listed as attachment: %+v", list)
			}

			if err := store.DeleteArticle(ctx, articleID); err != nil {
				t.Fatalf("delete article: %v", err)
			}
			if list, err := store.ListAttachments(ctx, articleID); err != nil || len(list) != 0 {
				t.Fatalf("after delete article: %+v, %v", list, err)
			}
			if _, err := store.ReadPlain(ctx, articleID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("plain after delete article: %v", err)
			}
		})
	}
}

func TestWriteAttachmentWithTxRollsBack(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	articleID := createArticle(t, db, time.Now(), "")

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewDatabaseStore(db).WithTx(tx).WriteAttachment(ctx, articleID, NewAttachment{Filename: "a.txt", Content: []byte("a")}); err != nil {
		t.Fatalf("write in tx: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if list, err := NewDatabaseStore(db).ListAttachments(ctx, articleID); err != nil || len(list) != 0 {
		t.Fatalf("rolled back write visible: %+v, %v", list, err)
	}
}

func TestFilesystemLayout(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	root := t.TempDir()
	store := NewFilesystemStore(root, db)

	t.Run("content_path from article_data_mime", func(t *testing.T) {
		articleID := createArticle(t, db, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), "2019/12/31")
		if _, err := store.WriteAttachment(ctx, articleID, NewAttachment{
			Filename: "../../etc/passwd", ContentType: "text/plain", ContentID: "<c1>", ContentAlternative: "1",
			Disposition: "attachment", Content: []byte("x"),
		}); err != nil {
			t.Fatalf("write: %v", err)
		}
		dir := filepath.Join(root, "2019", "12", "31", fmt.Sprint(articleID))
		want := map[string]string{
			"__.._etc_passwd":                     "x",
			"__.._etc_passwd.content_type":        "text/plain",
			"__.._etc_passwd.content_id":          "<c1>",
			"__.._etc_passwd.content_alternative": "1",
			"__.._etc_passwd.disposition":         "attachment",
		}
		assertDir(t, dir, want)
	})

	t.Run("content_path from article create_time", func(t *testing.T) {
		articleID := createArticle(t, db, time.Date(2023, 7, 4, 12, 0, 0, 0, time.UTC), "")
		if err := store.WritePlain(ctx, articleID, []byte("raw"), 1); err != nil {
			t.Fatalf("write plain: %v", err)
		}
		assertDir(t, filepath.Join(root, "2023", "07", "04", fmt.Sprint(articleID)), map[string]string{"plain.txt": "raw"})
	})

	t.Run("unsafe content_path rejected", func(t *testing.T) {
		articleID := createArticle(t, db, time.Now(), "../../outside")
		if _, err := store.WriteAttachment(ctx, articleID, NewAttachment{Filename: "a", Content: []byte("a")}); err == nil {
			t.Fatal("write with content_path ../../outside succeeded")
		}
	})

	t.Run("unknown article", func(t *testing.T) {
		if _, err := store.WriteAttachment(ctx, 987654321, NewAttachment{Filename: "a", Content: []byte("a")}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("write for unknown article: %v, want ErrNotFound", err)
		}
	})
}

func assertDir(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	got := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		got[e.Name()] = string(b)
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("files in %s:\n got  %v\n want %v", dir, got, want)
	}
}

// TestReadOTRSTree reads a directory laid out by OTRS/Znuny ArticleStorageFS.
func TestReadOTRSTree(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	root := t.TempDir()
	articleID := createArticle(t, db, time.Date(2014, 3, 6, 0, 0, 0, 0, time.UTC), "2014/03/05")

	dir := filepath.Join(root, "2014", "03", "05", fmt.Sprint(articleID))
	files := map[string]string{
		"file-2":                           "<html>body</html>",
		"file-2.content_type":              "text/html; charset=\"utf-8\"",
		"Report.pdf":                       "%PDF",
		"Report.pdf.content_type":          "application/pdf",
		"Report.pdf.disposition":           "attachment",
		"image001.png":                     "PNG",
		"image001.png.content_type":        "image/png",
		"image001.png.content_id":          "<image001.png@01D>",
		"image001.png.content_alternative": "",
		"legacy.txt":                       "text/plain\nold style\ncontent",
		"plain.txt":                        "From: x\n\nraw",
		".hidden":                          "skip",
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	store := NewFilesystemStore(root, db)
	list, err := store.ListAttachments(ctx, articleID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	want := []Attachment{
		{ArticleID: articleID, FileID: 1, Filename: "Report.pdf", ContentType: "application/pdf", Disposition: "attachment", Size: 4},
		{ArticleID: articleID, FileID: 2, Filename: "file-2", ContentType: "text/html; charset=\"utf-8\"", Disposition: "inline", Size: 17},
		{ArticleID: articleID, FileID: 3, Filename: "image001.png", ContentType: "image/png", ContentID: "<image001.png@01D>", Disposition: "inline", Size: 3},
		{ArticleID: articleID, FileID: 4, Filename: "legacy.txt", ContentType: "text/plain", Disposition: "attachment", Size: int64(len("old style\ncontent"))},
	}
	for i := range list {
		if list[i].CreateTime.IsZero() {
			t.Fatalf("entry %d has no CreateTime (file mtime)", i)
		}
		list[i].CreateTime = time.Time{}
	}
	if fmt.Sprintf("%+v", list) != fmt.Sprintf("%+v", want) {
		t.Fatalf("index:\n got  %+v\n want %+v", list, want)
	}

	if _, content, err := store.GetAttachment(ctx, articleID, 4); err != nil || string(content) != "old style\ncontent" {
		t.Fatalf("old-style content = %q, %v", content, err)
	}
	if _, content, err := store.GetAttachment(ctx, articleID, 1); err != nil || string(content) != "%PDF" {
		t.Fatalf("Report.pdf content = %q, %v", content, err)
	}
	if raw, err := store.ReadPlain(ctx, articleID); err != nil || string(raw) != "From: x\n\nraw" {
		t.Fatalf("plain = %q, %v", raw, err)
	}

	// A new attachment named like an existing one gets the OTRS "-N" suffix.
	a, err := store.WriteAttachment(ctx, articleID, NewAttachment{Filename: "Report.pdf", ContentType: "application/pdf", Content: []byte("v2")})
	if err != nil || a.Filename != "Report-1.pdf" || a.FileID != 1 { // "Report-1.pdf" sorts before "Report.pdf"
		t.Fatalf("write duplicate name = %+v, %v", a, err)
	}
}

func TestCleanFilename(t *testing.T) {
	long := string(bytes.Repeat([]byte("é"), 200)) + ".pdf"
	cases := map[string]string{
		"report.pdf":    "report.pdf",
		"a/b\\c.txt":    "a_b_c.txt",
		"../x":          "__x",
		".htaccess":     "_htaccess",
		"":              "file",
		"tab\there":     "tab_here",
		"plain.txt":     "plain.txt_",
		"x.content_id":  "x.content_id_",
		"x.disposition": "x.disposition_",
	}
	for in, want := range cases {
		if got := cleanFilename(in); got != want {
			t.Errorf("cleanFilename(%q) = %q, want %q", in, got, want)
		}
	}
	got := cleanFilename(long)
	if len(got) > maxFilenameBytes || filepath.Ext(got) != ".pdf" || !utf8Valid(got) {
		t.Errorf("long name cleaned to %d bytes %q", len(got), got)
	}
}

func utf8Valid(s string) bool {
	return bytes.Equal([]byte(string([]rune(s))), []byte(s))
}
