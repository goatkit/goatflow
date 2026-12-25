package service

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- In-memory SQLite harness -------------------------------------------------
//
// The setup service speaks MySQL dialect (NOW(), ?, RETURNING handled by the
// MySQL adapter). Registering NOW()/UUID() on a dedicated driver makes the
// same SQL runnable against SQLite so tests assert real row state instead of
// mock call sequences. Unique keys mirror migrations/mysql/000001.

var setupDBSeq atomic.Int64

func init() {
	sql.Register("sqlite3_setup", &sqlite3.SQLiteDriver{
		ConnectHook: func(c *sqlite3.SQLiteConn) error {
			if err := c.RegisterFunc("NOW", func() string {
				return time.Now().Format("2006-01-02 15:04:05")
			}, false); err != nil {
				return err
			}
			return c.RegisterFunc("UUID", func() string {
				b := make([]byte, 16)
				if _, err := rand.Read(b); err != nil {
					return ""
				}
				return hex.EncodeToString(b)
			}, false)
		},
	})
}

func setupDB(t *testing.T) *sql.DB {
	t.Helper()
	t.Setenv("TEST_DB_DRIVER", "mysql")
	n := setupDBSeq.Add(1)
	db, err := sql.Open("sqlite3_setup", fmt.Sprintf("file:setupdb%d?mode=memory&cache=shared", n))
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	stmts := []string{
		`CREATE TABLE groups (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, comments TEXT, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, login TEXT NOT NULL UNIQUE, pw TEXT NOT NULL, title TEXT, first_name TEXT NOT NULL, last_name TEXT NOT NULL, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, group_id INTEGER NOT NULL, unlock_timeout INTEGER, first_response_time INTEGER, first_response_notify INTEGER, update_time INTEGER, update_notify INTEGER, solution_time INTEGER, solution_notify INTEGER, system_address_id INTEGER NOT NULL, calendar_name TEXT, default_sign_key TEXT, salutation_id INTEGER NOT NULL, signature_id INTEGER NOT NULL, follow_up_id INTEGER NOT NULL, follow_up_lock INTEGER NOT NULL, comments TEXT, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE group_user (user_id INTEGER NOT NULL, group_id INTEGER NOT NULL, permission_key TEXT NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE customer_company (customer_id TEXT PRIMARY KEY, name TEXT NOT NULL UNIQUE, street TEXT, zip TEXT, city TEXT, country TEXT, url TEXT, comments TEXT, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE customer_user (id INTEGER PRIMARY KEY AUTOINCREMENT, login TEXT NOT NULL UNIQUE, email TEXT NOT NULL, customer_id TEXT NOT NULL, pw TEXT, title TEXT, first_name TEXT NOT NULL, last_name TEXT NOT NULL, phone TEXT, fax TEXT, mobile TEXT, street TEXT, zip TEXT, city TEXT, country TEXT, comments TEXT, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE group_customer (customer_id TEXT NOT NULL, group_id INTEGER NOT NULL, permission_key TEXT NOT NULL, permission_value INTEGER NOT NULL, permission_context TEXT NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE sla (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, calendar_name TEXT, first_response_time INTEGER NOT NULL, first_response_notify INTEGER, update_time INTEGER NOT NULL, update_notify INTEGER, solution_time INTEGER NOT NULL, solution_notify INTEGER, valid_id INTEGER NOT NULL, comments TEXT, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE service (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, valid_id INTEGER NOT NULL, comments TEXT, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE service_sla (service_id INTEGER NOT NULL, sla_id INTEGER NOT NULL, UNIQUE(service_id, sla_id))`,
		`CREATE TABLE service_customer_user (customer_user_login TEXT NOT NULL, service_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL)`,
		`CREATE TABLE mail_account (id INTEGER PRIMARY KEY AUTOINCREMENT, login TEXT NOT NULL, pw TEXT NOT NULL, host TEXT NOT NULL, account_type TEXT NOT NULL, queue_id INTEGER NOT NULL, trusted INTEGER NOT NULL, imap_folder TEXT, comments TEXT, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE sysconfig_default (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, description TEXT, navigation TEXT, is_invisible INTEGER NOT NULL, is_readonly INTEGER NOT NULL, is_required INTEGER NOT NULL, is_valid INTEGER NOT NULL, has_configlevel INTEGER NOT NULL, user_modification_possible INTEGER NOT NULL, user_modification_active INTEGER NOT NULL, effective_value TEXT NOT NULL, xml_content_raw TEXT, xml_content_parsed TEXT, xml_filename TEXT, is_dirty INTEGER NOT NULL, exclusive_lock_guid TEXT, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE sysconfig_modified (id INTEGER PRIMARY KEY AUTOINCREMENT, sysconfig_default_id INTEGER NOT NULL, name TEXT NOT NULL, user_id INTEGER, is_valid INTEGER NOT NULL, user_modification_active INTEGER NOT NULL, effective_value TEXT NOT NULL, is_dirty INTEGER NOT NULL, reset_to_default INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE calendar (id INTEGER PRIMARY KEY AUTOINCREMENT, group_id INTEGER NOT NULL, name TEXT NOT NULL UNIQUE, salt_string TEXT NOT NULL, color TEXT NOT NULL, ticket_appointments TEXT, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE roles (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, comments TEXT, valid_id INTEGER NOT NULL, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
		`CREATE TABLE canned_response (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, category TEXT, content TEXT NOT NULL, content_type TEXT NOT NULL DEFAULT 'text', tags TEXT, scope TEXT NOT NULL DEFAULT 'personal', owner_id INTEGER NOT NULL, team_id INTEGER, placeholders TEXT, usage_count INTEGER NOT NULL DEFAULT 0, last_used TEXT, valid_id INTEGER NOT NULL DEFAULT 1, create_time TEXT NOT NULL, create_by INTEGER NOT NULL, change_time TEXT NOT NULL, change_by INTEGER NOT NULL)`,
	}
	for _, s := range stmts {
		// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("setup schema %q: %v", s[:40], err)
		}
	}
	return db
}

func seedGroup(t *testing.T, db *sql.DB, name string, validID int) int {
	t.Helper()
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	res, err := db.Exec(`INSERT INTO groups (name, comments, valid_id, create_time, create_by, change_time, change_by) VALUES (?, '', ?, '2026-01-01 00:00:00', 1, '2026-01-01 00:00:00', 1)`, name, validID)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return int(id)
}

func seedUser(t *testing.T, db *sql.DB, login string, validID int) int {
	t.Helper()
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	res, err := db.Exec(`INSERT INTO users (login, pw, title, first_name, last_name, valid_id, create_time, create_by, change_time, change_by) VALUES (?, '', 'Agent', 'F', 'L', ?, '2026-01-01 00:00:00', 1, '2026-01-01 00:00:00', 1)`, login, validID)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return int(id)
}

func seedQueue(t *testing.T, db *sql.DB, name string, groupID, validID int) int {
	t.Helper()
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	res, err := db.Exec(`INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id, follow_up_id, follow_up_lock, valid_id, create_time, create_by, change_time, change_by) VALUES (?, ?, 1, 1, 1, 1, 0, ?, '2026-01-01 00:00:00', 1, '2026-01-01 00:00:00', 1)`, name, groupID, validID)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	id, err := res.LastInsertId()
	require.NoError(t, err)
	return int(id)
}

func setupCountRows(t *testing.T, db *sql.DB, query string, args ...interface{}) int {
	t.Helper()
	var n int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(query, args...).Scan(&n))
	return n
}

func setupQueryInt(t *testing.T, db *sql.DB, query string, args ...interface{}) int {
	t.Helper()
	var n int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(query, args...).Scan(&n))
	return n
}

func setupQueryString(t *testing.T, db *sql.DB, query string, args ...interface{}) string {
	t.Helper()
	var s string
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(query, args...).Scan(&s))
	return s
}

// --- CreateGroup / CreateQueue ------------------------------------------------

func TestSetupDB_CreateGroupPersistsFields(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	id, err := svc.CreateGroup(ctx, "  Support Team  ", " helps ", 0)
	require.NoError(t, err)
	require.Greater(t, id, 0)
	name, comments, validID, createBy := "", "", 0, 0
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT name, comments, valid_id, create_by FROM groups WHERE id = ?`, id).Scan(&name, &comments, &validID, &createBy))
	assert.Equal(t, "Support Team", name, "name is trimmed")
	assert.Equal(t, "helps", comments)
	assert.Equal(t, 1, validID)
	assert.Equal(t, 1, createBy, "createBy 0 defaults to admin 1")

	_, err = svc.CreateGroup(ctx, "Support Team", "", 1)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")
	_, err = svc.CreateGroup(ctx, "   ", "", 1)
	require.ErrorContains(t, err, "group name is required")
	_, err = svc.CreateGroup(ctx, strings.Repeat("x", 256), "", 1)
	require.ErrorContains(t, err, "too long")
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM groups`))
}

func TestSetupDB_CreateQueueRequiresValidTeam(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	good := seedGroup(t, db, "Support", 1)
	disabled := seedGroup(t, db, "Retired", 2)

	_, err := svc.CreateQueue(ctx, "", good, "", 1)
	require.ErrorContains(t, err, "queue name is required")
	_, err = svc.CreateQueue(ctx, strings.Repeat("q", 201), good, "", 1)
	require.ErrorContains(t, err, "too long")
	_, err = svc.CreateQueue(ctx, "Q", 0, "", 1)
	require.ErrorContains(t, err, "queue requires a team")
	_, err = svc.CreateQueue(ctx, "Q", 999, "", 1)
	require.ErrorIs(t, err, ErrInvalidGroup)
	_, err = svc.CreateQueue(ctx, "Q", disabled, "", 1)
	require.ErrorIs(t, err, ErrInvalidGroup)
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM queue`), "rejected queues leave no rows")

	id, err := svc.CreateQueue(ctx, "  Support Queue  ", good, "c", 0)
	require.NoError(t, err)
	require.Greater(t, id, 0)
	var name string
	var groupID, sysAddr, validID int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT name, group_id, system_address_id, valid_id FROM queue WHERE id = ?`, id).Scan(&name, &groupID, &sysAddr, &validID))
	assert.Equal(t, "Support Queue", name)
	assert.Equal(t, good, groupID)
	assert.Equal(t, 1, sysAddr, "seed system-address default")
	assert.Equal(t, 1, validID)
}

// --- CreateAgent / AssignAgentToGroups ----------------------------------------

func TestSetupDB_CreateAgentGrantsGroups(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	g1 := seedGroup(t, db, "Support", 1)
	g2 := seedGroup(t, db, "Billing", 1)

	id, err := svc.CreateAgent(ctx, " ada ", "Ada", "Lovelace", "ada@example.com", []int{g1, g2}, 1)
	require.NoError(t, err)
	var pw, title string
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT pw, title FROM users WHERE id = ?`, id).Scan(&pw, &title))
	assert.Empty(t, pw, "new agents have no usable credential until an admin sets one")
	assert.Equal(t, "Agent", title)
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM group_user WHERE user_id = ? AND permission_key = 'rw'`, id))
	assert.Equal(t, g1, setupQueryInt(t, db, `SELECT group_id FROM group_user WHERE user_id = ? ORDER BY group_id LIMIT 1`, id))
}

func TestSetupDB_CreateAgentBadGroupRollsBackUser(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	good := seedGroup(t, db, "Support", 1)
	disabled := seedGroup(t, db, "Retired", 2)

	for _, tc := range []struct {
		name string
		gids []int
	}{
		{"nonexistent", []int{999}},
		{"disabled", []int{disabled}},
		{"zero", []int{0}},
		{"negative", []int{-1}},
		{"good then bad", []int{good, 999}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.CreateAgent(ctx, "ada-"+tc.name, "Ada", "L", "", tc.gids, 1)
			require.Error(t, err, tc.name)
			assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM users WHERE login = ?`, "ada-"+tc.name), "failed grant must roll the user back")
			assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM group_user WHERE user_id IN (SELECT id FROM users WHERE login LIKE 'ada-%')`), "no grants survive a rollback")
		})
	}
	// Duplicate login is reported, not silently overwritten.
	_, err := svc.CreateAgent(ctx, "ada-dup", "A", "L", "", []int{good}, 1)
	require.NoError(t, err)
	_, err = svc.CreateAgent(ctx, "ada-dup", "A", "L", "", []int{good}, 1)
	require.ErrorContains(t, err, "already exists")
	_, err = svc.CreateAgent(ctx, "  ", "A", "L", "", nil, 1)
	require.ErrorContains(t, err, "login is required")
}

func TestSetupDB_AssignAgentToGroupsIdempotentAndAtomic(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	uid := seedUser(t, db, "ada", 1)
	g1 := seedGroup(t, db, "Support", 1)
	g2 := seedGroup(t, db, "Billing", 1)
	disabled := seedGroup(t, db, "Retired", 2)

	require.NoError(t, svc.AssignAgentToGroups(ctx, uid, []int{g1, g2}, 1))
	require.NoError(t, svc.AssignAgentToGroups(ctx, uid, []int{g1, g2}, 1), "re-assigning must be idempotent")
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM group_user WHERE user_id = ? AND permission_key = 'rw'`, uid))

	require.Error(t, svc.AssignAgentToGroups(ctx, 999, []int{g1}, 1))
	require.ErrorContains(t, svc.AssignAgentToGroups(ctx, uid, nil, 1), "at least one team")
	require.ErrorIs(t, svc.AssignAgentToGroups(ctx, uid, []int{0}, 1), ErrInvalidGroup)

	// A bad group in the batch rolls back the good grant from the same call.
	require.ErrorIs(t, svc.AssignAgentToGroups(ctx, uid, []int{g1, disabled}, 1), ErrInvalidGroup)
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM group_user WHERE user_id = ?`, uid), "batch must not add partial grants")
}

// --- AssignQueueToGroup / customer company / SLA / service --------------------

func TestSetupDB_AssignQueueToGroup(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	g1 := seedGroup(t, db, "Support", 1)
	g2 := seedGroup(t, db, "Billing", 1)
	disabled := seedGroup(t, db, "Retired", 2)
	qid := seedQueue(t, db, "Q", g1, 1)

	require.NoError(t, svc.AssignQueueToGroup(ctx, qid, g2, 1))
	assert.Equal(t, g2, setupQueryInt(t, db, `SELECT group_id FROM queue WHERE id = ?`, qid))
	require.NoError(t, svc.AssignQueueToGroup(ctx, qid, g2, 1), "idempotent")
	assert.Equal(t, g2, setupQueryInt(t, db, `SELECT group_id FROM queue WHERE id = ?`, qid))

	require.Error(t, svc.AssignQueueToGroup(ctx, 999, g1, 1))
	require.ErrorIs(t, svc.AssignQueueToGroup(ctx, qid, disabled, 1), ErrInvalidGroup)
	assert.Equal(t, g2, setupQueryInt(t, db, `SELECT group_id FROM queue WHERE id = ?`, qid), "rejected reassign leaves owner unchanged")
	require.Error(t, svc.AssignQueueToGroup(ctx, 0, g1, 1))
	require.Error(t, svc.AssignQueueToGroup(ctx, qid, 0, 1))
}

func TestSetupDB_CreateCustomerCompany(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	require.NoError(t, svc.CreateCustomerCompany(ctx, " ACME ", " Acme Corp ", map[string]string{
		"street": "1 Main St", "city": "Springfield", "comments": "vip",
	}, 1))
	var street, city string
	var zip sql.NullString
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT street, zip, city FROM customer_company WHERE customer_id = 'ACME'`).Scan(&street, &zip, &city))
	assert.Equal(t, "1 Main St", street)
	assert.False(t, zip.Valid, "omitted optional fields are stored NULL, not empty strings")
	assert.Equal(t, "Springfield", city)

	require.ErrorContains(t, svc.CreateCustomerCompany(ctx, "ACME", "Other", nil, 1), "already exists")
	require.ErrorContains(t, svc.CreateCustomerCompany(ctx, "OTHER", "Acme Corp", nil, 1), "already exists", "company name is unique")
	require.ErrorContains(t, svc.CreateCustomerCompany(ctx, "", "X", nil, 1), "customer_id is required")
	require.ErrorContains(t, svc.CreateCustomerCompany(ctx, "X", " ", nil, 1), "customer name is required")
	require.ErrorContains(t, svc.CreateCustomerCompany(ctx, strings.Repeat("c", 201), "X", nil, 1), "too long")
}

