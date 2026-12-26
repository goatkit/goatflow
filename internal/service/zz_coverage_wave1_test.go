package service

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

// zzSvcDB builds a fresh in-memory SQLite database for service-layer tests
// that exercise the real repositories (permissions, queue access, sessions).
func zzSvcDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:zzsvctest-"+strings.ReplaceAll(t.Name(), "/", "-")+"?mode=memory&cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	ddl := []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY AUTOINCREMENT, login TEXT, pw TEXT, title TEXT, first_name TEXT, last_name TEXT, valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE groups (id INTEGER PRIMARY KEY, name TEXT NOT NULL, comments TEXT, valid_id INTEGER NOT NULL DEFAULT 1, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE group_user (user_id INTEGER, group_id INTEGER, permission_key TEXT, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER, UNIQUE(user_id, group_id, permission_key))`,
		`CREATE TABLE queue (id INTEGER PRIMARY KEY, name TEXT, group_id INTEGER, valid_id INTEGER DEFAULT 1, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE roles (id INTEGER PRIMARY KEY, name TEXT, valid_id INTEGER DEFAULT 1, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE role_user (user_id INTEGER, role_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE group_role (group_id INTEGER, role_id INTEGER, permission_key TEXT, permission_value INTEGER)`,
		`CREATE TABLE sessions (session_id TEXT, data_key TEXT, data_value TEXT, serialized INTEGER)`,
		`CREATE TABLE ticket (id INTEGER PRIMARY KEY AUTOINCREMENT, tn TEXT, title TEXT, queue_id INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE article (id INTEGER PRIMARY KEY AUTOINCREMENT, ticket_id INTEGER, article_sender_type_id INTEGER, communication_channel_id INTEGER, is_visible_for_customer INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
		`CREATE TABLE article_data_mime (article_id INTEGER PRIMARY KEY, a_from TEXT, a_to TEXT, a_subject TEXT, a_body TEXT, a_content_type TEXT, incoming_time INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`,
	}
	for _, stmt := range ddl {
		// sql-converted: sqlite-only test fixture
		_, err := db.Exec(stmt)
		require.NoError(t, err, stmt)
	}
	return db
}

func intToStr(v int) string {
	if v == 0 {
		return "0"
	}
	s := ""
	for v > 0 {
		s = string(rune('0'+v%10)) + s
		v /= 10
	}
	return s
}

// zzRealDB returns the shared test database for repositories whose SQL is
// driver-specific (ConvertUpsert). Seeds use unique suffixes and are cleaned
// up by the caller-registered helper.
func zzRealDB(t *testing.T) *sql.DB {
	t.Helper()
	require.NoError(t, database.InitTestDB())
	db, err := database.GetDB()
	require.NoError(t, err)
	require.NotNil(t, db)
	return db
}

func zzSeedRealUserGroup(t *testing.T, db *sql.DB, suffix string) (userID, groupID uint) {
	t.Helper()
	now := time.Now()
	_, err := db.Exec(database.ConvertPlaceholders(
		`INSERT INTO users (login, pw, title, first_name, last_name, valid_id, create_time, create_by, change_time, change_by) VALUES (?, 'zzhash', '', 'Zed', 'Zee', 1, ?, 1, ?, 1)`),
		"zzperm"+suffix, now, now)
	require.NoError(t, err)
	var userID64 int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM users WHERE login = ?`), "zzperm"+suffix).Scan(&userID64))
	userID = uint(userID64)
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO groups (name, comments, valid_id, create_time, create_by, change_time, change_by) VALUES (?, '', 1, ?, 1, ?, 1)`),
		"zzpermgroup"+suffix, now, now)
	require.NoError(t, err)
	var groupID64 int64
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM groups WHERE name = ?`), "zzpermgroup"+suffix).Scan(&groupID64))
	groupID = uint(groupID64)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ?`), userID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), userID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM groups WHERE id = ?`), groupID)
	})
	return userID, groupID
}

func TestZZPermissionServiceUpdateAndRules(t *testing.T) {
	db := zzRealDB(t)
	userID, groupID := zzSeedRealUserGroup(t, db, "-updrules")
	otherID, otherGroup := zzSeedRealUserGroup(t, db, "-updrules2")
	svc := NewPermissionService(db)

	// Granting only rw must expand to every permission via the rule.
	require.NoError(t, svc.UpdateUserPermissions(userID, map[uint]map[string]bool{groupID: {"rw": true}}))
	matrix, err := svc.GetEffectivePermissions(userID, groupID)
	require.NoError(t, err)
	for _, k := range []string{"ro", "move_into", "create", "note", "owner", "priority", "rw"} {
		assert.True(t, matrix[k], "rw should imply %s", k)
	}

	// ValidatePermissions applies the same expansion on read.
	require.NoError(t, svc.UpdateUserPermissionsBy(otherID, map[uint]map[string]bool{otherGroup: {"create": true}}, otherID))
	ok, err := svc.ValidatePermissions(otherID, otherGroup, []string{"ro", "create"})
	require.NoError(t, err)
	assert.True(t, ok, "create should imply ro")
	ok, err = svc.ValidatePermissions(otherID, otherGroup, []string{"rw"})
	require.NoError(t, err)
	assert.False(t, ok)
	ok, err = svc.ValidatePermissions(otherID, otherGroup, nil)
	require.NoError(t, err)
	assert.True(t, ok, "no requirements is vacuously true")

	// Unknown user / group are rejected before any write.
	assert.ErrorContains(t, svc.UpdateUserPermissions(999999, map[uint]map[string]bool{groupID: {"ro": true}}), "user not found")
	assert.ErrorContains(t, svc.UpdateUserPermissions(userID, map[uint]map[string]bool{999999: {"ro": true}}), "group 999999 not found")

	// Updating replaces, not merges: removing rw leaves no grants.
	require.NoError(t, svc.UpdateUserPermissions(userID, map[uint]map[string]bool{groupID: {}}))
	matrix, err = svc.GetEffectivePermissions(userID, groupID)
	require.NoError(t, err)
	assert.False(t, matrix["rw"])
	assert.False(t, matrix["ro"])
}

func TestZZPermissionServiceCloneAndRemoveAll(t *testing.T) {
	db := zzRealDB(t)
	sourceID, groupID := zzSeedRealUserGroup(t, db, "-clone")
	targetID, _ := zzSeedRealUserGroup(t, db, "-clone-t")
	svc := NewPermissionService(db)
	require.NoError(t, svc.UpdateUserPermissions(sourceID, map[uint]map[string]bool{groupID: {"ro": true, "note": true}}))

	assert.ErrorIs(t, svc.CloneUserPermissions(sourceID, sourceID, 1), ErrCloneSameUser)
	assert.Error(t, svc.CloneUserPermissions(sourceID, 999999, 1))
	require.NoError(t, svc.CloneUserPermissions(sourceID, targetID, 1))
	matrix, err := svc.GetEffectivePermissions(targetID, groupID)
	require.NoError(t, err)
	assert.True(t, matrix["ro"])
	assert.True(t, matrix["note"])
	assert.False(t, matrix["rw"])

	require.NoError(t, svc.RemoveAllUserPermissions(targetID))
	matrix, err = svc.GetEffectivePermissions(targetID, groupID)
	require.NoError(t, err)
	assert.False(t, matrix["ro"], "all grants removed")
}

func TestZZQueueAccessHasPermissionOnGroup(t *testing.T) {
	ctx := context.Background()
	db := zzSvcDB(t)
	now := time.Now()
	// sql-converted: sqlite-only test fixture
	_, err := db.Exec(`INSERT INTO groups (id, name, valid_id, create_time, create_by, change_time, change_by) VALUES (1,'g1',1,?,?,?,?),(2,'g2',1,?,?,?,?),(3,'g3',2,?,?,?,?)`, now, 1, now, 1, now, 1, now, 1, now, 1, now, 1)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by) VALUES (9,1,'ro',?,?,?,?)`, now, 1, now, 1)
	require.NoError(t, err)
	// Role-based grant to group 2.
	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO roles (id, name, valid_id, create_time, create_by, change_time, change_by) VALUES (5,'role5',1,?,?,?,?)`, now, 1, now, 1)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO role_user (user_id, role_id, create_time, create_by, change_time, change_by) VALUES (9,5,?,?,?,?)`, now, 1, now, 1)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture
	_, err = db.Exec(`INSERT INTO group_role (group_id, role_id, permission_key, permission_value) VALUES (2,5,'rw',1)`)
	require.NoError(t, err)

	svc := NewQueueAccessService(db)
	ok, err := svc.HasPermissionOnGroup(ctx, 9, 1, "ro")
	require.NoError(t, err)
	assert.True(t, ok, "direct ro grant")
	ok, err = svc.HasPermissionOnGroup(ctx, 9, 2, "create")
	require.NoError(t, err)
	assert.True(t, ok, "role rw supersedes create")
	ok, err = svc.HasPermissionOnGroup(ctx, 9, 3, "ro")
	require.NoError(t, err)
	assert.False(t, ok, "no grant and group invalid")
	ok, err = svc.HasPermissionOnGroup(ctx, 999, 1, "ro")
	require.NoError(t, err)
	assert.False(t, ok)
}

