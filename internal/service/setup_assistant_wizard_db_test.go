package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/auth"
)

// --- Recce / sysconfig flag ----------------------------------------------------

func TestSetupDB_RecceCountsOnlyValidRows(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	seedGroup(t, db, "Support", 1)
	seedGroup(t, db, "Retired", 2)
	gid := seedGroup(t, db, "Billing", 1)
	seedQueue(t, db, "Q1", gid, 1)
	seedQueue(t, db, "QOld", gid, 2)
	seedUser(t, db, "ada", 1)
	seedUser(t, db, "ghost", 2)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`INSERT INTO roles (name, valid_id, create_time, create_by, change_time, change_by) VALUES ('Admin', 1, '2026-01-01', 1, '2026-01-01', 1)`)
	require.NoError(t, err)

	snap, err := svc.Recce(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, snap.Groups)
	assert.Equal(t, 1, snap.Queues)
	assert.Equal(t, 1, snap.Agents)
	assert.Equal(t, 0, snap.Customers)
	assert.Equal(t, 0, snap.SLAs)
	assert.Equal(t, 1, snap.Roles)
	assert.False(t, snap.SetupCompleted)
}

func TestSetupDB_RecceToleratesMissingTables(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`DROP TABLE roles`)
	require.NoError(t, err)
	snap, err := svc.Recce(ctx)
	require.NoError(t, err, "a missing table must not break wizard gating")
	assert.Equal(t, 0, snap.Roles)
}