func TestSetupDB_CreateSLAServiceAndLink(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	slaID, err := svc.CreateSLA(ctx, " Standard ", 60, 480, 0)
	require.NoError(t, err)
	assert.Equal(t, "Standard", setupQueryString(t, db, `SELECT name FROM sla WHERE id = ?`, slaID))
	assert.Equal(t, "Default", setupQueryString(t, db, `SELECT calendar_name FROM sla WHERE id = ?`, slaID))
	assert.Equal(t, 60, setupQueryInt(t, db, `SELECT first_response_time FROM sla WHERE id = ?`, slaID))
	assert.Equal(t, 480, setupQueryInt(t, db, `SELECT solution_time FROM sla WHERE id = ?`, slaID))

	_, err = svc.CreateSLA(ctx, "Standard", 1, 1, 1)
	require.ErrorContains(t, err, "already exists")
	_, err = svc.CreateSLA(ctx, "Bad", -1, 10, 1)
	require.ErrorContains(t, err, "non-negative")
	_, err = svc.CreateSLA(ctx, " ", 1, 1, 1)
	require.ErrorContains(t, err, "sla name is required")

	svcID, err := svc.CreateService(ctx, "Acme Service", 1)
	require.NoError(t, err)
	require.NoError(t, svc.LinkServiceSLA(ctx, svcID, slaID))
	require.NoError(t, svc.LinkServiceSLA(ctx, svcID, slaID), "duplicate link is idempotent")
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM service_sla WHERE service_id = ? AND sla_id = ?`, svcID, slaID))
	require.ErrorContains(t, svc.LinkServiceSLA(ctx, 0, slaID), "required")
	_, err = svc.CreateService(ctx, "Acme Service", 1)
	require.ErrorContains(t, err, "already exists")
}

func TestSetupDB_AssignGroupsToCustomerIdempotent(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	g1 := seedGroup(t, db, "Support", 1)
	require.NoError(t, svc.CreateCustomerCompany(ctx, "ACME", "Acme", nil, 1))

	require.NoError(t, svc.AssignGroupsToCustomer(ctx, "ACME", []int{g1}, 1))
	require.NoError(t, svc.AssignGroupsToCustomer(ctx, "ACME", []int{g1}, 1), "re-run must not stack duplicate rows")
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM group_customer WHERE customer_id = 'ACME' AND group_id = ?`, g1))
	assert.Equal(t, "rw", setupQueryString(t, db, `SELECT permission_key FROM group_customer WHERE customer_id = 'ACME'`))
	assert.Equal(t, "Ticket", setupQueryString(t, db, `SELECT permission_context FROM group_customer WHERE customer_id = 'ACME'`))

	require.ErrorIs(t, svc.AssignGroupsToCustomer(ctx, "ACME", []int{999}, 1), ErrInvalidGroup)
	require.ErrorIs(t, svc.AssignGroupsToCustomer(ctx, "ACME", []int{0}, 1), ErrInvalidGroup)
	require.ErrorContains(t, svc.AssignGroupsToCustomer(ctx, "", []int{g1}, 1), "customer_id is required")
}