func TestZZSessionServiceCleanupByMaxAge(t *testing.T) {
	db := zzSvcDB(t)
	svc := NewSessionService(repository.NewSessionRepository(db))

	id, err := svc.CreateSession(5, "zz", "User", "192.0.2.1", "agent")
	require.NoError(t, err)
	require.Len(t, id, 64)
	// A negative max age makes the cutoff the future, so the just-created
	// session is past its maximum lifetime and must be removed.
	n, err := svc.CleanupByMaxAge(-time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	_, err = svc.GetSession(id)
	require.Error(t, err)

	id2, err := svc.CreateSessionWithDetails(6, "zz2", "User", "Dr", "Zed Zee", "192.0.2.2", "agent")
	require.NoError(t, err)
	got, err := svc.GetSession(id2)
	require.NoError(t, err)
	assert.Equal(t, "Dr", got.UserTitle)
	assert.Equal(t, "Zed Zee", got.UserFullName)
	require.NoError(t, svc.TouchSession(id2))
	n, err = svc.CleanupExpired(-time.Hour)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "CleanupExpired uses LastRequest, also past the future cutoff")
	_, err = svc.GetSession(id2)
	require.Error(t, err)
}

func TestZZAPITokenServiceAdminPaths(t *testing.T) {
	ctx := context.Background()
	db := setupAPITokenServiceDB(t)
	// sql-converted: sqlite-only test fixture
	_, err := db.Exec(database.ConvertPlaceholders(`INSERT INTO users VALUES (7,1)`))
	require.NoError(t, err)
	svc := NewAPITokenService(db)

	resp, err := svc.GenerateTokenForUser(ctx, &models.APITokenCreateRequest{Name: "admin-made", Scopes: []string{"tickets:read"}}, 7, models.APITokenUserAgent, 1)
	require.NoError(t, err)
	got, err := svc.GetToken(ctx, resp.ID)
	require.NoError(t, err)
	assert.Equal(t, "admin-made", got.Name)
	assert.Equal(t, 7, got.UserID)
	missing, err := svc.GetToken(ctx, 99999)
	require.NoError(t, err)
	assert.Nil(t, missing, "unknown token id yields (nil, nil)")

	all, err := svc.ListAllTokens(ctx, false)
	require.NoError(t, err)
	assert.Len(t, all, 1)
	require.NoError(t, svc.RevokeTokenAdmin(ctx, resp.ID, 1))
	all, err = svc.ListAllTokens(ctx, false)
	require.NoError(t, err)
	assert.Empty(t, all, "revoked tokens hidden by default")
	all, err = svc.ListAllTokens(ctx, true)
	require.NoError(t, err)
	assert.Len(t, all, 1)
}