func TestSetupDB_MarkSetupCompleteStateTransitions(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	assert.False(t, svc.IsSetupComplete(ctx), "no flag row yet")
	require.NoError(t, svc.MarkSetupComplete(ctx))
	assert.True(t, svc.IsSetupComplete(ctx))
	assert.Equal(t, "true", setupQueryString(t, db, `SELECT effective_value FROM sysconfig_default WHERE name = ?`, SysconfigSetupCompleted))
	require.NoError(t, svc.MarkSetupComplete(ctx), "second mark uses the UPDATE path")
	assert.True(t, svc.IsSetupComplete(ctx))
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM sysconfig_default WHERE name = ?`, SysconfigSetupCompleted), "no duplicate flag rows")

	// A modified (user-level) value shadows the default.
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`INSERT INTO sysconfig_modified (sysconfig_default_id, name, user_id, is_valid, user_modification_active, effective_value, is_dirty, reset_to_default, create_time, create_by, change_time, change_by) VALUES (1, ?, NULL, 1, 1, '1', 0, 0, '2026-01-01', 1, '2026-01-01', 1)`, SysconfigSetupCompleted)
	require.NoError(t, err)
	assert.True(t, svc.IsSetupComplete(ctx), "'1' is accepted as complete")
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`UPDATE sysconfig_modified SET effective_value = '"false"' WHERE name = ?`, SysconfigSetupCompleted)
	require.NoError(t, err)
	assert.False(t, svc.IsSetupComplete(ctx), "quoted false shadows a true default")
}

// --- Email transport / canned responses / business hours -----------------------

func TestSetupDB_CreateEmailTransportStoresValidJSON(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	require.NoError(t, svc.CreateEmailTransport(ctx, EmailTransportInput{
		Host: `smtp."weird"\example.com`, Port: 587, User: `o'brien`, AuthType: "login",
		TLS: true, TLSMode: "starttls", From: `a"b@example.com`, FromName: `Boss "The" Man`,
	}, 1))
	raw := setupQueryString(t, db, `SELECT effective_value FROM sysconfig_default WHERE name = 'Email.SMTP.Config'`)
	var cfg map[string]interface{}
	require.NoError(t, json.Unmarshal([]byte(raw), &cfg), "stored config must be valid JSON: %s", raw)
	assert.Equal(t, `smtp."weird"\example.com`, cfg["host"])
	assert.Equal(t, float64(587), cfg["port"])
	assert.Equal(t, `o'brien`, cfg["user"])
	assert.Equal(t, `a"b@example.com`, cfg["from"])
	assert.Equal(t, `Boss "The" Man`, cfg["from_name"])
	assert.Equal(t, true, cfg["tls"])
	_, hasPassword := cfg["password"]
	assert.False(t, hasPassword, "password is never persisted in sysconfig")
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM sysconfig_default WHERE name = 'Email.SMTP.Config'`))

	require.ErrorContains(t, svc.CreateEmailTransport(ctx, EmailTransportInput{Port: 25}, 1), "SMTP host is required")
}

func TestSetupDB_CreateCannedResponses(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	require.NoError(t, svc.CreateCannedResponses(ctx, nil, 1), "empty list is a no-op")
	require.NoError(t, svc.CreateCannedResponses(ctx, []ResponseTemplateInput{
		{Name: "Greeting", Content: "<b>Hi</b>", ContentType: "text/plain", Category: "General", Tags: []string{"hi"}},
		{Name: "Closing", Content: "Bye"},
	}, 1))
	var ct1, ct2 string
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT content_type FROM canned_response WHERE name = 'Greeting'`).Scan(&ct1))
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	require.NoError(t, db.QueryRow(`SELECT content_type FROM canned_response WHERE name = 'Closing'`).Scan(&ct2))
	assert.Equal(t, "text/plain", ct1, "explicit content type is honoured")
	assert.Equal(t, "text/html", ct2, "omitted content type defaults to text/html")
	assert.Equal(t, `["hi"]`, setupQueryString(t, db, `SELECT tags FROM canned_response WHERE name = 'Greeting'`))

	// An invalid template in the batch rolls back the valid one before it.
	require.Error(t, svc.CreateCannedResponses(ctx, []ResponseTemplateInput{
		{Name: "Good", Content: "ok"},
		{Name: "Bad", Content: ""},
	}, 1))
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM canned_response WHERE name = 'Good'`), "batch must be atomic")
	require.ErrorContains(t, svc.CreateCannedResponses(ctx, []ResponseTemplateInput{{Name: " ", Content: "x"}}, 1), "response name is required")
}

func TestSetupDB_CreateBusinessHours(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	usersID := seedGroup(t, db, "users", 1)
	supportID := seedGroup(t, db, "Support", 1)

	require.NoError(t, svc.CreateBusinessHours(ctx, BusinessHoursInput{Name: "Default Hours", Timezone: "Europe/London"}, 1))
	assert.Equal(t, usersID, setupQueryInt(t, db, `SELECT group_id FROM calendar WHERE name = 'Default Hours'`), "GroupID 0 defaults to the users group")
	assert.Equal(t, "Europe/London", setupQueryString(t, db, `SELECT effective_value FROM sysconfig_default WHERE name = 'BusinessHours.Default Hours.Timezone'`))

	require.NoError(t, svc.CreateBusinessHours(ctx, BusinessHoursInput{Name: "Support Hours", GroupID: supportID, Timezone: "UTC"}, 1))
	assert.Equal(t, supportID, setupQueryInt(t, db, `SELECT group_id FROM calendar WHERE name = 'Support Hours'`))

	require.ErrorIs(t, svc.CreateBusinessHours(ctx, BusinessHoursInput{Name: "Bad", GroupID: -2}, 1), ErrInvalidGroup)
	require.ErrorIs(t, svc.CreateBusinessHours(ctx, BusinessHoursInput{Name: "Bad", GroupID: 999}, 1), ErrInvalidGroup)
	require.ErrorContains(t, svc.CreateBusinessHours(ctx, BusinessHoursInput{Name: " "}, 1), "business hours name is required")
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM calendar`), "rejected calendars leave no rows")
}

