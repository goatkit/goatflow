package postmaster

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/email/inbound/filters"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/email/inbound/connector"
	"github.com/goatkit/goatflow/internal/platform/lookups"
	"github.com/goatkit/goatflow/internal/repository"
	"github.com/goatkit/goatflow/internal/service"
	"github.com/goatkit/goatflow/internal/storage"
	"github.com/goatkit/goatflow/internal/ticketnumber"
)

func postmasterTestDB(t *testing.T) *sql.DB {
	t.Helper()
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	require.NotNil(t, db)
	gen, err := ticketnumber.Resolve("DateChecksum", "10", nil)
	require.NoError(t, err)
	repository.SetTicketNumberGenerator(gen, ticketnumber.NewDBStore(db, "10"))
	t.Cleanup(func() { repository.SetTicketNumberGenerator(nil, nil) })
	return db
}

var (
	fixturePDF       = []byte("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n1 0 obj << /Type /Catalog >> endobj\ntrailer\n%%EOF\n")
	fixtureLogo      = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR logo")
	fixtureSignature = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR signature")
)

// inboundFixture is an HTML mail with an inline logo (Content-Disposition:
// inline + Content-ID), a signature image with only a Content-ID, and a PDF
// attachment.
func inboundFixture() []byte {
	b64 := func(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
	return []byte(strings.ReplaceAll(`From: Alice Example <alice@example.com>
To: support@example.com
Subject: Invoice with logo
Message-ID: <inbound-fixture@example.com>
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="mixed"

--mixed
Content-Type: multipart/related; boundary="related"

--related
Content-Type: text/html; charset=utf-8

<p>See <img src="cid:logo@example.com"> and <img src="cid:sig@example.com"></p>
--related
Content-Type: image/png; name="logo.png"
Content-Transfer-Encoding: base64
Content-ID: <logo@example.com>
Content-Disposition: inline; filename="logo.png"

`+b64(fixtureLogo)+`
--related
Content-Type: image/png; name="signature.png"
Content-Transfer-Encoding: base64
Content-ID: <sig@example.com>

`+b64(fixtureSignature)+`
--related--
--mixed
Content-Type: application/pdf; name="invoice.pdf"
Content-Transfer-Encoding: base64
Content-Disposition: attachment; filename="invoice.pdf"

`+b64(fixturePDF)+`
--mixed--
`, "\n", "\r\n"))
}

func deleteTicket(db *sql.DB, ticketID int) {
	for _, q := range []string{
		"DELETE FROM article_data_mime_attachment WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)",
		"DELETE FROM article_data_mime_plain WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)",
		"DELETE FROM article_data_mime WHERE article_id IN (SELECT id FROM article WHERE ticket_id = ?)",
		"DELETE FROM ticket_history WHERE ticket_id = ?",
		"DELETE FROM article WHERE ticket_id = ?",
		"DELETE FROM ticket WHERE id = ?",
	} {
		_, _ = db.Exec(database.ConvertPlaceholders(q), ticketID)
	}
}

// TestProcessStoresMailAttachments processes a real multipart mail and checks
// that every attachment lands in the configured article storage (DB rows or
// the OTRS FS tree) exactly once, with its content type, Content-ID and
// disposition.
func TestProcessStoresMailAttachments(t *testing.T) {
	db := postmasterTestDB(t)

	for _, backend := range []string{storage.BackendDB, storage.BackendFS} {
		t.Run(backend, func(t *testing.T) {
			articleDir := t.TempDir()
			require.NoError(t, storage.Configure(storage.Config{Backend: backend, ArticleDir: articleDir}))
			t.Cleanup(func() { _ = storage.Configure(storage.Config{Backend: storage.BackendDB}) })

			ticketRepo := repository.NewTicketRepository(db)
			articleRepo := repository.NewArticleRepository(db)
			tp := NewTicketProcessor(
				service.NewTicketService(ticketRepo, service.WithArticleRepository(articleRepo)),
				WithTicketProcessorArticleLookup(articleRepo),
				WithTicketProcessorDatabase(db),
			)

			res, err := tp.Process(context.Background(), &connector.FetchedMessage{UID: "fixture-1", Raw: inboundFixture()}, nil)
			require.NoError(t, err)
			require.Equal(t, "new_ticket", res.Action)
			require.Positive(t, res.TicketID)
			t.Cleanup(func() { deleteTicket(db, res.TicketID) })

			article, err := articleRepo.GetLatestCustomerArticleForTicket(uint(res.TicketID))
			require.NoError(t, err)
			articleID := int64(article.ID)

			all, err := storage.ForDB(db).ListAttachments(context.Background(), articleID)
			require.NoError(t, err)
			var atts []storage.Attachment
			for _, a := range all {
				if !storage.IsHTMLBody(a) {
					atts = append(atts, a)
				}
			}
			require.Len(t, atts, 3, "%+v", all)

			want := map[string]struct {
				contentType, contentID, disposition string
				content                             []byte
			}{
				"logo.png":      {"image/png", "<logo@example.com>", "inline", fixtureLogo},
				"signature.png": {"image/png", "<sig@example.com>", "inline", fixtureSignature},
				"invoice.pdf":   {"application/pdf", "", "attachment", fixturePDF},
			}
			for _, a := range atts {
				w, ok := want[a.Filename]
				require.True(t, ok, "unexpected attachment %q", a.Filename)
				assert.Equal(t, w.contentType, a.ContentType, a.Filename)
				assert.Equal(t, w.contentID, a.ContentID, a.Filename)
				assert.Equal(t, w.disposition, a.Disposition, a.Filename)
				assert.Equal(t, int64(len(w.content)), a.Size, a.Filename)
				_, content, err := storage.ForDB(db).GetAttachment(context.Background(), articleID, a.FileID)
				require.NoError(t, err)
				assert.Equal(t, w.content, content, a.Filename)
			}

			var rows int
			require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
				"SELECT COUNT(*) FROM article_data_mime_attachment WHERE article_id = ?"), articleID).Scan(&rows))
			if backend == storage.BackendDB {
				assert.Equal(t, len(all), rows, "one row per stored part, no double write")
				return
			}
			assert.Zero(t, rows, "FS mode must not also write attachment rows")
			matches, err := filepath.Glob(filepath.Join(articleDir, "*", "*", "*", strconv.FormatInt(articleID, 10), "invoice.pdf"))
			require.NoError(t, err)
			require.Len(t, matches, 1, "invoice.pdf in <dir>/YYYY/MM/DD/<article id>/")
			onDisk, err := os.ReadFile(matches[0])
			require.NoError(t, err)
			assert.Equal(t, fixturePDF, onDisk)
			ct, err := os.ReadFile(matches[0] + ".content_type")
			require.NoError(t, err)
			assert.Equal(t, "application/pdf", string(ct))
			cid, err := os.ReadFile(filepath.Join(filepath.Dir(matches[0]), "logo.png.content_id"))
			require.NoError(t, err)
			assert.Equal(t, "<logo@example.com>", string(cid))
		})
	}
}

