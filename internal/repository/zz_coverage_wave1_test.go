package repository

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	platformmodels "github.com/goatkit/goatflow/internal/platform/models"
)

// zzRepoDB builds a fresh in-memory SQLite database with the superset of
// tables the zero-coverage repositories query, so each test is a real
// functional round-trip (insert via the repository, read back, assert state)
// rather than a mock expectation.
func zzRepoDB(t *testing.T) *sql.DB {
	t.Helper()
	name := "zzrepotest-" + strings.ReplaceAll(t.Name(), "/", "-")
	db, err := sql.Open("sqlite3_repotest", "file:"+name+"?mode=memory&cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })

	ddl := []string{
		`CREATE TABLE acl (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, comments TEXT, description TEXT, valid_id INTEGER NOT NULL DEFAULT 1, stop_after_match INTEGER, config_match BLOB, config_change BLOB, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE article (id INTEGER PRIMARY KEY AUTOINCREMENT, ticket_id INTEGER, article_sender_type_id INTEGER, communication_channel_id INTEGER, is_visible_for_customer INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE article_data_mime (article_id INTEGER PRIMARY KEY, a_subject TEXT, a_body TEXT, a_content_type TEXT, content_path TEXT, a_message_id TEXT, a_in_reply_to TEXT, a_references TEXT, incoming_time INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE article_sender_type (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1)`,
		`CREATE TABLE article_color (name TEXT, color TEXT)`,
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY AUTOINCREMENT, tn TEXT UNIQUE, title TEXT, queue_id INTEGER, ticket_state_id INTEGER, ticket_priority_id INTEGER, archive_flag INTEGER DEFAULT 0, until_time INTEGER DEFAULT 0, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE mail_account (id INTEGER PRIMARY KEY AUTOINCREMENT, login TEXT, pw TEXT, host TEXT, account_type TEXT, queue_id INTEGER, trusted INTEGER, imap_folder TEXT, comments TEXT, valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE generic_agent_jobs (job_name TEXT, job_key TEXT, job_value TEXT)`,
		`CREATE TABLE groups (id INTEGER PRIMARY KEY, name TEXT NOT NULL, comments TEXT, valid_id INTEGER NOT NULL DEFAULT 1, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE group_user (user_id INTEGER, group_id INTEGER, permission_key TEXT, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER, UNIQUE(user_id, group_id, permission_key))`,
		`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, login TEXT, pw TEXT, title TEXT, first_name TEXT, last_name TEXT, valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE group_customer_user (group_id INTEGER, user_id TEXT)`,
		`CREATE TABLE gk_org_plugin_access (id INTEGER PRIMARY KEY AUTOINCREMENT, org_id INTEGER, plugin_name TEXT, group_id INTEGER, create_time DATETIME, create_by INTEGER)`,
		`CREATE TABLE gk_identity_provider (id INTEGER PRIMARY KEY AUTOINCREMENT, org_id INTEGER, name TEXT, provider_type TEXT, client_id TEXT, client_secret TEXT, signing_cert TEXT, private_key TEXT, entity_id TEXT, acs_url TEXT, idp_metadata_xml TEXT, discovery_url TEXT, scopes TEXT, user_claim_email TEXT, user_claim_name TEXT, user_claim_groups TEXT, enabled INTEGER, auto_provision INTEGER, user_table TEXT, auto_add_to_group TEXT, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE sessions (session_id TEXT, data_key TEXT, data_value TEXT, serialized INTEGER)`,
		`CREATE TABLE gi_webservice_config (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, config BLOB, valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE gi_webservice_config_history (id INTEGER PRIMARY KEY AUTOINCREMENT, config_id INTEGER, config BLOB, config_md5 TEXT, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE postmaster_filter (f_name TEXT, f_stop INTEGER, f_type TEXT, f_key TEXT, f_value TEXT, f_not INTEGER)`,
		`CREATE TABLE ticket_priority (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, valid_id INTEGER DEFAULT 1, color TEXT, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE ticket_state (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, type_id INTEGER, comments TEXT, valid_id INTEGER DEFAULT 1, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE roles (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT, comments TEXT, valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE role_user (user_id INTEGER, role_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE group_role (group_id INTEGER, role_id INTEGER)`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE time_accounting (id INTEGER PRIMARY KEY AUTOINCREMENT, ticket_id INTEGER, article_id INTEGER, time_unit REAL, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	}
	for _, stmt := range ddl {
		// sql-converted: sqlite-only test fixture
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}
	return db
}

func zzGroupID(g *models.Group) uint { return uint(g.ID.(int64)) }

func zzNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

// --- ACL ---

func TestZZACLRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewACLRepository(db)
	now := zzNow()
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO acl (name, comments, description, valid_id, stop_after_match, config_match, config_change, create_time, create_by, change_time, change_by) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
		"zz-valid", "c1", "d1", 1, 1,
		`{"Properties":{"Queue":{"ID":["1","2"]}}}`, `{"Possible":{"Action":["AgentTicketNote"]}}`,
		now, 1, now, 1)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO acl (name, comments, description, valid_id, stop_after_match, config_match, config_change, create_time, create_by, change_time, change_by) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
		"zz-invalid", nil, nil, 2, 0, nil, nil, now, 1, now, 1)
	require.NoError(t, err)
	// Malformed JSON must not fail the listing (parse helpers fall back).
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO acl (name, comments, description, valid_id, stop_after_match, config_match, config_change, create_time, create_by, change_time, change_by) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
		"zz-badjson", nil, nil, 1, 0, `{not json`, `{also bad`, now, 1, now, 1)
	require.NoError(t, err)

	valid, err := repo.GetValidACLs(context.Background())
	require.NoError(t, err)
	require.Len(t, valid, 2, "only valid_id=1 rows")
	assert.Equal(t, "zz-badjson", valid[0].Name, "ordered by name")
	assert.Equal(t, "zz-valid", valid[1].Name)
	assert.True(t, valid[1].StopAfterMatch)
	require.NotNil(t, valid[1].Comments)
	assert.Equal(t, "c1", *valid[1].Comments)
	require.NotNil(t, valid[1].ConfigMatch)
	assert.Equal(t, []string{"1", "2"}, valid[1].ConfigMatch.Properties["Queue"]["ID"])
	require.NotNil(t, valid[1].ConfigChange)
	assert.Equal(t, []string{"AgentTicketNote"}, valid[1].ConfigChange.Possible["Action"][""])

	all, err := repo.GetAllACLs(context.Background())
	require.NoError(t, err)
	assert.Len(t, all, 3)

	byName, err := repo.GetACLByName(context.Background(), "zz-valid")
	require.NoError(t, err)
	assert.True(t, byName.StopAfterMatch)
	_, err = repo.GetACLByName(context.Background(), "nope")
	require.Error(t, err)

	byID, err := repo.GetACL(context.Background(), valid[1].ID)
	require.NoError(t, err)
	assert.Equal(t, "zz-valid", byID.Name)
	_, err = repo.GetACL(context.Background(), 9999)
	require.Error(t, err)
}

// --- Article reads ---

func TestZZArticleRepositoryReads(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewArticleRepository(db)
	now := zzNow()
	// sql-converted: sqlite-only test fixture
	_, err := db.Exec(`INSERT INTO ticket (id, tn, queue_id, create_time, create_by, change_time, change_by) VALUES (10,'T-10',1,?,?,?,?)`, now, 1, now, 1)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO article (id, ticket_id, article_sender_type_id, communication_channel_id, is_visible_for_customer, create_time, create_by, change_time, change_by) VALUES (?,?,?,?,?,?,?,?,?)`), 1, 10, 3, 1, 1, now, 1, now, 1)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO article_data_mime (article_id, a_subject, a_body, a_content_type, content_path, a_message_id, incoming_time, create_time, create_by, change_time, change_by) VALUES (?,?,?,?,?,?,?,?,?,?,?)`),
		1, "Hello", "body text", "text/plain; charset=utf-8", "/path/1", "<m1@x>", 100, now, 1, now, 1)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO article (id, ticket_id, article_sender_type_id, communication_channel_id, is_visible_for_customer, create_time, create_by, change_time, change_by) VALUES (?,?,?,?,?,?,?,?,?)`), 2, 10, 1, 1, 0, now.Add(time.Hour), 1, now.Add(time.Hour), 1)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO article_data_mime (article_id, a_subject, a_body, a_content_type, incoming_time, create_time, create_by, change_time, change_by) VALUES (?,?,?,?,?,?,?,?,?)`),
		2, "Internal", "secret", "text/html; charset=iso-8859-1", 200, now.Add(time.Hour), 1, now.Add(time.Hour), 1)
	require.NoError(t, err)

	got, err := repo.GetByID(1)
	require.NoError(t, err)
	assert.Equal(t, "Hello", got.Subject)
	assert.Equal(t, "body text", got.Body)
	assert.Equal(t, "text/plain; charset=utf-8", got.MimeType)
	require.NotNil(t, got.ContentPath)
	assert.Equal(t, "/path/1", *got.ContentPath)
	_, err = repo.GetByID(9999)
	require.ErrorContains(t, err, "article not found")

	visible, err := repo.GetByTicketID(10, false)
	require.NoError(t, err)
	require.Len(t, visible, 1, "internal articles excluded when includeInternal=false")
	assert.Equal(t, 1, visible[0].ID)
	all, err := repo.GetByTicketID(10, true)
	require.NoError(t, err)
	assert.Len(t, all, 2)

	latest, err := repo.GetLatestArticleForTicket(10)
	require.NoError(t, err)
	require.NotNil(t, latest)
	assert.Equal(t, 2, latest.ID)
	assert.Equal(t, "text/html", latest.BodyType)
	assert.Equal(t, "iso-8859-1", latest.Charset, "deriveBodyMeta must extract charset")
	latestCust, err := repo.GetLatestCustomerArticleForTicket(10)
	require.NoError(t, err)
	require.NotNil(t, latestCust)
	assert.Equal(t, 1, latestCust.ID, "sender type 3 is customer")
	none, err := repo.GetLatestArticleForTicket(4242)
	require.NoError(t, err)
	assert.Nil(t, none, "no articles -> (nil, nil)")

	tk, err := repo.FindTicketByMessageID(context.Background(), " <m1@x> ")
	require.NoError(t, err)
	require.NotNil(t, tk)
	assert.Equal(t, "T-10", tk.TicketNumber)
	assert.Equal(t, 1, tk.QueueID)
	blank, err := repo.FindTicketByMessageID(context.Background(), "  ")
	require.NoError(t, err)
	assert.Nil(t, blank)
	missing, err := repo.FindTicketByMessageID(context.Background(), "<none@x>")
	require.NoError(t, err)
	assert.Nil(t, missing)

	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO article_sender_type (id, name, valid_id) VALUES (1,'agent',1),(3,'customer',1),(9,'hidden',2)`)
	require.NoError(t, err)
	// sql-converted: SQLite-only test fixture
	_, err = db.Exec(`INSERT INTO article_color (name, color) VALUES ('agent','#111111'),('customer','#222222')`)
	require.NoError(t, err)
	colors, err := repo.GetSenderTypeColors()
	require.NoError(t, err)
	assert.Equal(t, "#111111", colors[1])
	assert.Equal(t, "#222222", colors[3])
	_, ok := colors[9]
	assert.False(t, ok, "invalid sender types excluded")

	bt, cs := deriveBodyMeta("")
	assert.Equal(t, "text/plain", bt)
	assert.Equal(t, "utf-8", cs)
	bt, cs = deriveBodyMeta("application/json")
	assert.Equal(t, "application/json", bt)
	bt, cs = deriveBodyMeta("text/html; charset=windows-1252")
	assert.Equal(t, "text/html", bt)
	assert.Equal(t, "windows-1252", cs)
	bt, _ = deriveBodyMeta("garbage;;;")
	assert.Equal(t, "text/plain", bt, "unparseable media type falls back")
}

// --- Email account ---

func TestZZEmailAccountRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewEmailAccountRepository(db)

	_, err := repo.Create(nil)
	require.Error(t, err)
	_, err = repo.Create(&models.EmailAccount{Login: "x"})
	require.ErrorContains(t, err, "password is required")
	_, err = repo.Create(&models.EmailAccount{Login: "x", PasswordEncrypted: "p", Host: "h", AccountType: "imap", DispatchingMode: "queue"})
	require.ErrorContains(t, err, "queue_id required")

	id, err := repo.Create(&models.EmailAccount{
		Login: "zz@example.com", PasswordEncrypted: "secret", Host: "mail.example.com",
		AccountType: "imap", QueueID: 7, Trusted: true, DispatchingMode: "queue", ValidID: 1,
	})
	require.NoError(t, err)
	require.NotZero(t, id)

	got, err := repo.GetByID(id)
	require.NoError(t, err)
	assert.Equal(t, "zz@example.com", got.Login)
	assert.Equal(t, 7, got.QueueID)
	assert.Equal(t, "queue", got.DispatchingMode)
	assert.True(t, got.Trusted)
	assert.True(t, got.IsActive)
	_, err = repo.GetByID(9999)
	require.ErrorContains(t, err, "not found")
	byLogin, err := repo.GetByLogin("zz@example.com")
	require.NoError(t, err)
	assert.Equal(t, id, byLogin.ID)
	byEmail, err := repo.GetByEmail("zz@example.com")
	require.NoError(t, err)
	assert.Equal(t, id, byEmail.ID)
	_, err = repo.GetByLogin("missing@example.com")
	require.Error(t, err)

	// Regression: Update previously shifted every column by one (ID written
	// as login, ...). Round-trip must preserve identity and change fields.
	got.Login = "zz2@example.com"
	got.Host = "mail2.example.com"
	got.QueueID = 8
	got.ValidID = 2
	require.NoError(t, repo.Update(got))
	after, err := repo.GetByID(id)
	require.NoError(t, err)
	assert.Equal(t, "zz2@example.com", after.Login)
	assert.Equal(t, "mail2.example.com", after.Host)
	assert.Equal(t, 8, after.QueueID)
	assert.Equal(t, 2, after.ValidID, "update must target the same row")
	assert.Equal(t, "secret", after.PasswordEncrypted)

	// "from" dispatching mode forces queue_id 0 on write.
	id2, err := repo.Create(&models.EmailAccount{
		Login: "from@example.com", PasswordEncrypted: "p", Host: "h",
		AccountType: "pop3", DispatchingMode: "from", ValidID: 1,
	})
	require.NoError(t, err)
	got2, err := repo.GetByID(id2)
	require.NoError(t, err)
	assert.Equal(t, 0, got2.QueueID)
	assert.Equal(t, "from", got2.DispatchingMode)
	assert.Equal(t, "POP3", got2.AccountType, "account type normalized")

	active, err := repo.GetActiveAccounts()
	require.NoError(t, err)
	assert.Len(t, active, 1, "only valid_id=1 accounts listed")
	assert.Equal(t, id2, active[0].ID)

	require.Error(t, repo.Update(nil))
	require.NoError(t, repo.Delete(id2))
	_, err = repo.GetByID(id2)
	require.Error(t, err)
	require.NoError(t, repo.Delete(12345), "delete of missing row is a no-op")

	// CreateTx on a caller-owned transaction.
	tx, err := db.Begin()
	require.NoError(t, err)
	txID, err := repo.CreateTx(tx, &models.EmailAccount{Login: "tx@example.com", PasswordEncrypted: "p", Host: "h", AccountType: "imap", QueueID: 1})
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	_, err = repo.GetByID(txID)
	require.NoError(t, err)
}

// --- Generic agent ---

func TestZZGenericAgentRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewGenericAgentRepository(db)
	// sql-converted: SQLite-only test fixture
	_, err := db.Exec(`INSERT INTO generic_agent_jobs (job_name, job_key, job_value) VALUES ('zz-job','Valid','1'),('zz-job','ScheduleLastRun','2026-01-02T03:04:05Z'),('zz-off','Valid','0')`)
	require.NoError(t, err)

	job, err := repo.GetJob(context.Background(), "zz-job")
	require.NoError(t, err)
	assert.True(t, job.Valid)
	assert.Equal(t, "1", job.Config["Valid"])
	require.NotNil(t, job.LastRunAt)
	assert.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), *job.LastRunAt)
	_, err = repo.GetJob(context.Background(), "missing")
	require.ErrorIs(t, err, sql.ErrNoRows)

	valid, err := repo.GetValidJobs(context.Background())
	require.NoError(t, err)
	require.Len(t, valid, 1)
	assert.Equal(t, "zz-job", valid[0].Name)
	all, err := repo.GetAllJobs(context.Background())
	require.NoError(t, err)
	assert.Len(t, all, 2)

	exists, err := repo.JobExists(context.Background(), "zz-job")
	require.NoError(t, err)
	assert.True(t, exists)
	exists, err = repo.JobExists(context.Background(), "nope")
	require.NoError(t, err)
	assert.False(t, exists)

	require.NoError(t, repo.SetConfigValue(context.Background(), "zz-job", "ScheduleDays", "1,2"))
	got, err := repo.GetJob(context.Background(), "zz-job")
	require.NoError(t, err)
	assert.Equal(t, "1,2", got.Config["ScheduleDays"])
	require.NoError(t, repo.SetConfigValue(context.Background(), "zz-job", "ScheduleDays", "3"))
	got, err = repo.GetJob(context.Background(), "zz-job")
	require.NoError(t, err)
	assert.Equal(t, "3", got.Config["ScheduleDays"], "set replaces, not duplicates")

	run := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	require.NoError(t, repo.UpdateLastRun(context.Background(), "zz-job", run))
	got, err = repo.GetJob(context.Background(), "zz-job")
	require.NoError(t, err)
	require.NotNil(t, got.LastRunAt)
	assert.Equal(t, run, *got.LastRunAt)
}

// --- Group SQL ---

func TestZZGroupSQLRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewGroupRepository(db)
	now := zzNow()

	require.Error(t, repo.Create(nil))
	require.Error(t, repo.Create(&models.Group{Name: "  "}))
	g := &models.Group{Name: "zz-team", Comments: "wave1", ValidID: 1, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.Create(g))
	require.NotZero(t, g.ID)
	require.False(t, g.CreateTime.IsZero())

	byID, err := repo.GetByID(zzGroupID(g))
	require.NoError(t, err)
	assert.Equal(t, "zz-team", byID.Name)
	_, err = repo.GetByID(9999)
	require.ErrorContains(t, err, "group not found")
	if !database.IsMySQL() {
		byName, err := repo.GetByName("zz-team")
		require.NoError(t, err)
		assert.Equal(t, g.ID, byName.ID)
		_, err = repo.GetByName("missing")
		require.Error(t, err)
	}
	_, err = repo.GetByName("   ")
	require.Error(t, err)

	// CreateTx + Update + List.
	tx, err := db.Begin()
	require.NoError(t, err)
	txG := &models.Group{Name: "zz-tx", ValidID: 1, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.CreateTx(tx, txG))
	require.NoError(t, tx.Commit())
	require.NotZero(t, txG.ID)

	byID.Comments = "updated"
	byID.ValidID = 2
	require.NoError(t, repo.Update(byID))
	reloaded, err := repo.GetByID(zzGroupID(g))
	require.NoError(t, err)
	assert.Equal(t, "updated", reloaded.Comments)
	assert.Equal(t, 2, reloaded.ValidID)
	assert.Error(t, repo.Update(&models.Group{ID: 9999, Name: "x", ValidID: 1}))

	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 2)

	// Membership.
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO users (id, login, first_name, last_name, valid_id, create_time, create_by, change_time, change_by) VALUES (42,'zzuser','Zed','Zee',1,?,?,?,?)`), now, 1, now, 1)
	require.NoError(t, err)
	// Membership against the still-valid tx group (g was set invalid above).
	require.NoError(t, repo.AddUserToGroup(42, zzGroupID(txG)))
	require.NoError(t, repo.AddUserToGroup(42, zzGroupID(txG)), "idempotent")
	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT COUNT(*) FROM group_user WHERE user_id=42 AND group_id=?`), txG.ID).Scan(&count))
	assert.Equal(t, 1, count)
	names, err := repo.GetUserGroups(42)
	require.NoError(t, err)
	assert.Equal(t, []string{"zz-tx"}, names)
	members, err := repo.GetGroupMembers(zzGroupID(txG))
	require.NoError(t, err)
	require.Len(t, members, 1)
	assert.Equal(t, "zzuser", members[0].Login)
	require.NoError(t, repo.RemoveUserFromGroup(42, zzGroupID(txG)))
	assert.Error(t, repo.RemoveUserFromGroup(42, zzGroupID(txG)))

	require.Error(t, repo.Delete(9999))
	require.NoError(t, repo.Delete(zzGroupID(g)))
	_, err = repo.GetByID(zzGroupID(g))
	require.Error(t, err)
}