// --- SimpleTicketService with a fake ITicketRepository ---

type zzFakeTicketRepo struct {
	byID map[uint]*models.Ticket
}

func newZZFakeTicketRepo() *zzFakeTicketRepo {
	return &zzFakeTicketRepo{byID: map[uint]*models.Ticket{}}
}
func (f *zzFakeTicketRepo) Create(t *models.Ticket) error {
	t.ID = int(len(f.byID) + 1)
	f.byID[uint(t.ID)] = t
	return nil
}
func (f *zzFakeTicketRepo) GetByID(id uint) (*models.Ticket, error) {
	t, ok := f.byID[id]
	if !ok {
		return nil, errors.New("ticket not found")
	}
	return t, nil
}
func (f *zzFakeTicketRepo) Update(t *models.Ticket) error {
	if _, ok := f.byID[uint(t.ID)]; !ok {
		return errors.New("ticket not found")
	}
	f.byID[uint(t.ID)] = t
	return nil
}
func (f *zzFakeTicketRepo) Delete(id uint) error {
	if _, ok := f.byID[id]; !ok {
		return errors.New("ticket not found")
	}
	delete(f.byID, id)
	return nil
}
func (f *zzFakeTicketRepo) List(req *models.TicketListRequest) (*models.TicketListResponse, error) {
	out := &models.TicketListResponse{Total: len(f.byID), Page: req.Page, PerPage: req.PerPage}
	for _, t := range f.byID {
		out.Tickets = append(out.Tickets, *t)
	}
	return out, nil
}
func (f *zzFakeTicketRepo) GetByTicketNumber(string) (*models.Ticket, error) {
	return nil, errors.New("ticket not found")
}
func (f *zzFakeTicketRepo) Count() (int, error)               { return len(f.byID), nil }
func (f *zzFakeTicketRepo) CountByStatus(string) (int, error) { return 0, nil }
func (f *zzFakeTicketRepo) CountByStateID(int) (int, error)   { return 0, nil }

