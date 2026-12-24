package repository

import (
	"database/sql"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

func setupDBRoleDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:dbroletest?mode=memory&cache=shared")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE roles (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT UNIQUE, comments TEXT,
		valid_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE role_user (user_id INTEGER, role_id INTEGER, create_time DATETIME, create_by INTEGER, change_time DATETIME, change_by INTEGER)`))
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`CREATE TABLE group_role (group_id INTEGER, role_id INTEGER)`))
	require.NoError(t, err)
	return db
}

func TestDBRoleCRUDAndLookup(t *testing.T) {
	repo := NewDBRoleRepository(setupDBRoleDB(t))
	admin := &models.DBRole{Name: "admin", Comments: "full access", ValidID: 1, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.Create(admin))
	require.NotZero(t, admin.ID)
	assert.False(t, admin.CreateTime.IsZero(), "Create must stamp create_time")

	byName, err := repo.GetByName("admin")
	require.NoError(t, err)
	assert.Equal(t, "full access", byName.Comments)
	byID, err := repo.GetByID(admin.ID)
	require.NoError(t, err)
	assert.Equal(t, "admin", byID.Name)

	// Duplicate unique name must fail and not create a second row.
	dup := &models.DBRole{Name: "admin", ValidID: 1, CreateBy: 1, ChangeBy: 1}
	assert.Error(t, repo.Create(dup))
	list, err := repo.List()
	require.NoError(t, err)
	assert.Len(t, list, 1)

	byName.Comments = "updated"
	byName.ValidID = 0
	require.NoError(t, repo.Update(byName))
	reloaded, err := repo.GetByID(admin.ID)
	require.NoError(t, err)
	assert.Equal(t, "updated", reloaded.Comments)
	assert.Equal(t, 0, reloaded.ValidID)

	assert.Error(t, repo.Update(&models.DBRole{ID: 9999, Name: "ghost", ValidID: 1}))
	_, err = repo.GetByID(9999)
	assert.Error(t, err)
	assert.Error(t, repo.Delete(9999))

	require.NoError(t, repo.Delete(admin.ID))
	_, err = repo.GetByID(admin.ID)
	assert.Error(t, err)
}

func TestDBRoleMembershipIdempotentAndReplace(t *testing.T) {
	db := setupDBRoleDB(t)
	repo := NewDBRoleRepository(db)
	role := &models.DBRole{Name: "coach", ValidID: 1, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.Create(role))

	// Adding the same user twice must leave exactly one membership row.
	require.NoError(t, repo.AddUserToRole(10, role.ID, 1))
	require.NoError(t, repo.AddUserToRole(10, role.ID, 1))
	n, err := repo.GetUserCount(role.ID)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	require.NoError(t, repo.AddUserToRole(11, role.ID, 1))
	require.NoError(t, repo.RemoveUserFromRole(11, role.ID))
	users, err := repo.ListRoleUsers(role.ID)
	require.NoError(t, err)
	assert.Equal(t, []int{10}, users)

	// SetRoleUsers replaces atomically: prior members gone, new set exactly as given.
	require.NoError(t, repo.SetRoleUsers(role.ID, []int{20, 21}, 1))
	users, err = repo.ListRoleUsers(role.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int{20, 21}, users)
	// Empty set clears membership.
	require.NoError(t, repo.SetRoleUsers(role.ID, nil, 1))
	users, err = repo.ListRoleUsers(role.ID)
	require.NoError(t, err)
	assert.Empty(t, users)

	// SetUserRoles replaces a user's roles and ListUserRoles reflects it.
	other := &models.DBRole{Name: "viewer", ValidID: 1, CreateBy: 1, ChangeBy: 1}
	require.NoError(t, repo.Create(other))
	require.NoError(t, repo.SetUserRoles(30, []int{role.ID, other.ID}, 1))
	userRoles, err := repo.ListUserRoles(30)
	require.NoError(t, err)
	assert.Len(t, userRoles, 2)
	require.NoError(t, repo.SetUserRoles(30, []int{other.ID}, 1))
	userRoles, err = repo.ListUserRoles(30)
	require.NoError(t, err)
	require.Len(t, userRoles, 1)
	assert.Equal(t, "viewer", userRoles[0].Name)

	// Group count counts distinct groups.
	_, err = db.Exec(database.ConvertPlaceholders(`INSERT INTO group_role VALUES (1, ?), (1, ?), (2, ?)`), role.ID, role.ID, role.ID)
	require.NoError(t, err)
	gc, err := repo.GetGroupCount(role.ID)
	require.NoError(t, err)
	assert.Equal(t, 2, gc)
}