// TestProcessAppliesNameAnnotations covers the priority, type and state names
// set by postmaster filter rules (X-GoatFlow-Priority / -Type / -State) and
// by the decision filter: known names set the new ticket's ids, unknown names
// leave the defaults instead of failing the message.
func TestProcessAppliesNameAnnotations(t *testing.T) {
	db := postmasterTestDB(t)
	ticketRepo := repository.NewTicketRepository(db)
	articleRepo := repository.NewArticleRepository(db)
	tp := NewTicketProcessor(
		service.NewTicketService(ticketRepo, service.WithArticleRepository(articleRepo)),
		WithTicketProcessorArticleLookup(articleRepo),
		WithTicketProcessorDatabase(db),
	)
	pick := func(query string) (int, string) {
		var id int
		var name string
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(query)).Scan(&id, &name))
		return id, name
	}
	priorityID, priorityName := pick(`SELECT id, name FROM ticket_priority WHERE valid_id = 1 ORDER BY id DESC LIMIT 1`)
	typeID, typeName := pick(`SELECT id, name FROM ticket_type WHERE valid_id = 1 ORDER BY id DESC LIMIT 1`)
	stateID, stateName := pick(`SELECT id, name FROM ticket_state WHERE valid_id = 1 AND name = 'open'`)

	type ids struct{ priority, typ, state int }
	process := func(uid string, annotations map[string]any) ids {
		raw := []byte(strings.ReplaceAll("From: alice@example.com\nSubject: name annotations "+uid+"\nMessage-ID: <"+uid+"@example.com>\n\nbody\n", "\n", "\r\n"))
		res, err := tp.Process(context.Background(), &connector.FetchedMessage{UID: uid, Raw: raw}, &filters.MessageContext{Annotations: annotations})
		require.NoError(t, err)
		require.Equal(t, "new_ticket", res.Action)
		t.Cleanup(func() { deleteTicket(db, res.TicketID) })
		var got ids
		var typeCol sql.NullInt64
		require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
			`SELECT ticket_priority_id, type_id, ticket_state_id FROM ticket WHERE id = ?`), res.TicketID).Scan(&got.priority, &typeCol, &got.state))
		got.typ = int(typeCol.Int64)
		return got
	}

	known := process("names-known", map[string]any{
		filters.AnnotationPriorityNameOverride: priorityName,
		filters.AnnotationTypeOverride:         typeName,
		filters.AnnotationStateOverride:        stateName,
	})
	assert.Equal(t, ids{priorityID, typeID, stateID}, known)

	baseline := process("names-none", nil)
	require.NotEqual(t, known, baseline, "fixture names must differ from the defaults")
	unknown := process("names-unknown", map[string]any{
		filters.AnnotationPriorityNameOverride: "no such priority",
		filters.AnnotationTypeOverride:         "no such type",
		filters.AnnotationStateOverride:        "no such state",
	})
	assert.Equal(t, baseline, unknown, "unknown names keep the defaults")
}