func TestSetupDB_AssignServiceToCustomerUser(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	svcID, err := svc.CreateService(ctx, "Svc", 1)
	require.NoError(t, err)
	require.NoError(t, svc.AssignServiceToCustomerUser(ctx, " ada ", svcID, 1))
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM service_customer_user WHERE customer_user_login = 'ada' AND service_id = ?`, svcID))
	require.ErrorContains(t, svc.AssignServiceToCustomerUser(ctx, "", svcID, 1), "required")
	require.ErrorContains(t, svc.AssignServiceToCustomerUser(ctx, "ada", 0, 1), "required")
}

// --- CreateMailAccount ----------------------------------------------------------

func TestSetupDB_CreateMailAccount(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	gid := seedGroup(t, db, "Support", 1)
	qid := seedQueue(t, db, "Q", gid, 1)

	for _, tc := range []struct {
		name string
		m    MailAccountInput
		want string
	}{
		{"no login", MailAccountInput{Host: "imap.x", Password: "p", QueueID: qid}, "login is required"},
		{"no host", MailAccountInput{Login: "a@x", Password: "p", QueueID: qid}, "host is required"},
		{"no password", MailAccountInput{Login: "a@x", Host: "imap.x", QueueID: qid}, "password is required"},
		{"no queue", MailAccountInput{Login: "a@x", Host: "imap.x", Password: "p"}, "destination queue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.CreateMailAccount(ctx, tc.m, 1)
			require.ErrorContains(t, err, tc.want)
		})
	}
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM mail_account`))

	id, err := svc.CreateMailAccount(ctx, MailAccountInput{
		Login: " support@x.example ", Password: "s3cret", Host: " imap.x.example ", QueueID: qid, Trusted: true, IMAPFolder: "INBOX",
	}, 1)
	require.NoError(t, err)
	var login, host, acctType, folder string
	var trusted int
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT login, host, account_type, imap_folder, trusted FROM mail_account WHERE id = ?`, id).Scan(&login, &host, &acctType, &folder, &trusted))
	assert.Equal(t, "support@x.example", login)
	assert.Equal(t, "imap.x.example", host)
	assert.Equal(t, "IMAP", acctType, "account type defaults to IMAP")
	assert.Equal(t, "INBOX", folder)
	assert.Equal(t, 1, trusted)
}

// --- SuggestCustomerID / nil-db guards -----------------------------------------

func TestSetupDB_SuggestCustomerID(t *testing.T) {
	assert.Equal(t, "ACME-CORPORATION", SuggestCustomerID("Acme Corporation"))
	assert.Equal(t, "SMITH-CO", SuggestCustomerID("Smith & Co."))
	assert.Equal(t, "TECH-IT-SOLUTIONS", SuggestCustomerID("Tech/IT_Solutions"))
	assert.Equal(t, "", SuggestCustomerID("   "))
	assert.Equal(t, "", SuggestCustomerID("!!!"))
	assert.Len(t, SuggestCustomerID(strings.Repeat("a", 60)), 50)
}

func TestSetupDB_NilDBGuards(t *testing.T) {
	ctx := context.Background()
	svc := NewSetupAssistantService(nil, nil)
	_, err := svc.Recce(ctx)
	require.ErrorContains(t, err, "database unavailable")
	assert.False(t, svc.IsSetupComplete(ctx))
	require.ErrorContains(t, svc.MarkSetupComplete(ctx), "database unavailable")
	res := svc.ExecuteWizard(ctx, WizardRequest{Groups: []GroupInput{{Name: "G"}}})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "database unavailable")
	assert.Empty(t, res.Created)
	onb := svc.OnboardCustomer(ctx, OnboardCustomerRequest{Name: "Acme"})
	assert.False(t, onb.Success)
	assert.Contains(t, onb.Error, "database unavailable")
}
