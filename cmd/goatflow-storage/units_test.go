package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/goatkit/goatflow/internal/storage"
)

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{999, "999 B"},
		{1024, "1.0 KB"},
		{1536, "1.5 KB"},
		{1024 * 1024, "1.0 MB"},
		{5 * 1024 * 1024 * 1024, "5.0 GB"},
		{3 * 1024 * 1024 * 1024 * 1024, "3.0 TB"},
	}
	for _, tc := range cases {
		if got := formatBytes(tc.n); got != tc.want {
			t.Errorf("formatBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestParseDate(t *testing.T) {
	if got, err := parseDate(""); err != nil || !got.IsZero() {
		t.Errorf("empty date = %v, %v", got, err)
	}
	got, err := parseDate("2025-11-30")
	if err != nil || got.Format("2006-01-02") != "2025-11-30" {
		t.Errorf("plain date = %v, %v", got, err)
	}
	got, err = parseDate("2025-11-30T10:00:00Z")
	if err != nil || !got.Equal(time.Date(2025, 11, 30, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("RFC 3339 date = %v, %v", got, err)
	}
	if _, err := parseDate("nonsense"); err == nil {
		t.Error("nonsense date: no error")
	}
	if _, err := parseDate("2025-13-45"); err == nil {
		t.Error("out-of-range date: no error")
	}
}

// fakeStore is an in-memory storage.ArticleStore for the unit tests.
type fakeStore struct {
	backend     string
	attachments []storage.Attachment
	contents    map[int64][]byte
	plain       []byte
	listErr     error
	getErr      error
	plainErr    error
}

func (f *fakeStore) Backend() string { return f.backend }

func (f *fakeStore) ListAttachments(_ context.Context, _ int64) ([]storage.Attachment, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.attachments, nil
}

func (f *fakeStore) GetAttachment(_ context.Context, _ int64, fileID int64) (storage.Attachment, []byte, error) {
	if f.getErr != nil {
		return storage.Attachment{}, nil, f.getErr
	}
	for _, a := range f.attachments {
		if a.FileID == fileID {
			return a, f.contents[fileID], nil
		}
	}
	return storage.Attachment{}, nil, storage.ErrNotFound
}

func (f *fakeStore) WriteAttachment(context.Context, int64, storage.NewAttachment) (storage.Attachment, error) {
	return storage.Attachment{}, errors.New("not implemented")
}

func (f *fakeStore) DeleteAttachment(context.Context, int64, int64) error {
	return errors.New("not implemented")
}

func (f *fakeStore) WritePlain(context.Context, int64, []byte, int) error {
	return errors.New("not implemented")
}

func (f *fakeStore) ReadPlain(context.Context, int64) ([]byte, error) {
	if f.plainErr != nil {
		return nil, f.plainErr
	}
	if f.plain == nil {
		return nil, storage.ErrNotFound
	}
	return f.plain, nil
}

func (f *fakeStore) DeleteArticle(context.Context, int64) error {
	return errors.New("not implemented")
}

func (f *fakeStore) WithTx(_ *sql.Tx) storage.ArticleStore { return f }

func TestLoadItems(t *testing.T) {
	ctx := context.Background()
	att := func(id int64, name string) storage.Attachment {
		return storage.Attachment{ArticleID: 1, FileID: id, Filename: name, ContentType: "text/plain", Disposition: "attachment"}
	}
	src := &fakeStore{
		backend:     "FS",
		attachments: []storage.Attachment{att(1, "a.txt"), att(2, "b.txt")},
		contents:    map[int64][]byte{1: []byte("A"), 2: []byte("B")},
		plain:       []byte("raw"),
	}
	items, err := loadItems(ctx, src, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 {
		t.Fatalf("loadItems = %d items, want 2 attachments + plain", len(items))
	}
	if items[0].attachment.Filename != "a.txt" || items[1].attachment.Filename != "b.txt" || !items[2].plain {
		t.Errorf("items = %+v", items)
	}

	// No plain email: the attachments alone.
	src.plain = nil
	if items, err = loadItems(ctx, src, 1); err != nil || len(items) != 2 {
		t.Errorf("loadItems without plain = %d items, %v", len(items), err)
	}

	// Errors propagate.
	src.listErr = errors.New("boom")
	if _, err := loadItems(ctx, src, 1); err == nil {
		t.Error("list error not propagated")
	}
	src.listErr = nil
	src.getErr = errors.New("boom")
	if _, err := loadItems(ctx, src, 1); err == nil {
		t.Error("get error not propagated")
	}
	src.getErr = nil
	src.plainErr = errors.New("boom")
	if _, err := loadItems(ctx, src, 1); err == nil {
		t.Error("plain read error propagated as failure")
	}
}

func TestItemSameAsAndString(t *testing.T) {
	att := storage.Attachment{Filename: "a.pdf", ContentType: "application/pdf", ContentID: "<a@x>"}
	a1 := item{attachment: att, content: []byte("x")}
	a2 := item{attachment: att, content: []byte("x")}
	a3 := item{attachment: storage.Attachment{Filename: "a.pdf", ContentType: "application/pdf", ContentID: "<b@x>"}, content: []byte("x")}
	p1 := item{plain: true, content: []byte("raw")}
	p2 := item{plain: true, content: []byte("other")}

	if !a1.sameAs(a2) {
		t.Error("identical attachments do not match")
	}
	if a1.sameAs(a3) {
		t.Error("attachments with different ContentIDs match")
	}
	if !p1.sameAs(item{plain: true, content: []byte("raw")}) {
		t.Error("identical plain emails do not match")
	}
	if p1.sameAs(p2) {
		t.Error("different plain emails match")
	}
	if a1.sameAs(p1) {
		t.Error("an attachment matches a plain email")
	}
	if a1.String() != `attachment "a.pdf"` {
		t.Errorf("attachment String = %q", a1.String())
	}
	if p1.String() != "plain email" {
		t.Errorf("plain String = %q", p1.String())
	}
}

func TestMissingItemsMatchesEachTargetItemOnce(t *testing.T) {
	att := storage.Attachment{Filename: "a.pdf", ContentType: "application/pdf"}
	dup := []item{{attachment: att, content: []byte("x")}, {attachment: att, content: []byte("x")}}

	// Two identical source items against one target item: one is missing.
	if got := missingItems(dup, dup[:1]); len(got) != 1 {
		t.Errorf("missing = %d, want 1", len(got))
	}
	// One source item against two identical target items: nothing missing.
	if got := missingItems(dup[:1], dup); len(got) != 0 {
		t.Errorf("missing = %d, want 0", len(got))
	}
	// An attachment never stands in for a plain email.
	if got := missingItems([]item{{plain: true, content: []byte("x")}}, dup[:1]); len(got) != 1 {
		t.Errorf("plain vs attachment missing = %d, want 1", len(got))
	}
}

func TestBackendsPairing(t *testing.T) {
	dir := t.TempDir()
	for target, want := range map[string][2]string{
		"FS": {storage.BackendDB, storage.BackendFS},
		"fs": {storage.BackendDB, storage.BackendFS},
		"DB": {storage.BackendFS, storage.BackendDB},
		"db": {storage.BackendFS, storage.BackendDB},
	} {
		src, dst := backends(nil, target, dir)
		if src.Backend() != want[0] || dst.Backend() != want[1] {
			t.Errorf("backends(%q) = %s -> %s, want %s -> %s", target, src.Backend(), dst.Backend(), want[0], want[1])
		}
	}
}

func TestPrintReportFormat(t *testing.T) {
	src := &fakeStore{backend: storage.BackendFS}
	dst := &fakeStore{backend: storage.BackendDB}
	var out bytes.Buffer
	printReport(&out, "migrate", src, dst, report{Articles: 3, Copied: 5, AlreadyThere: 2, SourceDeleted: 1, Failed: 0})
	if got := out.String(); got != "migrate FS -> DB: 3 articles, 5 items copied, 2 already present, 1 source copies deleted, 0 failed\n" {
		t.Errorf("migrate report = %q", got)
	}
	out.Reset()
	printReport(&out, "verify", src, dst, report{Articles: 3, AlreadyThere: 5, Missing: 2, Failed: 1})
	if got := out.String(); got != "verify FS -> DB: 3 articles, 5 items present, 2 missing, 1 failed\n" {
		t.Errorf("verify report = %q", got)
	}
}

func TestRunDateFlagErrorsBeforeDatabase(t *testing.T) {
	// Date flags are parsed before the target is validated and before the
	// database is opened, so a bad date is reported without any connection.
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"migrate", "-target", "FS", "-closed-before", "nonsense"}, "-closed-before:"},
		{[]string{"migrate", "-target", "FS", "-created-after", "2025-13-45"}, "-created-after:"},
		{[]string{"verify", "-target", "S3", "-closed-before", "nonsense"}, "-closed-before:"},
	}
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		if code := run(tc.args, &out, &errOut); code != 2 {
			t.Errorf("run(%q) = %d, want 2", tc.args, code)
		}
		if !strings.Contains(errOut.String(), tc.want) {
			t.Errorf("run(%q) stderr = %q, want %q", tc.args, errOut.String(), tc.want)
		}
	}
}