func newFullTicketProcessor(t *testing.T, db *sql.DB, extraOpts ...TicketProcessorOption) *TicketProcessor {
	t.Helper()
	ticketRepo := repository.NewTicketRepository(db)
	articleRepo := repository.NewArticleRepository(db)
	queueRepo := repository.NewQueueRepository(db)
	opts := []TicketProcessorOption{
		WithTicketProcessorLogger(log.New(&bytes.Buffer{}, "", 0)),
		WithTicketProcessorQueueLookup(func(_ context.Context, name string) (int, error) {
			q, err := queueRepo.GetByName(name)
			if err != nil {
				return 0, err
			}
			return int(q.ID), nil
		}),
		WithTicketProcessorArticleLookup(articleRepo),
		WithTicketProcessorTicketFinder(ticketRepo),
		WithTicketProcessorQueueFinder(queueRepo),
		WithTicketProcessorArticleStore(articleRepo),
		WithTicketProcessorMessageLookup(articleRepo),
		WithTicketProcessorDatabase(db),
	}
	opts = append(opts, extraOpts...)
	return NewTicketProcessor(
		service.NewTicketService(ticketRepo, service.WithArticleRepository(articleRepo)),
		opts...,
	)
}

func createTestQueue(t *testing.T, db *sql.DB, name string, followUpID int) int {
	t.Helper()
	var groupID, sysAddrID, salID, sigID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM groups WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&groupID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM system_address WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&sysAddrID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM salutation WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&salID))
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders("SELECT id FROM signature WHERE valid_id = 1 ORDER BY id ASC LIMIT 1")).Scan(&sigID))

	q := database.ConvertPlaceholders(`
		INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id,
		                   follow_up_id, follow_up_lock, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, ?, 0, 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`)
	id, err := database.GetAdapter().InsertWithReturning(db, q, name, groupID, sysAddrID, salID, sigID, followUpID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM queue WHERE id = ?"), id)
	})
	return int(id)
}

func TestProcessValidationAndIgnoreAnnotations(t *testing.T) {
	db := postmasterTestDB(t)
	tp := newFullTicketProcessor(t, db)
	ctx := context.Background()

	_, err := tp.Process(ctx, nil, nil)
	assert.Error(t, err)

	var nilTP *TicketProcessor
	_, err = nilTP.Process(ctx, &connector.FetchedMessage{UID: "u"}, nil)
	assert.Error(t, err)

	noSvc := NewTicketProcessor(nil)
	_, err = noSvc.Process(ctx, &connector.FetchedMessage{UID: "u"}, nil)
	assert.Error(t, err)

	// Ignore annotations in multiple types (bool, int, string).
	for _, val := range []any{true, 1, int64(1), "yes", "TRUE", "1"} {
		res, err := tp.Process(ctx, &connector.FetchedMessage{
			UID: "ign",
			Raw: []byte("From: a@example.com\r\nSubject: ignore me\r\n\r\nbody"),
		}, &filters.MessageContext{Annotations: map[string]any{
			filters.AnnotationIgnoreMessage: val,
		}})
		require.NoError(t, err)
		assert.Equal(t, "ignored", res.Action)
		assert.Zero(t, res.TicketID)
	}
}

func TestProcessAutoReplyAndLoopDetection(t *testing.T) {
	db := postmasterTestDB(t)
	tp := newFullTicketProcessor(t, db)
	ctx := context.Background()

	ignoredHeaders := []struct {
		name   string
		header string
	}{
		{"Auto-Submitted auto-replied", "Auto-Submitted: auto-replied"},
		{"Auto-Submitted auto-generated", "Auto-Submitted: auto-generated"},
		{"X-Loop yes", "X-Loop: yes"},
		{"X-GoatFlow-Loop yes", "X-GoatFlow-Loop: yes"},
		{"X-OTRS-Loop 1", "X-OTRS-Loop: 1"},
		{"Precedence auto_reply", "Precedence: auto_reply"},
		{"X-Autoreply yes", "X-Autoreply: yes"},
		{"X-Autorespond true", "X-Autorespond: true"},
	}
	for _, tc := range ignoredHeaders {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte("From: mailer@example.com\r\nSubject: OOO reply\r\n" + tc.header + "\r\n\r\nOut of office")
			res, err := tp.Process(ctx, &connector.FetchedMessage{UID: tc.name, Raw: raw}, nil)
			require.NoError(t, err)
			assert.Equal(t, "ignored", res.Action)
			assert.Zero(t, res.TicketID)
		})
	}

	// Explicit Auto-Submitted: no and X-Loop: no must NOT be ignored.
	raw := []byte("From: human@example.com\r\nSubject: Normal human mail\r\nAuto-Submitted: no\r\nX-Loop: no\r\n\r\nReal request")
	res, err := tp.Process(ctx, &connector.FetchedMessage{UID: "human-1", Raw: raw}, nil)
	require.NoError(t, err)
	assert.Equal(t, "new_ticket", res.Action)
	require.Positive(t, res.TicketID)
	t.Cleanup(func() { deleteTicket(db, res.TicketID) })
}

