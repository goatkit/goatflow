package api

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Fixtures owned by a single test. Tests that update, deactivate or change the
// memberships of an agent, group or queue use these instead of the seeded rows
// (users.id 1, groups 1-5, queues 1-6), and every row is deleted again, in
// foreign-key order, when the test ends.

var (
	agentCleanup = []string{
		`DELETE FROM group_user WHERE user_id = ?`,
		`DELETE FROM role_user WHERE user_id = ?`,
		`DELETE FROM user_preferences WHERE user_id = ?`,
		// Settings handlers (e.g. SaveAuditSettings) stamp sysconfig rows
		// with the acting agent's id; detach them so the user delete below
		// does not trip the sysconfig_*_change_by_id / _create_by_id FKs.
		`UPDATE sysconfig_default SET create_by = 1 WHERE create_by = ?`,
		`UPDATE sysconfig_default SET change_by = 1 WHERE change_by = ?`,
		`UPDATE sysconfig_modified SET create_by = 1 WHERE create_by = ?`,
		`UPDATE sysconfig_modified SET change_by = 1 WHERE change_by = ?`,
		// Handlers stamp change_by with the acting agent; a self-reference
		// blocks the delete on MySQL (FK_users_change_by_id).
		`UPDATE users SET create_by = 1, change_by = 1 WHERE id = ?`,
		`DELETE FROM users WHERE id = ?`,
	}
	groupCleanup = []string{
		`DELETE FROM group_user WHERE group_id = ?`,
		`DELETE FROM group_role WHERE group_id = ?`,
		`DELETE FROM group_customer_user WHERE group_id = ?`,
		`DELETE FROM group_customer WHERE group_id = ?`,
		"DELETE FROM `groups` WHERE id = ?",
	}
	queueCleanup = []string{
		`DELETE FROM personal_queues WHERE queue_id = ?`,
		`DELETE FROM queue_auto_response WHERE queue_id = ?`,
		`DELETE FROM queue_preferences WHERE queue_id = ?`,
		`DELETE FROM queue_standard_template WHERE queue_id = ?`,
		`DELETE FROM queue WHERE id = ?`,
	}
)

// grantAdminGroupMembership adds userID to the 'admin' group (creating the
// group if the test DB has none) and removes the membership again at test
// end. Admin access is derived from group membership, not the JWT claim, so
// fixtures minting admin tokens must grant membership first.
func grantAdminGroupMembership(t *testing.T, userID int) {
	t.Helper()
	db := isolatedDB(t)
	var groupID int
	err := db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM ` + "`groups`" + ` WHERE LOWER(name) = 'admin' ORDER BY id LIMIT 1`)).Scan(&groupID)
	created := false
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			require.NoError(t, err)
		}
		var createdGroupID int64
		createdGroupID, err = database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
			INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, create_by, change_time, change_by)
			VALUES ('admin', 'isolated test admin group', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
			RETURNING id`))
		require.NoError(t, err)
		groupID = int(createdGroupID)
		created = true
	}
	var existing int
	_ = db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ?`), userID, groupID).Scan(&existing)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		SELECT ?, g.id, 'rw', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1
		FROM `+"`groups`"+` g WHERE g.id = ? AND NOT EXISTS (
			SELECT 1 FROM group_user gu WHERE gu.user_id = ? AND gu.group_id = g.id)`), userID, groupID, userID)
	require.NoError(t, err)
	// Only remove the membership if this call created it — deleting a
	// pre-existing (seeded) row would strip later tests' admin access.
	inserted := existing == 0
	t.Cleanup(func() {
		if inserted {
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id = ? AND group_id = ?`), userID, groupID)
		}
		if created {
			_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM `groups` WHERE id = ?"), groupID)
		}
	})
}

// createIsolatedAgent inserts an agent owned by the calling test.
func createIsolatedAgent(t *testing.T, prefix string) (int, string) {
	t.Helper()
	db := isolatedDB(t)
	login := fmt.Sprintf("%s_%d@example.test", prefix, time.Now().UnixNano())
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO users (login, pw, title, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'x', '', 'Isolated', 'Agent', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`), login)
	require.NoError(t, err)
	t.Cleanup(func() { deleteIsolatedRows(t, int(id), agentCleanup) })
	return int(id), login
}

// createIsolatedGroup inserts a group owned by the calling test.
func createIsolatedGroup(t *testing.T, prefix string) (int, string) {
	t.Helper()
	db := isolatedDB(t)
	name := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO `+"`groups`"+` (name, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 'isolated test group', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`), name)
	require.NoError(t, err)
	t.Cleanup(func() { deleteIsolatedRows(t, int(id), groupCleanup) })
	return int(id), name
}

// createIsolatedQueue inserts a queue (in the seeded users group) owned by the
// calling test.
func createIsolatedQueue(t *testing.T, prefix string) (int, string) {
	t.Helper()
	db := isolatedDB(t)
	name := fmt.Sprintf("%s_%d", prefix, time.Now().UnixNano())
	id, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO queue (name, group_id, system_address_id, salutation_id, signature_id, unlock_timeout,
			follow_up_id, follow_up_lock, comments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, 1, 1, 1, 1, 0, 1, 0, 'isolated test queue', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)
		RETURNING id`), name)
	require.NoError(t, err)
	t.Cleanup(func() { deleteIsolatedRows(t, int(id), queueCleanup) })
	return int(id), name
}

// cleanupAgentByLogin deletes an agent created through a handler under test.
func cleanupAgentByLogin(t *testing.T, login string) {
	t.Helper()
	cleanupByName(t, `SELECT id FROM users WHERE login = ?`, login, agentCleanup)
}

// cleanupGroupByNameAtEnd deletes a group created through a handler under test.
func cleanupGroupByNameAtEnd(t *testing.T, name string) {
	t.Helper()
	cleanupByName(t, "SELECT id FROM `groups` WHERE name = ?", name, groupCleanup)
}

// cleanupQueueByNameAtEnd deletes a queue created through a handler under test.
func cleanupQueueByNameAtEnd(t *testing.T, name string) {
	t.Helper()
	cleanupByName(t, `SELECT id FROM queue WHERE name = ?`, name, queueCleanup)
}

func isolatedDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := database.GetDB()
	require.NoError(t, err)
	return db
}

// cleanupByName resolves the id when the test ends, so it also covers rows the
// handler under test created; a missing row means the handler created nothing.
func cleanupByName(t *testing.T, lookup, name string, cleanup []string) {
	t.Helper()
	t.Cleanup(func() {
		db, err := database.GetDB()
		if err != nil {
			t.Errorf("cleanup %q: %v", name, err)
			return
		}
		var id int
		err = db.QueryRow(database.ConvertPlaceholders(lookup), name).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return
		}
		if err != nil {
			t.Errorf("cleanup %q: %v", name, err)
			return
		}
		deleteIsolatedRows(t, id, cleanup)
	})
}

func deleteIsolatedRows(t *testing.T, id int, cleanup []string) {
	t.Helper()
	db, err := database.GetDB()
	if err != nil {
		t.Errorf("cleanup %d: %v", id, err)
		return
	}
	for _, q := range cleanup {
		if _, err := db.Exec(database.ConvertPlaceholders(q), id); err != nil {
			t.Errorf("cleanup %d: %s: %v", id, q, err)
		}
	}
}