func TestZZSimpleTicketServiceCRUD(t *testing.T) {
	svc := NewSimpleTicketService(newZZFakeTicketRepo(), nil)

	assert.Error(t, svc.CreateTicket(nil))
	assert.Error(t, svc.CreateTicket(&models.Ticket{}))
	require.NoError(t, svc.CreateTicket(&models.Ticket{Title: "help"}))
	got, err := svc.GetTicket(1)
	require.NoError(t, err)
	assert.Equal(t, "help", got.Title)
	_, err = svc.GetTicket(999)
	require.Error(t, err)

	assert.Error(t, svc.UpdateTicket(nil))
	got.Title = "renamed"
	require.NoError(t, svc.UpdateTicket(got))
	again, err := svc.GetTicket(1)
	require.NoError(t, err)
	assert.Equal(t, "renamed", again.Title)

	list, err := svc.ListTickets(nil)
	require.NoError(t, err)
	assert.Equal(t, 1, list.Total)
	assert.Equal(t, 1, list.Page)
	assert.Equal(t, 20, list.PerPage, "nil request defaults to page 1, per-page 20")

	require.NoError(t, svc.DeleteTicket(1))
	assert.Error(t, svc.DeleteTicket(1))

	// Nil repository must fail hard, not panic.
	bare := NewSimpleTicketService(nil, nil)
	_, err = bare.GetTicket(1)
	require.ErrorIs(t, err, errNoTicketStore)
	assert.Error(t, bare.AddMessage(1, &SimpleTicketMessage{Body: "x"}))
	_, err = bare.GetMessages(1)
	require.ErrorIs(t, err, errNoTicketStore)
}