func TestSetupDB_CreateBusinessHoursRollsBackWhenSysconfigFails(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	gid := seedGroup(t, db, "users", 1)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`DROP TABLE sysconfig_default`)
	require.NoError(t, err)

	err = svc.CreateBusinessHours(ctx, BusinessHoursInput{Name: "Hours", GroupID: gid, Timezone: "UTC"}, 1)
	require.Error(t, err)
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM calendar WHERE name = 'Hours'`), "failed sysconfig write must roll back the calendar row")
}

// --- ExecuteWizard --------------------------------------------------------------

func TestSetupDB_ExecuteWizardFullFlow(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	seedGroup(t, db, "users", 1)
	existingID := seedGroup(t, db, "Existing", 1)

	res := svc.ExecuteWizard(ctx, WizardRequest{
		CreateBy: 1,
		Groups: []GroupInput{
			{Name: "Support", Comments: "first"},
			{Name: "Billing"},
		},
		Queues: []QueueInput{
			{Name: "Support Q", GroupID: -1},
			{Name: "Billing Q", GroupID: -2},
			{Name: "Legacy Q", GroupID: existingID},
		},
		Agents: []AgentInput{
			{Login: "ada", FirstName: "Ada", LastName: "L", GroupIDs: []int{-1, existingID}},
			{Login: "bob", FirstName: "Bob", LastName: "B", GroupIDs: []int{-2}},
		},
		CustomerCompanies: []CustomerInput{
			{CustomerID: "ACME", Name: "Acme Corp", Fields: map[string]string{"city": "Springfield"}},
		},
		SLAs:              []SLAInput{{Name: "Standard", FirstResponseTime: 60, SolutionTime: 480}},
		ResponseTemplates: []ResponseTemplateInput{{Name: "Greeting", Content: "Hi"}},
		BusinessHours: []BusinessHoursInput{
			{Name: "Support Hours", GroupID: -1, Timezone: "Europe/London"},
			{Name: "Default Hours", GroupID: 0, Timezone: "UTC"},
		},
		MailTransport: &EmailTransportInput{Host: "smtp.example.com", Port: 587},
	})
	require.True(t, res.Success, "wizard error: %s", res.Error)
	kinds := make([]string, 0, len(res.Created))
	for _, c := range res.Created {
		kinds = append(kinds, c.Kind)
	}
	assert.Equal(t, []string{
		"group", "group", "queue", "queue", "queue", "agent", "agent",
		"customer", "sla", "canned_response", "business_hours", "business_hours", "mail_transport",
	}, kinds, "dependency order: groups before queues/agents/calendars")

	groupID := func(name string) int {
		return setupQueryInt(t, db, `SELECT id FROM groups WHERE name = ?`, name)
	}
	assert.Equal(t, groupID("Support"), setupQueryInt(t, db, `SELECT group_id FROM queue WHERE name = 'Support Q'`), "-1 resolves to first created group")
	assert.Equal(t, groupID("Billing"), setupQueryInt(t, db, `SELECT group_id FROM queue WHERE name = 'Billing Q'`), "-2 resolves to second created group")
	assert.Equal(t, existingID, setupQueryInt(t, db, `SELECT group_id FROM queue WHERE name = 'Legacy Q'`), "positive refs are literal DB ids")

	adaID := setupQueryInt(t, db, `SELECT id FROM users WHERE login = 'ada'`)
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM group_user WHERE user_id = ? AND permission_key = 'rw'`, adaID))
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ?`, adaID, groupID("Support")))
	bobID := setupQueryInt(t, db, `SELECT id FROM users WHERE login = 'bob'`)
	assert.Equal(t, groupID("Billing"), setupQueryInt(t, db, `SELECT group_id FROM group_user WHERE user_id = ?`, bobID))

	assert.Equal(t, "Springfield", setupQueryString(t, db, `SELECT city FROM customer_company WHERE customer_id = 'ACME'`))
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM sla WHERE name = 'Standard'`))
	assert.Equal(t, groupID("Support"), setupQueryInt(t, db, `SELECT group_id FROM calendar WHERE name = 'Support Hours'`))
	assert.Equal(t, setupQueryInt(t, db, `SELECT id FROM groups WHERE name = 'users'`), setupQueryInt(t, db, `SELECT group_id FROM calendar WHERE name = 'Default Hours'`))
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM sysconfig_default WHERE name = 'Email.SMTP.Config'`))
}

func TestSetupDB_ExecuteWizardBadGroupRefFailsLoudly(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	seedGroup(t, db, "users", 1)

	t.Run("agent out-of-range negative", func(t *testing.T) {
		res := svc.ExecuteWizard(ctx, WizardRequest{
			Groups: []GroupInput{{Name: "Only"}},
			Agents: []AgentInput{{Login: "ada", GroupIDs: []int{-3}}},
		})
		assert.False(t, res.Success)
		assert.Contains(t, res.Error, "agent")
		assert.Contains(t, res.Error, "out of range")
		assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM users WHERE login = 'ada'`), "no agent is created with a dangling ref")
		assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM groups WHERE name = 'Only'`), "earlier groups are reported as partial state")
	})

	t.Run("agent zero ref", func(t *testing.T) {
		res := svc.ExecuteWizard(ctx, WizardRequest{
			Groups: []GroupInput{{Name: "Only2"}},
			Agents: []AgentInput{{Login: "bob", GroupIDs: []int{0}}},
		})
		assert.False(t, res.Success)
		assert.Contains(t, res.Error, "agent")
		assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM users WHERE login = 'bob'`))
	})

	t.Run("queue out-of-range negative", func(t *testing.T) {
		res := svc.ExecuteWizard(ctx, WizardRequest{
			Groups: []GroupInput{{Name: "Only3"}},
			Queues: []QueueInput{{Name: "Q", GroupID: -2}},
		})
		assert.False(t, res.Success)
		assert.Contains(t, res.Error, "queue")
		assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM queue WHERE name = 'Q'`))
	})

	t.Run("business hours out-of-range negative", func(t *testing.T) {
		res := svc.ExecuteWizard(ctx, WizardRequest{
			Groups:        []GroupInput{{Name: "Only4"}},
			BusinessHours: []BusinessHoursInput{{Name: "H", GroupID: -5}},
		})
		assert.False(t, res.Success)
		assert.Contains(t, res.Error, "business hours")
		assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM calendar WHERE name = 'H'`))
	})
}