func TestProcessThreadingByInReplyToAndReferences(t *testing.T) {
	db := postmasterTestDB(t)
	tp := newFullTicketProcessor(t, db)
	ctx := context.Background()

	tag := fmt.Sprintf("thread-%d", time.Now().UnixNano())
	msg1ID := tag + "-1@example.com"
	msg2ID := tag + "-2@example.com"
	msg3ID := tag + "-3@example.com"

	// 1. Initial inbound email creates ticket and persists Message-ID & From.
	raw1 := []byte(fmt.Sprintf(
		"From: Alice <alice@example.com>\r\nSubject: %s initial\r\nMessage-ID: <%s>\r\n\r\nFirst message body",
		tag, msg1ID,
	))
	res1, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-1", Raw: raw1}, nil)
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res1.Action)
	require.Positive(t, res1.TicketID)
	require.Positive(t, res1.ArticleID, "new_ticket Result must include ArticleID")
	t.Cleanup(func() { deleteTicket(db, res1.TicketID) })

	var storedMsgID, storedFrom sql.NullString
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT a_message_id, a_from FROM article_data_mime WHERE article_id = ?"), res1.ArticleID).
		Scan(&storedMsgID, &storedFrom))
	assert.Equal(t, msg1ID, storedMsgID.String)
	assert.Equal(t, "alice@example.com", storedFrom.String)

	// 2. Reply with ONLY In-Reply-To (no [Ticket#] token) threads onto ticket 1.
	raw2 := []byte(fmt.Sprintf(
		"From: Alice <alice@example.com>\r\nSubject: Re: %s initial\r\nMessage-ID: <%s>\r\nIn-Reply-To: <%s>\r\n\r\nSecond reply body",
		tag, msg2ID, msg1ID,
	))
	res2, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-2", Raw: raw2}, nil)
	require.NoError(t, err)
	assert.Equal(t, "follow_up", res2.Action)
	assert.Equal(t, res1.TicketID, res2.TicketID)
	assert.Positive(t, res2.ArticleID)
	assert.NotEqual(t, res1.ArticleID, res2.ArticleID)

	var storedInReplyTo, storedRefs sql.NullString
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT a_message_id, a_in_reply_to, a_references FROM article_data_mime WHERE article_id = ?"), res2.ArticleID).
		Scan(&storedMsgID, &storedInReplyTo, &storedRefs))
	assert.Equal(t, msg2ID, storedMsgID.String)
	assert.Equal(t, "<"+msg1ID+">", storedInReplyTo.String)
	assert.Contains(t, storedRefs.String, "<"+msg1ID+">")

	// 3. Third reply referencing msg2 via References threads onto the same ticket.
	raw3 := []byte(fmt.Sprintf(
		"From: Alice <alice@example.com>\r\nSubject: Re: %s initial\r\nMessage-ID: <%s>\r\nReferences: <unknown@example.com> <%s>\r\n\r\nThird reply body",
		tag, msg3ID, msg2ID,
	))
	res3, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-3", Raw: raw3}, nil)
	require.NoError(t, err)
	assert.Equal(t, "follow_up", res3.Action)
	assert.Equal(t, res1.TicketID, res3.TicketID)

	// 4. Legacy bracketed a_message_id in DB (<...>) also matches on In-Reply-To.
	bracketedID := tag + "-bracketed@example.com"
	_, err = db.ExecContext(ctx, database.ConvertPlaceholders(
		"UPDATE article_data_mime SET a_message_id = ? WHERE article_id = ?"),
		"<"+bracketedID+">", res3.ArticleID)
	require.NoError(t, err)

	raw4 := []byte(fmt.Sprintf(
		"From: Alice <alice@example.com>\r\nSubject: Re: bracketed\r\nIn-Reply-To: <%s>\r\n\r\nFourth reply",
		bracketedID,
	))
	res4, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-4", Raw: raw4}, nil)
	require.NoError(t, err)
	assert.Equal(t, "follow_up", res4.Action)
	assert.Equal(t, res1.TicketID, res4.TicketID)
}