// --- User ---

func TestZZUserRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewUserRepository(db)
	now := zzNow()
	// sql-converted: sqlite-only test fixture
	_, err := db.Exec(`INSERT INTO groups (id, name, valid_id, create_time, create_by, change_time, change_by) VALUES (1,'admin',1,?,?,?,?), (2,'users',1,?,?,?,?)`, now, 1, now, 1, now, 1, now, 1)
	require.NoError(t, err)

	u := &models.User{
		Login: "zzagent", Password: "hash", Title: strings.Repeat("T", 60),
		FirstName: "Zed", LastName: "Zee", ValidID: 1,
		CreateTime: now, CreateBy: 1, ChangeTime: now, ChangeBy: 1,
	}
	require.NoError(t, repo.Create(u))
	require.NotZero(t, u.ID)
	assert.Len(t, u.Title, 50, "title truncated to varchar(50)")

	got, err := repo.GetByID(u.ID)
	require.NoError(t, err)
	assert.Equal(t, "zzagent", got.Login)
	assert.Equal(t, "hash", got.Password)
	assert.Equal(t, "zzagent", got.Email)
	assert.Equal(t, "Agent", got.Role)
	_, err = repo.GetByID(9999)
	require.ErrorContains(t, err, "user not found")
	_, err = repo.GetByEmail("zzagent")
	require.ErrorContains(t, err, "not supported")

	// Regression: Update previously wrote ID into login and shifted every
	// column. Round-trip must change fields and keep identity.
	got.Login = "zzagent2"
	got.FirstName = "Zeddy"
	got.ValidID = 1
	require.NoError(t, repo.Update(got))
	after, err := repo.GetByID(u.ID)
	require.NoError(t, err)
	assert.Equal(t, "zzagent2", after.Login)
	assert.Equal(t, "Zeddy", after.FirstName)
	assert.Equal(t, "hash", after.Password, "password must not be overwritten by shifted title")
	assert.Error(t, repo.Update(&models.User{ID: 9999, Login: "ghost", ValidID: 1}))

	// GetByLogin resolves role from group membership (admin wins).
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by) VALUES (?,2,'rw',?,?,?,?)`), u.ID, now, 1, now, 1)
	require.NoError(t, err)
	byLogin, err := repo.GetByLogin("zzagent2")
	require.NoError(t, err)
	assert.Equal(t, "Agent", byLogin.Role)
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by) VALUES (?,1,'rw',?,?,?,?)`), u.ID, now, 1, now, 1)
	require.NoError(t, err)
	byLogin, err = repo.GetByLogin("zzagent2")
	require.NoError(t, err)
	assert.Equal(t, "Admin", byLogin.Role)
	_, err = repo.GetByLogin("no-such-user")
	require.Error(t, err)

	require.NoError(t, repo.UpdateProfile(u.ID, "First", "Last", "Boss", 1, now))
	after, err = repo.GetByID(u.ID)
	require.NoError(t, err)
	assert.Equal(t, "First", after.FirstName)
	assert.Equal(t, "Boss", after.Title)
	assert.Error(t, repo.UpdateProfile(9999, "a", "b", "c", 1, now))

	require.NoError(t, repo.SetValidID(u.ID, 2, 1, now))
	_, err = repo.GetByLogin("zzagent2")
	require.Error(t, err, "valid_id=2 hides user from GetByLogin")
	require.NoError(t, repo.SetValidID(u.ID, 1, 1, now))
	assert.Error(t, repo.SetValidID(9999, 1, 1, now))

	groups, err := repo.GetUserGroups(u.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"admin", "users"}, groups)

	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 1)
	withGroups, err := repo.ListWithGroups()
	require.NoError(t, err)
	require.Len(t, withGroups, 1)
	assert.ElementsMatch(t, []string{"admin", "users"}, withGroups[0].Groups)

	// CreateTx inside a transaction.
	tx, err := db.Begin()
	require.NoError(t, err)
	txU := &models.User{Login: "txtest", Password: "h", FirstName: "T", LastName: "X", ValidID: 1, CreateTime: now, CreateBy: 1, ChangeTime: now, ChangeBy: 1}
	require.NoError(t, repo.CreateTx(tx, txU))
	require.NoError(t, tx.Commit())
	require.NotZero(t, txU.ID)

	assert.Error(t, repo.Delete(9999))
	require.NoError(t, repo.Delete(txU.ID))
	_, err = repo.GetByID(txU.ID)
	require.Error(t, err)
}