func TestOpenDBRejectsUnsupportedDriver(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "sqlite-ish")
	if _, err := openDB("localhost", "5432", "u", "pw", "goatflow"); err == nil ||
		!strings.Contains(err.Error(), `unsupported DB_DRIVER "sqlite-ish"`) {
		t.Errorf("openDB with an unknown driver = %v", err)
	}
}

func TestOpenDBReportsPingFailure(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "postgres")
	// Port 1 on the loopback interface refuses the connection.
	if _, err := openDB("127.0.0.1", "1", "u", "pw", "goatflow"); err == nil {
		t.Error("openDB to a closed port: no error")
	}
}

func TestRunReportsDatabaseFailure(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "sqlite-ish")
	var out, errOut bytes.Buffer
	if code := run([]string{"status"}, &out, &errOut); code != 1 {
		t.Errorf("run(status) = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "database:") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestMigrateErrorPaths(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	start := time.Now().Add(-time.Second)
	id := createArticle(t, db, time.Now())
	if _, err := storage.NewDatabaseStore(db).WriteAttachment(ctx, id, storage.NewAttachment{Filename: "a.txt", Content: []byte("a")}); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fsStore := storage.NewFilesystemStore(dir, db)
	scope := func(o migrateOptions) migrateOptions {
		o.CreatedAfter = start
		return o
	}
	opts := scope(migrateOptions{Out: &bytes.Buffer{}})

	// A source that cannot be read fails the article; without -tolerant the
	// run stops with the error.
	failing := &fakeStore{backend: "FAKE", listErr: errors.New("boom")}
	rep, err := migrate(ctx, db, failing, fsStore, opts)
	if err == nil || !strings.Contains(err.Error(), "read FAKE: boom") || rep.Failed != 1 {
		t.Errorf("migrate with failing source = %v, %v", rep, err)
	}

	// With -tolerant the run completes and counts the failure.
	opts.Tolerant = true
	out := &bytes.Buffer{}
	opts.Out = out
	rep, err = migrate(ctx, db, failing, fsStore, opts)
	if err != nil || rep.Failed != 1 || !strings.Contains(out.String(), "article ") {
		t.Errorf("tolerant migrate = %v, %v, out %q", rep, err, out.String())
	}

	// Verify counts a failing article too.
	opts.Out = &bytes.Buffer{}
	rep, err = verify(ctx, db, failing, fsStore, opts)
	if err != nil || rep.Failed != 1 {
		t.Errorf("verify with failing source = %v, %v", rep, err)
	}

	// Dry run never deletes the source, even with -delete-source.
	opts = scope(migrateOptions{DeleteSource: true, DryRun: true, Out: &bytes.Buffer{}})
	if _, err := migrate(ctx, db, storage.NewDatabaseStore(db), fsStore, opts); err != nil {
		t.Fatal(err)
	}
	if got := contentOf(t, storage.NewDatabaseStore(db), id); len(got) == 0 {
		t.Error("dry run with -delete-source deleted the source copy")
	}
}