func TestProcessFollowUpQueuePoliciesAndSubjectToken(t *testing.T) {
	db := postmasterTestDB(t)
	tp := newFullTicketProcessor(t, db)
	ctx := context.Background()

	tag := fmt.Sprintf("fup-%d", time.Now().UnixNano())
	qPossible := createTestQueue(t, db, tag+"-possible", followUpPolicyPossible)
	qReject := createTestQueue(t, db, tag+"-reject", followUpPolicyReject)
	qNewTicket := createTestQueue(t, db, tag+"-newticket", followUpPolicyNewTicket)

	closedStateID, err := lookups.ID(ctx, db, lookups.StateLookup, "closed successful")
	require.NoError(t, err)

	createTicketInQueue := func(queueID int, closeIt bool) (int, string) {
		msg := &connector.FetchedMessage{
			UID: fmt.Sprintf("%s-seed-%d-%v", tag, queueID, closeIt),
			Raw: []byte("From: bob@example.com\r\nSubject: Seed ticket\r\n\r\nInitial"),
		}
		msg.WithAccount(connector.Account{ID: 1, QueueID: queueID})
		res, err := tp.Process(ctx, msg, nil)
		require.NoError(t, err)
		require.Equal(t, "new_ticket", res.Action)
		t.Cleanup(func() { deleteTicket(db, res.TicketID) })
		if closeIt {
			_, err := db.ExecContext(ctx, database.ConvertPlaceholders(
				"UPDATE ticket SET ticket_state_id = ? WHERE id = ?"), closedStateID, res.TicketID)
			require.NoError(t, err)
		}
		var tn string
		require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
			"SELECT tn FROM ticket WHERE id = ?"), res.TicketID).Scan(&tn))
		return res.TicketID, tn
	}

	articleCount := func(ticketID int) int {
		var n int
		require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
			"SELECT COUNT(*) FROM article WHERE ticket_id = ?"), ticketID).Scan(&n))
		return n
	}

	runViaService := func(queueID int, tn string) Result {
		msg := &connector.FetchedMessage{
			UID: fmt.Sprintf("%s-reply-%s", tag, tn),
			Raw: []byte(fmt.Sprintf("From: bob@example.com\r\nSubject: Re: [Ticket#%s] follow up\r\n\r\nCustomer reply", tn)),
		}
		msg.WithAccount(connector.Account{ID: 1, QueueID: queueID})
		meta := &filters.MessageContext{Account: msg.AccountSnapshot(), Message: msg, Annotations: map[string]any{}}
		require.NoError(t, filters.NewSubjectTokenFilter(log.New(&bytes.Buffer{}, "", 0)).Apply(ctx, meta))
		res, err := tp.Process(ctx, msg, meta)
		require.NoError(t, err)
		return res
	}

	// 1. Possible queue + closed ticket -> appends follow-up.
	tidPoss, tnPoss := createTicketInQueue(qPossible, true)
	res := runViaService(qPossible, tnPoss)
	assert.Equal(t, "follow_up", res.Action)
	assert.Equal(t, tidPoss, res.TicketID)
	assert.Equal(t, 2, articleCount(tidPoss))

	// 2. Regression: Reject queue + closed ticket -> rejected (NO article, NO new ticket!).
	tidRejClosed, tnRejClosed := createTicketInQueue(qReject, true)
	res = runViaService(qReject, tnRejClosed)
	assert.Equal(t, "rejected", res.Action)
	assert.Equal(t, tidRejClosed, res.TicketID)
	assert.Zero(t, res.ArticleID)
	assert.Equal(t, 1, articleCount(tidRejClosed))

	// 3. Reject queue + OPEN ticket -> still accepts follow-up.
	tidRejOpen, tnRejOpen := createTicketInQueue(qReject, false)
	res = runViaService(qReject, tnRejOpen)
	assert.Equal(t, "follow_up", res.Action)
	assert.Equal(t, tidRejOpen, res.TicketID)
	assert.Equal(t, 2, articleCount(tidRejOpen))

	// 4. New-ticket queue + closed ticket -> opens a brand-new ticket.
	tidNewClosed, tnNewClosed := createTicketInQueue(qNewTicket, true)
	res = runViaService(qNewTicket, tnNewClosed)
	assert.Equal(t, "new_ticket", res.Action)
	assert.NotEqual(t, tidNewClosed, res.TicketID)
	require.Positive(t, res.TicketID)
	t.Cleanup(func() { deleteTicket(db, res.TicketID) })
	assert.Equal(t, 1, articleCount(tidNewClosed))

	// 5. New-ticket queue + OPEN ticket -> appends follow-up.
	tidNewOpen, tnNewOpen := createTicketInQueue(qNewTicket, false)
	res = runViaService(qNewTicket, tnNewOpen)
	assert.Equal(t, "follow_up", res.Action)
	assert.Equal(t, tidNewOpen, res.TicketID)
	assert.Equal(t, 2, articleCount(tidNewOpen))
}