// --- Permission repository (SQLite-safe paths) ---

func TestZZPermissionRepositoryReadsAndReplace(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewPermissionRepository(db)
	now := zzNow()
	for _, id := range []int{1, 2} {
		// sql-converted: sqlite-only test fixture
		_, err := db.Exec(`INSERT INTO users (id, login, valid_id, create_time, create_by, change_time, change_by) VALUES (?, 'u'||?, 1, ?, 1, ?, 1)`, id, id, now, now)
		require.NoError(t, err)
	}
	// sql-converted: sqlite-only test fixture
	_, err := db.Exec(`INSERT INTO groups (id, name, valid_id, create_time, create_by, change_time, change_by) VALUES (5,'g5',1,?,?,?,?)`, now, 1, now, 1)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by) VALUES (1,5,'rw',?,?,?,?),(1,5,'ro',?,?,?,?),(2,5,'rw',?,?,?,?)`, now, 1, now, 1, now, 1, now, 1, now, 1, now, 1)
	require.NoError(t, err)

	perms, err := repo.GetUserPermissions(1)
	require.NoError(t, err)
	assert.Equal(t, []string{"ro", "rw"}, perms[5])
	byGroup, err := repo.GetGroupPermissions(5)
	require.NoError(t, err)
	assert.Equal(t, []string{"rw"}, byGroup[2])

	matrix, err := repo.GetUserGroupMatrix(1, 5)
	require.NoError(t, err)
	assert.True(t, matrix["rw"])
	assert.True(t, matrix["ro"])
	assert.False(t, matrix["note"])
	matrix, err = repo.GetUserGroupMatrix(1, 99)
	require.NoError(t, err)
	assert.False(t, matrix["rw"])

	all, err := repo.GetAllUserGroupPermissions()
	require.NoError(t, err)
	assert.Len(t, all, 3)
	assert.Equal(t, 1, all[0].PermissionValue)

	// Replace copies source -> target exactly.
	require.NoError(t, repo.ReplaceUserPermissionsFrom(1, 2, 9))
	perms, err = repo.GetUserPermissions(2)
	require.NoError(t, err)
	assert.Equal(t, []string{"ro", "rw"}, perms[5])
	// sql-converted: SQLite-only test fixture
	_, err = db.Exec(`SELECT change_by FROM group_user WHERE user_id=2 AND group_id=5 LIMIT 1`)
	require.NoError(t, err)
	var changeBy int
	// sql-converted: SQLite-only test fixture
	require.NoError(t, db.QueryRow(`SELECT change_by FROM group_user WHERE user_id=2 AND group_id=5 LIMIT 1`).Scan(&changeBy))
	assert.Equal(t, 9, changeBy)
	assert.ErrorIs(t, repo.ReplaceUserPermissionsFrom(1, 9999, 9), ErrPermissionUserNotFound)

	// Remove + DeleteAll use plain DELETE.
	require.NoError(t, repo.RemoveUserGroupPermission(2, 5, "rw"))
	perms, err = repo.GetUserPermissions(2)
	require.NoError(t, err)
	assert.Equal(t, []string{"ro"}, perms[5])
	require.NoError(t, repo.DeleteAllForUser(2))
	perms, err = repo.GetUserPermissions(2)
	require.NoError(t, err)
	assert.Empty(t, perms)
}

// --- Plugin access ---

func TestZZPluginAccessRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewPluginAccessRepository(db)
	now := zzNow()
	// sql-converted: sqlite-only test fixture
	_, err := db.Exec(`INSERT INTO groups (id, name, valid_id, create_time, create_by, change_time, change_by) VALUES (7,'zzgroup',1,?,?,?,?)`, now, 1, now, 1)
	require.NoError(t, err)
	// sql-converted: SQLite-only test fixture
	_, err = db.Exec(`INSERT INTO group_customer_user (group_id, user_id) VALUES (7,'cust-1')`)
	require.NoError(t, err)

	has, err := repo.HasCustomerAccess(3, "zzplug", "cust-1")
	require.NoError(t, err)
	assert.False(t, has, "no binding yet")

	require.NoError(t, repo.ReplaceForOrgPlugin(3, "zzplug", 7, 1))
	has, err = repo.HasCustomerAccess(3, "zzplug", "cust-1")
	require.NoError(t, err)
	assert.True(t, has)
	has, err = repo.HasCustomerAccess(3, "zzplug", "other")
	require.NoError(t, err)
	assert.False(t, has)
	has, err = repo.HasCustomerAccess(99, "zzplug", "cust-1")
	require.NoError(t, err)
	assert.False(t, has)

	list, err := repo.ListForOrg(3)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "zzgroup", list[0].GroupName)
	assert.Equal(t, 7, list[0].GroupID)

	// Replace swaps the binding; groupID 0 disables.
	require.NoError(t, repo.ReplaceForOrgPlugin(3, "zzplug", 0, 2))
	list, err = repo.ListForOrg(3)
	require.NoError(t, err)
	assert.Empty(t, list)
}

// --- Session ---

func TestZZSessionRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewSessionRepository(db)
	now := time.Now()
	s := &models.Session{
		SessionID: "zz-sess-1", UserID: 7, UserLogin: "zz", UserType: "User",
		UserTitle: "Dr", UserFullName: "Zed Zee", CreateTime: now,
		LastRequest: now, RemoteAddr: "192.0.2.1", UserAgent: "test",
	}
	require.NoError(t, repo.Create(s))
	require.Error(t, repo.Create(&models.Session{}))

	got, err := repo.GetByID("zz-sess-1")
	require.NoError(t, err)
	assert.Equal(t, 7, got.UserID)
	assert.Equal(t, "zz", got.UserLogin)
	assert.Equal(t, "Dr", got.UserTitle)
	assert.Equal(t, "Zed Zee", got.UserFullName)
	assert.Equal(t, "192.0.2.1", got.RemoteAddr)
	assert.False(t, got.CreateTime.IsZero())
	assert.False(t, got.LastRequest.IsZero())
	_, err = repo.GetByID("missing")
	require.ErrorContains(t, err, "session not found")

	// Old + ChangeTime-format rows exercise parseTime fallbacks.
	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO sessions (session_id, data_key, data_value, serialized) VALUES ('zz-old','UserID','7',0),('zz-old','CreateTime','2026-01-02 03:04:05',0),('zz-old','ChangeTime','2026-01-02 03:04:05',0)`)
	require.NoError(t, err)
	old, err := repo.GetByID("zz-old")
	require.NoError(t, err)
	assert.Equal(t, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), old.LastRequest)

	byUser, err := repo.GetByUserID(7)
	require.NoError(t, err)
	assert.Len(t, byUser, 2)
	all, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, all, 2)

	require.NoError(t, repo.UpdateLastRequest("zz-sess-1"))
	assert.Error(t, repo.UpdateLastRequest("missing"))

	n, err := repo.DeleteByMaxAge(time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "only the old zz-old session expires by max age")
	_, err = repo.GetByID("zz-old")
	require.Error(t, err)

	// DeleteByUserID / Delete / DeleteExpired.
	n, err = repo.DeleteByUserID(7)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Error(t, repo.Delete("zz-sess-1"))
	require.NoError(t, repo.Create(s))
	n, err = repo.DeleteExpired(time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 0, n, "fresh LastRequest must not expire")
	// Backdate LastRequest directly; DeleteExpired must remove it.
	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`UPDATE sessions SET data_value = ? WHERE session_id = ? AND data_key = ?`,
		time.Now().Add(-3*time.Hour).Format(time.RFC3339), "zz-sess-1", models.SessionKeyLastRequest)
	require.NoError(t, err)
	n, err = repo.DeleteExpired(time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, err = repo.GetByID("zz-sess-1")
	require.Error(t, err)
	require.NoError(t, repo.Create(s))
	require.NoError(t, repo.Delete("zz-sess-1"))
}

