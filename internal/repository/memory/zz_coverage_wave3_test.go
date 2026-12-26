package memory

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
)

func TestWave3UserCRUD(t *testing.T) {
	r := NewUserRepository()
	require.Error(t, func() error { _, e := r.GetByID(1); return e }())
	_, err := r.GetByID(99)
	require.Error(t, err)
	_, err = r.GetByEmail("nobody@x")
	require.Error(t, err)
	_, err = r.GetByLogin("nobody")
	require.Error(t, err)
	require.Error(t, r.Update(&models.User{ID: 7, Login: "ghost"}))
	require.Error(t, r.Delete(7))
	empty, err := r.List()
	require.NoError(t, err)
	assert.Empty(t, empty)

	u1 := &models.User{Login: "alice", Email: "alice@x"}
	require.NoError(t, r.Create(u1))
	assert.Equal(t, uint(1), u1.ID)
	u2 := &models.User{Login: "bob", Email: "bob@x"}
	require.NoError(t, r.Create(u2))
	assert.Equal(t, uint(2), u2.ID)

	got, err := r.GetByID(1)
	require.NoError(t, err)
	assert.Equal(t, "alice", got.Login)
	byEmail, err := r.GetByEmail("bob@x")
	require.NoError(t, err)
	assert.Equal(t, uint(2), byEmail.ID)
	byLogin, err := r.GetByLogin("alice")
	require.NoError(t, err)
	assert.Equal(t, "alice@x", byLogin.Email)

	u1.Email = "alice2@x"
	require.NoError(t, r.Update(u1))
	got, _ = r.GetByID(1)
	assert.Equal(t, "alice2@x", got.Email)

	all, err := r.List()
	require.NoError(t, err)
	assert.Len(t, all, 2)

	require.NoError(t, r.Delete(2))
	_, err = r.GetByID(2)
	require.Error(t, err)
	// IDs keep incrementing after delete.
	u3 := &models.User{Login: "carol"}
	require.NoError(t, r.Create(u3))
	assert.Equal(t, uint(3), u3.ID)
}

func TestWave3RoleCRUDAndDefaults(t *testing.T) {
	ctx := context.Background()
	r := NewRoleRepository()
	// Default seed: admin/agent/user.
	for _, id := range []string{"admin", "agent", "user"} {
		role, err := r.GetRole(ctx, id)
		require.NoError(t, err)
		assert.True(t, role.IsSystem)
		assert.True(t, role.IsActive)
	}
	admin, _ := r.GetRoleByName(ctx, "admin")
	assert.Equal(t, "admin", admin.ID)
	admin2, _ := r.GetByName(ctx, "admin")
	assert.Equal(t, admin.ID, admin2.ID)
	_, err := r.GetRole(ctx, "nope")
	require.Error(t, err)
	_, err = r.GetByName(ctx, "nope")
	require.Error(t, err)
	_, err = r.GetRoleByName(ctx, "nope")
	require.Error(t, err)

	require.Error(t, r.CreateRole(ctx, &models.Role{ID: "admin", Name: "dup"}))
	require.NoError(t, r.CreateRole(ctx, &models.Role{ID: "editor", Name: "editor", Permissions: []string{"edit"}}))
	got, err := r.GetRole(ctx, "editor")
	require.NoError(t, err)
	assert.Equal(t, []string{"edit"}, got.Permissions)

	require.Error(t, r.UpdateRole(ctx, &models.Role{ID: "ghost"}))
	got.Description = "updated"
	require.NoError(t, r.UpdateRole(ctx, got))
	got, _ = r.GetRole(ctx, "editor")
	assert.Equal(t, "updated", got.Description)

	list, err := r.ListRoles(ctx)
	require.NoError(t, err)
	assert.Len(t, list, 4)

	require.NoError(t, r.DeleteRole(ctx, "editor"))
	_, err = r.GetRole(ctx, "editor")
	require.Error(t, err)
	require.Error(t, r.DeleteRole(ctx, "editor"))
}

func TestWave3GroupCRUDAndMembership(t *testing.T) {
	ctx := context.Background()
	r := NewGroupRepository()
	_, err := r.GetGroup(ctx, "g1")
	require.Error(t, err)
	_, err = r.GetByName(ctx, "agents")
	require.Error(t, err)
	_, err = r.GetGroupByName(ctx, "agents")
	require.Error(t, err)
	require.Error(t, r.DeleteGroup(ctx, "g1"))
	require.Error(t, r.AddUserToGroup(ctx, "g1", "u1"))
	require.Error(t, r.RemoveUserFromGroup(ctx, "g1", "u1"))

	g := &models.Group{Name: "agents", ID: "g1"}
	require.NoError(t, r.CreateGroup(ctx, g))
	require.Error(t, r.CreateGroup(ctx, &models.Group{Name: "dup", ID: "g1"}))
	got, err := r.GetGroup(ctx, "g1")
	require.NoError(t, err)
	assert.Equal(t, "agents", got.Name)
	byName, err := r.GetByName(ctx, "agents")
	require.NoError(t, err)
	assert.Equal(t, "g1", byName.ID)
	byName2, err := r.GetGroupByName(ctx, "agents")
	require.NoError(t, err)
	assert.Equal(t, "g1", byName2.ID)

	// int ID, empty-string ID, and default-ID branches.
	gi := &models.Group{Name: "ints"}
	gi.ID = 42
	require.NoError(t, r.CreateGroup(ctx, gi))
	gotI, err := r.GetGroup(ctx, "42")
	require.NoError(t, err)
	assert.Equal(t, "ints", gotI.Name)
	ge := &models.Group{Name: "empty"}
	ge.ID = ""
	require.NoError(t, r.CreateGroup(ctx, ge))
	assert.NotEmpty(t, ge.ID)
	gd := &models.Group{Name: "defaulted"}
	require.NoError(t, r.CreateGroup(ctx, gd))
	assert.NotEmpty(t, gd.ID)

	// Update: int, string, invalid type, missing.
	gi.Name = "ints2"
	require.NoError(t, r.UpdateGroup(ctx, gi))
	g.Name = "agents2"
	require.NoError(t, r.UpdateGroup(ctx, g))
	bad := &models.Group{Name: "bad"}
	bad.ID = 1.5
	require.Error(t, r.UpdateGroup(ctx, bad))
	require.Error(t, r.UpdateGroup(ctx, &models.Group{Name: "x", ID: "missing"}))

	// Membership: idempotent add, remove, errors.
	require.NoError(t, r.AddUserToGroup(ctx, "g1", "u1"))
	require.NoError(t, r.AddUserToGroup(ctx, "g1", "u1")) // already member: no-op
	require.NoError(t, r.AddUserToGroup(ctx, "g1", "u2"))
	groups, err := r.GetUserGroups(ctx, "u1")
	require.NoError(t, err)
	require.Len(t, groups, 1)
	assert.Equal(t, "g1", groups[0].ID)
	groups, err = r.GetUserGroups(ctx, "nobody")
	require.NoError(t, err)
	assert.Empty(t, groups)
	require.Error(t, r.RemoveUserFromGroup(ctx, "g1", "nobody"))
	require.NoError(t, r.RemoveUserFromGroup(ctx, "g1", "u1"))
	groups, _ = r.GetUserGroups(ctx, "u1")
	assert.Empty(t, groups)

	list, err := r.ListGroups(ctx)
	require.NoError(t, err)
	assert.Len(t, list, 4)
	require.NoError(t, r.DeleteGroup(ctx, "g1"))
	_, err = r.GetGroup(ctx, "g1")
	require.Error(t, err)
}