func TestZZSimpleTicketServiceAddAndGetMessages(t *testing.T) {
	db := zzSvcDB(t)
	// sql-converted: sqlite-only test fixture
	_, err := db.Exec(`INSERT INTO ticket (id, tn, title, queue_id, change_time, change_by) VALUES (1,'T-1','help',1,?,1)`, time.Now())
	require.NoError(t, err)
	repo := newZZFakeTicketRepo()
	repo.byID[1] = &models.Ticket{ID: 1}
	svc := NewSimpleTicketService(repo, db)

	assert.Error(t, svc.AddMessage(999, &SimpleTicketMessage{Body: "x"}))
	assert.Error(t, svc.AddMessage(1, nil))
	assert.Error(t, svc.AddMessage(1, &SimpleTicketMessage{}))

	msg := &SimpleTicketMessage{Body: "customer reply", Subject: "Re: help", AuthorType: "Customer", AuthorEmail: "cust@example.com", CreatedBy: 7}
	require.NoError(t, svc.AddMessage(1, msg))
	require.NotZero(t, msg.ID)
	assert.Equal(t, uint(1), msg.TicketID)
	assert.False(t, msg.CreatedAt.IsZero())

	internal := &SimpleTicketMessage{Body: "agent note", AuthorType: "Agent", AuthorEmail: "agent@example.com", CreatedBy: 7, IsInternal: true}
	require.NoError(t, svc.AddMessage(1, internal))

	// Rows landed with the right sender type / visibility mapping.
	var sender, visible int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT article_sender_type_id, is_visible_for_customer FROM article WHERE id = ?`), msg.ID).Scan(&sender, &visible))
	assert.Equal(t, 3, sender, "Customer author maps to customer sender type")
	assert.Equal(t, 1, visible)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT article_sender_type_id, is_visible_for_customer FROM article WHERE id = ?`), internal.ID).Scan(&sender, &visible))
	assert.Equal(t, 1, sender, "Agent author maps to agent sender type")
	assert.Equal(t, 0, visible, "internal message hidden from customer")

	_, err = svc.GetMessages(999)
	require.ErrorContains(t, err, "ticket not found")
}

// --- TicketTemplateService with fakes ---

type zzFakeTemplateRepo struct {
	byID map[uint]*models.TicketTemplate
}

func newZZFakeTemplateRepo() *zzFakeTemplateRepo {
	return &zzFakeTemplateRepo{byID: map[uint]*models.TicketTemplate{}}
}
func (f *zzFakeTemplateRepo) CreateTemplate(_ context.Context, t *models.TicketTemplate) error {
	t.ID = uint(len(f.byID) + 1)
	f.byID[t.ID] = t
	return nil
}
func (f *zzFakeTemplateRepo) GetTemplateByID(_ context.Context, id uint) (*models.TicketTemplate, error) {
	t, ok := f.byID[id]
	if !ok {
		return nil, errors.New("template not found")
	}
	return t, nil
}
func (f *zzFakeTemplateRepo) GetActiveTemplates(context.Context) ([]models.TicketTemplate, error) {
	var out []models.TicketTemplate
	for _, t := range f.byID {
		if t.Active {
			out = append(out, *t)
		}
	}
	return out, nil
}
func (f *zzFakeTemplateRepo) GetTemplatesByCategory(_ context.Context, category string) ([]models.TicketTemplate, error) {
	var out []models.TicketTemplate
	for _, t := range f.byID {
		if t.Category == category {
			out = append(out, *t)
		}
	}
	return out, nil
}
func (f *zzFakeTemplateRepo) UpdateTemplate(_ context.Context, t *models.TicketTemplate) error {
	f.byID[t.ID] = t
	return nil
}
func (f *zzFakeTemplateRepo) DeleteTemplate(_ context.Context, id uint) error {
	delete(f.byID, id)
	return nil
}
func (f *zzFakeTemplateRepo) IncrementUsageCount(_ context.Context, id uint) error {
	if t, ok := f.byID[id]; ok {
		t.UsageCount++
	}
	return nil
}
func (f *zzFakeTemplateRepo) SearchTemplates(_ context.Context, query string) ([]models.TicketTemplate, error) {
	var out []models.TicketTemplate
	for _, t := range f.byID {
		if strings.Contains(strings.ToLower(t.Name), strings.ToLower(query)) {
			out = append(out, *t)
		}
	}
	return out, nil
}
func (f *zzFakeTemplateRepo) GetCategories(context.Context) ([]models.TemplateCategory, error) {
	return []models.TemplateCategory{{ID: 1, Name: "General", Active: true}}, nil
}