// --- Webservice ---

func TestZZWebserviceRepository(t *testing.T) {
	ctx := context.Background()
	db := zzRepoDB(t)
	repo := NewWebserviceRepository(db)

	ws := &models.WebserviceConfig{
		Name: "zz-ws", ValidID: 1,
		Config: &models.WebserviceConfigData{
			Name:         "zz-ws",
			RemoteSystem: "https://example.test",
			Requester:    models.RequesterConfig{Invoker: map[string]models.InvokerConfig{"HTTP::POST": {}}},
		},
	}
	id, err := repo.Create(ctx, ws, 1)
	require.NoError(t, err)
	require.NotZero(t, id)
	ws.ID = id

	got, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "zz-ws", got.Name)
	require.NotNil(t, got.Config)
	assert.Equal(t, "https://example.test", got.Config.RemoteSystem)
	assert.Contains(t, got.Config.Requester.Invoker, "HTTP::POST")
	byName, err := repo.GetByName(ctx, "zz-ws")
	require.NoError(t, err)
	assert.Equal(t, id, byName.ID)
	_, err = repo.GetByID(ctx, 9999)
	require.Error(t, err)
	_, err = repo.GetByName(ctx, "nope")
	require.Error(t, err)

	exists, err := repo.Exists(ctx, "zz-ws")
	require.NoError(t, err)
	assert.True(t, exists)
	exists, err = repo.ExistsExcluding(ctx, "zz-ws", id)
	require.NoError(t, err)
	assert.False(t, exists)
	exists, err = repo.ExistsExcluding(ctx, "zz-ws", 12345)
	require.NoError(t, err)
	assert.True(t, exists)

	list, err := repo.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	valid, err := repo.ListValid(ctx)
	require.NoError(t, err)
	assert.Len(t, valid, 1)
	forField, err := repo.GetValidWebservicesForField(ctx)
	require.NoError(t, err)
	require.Len(t, forField, 1, "webservice with invoker qualifies")
	// Empty requester invoker disqualifies.
	ws.Config.Requester.Invoker = nil
	require.NoError(t, repo.Update(ctx, ws, 1))
	forField, err = repo.GetValidWebservicesForField(ctx)
	require.NoError(t, err)
	assert.Empty(t, forField)
	assert.ErrorIs(t, repo.Update(ctx, &models.WebserviceConfig{ID: 9999, Name: "ghost", Config: &models.WebserviceConfigData{}}, 1), sql.ErrNoRows)

	hist, err := repo.GetHistory(ctx, id)
	require.NoError(t, err)
	assert.Len(t, hist, 2, "create + update each recorded history")
	assert.Equal(t, id, hist[0].ConfigID)
	entry, err := repo.GetHistoryEntry(ctx, hist[0].ID)
	require.NoError(t, err)
	assert.Equal(t, id, entry.ConfigID)
	_, err = repo.GetHistoryEntry(ctx, 99999)
	require.Error(t, err)
	require.Error(t, repo.RestoreFromHistory(ctx, 99999, 1))
	require.NoError(t, repo.RestoreFromHistory(ctx, hist[0].ID, 1))

	require.NoError(t, repo.Delete(ctx, id))
	_, err = repo.GetByID(ctx, id)
	require.Error(t, err)
	assert.ErrorIs(t, repo.Delete(ctx, id), sql.ErrNoRows)
}