func TestSetupDB_ExecuteWizardPartialFailureAndRerun(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	res := svc.ExecuteWizard(ctx, WizardRequest{
		Groups: []GroupInput{{Name: "Dup"}, {Name: "Dup"}},
	})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "group")
	assert.Contains(t, res.Error, "already exists")
	require.Len(t, res.Created, 1, "the first group is reported before the failure")
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM groups WHERE name = 'Dup'`))

	// Re-running a completed wizard reports the duplicate and creates nothing new.
	req := WizardRequest{
		Groups: []GroupInput{{Name: "Once"}},
		Queues: []QueueInput{{Name: "OnceQ", GroupID: -1}},
	}
	require.True(t, svc.ExecuteWizard(ctx, req).Success)
	second := svc.ExecuteWizard(ctx, req)
	assert.False(t, second.Success)
	assert.Contains(t, second.Error, "already exists")
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM groups WHERE name = 'Once'`))
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM queue WHERE name = 'OnceQ'`), "re-run does not stack duplicate queues")
}

func TestSetupDB_ExecuteWizardNilDBAndEmptyRequest(t *testing.T) {
	res := NewSetupAssistantService(nil, nil).ExecuteWizard(context.Background(), WizardRequest{})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "database unavailable")

	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	res = svc.ExecuteWizard(context.Background(), WizardRequest{})
	assert.True(t, res.Success, "an empty request is a successful no-op")
	assert.Empty(t, res.Created)
}

// --- OnboardCustomer --------------------------------------------------------------

func TestSetupDB_OnboardCustomerFullFlow(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	managingID := seedGroup(t, db, "Managers", 1)
	// Seed an SLA directly (CreateSLA is covered elsewhere).
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	insertRes, err := db.Exec(`INSERT INTO sla (name, calendar_name, first_response_time, update_time, solution_time, valid_id, comments, create_time, create_by, change_time, change_by) VALUES ('Gold', 'Default', 30, 0, 240, 1, '', '2026-01-01', 1, '2026-01-01', 1)`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	slaID64, err := insertRes.LastInsertId()
	require.NoError(t, err)
	sla := int(slaID64)

	res := svc.OnboardCustomer(ctx, OnboardCustomerRequest{
		Name:                    "Acme Corp",
		Street:                  "1 Main St",
		City:                    "Springfield",
		ManagingGroupIDs:        []int{managingID},
		CreateManagingGroupName: "Acme Support",
		SLAID:                   sla,
		Users: []CustomerUserInput{
			{Login: "ada", Email: "ada@acme.example", FirstName: "Ada", LastName: "L"},
			{Login: "bob", FirstName: "Bob", LastName: "B"}, // email falls back to login
			{Login: "  ", Email: "ghost@acme.example"},      // empty login is skipped
		},
		MailAccount: &MailAccountInput{
			Login: "support@acme.example", Password: "pw", Host: "imap.acme.example",
			CreateQueueName: "Acme Inbox", CreateQueueUseNewTeam: true,
		},
	})
	require.True(t, res.Success, "onboard error: %s", res.Error)
	assert.Equal(t, "ACME-CORP", res.CustomerID, "customer id derived from company name")
	assert.Len(t, res.UsersCreated, 2)
	assert.Greater(t, res.CreatedGroupID, 0)
	assert.Equal(t, "Acme Support", res.CreatedGroupName)
	assert.True(t, res.SLALinked)
	assert.Greater(t, res.ServiceID, 0)
	assert.Equal(t, "Acme Corp Service", res.ServiceName)
	assert.Greater(t, res.MailAccountID, 0)
	assert.Greater(t, res.CreatedQueueID, 0)

	assert.Equal(t, "1 Main St", setupQueryString(t, db, `SELECT street FROM customer_company WHERE customer_id = 'ACME-CORP'`))
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM group_customer WHERE customer_id = 'ACME-CORP' AND permission_key = 'rw'`))
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM customer_user WHERE customer_id = 'ACME-CORP'`))
	assert.Equal(t, "bob", setupQueryString(t, db, `SELECT email FROM customer_user WHERE login = 'bob'`), "missing email defaults to the login")

	// Passwords are stored hashed and verify against the one-time plaintext.
	hasher := auth.NewPasswordHasher()
	for _, u := range res.UsersCreated {
		stored := setupQueryString(t, db, `SELECT pw FROM customer_user WHERE login = ?`, u.Login)
		assert.NotEqual(t, u.Password, stored)
		assert.True(t, hasher.VerifyPassword(u.Password, stored), "returned temp password must verify for %s", u.Login)
	}
	assert.Equal(t, 1, setupCountRows(t, db, `SELECT COUNT(*) FROM service_sla WHERE service_id = ? AND sla_id = ?`, res.ServiceID, sla))
	assert.Equal(t, 2, setupCountRows(t, db, `SELECT COUNT(*) FROM service_customer_user WHERE service_id = ?`, res.ServiceID))
	assert.Equal(t, res.CreatedGroupID, setupQueryInt(t, db, `SELECT group_id FROM queue WHERE id = ?`, res.CreatedQueueID), "new queue is owned by the team created in the same wizard")
	assert.Equal(t, res.CreatedQueueID, setupQueryInt(t, db, `SELECT queue_id FROM mail_account WHERE id = ?`, res.MailAccountID))
}

func TestSetupDB_OnboardCustomerRollsBackOnFailure(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)

	// Duplicate portal-user login: the company and first user must roll back.
	res := svc.OnboardCustomer(ctx, OnboardCustomerRequest{
		CustomerID: "ACME", Name: "Acme",
		Users: []CustomerUserInput{
			{Login: "ada", Email: "ada@x.example"},
			{Login: "ada", Email: "ada2@x.example"},
		},
	})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "ada")
	assert.Empty(t, res.UsersCreated)
	assert.Empty(t, res.CustomerID)
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM customer_company`))
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM customer_user`))

	// A bad mailbox destination rolls the whole onboarding back.
	res = svc.OnboardCustomer(ctx, OnboardCustomerRequest{
		CustomerID: "BETA", Name: "Beta",
		Users:       []CustomerUserInput{{Login: "betty", Email: "betty@x.example"}},
		MailAccount: &MailAccountInput{Login: "m@x.example", Password: "pw", Host: "imap.x.example", QueueID: 999},
	})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "999")
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM customer_company WHERE customer_id = 'BETA'`))
	assert.Equal(t, 0, setupCountRows(t, db, `SELECT COUNT(*) FROM customer_user WHERE login = 'betty'`))

	res = svc.OnboardCustomer(ctx, OnboardCustomerRequest{Name: " "})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "company name is required")
	res = svc.OnboardCustomer(ctx, OnboardCustomerRequest{Name: "!!!"})
	assert.False(t, res.Success)
	assert.Contains(t, res.Error, "derive")
}