type zzFakeCreator struct {
	last CreateTicketInput
	err  error
}

func (c *zzFakeCreator) Create(_ context.Context, in CreateTicketInput) (*models.Ticket, error) {
	if c.err != nil {
		return nil, c.err
	}
	c.last = in
	return &models.Ticket{ID: 42, Title: in.Title, QueueID: in.QueueID}, nil
}

func TestZZTicketTemplateServiceCRUDAndValidation(t *testing.T) {
	ctx := context.Background()
	svc := NewTicketTemplateService(newZZFakeTemplateRepo(), nil)

	assert.ErrorContains(t, svc.CreateTemplate(ctx, &models.TicketTemplate{Subject: "s", Body: "b"}), "name is required")
	assert.ErrorContains(t, svc.CreateTemplate(ctx, &models.TicketTemplate{Name: "n", Body: "b"}), "subject is required")
	assert.ErrorContains(t, svc.CreateTemplate(ctx, &models.TicketTemplate{Name: "n", Subject: "s"}), "body is required")
	assert.ErrorContains(t, svc.CreateTemplate(ctx, &models.TicketTemplate{Name: strings.Repeat("x", 256), Subject: "s", Body: "b"}), "too long")

	tpl := &models.TicketTemplate{Name: "Welcome", Category: "General", Subject: "Hi {{customer_name}}", Body: "Hello {{customer_name}}, {{issue}} again {{customer_name}}", Active: true}
	require.NoError(t, svc.CreateTemplate(ctx, tpl))
	require.NotZero(t, tpl.ID)
	// Variables extracted, deduplicated, with brackets preserved in Name.
	assert.Len(t, tpl.Variables, 2)
	assert.Equal(t, "{{customer_name}}", tpl.Variables[0].Name)

	got, err := svc.GetTemplate(ctx, tpl.ID)
	require.NoError(t, err)
	assert.Equal(t, "Welcome", got.Name)
	active, err := svc.GetActiveTemplates(ctx)
	require.NoError(t, err)
	assert.Len(t, active, 1)
	byCat, err := svc.GetTemplatesByCategory(ctx, "General")
	require.NoError(t, err)
	assert.Len(t, byCat, 1)
	byCat, err = svc.GetTemplatesByCategory(ctx, "Billing")
	require.NoError(t, err)
	assert.Empty(t, byCat)
	found, err := svc.SearchTemplates(ctx, "wel")
	require.NoError(t, err)
	assert.Len(t, found, 1)
	cats, err := svc.GetCategories(ctx)
	require.NoError(t, err)
	assert.Len(t, cats, 1)

	got.Subject = "Updated {{topic}}"
	got.Body = "plain body"
	require.NoError(t, svc.UpdateTemplate(ctx, got))
	again, err := svc.GetTemplate(ctx, tpl.ID)
	require.NoError(t, err)
	assert.Equal(t, "Updated {{topic}}", again.Subject)
	require.Len(t, again.Variables, 1)

	require.NoError(t, svc.DeleteTemplate(ctx, tpl.ID))
	_, err = svc.GetTemplate(ctx, tpl.ID)
	require.Error(t, err)
}