// --- Postmaster filter ---

func TestZZPostmasterFilterRepository(t *testing.T) {
	ctx := context.Background()
	db := zzRepoDB(t)
	repo := NewPostmasterFilterRepository(db)

	require.Error(t, repo.Create(ctx, nil))
	require.Error(t, repo.Create(ctx, &PostmasterFilter{}))
	require.Error(t, repo.Delete(ctx, "missing"))

	f := &PostmasterFilter{
		Name: "zz-filter", Stop: true,
		Matches: []FilterMatch{{Key: "From", Value: ".*@spam\\.test", Not: true}},
		Sets:    []FilterSet{{Key: "X-GoatFlow-Queue", Value: "3"}},
	}
	require.NoError(t, repo.Create(ctx, f))

	got, err := repo.Get(ctx, "zz-filter")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.True(t, got.Stop)
	require.Len(t, got.Matches, 1)
	assert.True(t, got.Matches[0].Not)
	assert.Equal(t, ".*@spam\\.test", got.Matches[0].Value)
	require.Len(t, got.Sets, 1)
	assert.Equal(t, "3", got.Sets[0].Value)
	_, err = repo.Get(ctx, "missing")
	require.ErrorIs(t, err, sql.ErrNoRows)

	list, err := repo.List(ctx)
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "zz-filter", list[0].Name)

	// Update replaces rules wholesale and can rename.
	require.NoError(t, repo.Update(ctx, "zz-filter", &PostmasterFilter{
		Name: "zz-filter2", Stop: false,
		Matches: []FilterMatch{{Key: "Subject", Value: "urgent"}},
	}))
	_, err = repo.Get(ctx, "zz-filter")
	require.ErrorIs(t, err, sql.ErrNoRows)
	got, err = repo.Get(ctx, "zz-filter2")
	require.NoError(t, err)
	assert.False(t, got.Stop)
	assert.Empty(t, got.Sets)
	require.Len(t, got.Matches, 1)
	assert.Equal(t, "Subject", got.Matches[0].Key)
	// Update without a name keeps the existing name.
	require.NoError(t, repo.Update(ctx, "zz-filter2", &PostmasterFilter{
		Sets: []FilterSet{{Key: "X-GoatFlow-Priority", Value: "5"}},
	}))
	got, err = repo.Get(ctx, "zz-filter2")
	require.NoError(t, err)
	require.Len(t, got.Sets, 1)
	assert.Empty(t, got.Matches)

	require.NoError(t, repo.Delete(ctx, "zz-filter2"))
	_, err = repo.Get(ctx, "zz-filter2")
	require.ErrorIs(t, err, sql.ErrNoRows)
}