// --- LoadExistingCustomer / tasks --------------------------------------------------

func TestSetupDB_LoadExistingCustomer(t *testing.T) {
	ctx := context.Background()
	db := setupDB(t)
	svc := NewSetupAssistantService(db, nil)
	gid := seedGroup(t, db, "Support", 1)
	qid := seedQueue(t, db, "Support Q", gid, 1)
	require.NoError(t, svc.CreateCustomerCompany(ctx, "ACME", "Acme Corp", map[string]string{"city": "Springfield"}, 1))
	require.NoError(t, svc.AssignGroupsToCustomer(ctx, "ACME", []int{gid}, 1))
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err := db.Exec(`INSERT INTO customer_user (login, email, customer_id, first_name, last_name, valid_id, create_time, create_by, change_time, change_by) VALUES ('zoe', 'zoe@x.example', 'ACME', 'Zoe', 'Z', 1, '2026-01-01', 1, '2026-01-01', 1), ('ada', 'ada@x.example', 'ACME', 'Ada', 'L', 1, '2026-01-01', 1, '2026-01-01', 1)`)
	require.NoError(t, err)
	// sql-converted: sqlite-only test fixture (fixed MySQL dialect)
	_, err = db.Exec(`INSERT INTO mail_account (login, pw, host, account_type, queue_id, trusted, imap_folder, comments, valid_id, create_time, create_by, change_time, change_by) VALUES ('support@x.example', 'pw', 'imap.x.example', 'IMAP', ?, 1, 'INBOX', '', 1, '2026-01-01', 1, '2026-01-01', 1)`, qid)
	require.NoError(t, err)
	svcID, err := svc.CreateService(ctx, "Acme Service", 1)
	require.NoError(t, err)
	require.NoError(t, svc.AssignServiceToCustomerUser(ctx, "ada", svcID, 1))

	cfg, err := svc.LoadExistingCustomer(ctx, "ACME")
	require.NoError(t, err)
	require.NotNil(t, cfg.Customer)
	assert.Equal(t, "Acme Corp", cfg.Customer.Name)
	assert.Equal(t, "Springfield", cfg.Customer.City)
	require.Len(t, cfg.Groups, 1)
	assert.Equal(t, "Support", cfg.Groups[0].Name)
	assert.Equal(t, gid, cfg.Groups[0].ID)
	require.Len(t, cfg.Queues, 1)
	assert.Equal(t, "Support Q", cfg.Queues[0].Name)
	assert.Equal(t, gid, cfg.Queues[0].GroupID)
	require.Len(t, cfg.PortalUsers, 2)
	assert.Equal(t, "ada", cfg.PortalUsers[0].Login, "portal users are ordered by login")
	assert.Equal(t, "zoe", cfg.PortalUsers[1].Login)
	require.Len(t, cfg.MailAccounts, 1)
	assert.Equal(t, "support@x.example", cfg.MailAccounts[0].Login)
	assert.Equal(t, "pw", cfg.MailAccounts[0].Password)
	assert.True(t, cfg.MailAccounts[0].Trusted)
	require.Equal(t, []string{"Acme Service"}, cfg.Services)
	assert.Empty(t, cfg.Agents, "agents are not directly customer-scoped")
	assert.Empty(t, cfg.SLAs)

	_, err = svc.LoadExistingCustomer(ctx, "NOPE")
	require.ErrorContains(t, err, "not found")
	_, err = svc.LoadExistingCustomer(ctx, "  ")
	require.ErrorContains(t, err, "customer_id is required")
}

func TestSetupDB_TaskCatalogNilManager(t *testing.T) {
	svc := NewSetupAssistantService(nil, nil)
	core := svc.GetCoreTasks()
	require.Len(t, core, 11)
	seen := map[string]bool{}
	for _, task := range core {
		assert.False(t, seen[task.ID], "duplicate task id %s", task.ID)
		seen[task.ID] = true
		assert.Equal(t, "setup-assistant", task.Plugin)
	}
	assert.Empty(t, svc.GetPluginTasks())
	assert.Equal(t, len(core), len(svc.GetAllTasks()))
	_, err := svc.CallPluginTask(context.Background(), "plug", "task", []byte(`{}`))
	require.ErrorContains(t, err, "plugin manager unavailable")
}