func TestZZTicketTemplateServiceApplyAndPopular(t *testing.T) {
	ctx := context.Background()
	repo := newZZFakeTemplateRepo()
	creator := &zzFakeCreator{}
	svc := NewTicketTemplateServiceWithCreator(repo, creator)

	// extractVariables edges: unterminated and empty placeholders.
	assert.Empty(t, svc.extractVariables("no placeholders"))
	assert.Empty(t, svc.extractVariables("unterminated {{open"))
	assert.Len(t, svc.extractVariables("{{a}} {{b}} {{a}}"), 2)

	_, err := svc.ApplyTemplate(ctx, &models.TemplateApplication{TemplateID: 99})
	require.ErrorContains(t, err, "template not found")

	tpl := &models.TicketTemplate{Name: "T", Category: "General", Subject: "Hi {{customer_name}}", Body: "About {{issue}}", Active: true, QueueID: 4, Priority: "5", CreatedBy: 8}
	require.NoError(t, repo.CreateTemplate(ctx, tpl))
	require.NoError(t, repo.CreateTemplate(ctx, &models.TicketTemplate{Name: "Second", Subject: "s", Body: "b", Active: true}))
	// Make template 2 inactive after creation, then apply must refuse.
	repo.byID[2].Active = false
	_, err = svc.ApplyTemplate(ctx, &models.TemplateApplication{TemplateID: 2})
	require.ErrorContains(t, err, "not active")
	repo.byID[2].Active = true

	ticket, err := svc.ApplyTemplate(ctx, &models.TemplateApplication{
		TemplateID: tpl.ID, Variables: map[string]string{"{{customer_name}}": "Ada", "{{issue}}": "login"},
		AdditionalNotes: "urgent",
	})
	require.NoError(t, err)
	assert.Equal(t, "Hi Ada", ticket.Title)
	assert.Equal(t, "Hi Ada", creator.last.Title)
	assert.Contains(t, creator.last.Body, "About login")
	assert.Contains(t, creator.last.Body, "Additional Notes:\nurgent")
	assert.Equal(t, 5, creator.last.PriorityID, "numeric priority string parsed")
	assert.Equal(t, 4, creator.last.QueueID)
	assert.Equal(t, 8, creator.last.UserID)
	assert.Equal(t, 1, repo.byID[tpl.ID].UsageCount, "usage incremented on apply")

	creator.err = errors.New("db down")
	_, err = svc.ApplyTemplate(ctx, &models.TemplateApplication{TemplateID: tpl.ID})
	require.ErrorContains(t, err, "create ticket from template")

	// No creator and no ticket service is a hard error, not a silent no-op.
	bare := NewTicketTemplateService(repo, nil)
	_, err = bare.ApplyTemplate(ctx, &models.TemplateApplication{TemplateID: tpl.ID})
	require.ErrorContains(t, err, "no ticket service configured")

	// Popular templates: usage-desc order, limit honoured.
	repo.byID[1].UsageCount, repo.byID[2].UsageCount = 3, 9
	popular, err := svc.GetPopularTemplates(ctx, 0)
	require.NoError(t, err)
	require.Len(t, popular, 2, "only active templates considered")
	assert.Equal(t, uint(2), popular[0].ID, "highest usage first")
	top, err := svc.GetPopularTemplates(ctx, 1)
	require.NoError(t, err)
	assert.Len(t, top, 1)
	assert.Equal(t, uint(2), top[0].ID)
}

// --- Thumbnail (no Redis in test env: decode-error + option/placeholder paths) ---

func TestZZThumbnailServiceWithoutRedis(t *testing.T) {
	svc := NewThumbnailService(nil)
	require.NotNil(t, svc)
	assert.Equal(t, 7*24*time.Hour, svc.cacheTTL)

	opts := DefaultThumbnailOptions()
	assert.Equal(t, 200, opts.Width)
	assert.Equal(t, 85, opts.Quality)
	assert.Equal(t, "jpeg", opts.Format)

	_, _, err := svc.GenerateThumbnail([]byte("not an image"), "image/jpeg", opts)
	require.ErrorContains(t, err, "failed to decode image")

	_, format := GetPlaceholderThumbnail("application/pdf")
	assert.Equal(t, "image/svg+xml", format)
	_, format = GetPlaceholderThumbnail("video/mp4")
	assert.Equal(t, "image/svg+xml", format)
	_, format = GetPlaceholderThumbnail("text/plain")
	assert.Equal(t, "image/svg+xml", format)
}