// --- DB role ---

func TestZZDBRoleRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewDBRoleRepository(db)

	role := &models.DBRole{Name: "zz-role", Comments: "wave1", ValidID: 1, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.Create(role))
	require.NotZero(t, role.ID)
	require.False(t, role.CreateTime.IsZero())

	byID, err := repo.GetByID(role.ID)
	require.NoError(t, err)
	assert.Equal(t, "zz-role", byID.Name)
	_, err = repo.GetByID(9999)
	require.Error(t, err)
	byName, err := repo.GetByName("zz-role")
	require.NoError(t, err)
	assert.Equal(t, role.ID, byName.ID)
	_, err = repo.GetByName("missing")
	require.Error(t, err)
	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 1)

	byID.Name = "zz-role2"
	byID.Comments = ""
	require.NoError(t, repo.Update(byID))
	reloaded, err := repo.GetByID(role.ID)
	require.NoError(t, err)
	assert.Equal(t, "zz-role2", reloaded.Name)
	assert.Empty(t, reloaded.Comments)
	assert.Error(t, repo.Update(&models.DBRole{ID: 9999, Name: "x"}))

	// Membership: AddUserToRole is idempotent (touch, not duplicate).
	require.NoError(t, repo.AddUserToRole(11, role.ID, 1))
	require.NoError(t, repo.AddUserToRole(11, role.ID, 2))
	cnt, err := repo.GetUserCount(role.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, cnt)
	users, err := repo.ListRoleUsers(role.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{11}, users)
	userRoles, err := repo.ListUserRoles(11)
	require.NoError(t, err)
	require.Len(t, userRoles, 1)
	assert.Equal(t, "zz-role2", userRoles[0].Name)

	// SetRoleUsers / SetUserRoles replace wholesale.
	require.NoError(t, repo.SetRoleUsers(role.ID, []int{11, 12}, 3))
	cnt, err = repo.GetUserCount(role.ID)
	require.NoError(t, err)
	assert.Equal(t, 2, cnt)
	require.NoError(t, repo.SetUserRoles(11, []int{}, 3))
	users, err = repo.ListRoleUsers(role.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{12}, users)

	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO group_role (group_id, role_id) VALUES (5, ?)`, role.ID)
	require.NoError(t, err)
	gc, err := repo.GetGroupCount(role.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, gc)

	require.NoError(t, repo.RemoveUserFromRole(12, role.ID))
	cnt, err = repo.GetUserCount(role.ID)
	require.NoError(t, err)
	assert.Equal(t, 0, cnt)

	assert.Error(t, repo.Delete(9999))
	require.NoError(t, repo.Delete(role.ID))
	_, err = repo.GetByID(role.ID)
	require.Error(t, err)
}

func TestZZIdentityProviderRepository(t *testing.T) {
	db := zzRepoDB(t)
	repo := NewIdentityProviderRepository(db)
	now := zzNow()
	orgID := uint(5)
	p := &platformmodels.IdentityProvider{
		Name: "zz-idp", ProviderType: "oidc", ClientID: "cid", ClientSecret: "plain-secret",
		DiscoveryURL: "https://idp.test/.well-known", Scopes: "openid email",
		UserClaimEmail: "email", UserClaimName: "name", UserClaimGroups: "groups",
		Enabled: true, AutoProvision: true, UserTable: "users", AutoAddToGroup: "users",
		OrgID: &orgID, CreateTime: now, CreateBy: 1, ChangeTime: now, ChangeBy: 1,
	}
	require.NoError(t, repo.CreateProvider(p))
	require.NotZero(t, p.ID)

	got, err := repo.GetProvider(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "zz-idp", got.Name)
	assert.Equal(t, "plain-secret", got.ClientSecret, "no secure key configured -> legacy plain text round-trips")
	require.NotNil(t, got.OrgID)
	assert.Equal(t, uint(5), *got.OrgID)
	_, err = repo.GetProvider(9999)
	require.ErrorIs(t, err, ErrIdentityProviderNotFound)

	byOrg, err := repo.GetProvidersByOrg(5)
	require.NoError(t, err)
	require.Len(t, byOrg, 1)
	byOrg, err = repo.GetProvidersByOrg(99)
	require.NoError(t, err)
	assert.Empty(t, byOrg, "org-scoped provider not visible to other orgs")
	globals, err := repo.GetGlobalProviders()
	require.NoError(t, err)
	assert.Empty(t, globals)
	byType, err := repo.GetProviderByOrgAndType(5, "oidc")
	require.NoError(t, err)
	require.NotNil(t, byType)
	assert.Equal(t, p.ID, byType.ID)
	none, err := repo.GetProviderByOrgAndType(5, "saml")
	require.NoError(t, err)
	assert.Nil(t, none)

	// Global provider fallback.
	gp := &platformmodels.IdentityProvider{Name: "zz-global", ProviderType: "saml", ClientID: "g", Enabled: true, CreateTime: now, CreateBy: 1, ChangeTime: now, ChangeBy: 1}
	require.NoError(t, repo.CreateProvider(gp))
	byType, err = repo.GetProviderByOrgAndType(42, "saml")
	require.NoError(t, err)
	require.NotNil(t, byType)
	assert.Equal(t, gp.ID, byType.ID)
	globals, err = repo.GetGlobalProviders()
	require.NoError(t, err)
	assert.Len(t, globals, 1)

	got.Name = "zz-idp-renamed"
	got.ClientSecret = "rotated"
	require.NoError(t, repo.UpdateProvider(got))
	reloaded, err := repo.GetProvider(p.ID)
	require.NoError(t, err)
	assert.Equal(t, "zz-idp-renamed", reloaded.Name)
	assert.Equal(t, "rotated", reloaded.ClientSecret)

	all, err := repo.ListProviders()
	require.NoError(t, err)
	assert.Len(t, all, 2)
	require.NoError(t, repo.DeleteProvider(p.ID))
	_, err = repo.GetProvider(p.ID)
	require.ErrorIs(t, err, ErrIdentityProviderNotFound)
}