func TestProcessAttachmentOnlyOversizedAndPathTraversal(t *testing.T) {
	db := postmasterTestDB(t)
	ctx := context.Background()
	require.NoError(t, storage.Configure(storage.Config{Backend: storage.BackendDB}))
	t.Cleanup(func() { _ = storage.Configure(storage.Config{Backend: storage.BackendDB}) })

	// 1. Regression: attachment-only email must NOT leak raw MIME/base64 into body
	//    and MUST create an article so attachments are stored.
	b64PDF := base64.StdEncoding.EncodeToString(fixturePDF)
	rawAttachOnly := []byte(strings.ReplaceAll(`From: sender@example.com
Subject: Attachment only email
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="onlyatt"

--onlyatt
Content-Type: application/pdf; name="../../etc/secret.pdf"
Content-Transfer-Encoding: base64
Content-Disposition: attachment; filename="../../etc/secret.pdf"

`+b64PDF+`
--onlyatt--
`, "\n", "\r\n"))

	tp := newFullTicketProcessor(t, db)
	res, err := tp.Process(ctx, &connector.FetchedMessage{UID: "att-only", Raw: rawAttachOnly}, nil)
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res.Action)
	require.Positive(t, res.TicketID)
	require.Positive(t, res.ArticleID)
	t.Cleanup(func() { deleteTicket(db, res.TicketID) })

	var body string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT a_body FROM article_data_mime WHERE article_id = ?"), res.ArticleID).Scan(&body))
	assert.NotContains(t, body, "--onlyatt", "raw MIME boundary must not leak into ticket body")
	assert.NotContains(t, body, b64PDF, "raw base64 payload must not leak into ticket body")

	atts, err := storage.ForDB(db).ListAttachments(ctx, int64(res.ArticleID))
	require.NoError(t, err)
	require.Len(t, atts, 1)
	// Regression: path traversal components stripped from filename.
	assert.Equal(t, "secret.pdf", atts[0].Filename)
	_, content, err := storage.ForDB(db).GetAttachment(ctx, int64(res.ArticleID), atts[0].FileID)
	require.NoError(t, err)
	assert.Equal(t, fixturePDF, content)

	// 2. Regression: oversized attachment is skipped rather than stored truncated.
	smallBytes := []byte("small-ok")
	bigBytes := bytes.Repeat([]byte("X"), 64)
	rawOversized := []byte(strings.ReplaceAll(`From: sender@example.com
Subject: Mixed attachment sizes
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="sizebound"

--sizebound
Content-Type: text/plain; charset=utf-8

Body text
--sizebound
Content-Type: application/octet-stream
Content-Transfer-Encoding: base64
Content-Disposition: attachment; filename="too-big.bin"

`+base64.StdEncoding.EncodeToString(bigBytes)+`
--sizebound
Content-Type: text/plain
Content-Transfer-Encoding: base64
Content-Disposition: attachment; filename="small.txt"

`+base64.StdEncoding.EncodeToString(smallBytes)+`
--sizebound--
`, "\n", "\r\n"))

	tpLimited := newFullTicketProcessor(t, db, WithTicketProcessorAttachmentLimit(32))
	res2, err := tpLimited.Process(ctx, &connector.FetchedMessage{UID: "att-limit", Raw: rawOversized}, nil)
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res2.Action)
	t.Cleanup(func() { deleteTicket(db, res2.TicketID) })

	atts2, err := storage.ForDB(db).ListAttachments(ctx, int64(res2.ArticleID))
	require.NoError(t, err)
	require.Len(t, atts2, 1, "oversized attachment must be skipped, valid one stored")
	assert.Equal(t, "small.txt", atts2[0].Filename)
	_, gotSmall, err := storage.ForDB(db).GetAttachment(ctx, int64(res2.ArticleID), atts2[0].FileID)
	require.NoError(t, err)
	assert.Equal(t, smallBytes, gotSmall)
}

