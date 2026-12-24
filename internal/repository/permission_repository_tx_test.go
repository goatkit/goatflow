package repository

import (
	"fmt"
	"sync"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// SetUserGroupPermission grants with a single upsert on the unique key and
// records the real actor, not the grantee.
func TestSetUserGroupPermissionUsesUpsertWithActor(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectExec("INSERT INTO group_user").
		WithArgs(uint(7), uint(3), "rw", uint(99), uint(99)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	repo := NewPermissionRepository(db)
	require.NoError(t, repo.SetUserGroupPermission(7, 3, "rw", 1, 99))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSetUserGroupPermissionRevokeDeletes(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectExec("DELETE FROM group_user").
		WithArgs(uint(7), uint(3), "rw").
		WillReturnResult(sqlmock.NewResult(0, 1))

	repo := NewPermissionRepository(db)
	require.NoError(t, repo.SetUserGroupPermission(7, 3, "rw", 0, 99))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestSetUserGroupMatrixThreadsActorInTransaction(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	mock.ExpectExec("DELETE FROM group_user").
		WithArgs(uint(7), uint(3)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO group_user").
		WithArgs(uint(7), uint(3), "rw", uint(42), uint(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	repo := NewPermissionRepository(db)
	require.NoError(t, repo.SetUserGroupMatrix(7, 3, map[string]bool{"rw": true, "ro": false}, 42))
	require.NoError(t, mock.ExpectationsWereMet())
}

// Concurrent grants of the same (user, group, permission) must produce
// exactly one row, backed by the unique key. Requires a migrated test DB.
func TestConcurrentGrantsProduceOneRow(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Skipf("no test database: %v", err)
	}
	db, err := database.GetDB()
	require.NoError(t, err)
	if db == nil {
		t.Skip("no test database")
	}

	suffix := fmt.Sprintf("hunt4-%d", syncNum())
	login := suffix
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO users (login, pw, valid_id, create_time, create_by, change_time, change_by)
		 VALUES (?, '', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), login)
	if err != nil {
		t.Skipf("cannot seed test user (migrated DB needed): %v", err)
	}
	defer func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_user WHERE user_id IN (SELECT id FROM users WHERE login = ?)`), login)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE login = ?`), login)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM groups WHERE name = ?`), suffix+"-group")
	}()
	var userID, groupID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM users WHERE login = ?`), login).Scan(&userID))
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO groups (name, valid_id, create_time, create_by, change_time, change_by)
		 VALUES (?, 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), suffix+"-group")
	if err != nil {
		t.Skipf("cannot seed test group: %v", err)
	}
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(`SELECT id FROM groups WHERE name = ?`), suffix+"-group").Scan(&groupID))

	repo := NewPermissionRepository(db)
	const workers = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- repo.SetUserGroupPermission(uint(userID), uint(groupID), "rw", 1, 1)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	var count int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM group_user WHERE user_id = ? AND group_id = ? AND permission_key = 'rw'`), userID, groupID).Scan(&count))
	assert.Equal(t, 1, count)
}

var numMu sync.Mutex
var numCounter int

func syncNum() int {
	numMu.Lock()
	defer numMu.Unlock()
	numCounter++
	return numCounter
}