func TestProcessRoutingLongSubjectPendingStateAndMimeEdgeCases(t *testing.T) {
	db := postmasterTestDB(t)
	ctx := context.Background()

	tag := fmt.Sprintf("route-%d", time.Now().UnixNano())
	qByName := createTestQueue(t, db, tag+"-named-queue", 1)
	qByID := createTestQueue(t, db, tag+"-id-queue", 1)
	qFallback := createTestQueue(t, db, tag+"-fallback-queue", 1)

	tp := newFullTicketProcessor(t, db,
		WithTicketProcessorFallbackQueue(qFallback),
		WithTicketProcessorSystemUser(1),
		WithTicketProcessorBodyLimit(40),
	)

	// 1. Queue name lookup override + pending state annotation + customer user override derives domain.
	raw1 := []byte("Subject: Route by name\r\n\r\nShort body")
	res1, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-1", Raw: raw1}, &filters.MessageContext{
		Annotations: map[string]any{
			filters.AnnotationQueueNameOverride:    tag + "-named-queue",
			filters.AnnotationStateOverride:        "pending reminder",
			filters.AnnotationPriorityIDOverride:   "4",
			filters.AnnotationCustomerUserOverride: "carol@contoso.test",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res1.Action)
	t.Cleanup(func() { deleteTicket(db, res1.TicketID) })

	var gotQueue, gotPrio int
	var gotUntil int64
	var gotCustID, gotCustUser string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT queue_id, ticket_priority_id, until_time, customer_id, customer_user_id FROM ticket WHERE id = ?"), res1.TicketID).
		Scan(&gotQueue, &gotPrio, &gotUntil, &gotCustID, &gotCustUser))
	assert.Equal(t, qByName, gotQueue)
	assert.Equal(t, 4, gotPrio)
	assert.Positive(t, gotUntil, "pending state override must populate until_time")
	assert.Equal(t, "contoso.test", gotCustID)
	assert.Equal(t, "carol@contoso.test", gotCustUser)

	// 2. Queue ID override beats queue name override; overlong UTF-8 subject truncates cleanly.
	longSubj := strings.Repeat("é", 200) // 400 bytes of 2-byte UTF-8 runes
	raw2 := []byte(fmt.Sprintf("From: dave@example.com\r\nSubject: %s\r\n\r\n%s", longSubj, strings.Repeat("A", 100)))
	res2, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-2", Raw: raw2}, &filters.MessageContext{
		Annotations: map[string]any{
			filters.AnnotationQueueIDOverride:   qByID,
			filters.AnnotationQueueNameOverride: tag + "-named-queue",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res2.Action)
	t.Cleanup(func() { deleteTicket(db, res2.TicketID) })

	var gotTitle string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT queue_id, title FROM ticket WHERE id = ?"), res2.TicketID).Scan(&gotQueue, &gotTitle))
	assert.Equal(t, qByID, gotQueue)
	assert.LessOrEqual(t, len(gotTitle), 255)
	assert.True(t, utf8.ValidString(gotTitle), "truncated title must remain valid UTF-8")

	// Body limit (40 bytes) enforced.
	var gotBody string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT a_body FROM article_data_mime WHERE article_id = ?"), res2.ArticleID).Scan(&gotBody))
	assert.Equal(t, 40, len(gotBody))

	// 3. multipart/alternative prefers text/plain over text/html; RFC 2047 subject decoded;
	//    missing Subject falls back to defaultSubject; fallbackQueueID used when no account queue.
	rawAlt := []byte(strings.ReplaceAll(`From: "Eve" <eve@example.com>
Subject: =?UTF-8?B?SGVsbG8gV29ybGQ=?=
MIME-Version: 1.0
Content-Type: multipart/alternative; boundary="altb"

--altb
Content-Type: text/html; charset=utf-8

<p>HTML version</p>
--altb
Content-Type: text/plain; charset=utf-8

Plain version
--altb--
`, "\n", "\r\n"))
	res3, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-3", Raw: rawAlt}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { deleteTicket(db, res3.TicketID) })
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT queue_id, title FROM ticket WHERE id = ?"), res3.TicketID).Scan(&gotQueue, &gotTitle))
	assert.Equal(t, qFallback, gotQueue)
	assert.Equal(t, "Hello World", gotTitle)
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT a_body FROM article_data_mime WHERE article_id = ?"), res3.ArticleID).Scan(&gotBody))
	assert.Equal(t, "Plain version", strings.TrimSpace(gotBody))

	// 4. Malformed headerless message uses legacy fallback body and RemoteID default subject.
	res4, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-4", RemoteID: "REM-42", Raw: []byte("not-a-valid-rfc822-header")}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { deleteTicket(db, res4.TicketID) })
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT title FROM ticket WHERE id = ?"), res4.TicketID).Scan(&gotTitle))
	assert.Equal(t, "Inbound email REM-42", gotTitle)
}

func TestHelpersAnnotationAndSanitize(t *testing.T) {
	assert.Equal(t, "file.pdf", sanitizeAttachmentFilename("../../dir/file.pdf"))
	assert.Equal(t, "win.txt", sanitizeAttachmentFilename(`C:\Users\bad\..\..\win.txt`))
	assert.Equal(t, "", sanitizeAttachmentFilename(".."))
	assert.Equal(t, "", sanitizeAttachmentFilename(".\r\n"))

	meta := &filters.MessageContext{Annotations: map[string]any{
		"s_bytes": []byte(" trimmed "),
		"s_int":   42,
		"i32":     int32(7),
		"i64":     int64(8),
		"f64":     float64(9),
		"b_f64":   float64(1),
		"b_i32":   int32(1),
	}}
	assert.Equal(t, "trimmed", annotationString(meta, "s_bytes"))
	assert.Equal(t, "42", annotationString(meta, "s_int"))
	assert.Equal(t, 7, annotationInt(meta, "i32"))
	assert.Equal(t, 8, annotationInt(meta, "i64"))
	assert.Equal(t, 9, annotationInt(meta, "f64"))
	assert.True(t, annotationBool(meta, "b_f64"))
	assert.True(t, annotationBool(meta, "b_i32"))
}

func TestProcessLegacyFallbackCharsetsAndOverrides(t *testing.T) {
	db := postmasterTestDB(t)
	ctx := context.Background()
	tp := newFullTicketProcessor(t, db)

	tag := fmt.Sprintf("edge-%d", time.Now().UnixNano())

	// 1. Non-UTF-8 (ISO-8859-1) body decoded through gomessage.CharsetReader.
	//    Byte 0xe9 in ISO-8859-1 is 'é'.
	rawLatin1 := append(
		[]byte("From: Cafe <cafe@example.com>\r\nSubject: Latin1 body\r\nContent-Type: text/plain; charset=iso-8859-1\r\n\r\nCaf"),
		0xe9, ' ', 'o', 'k',
	)
	res1, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-l1", Raw: rawLatin1}, nil)
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res1.Action)
	t.Cleanup(func() { deleteTicket(db, res1.TicketID) })

	var body1 string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT a_body FROM article_data_mime WHERE article_id = ?"), res1.ArticleID).Scan(&body1))
	assert.Equal(t, "Café ok", body1)

	// 2. Malformed Content-Type forces legacyEnvelope fallback; verifies decodeHeader,
	//    parseAddress, parseContentType, and Title/CustomerID overrides.
	rawLegacy := []byte(
		"From: =?UTF-8?Q?Jane_Doe?= <jane@legacy.test>\r\n" +
			"Subject: =?UTF-8?Q?Legacy_Subj?=\r\n" +
			"Content-Type: text/plain; ; invalid=;\r\n" +
			"In-Reply-To: bare-message-id@legacy.test\r\n\r\n" +
			"Legacy fallback body content",
	)
	res2, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-leg", Raw: rawLegacy}, &filters.MessageContext{
		Annotations: map[string]any{
			filters.AnnotationTitleOverride:        "Overridden Title " + tag,
			filters.AnnotationCustomerIDOverride:   "override-company",
			filters.AnnotationQueueNameOverride:    "no-such-queue-" + tag, // lookup error falls back gracefully
			filters.AnnotationFollowUpTicketNumber: "99999999999999",       // unknown ticket falls through to new ticket
		},
	})
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res2.Action)
	t.Cleanup(func() { deleteTicket(db, res2.TicketID) })

	var title2, custID2, custUser2, body2 string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT title, customer_id, customer_user_id FROM ticket WHERE id = ?"), res2.TicketID).
		Scan(&title2, &custID2, &custUser2))
	assert.Equal(t, "Overridden Title "+tag, title2)
	assert.Equal(t, "override-company", custID2)
	assert.Equal(t, "jane@legacy.test", custUser2)

	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT a_body FROM article_data_mime WHERE article_id = ?"), res2.ArticleID).Scan(&body2))
	assert.Equal(t, "Legacy fallback body content", body2)

	// 3. Unnamed attachment gets generated attachment-*.bin name; missing Subject
	//    uses UID fallback, and completely empty identifiers use "Inbound email".
	rawUnnamed := []byte(strings.ReplaceAll(`From: sender@example.com
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="unm"

--unm
Content-Type: text/csv; charset=utf-8

a,b,c
--unm
Content-Type: application/octet-stream
Content-Transfer-Encoding: base64
Content-Disposition: attachment

`+base64.StdEncoding.EncodeToString([]byte("rawbin"))+`
--unm--
`, "\n", "\r\n"))
	res3, err := tp.Process(ctx, &connector.FetchedMessage{UID: tag + "-uid", Raw: rawUnnamed}, nil)
	require.NoError(t, err)
	require.Equal(t, "new_ticket", res3.Action)
	t.Cleanup(func() { deleteTicket(db, res3.TicketID) })

	var title3 string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT title FROM ticket WHERE id = ?"), res3.TicketID).Scan(&title3))
	assert.Equal(t, "Inbound email "+tag+"-uid", title3)

	atts3, err := storage.ForDB(db).ListAttachments(ctx, int64(res3.ArticleID))
	require.NoError(t, err)
	require.Len(t, atts3, 1)
	assert.True(t, strings.HasPrefix(atts3[0].Filename, "attachment-"))
	assert.True(t, strings.HasSuffix(atts3[0].Filename, ".bin"))

	// 4. Empty UID and RemoteID uses "Inbound email" default subject.
	res4, err := tp.Process(ctx, &connector.FetchedMessage{Raw: []byte("From: x@example.com\r\n\r\njust body")}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { deleteTicket(db, res4.TicketID) })
	var title4 string
	require.NoError(t, db.QueryRowContext(ctx, database.ConvertPlaceholders(
		"SELECT title FROM ticket WHERE id = ?"), res4.TicketID).Scan(&title4))
	assert.Equal(t, "Inbound email", title4)
}
