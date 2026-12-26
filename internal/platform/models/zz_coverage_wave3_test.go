package models

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWave3APITokenExpiryRevokedActive(t *testing.T) {
	future := time.Now().Add(time.Hour)
	past := time.Now().Add(-time.Hour)
	never := &APIToken{}
	assert.False(t, never.IsExpired())
	assert.False(t, never.IsRevoked())
	assert.True(t, never.IsActive())

	exp := &APIToken{ExpiresAt: sql.NullTime{Time: future, Valid: true}}
	assert.False(t, exp.IsExpired())
	assert.True(t, exp.IsActive())
	exp.ExpiresAt = sql.NullTime{Time: past, Valid: true}
	assert.True(t, exp.IsExpired())
	assert.False(t, exp.IsActive())

	rev := &APIToken{RevokedAt: sql.NullTime{Time: past, Valid: true}}
	assert.True(t, rev.IsRevoked())
	assert.False(t, rev.IsActive())
	rev.RevokedAt = sql.NullTime{}
	assert.False(t, rev.IsRevoked())
}

func TestWave3APITokenHasScope(t *testing.T) {
	assert.True(t, (&APIToken{}).HasScope("tickets:read"), "empty scopes = full access")
	assert.True(t, (&APIToken{Scopes: []string{"*"}}).HasScope("anything:at-all"))
	assert.True(t, (&APIToken{Scopes: []string{"tickets:read"}}).HasScope("tickets:read"))
	assert.False(t, (&APIToken{Scopes: []string{"tickets:read"}}).HasScope("tickets:write"))
	assert.True(t, (&APIToken{Scopes: []string{"tickets:*"}}).HasScope("tickets:delete"))
	assert.False(t, (&APIToken{Scopes: []string{"tickets:*"}}).HasScope("tickets"), "prefix needs longer scope")
	assert.False(t, (&APIToken{Scopes: []string{"tickets:*"}}).HasScope("articles:read"))
	assert.False(t, (&APIToken{Scopes: []string{"ab"}}).HasScope("abc"), "exact match only, no wildcard")
	assert.False(t, (&APIToken{Scopes: []string{"a:*"}}).HasScope("a:"), "wildcard needs longer scope")
	assert.True(t, (&APIToken{Scopes: []string{"admin:*", "users:read"}}).HasScope("users:read"))
	assert.False(t, (&APIToken{Scopes: []string{"admin:*"}}).HasScope("admin"))
	assert.Equal(t, "gf_", TokenPrefix)
	assert.Equal(t, 1000, DefaultRateLimit)
	assert.Contains(t, ValidScopes, "tickets:read")
}

func TestWave3UserLockLifecycle(t *testing.T) {
	u := &User{ValidID: 1}
	assert.True(t, u.IsActive())
	assert.False(t, u.IsLocked())
	u.ValidID = 2
	assert.False(t, u.IsActive())

	u.LockAccount(time.Hour)
	assert.True(t, u.IsLocked())
	u.UnlockAccount()
	assert.False(t, u.IsLocked())
	assert.Equal(t, 0, u.FailedLoginCount)

	for range 4 {
		u.IncrementFailedLogin()
	}
	assert.False(t, u.IsLocked())
	u.IncrementFailedLogin()
	assert.True(t, u.IsLocked(), "5th failure locks")
	assert.Equal(t, 5, u.FailedLoginCount)
	u.ResetFailedLogin()
	assert.Equal(t, 0, u.FailedLoginCount)
	// Past lock is not locked.
	past := time.Now().Add(-time.Minute)
	u.LockedUntil = &past
	assert.False(t, u.IsLocked())
}

func TestWave3SystemMaintenanceWindows(t *testing.T) {
	now := time.Now().Unix()
	m := &SystemMaintenance{ValidID: 1, StartDate: now - 600, StopDate: now + 600}
	assert.True(t, m.IsCurrentlyActive())
	assert.True(t, m.IsValid())
	assert.False(t, m.IsPast())
	assert.Equal(t, 20, m.Duration())
	assert.Equal(t, time.Unix(now-600, 0).Format("2006-01-02 15:04"), m.StartDateFormatted())
	assert.Equal(t, time.Unix(now+600, 0).Format("2006-01-02 15:04"), m.StopDateFormatted())
	assert.Equal(t, time.Unix(now-600, 0).Format("2006-01-02T15:04"), m.StartDateInput())
	assert.Equal(t, time.Unix(now+600, 0).Format("2006-01-02T15:04"), m.StopDateInput())
	assert.Equal(t, "", m.GetLoginMessage())
	assert.Equal(t, "", m.GetNotifyMessage())
	assert.False(t, m.ShowsLoginMessage())
	assert.False(t, m.IsUpcoming(10))

	login, notify := "login msg", "notify msg"
	m.LoginMessage, m.NotifyMessage, m.ShowLoginMessage = &login, &notify, 1
	assert.Equal(t, "login msg", m.GetLoginMessage())
	assert.Equal(t, "notify msg", m.GetNotifyMessage())
	assert.True(t, m.ShowsLoginMessage())

	up := &SystemMaintenance{ValidID: 1, StartDate: now + 300, StopDate: now + 900}
	assert.True(t, up.IsUpcoming(10))
	assert.False(t, up.IsUpcoming(1))
	assert.False(t, up.IsCurrentlyActive())
	disabled := &SystemMaintenance{ValidID: 2, StartDate: now + 300, StopDate: now + 900}
	assert.False(t, disabled.IsUpcoming(10))
	assert.False(t, disabled.IsValid())
	past := &SystemMaintenance{ValidID: 1, StartDate: now - 1200, StopDate: now - 600}
	assert.True(t, past.IsPast())
	assert.False(t, past.IsCurrentlyActive())
	zero := &SystemMaintenance{}
	assert.Equal(t, 0, zero.Duration())
}

func TestWave3SmallModelPredicates(t *testing.T) {
	assert.True(t, (&DBRole{ValidID: 1}).IsValid())
	assert.False(t, (&DBRole{ValidID: 2}).IsValid())
	assert.False(t, (&DBRole{}).IsValid())
	assert.Contains(t, PermissionTypes, "rw")
	assert.Len(t, PermissionTypes, 7)
	idp := &IdentityProvider{Enabled: true, ProviderType: "oidc"}
	assert.True(t, idp.IsActive())
	assert.Equal(t, "oidc", idp.GetProviderType())
	idp.Enabled = false
	assert.False(t, idp.IsActive())
	assert.Equal(t, UserRole("Admin"), RoleAdmin)
	assert.Equal(t, "User", UserTypeAgent)
	assert.Equal(t, "UserID", SessionKeyUserID)
	assert.Equal(t, "user", RoleUser)
	assert.Equal(t, PermissionViewTickets, "view_tickets")
}

func TestWave3ScopeRegistry(t *testing.T) {
	// Built-ins.
	assert.True(t, IsValidScope("tickets:read"))
	assert.False(t, IsValidScope("nope:scope"))
	assert.True(t, IsScopeAllowed("tickets:read", "Agent", false))
	assert.False(t, IsScopeAllowed("tickets:delete", "Agent", true), "agent-only for customers")
	assert.True(t, IsScopeAllowed("tickets:delete", "Agent", false))
	assert.True(t, IsScopeAllowed("plugin:calendar:*", "Agent", false), "valid wildcard pattern")
	assert.False(t, IsScopeAllowed("plugin:calendar", "Agent", false))
	assert.False(t, IsScopeAllowed("plugin:*x", "Agent", false))
	assert.True(t, IsScopeAllowed("*:*", "Agent", false))
	assert.NotEmpty(t, GetAllScopes())
	assert.NotEmpty(t, GetAvailableScopes("Agent", false))
	// Customer view excludes agent-only scopes.
	for _, s := range GetAvailableScopes("Agent", true) {
		assert.False(t, s.AgentOnly, "%s leaked to customer", s.Scope)
	}

	// Role-restricted custom scope, cleaned up afterwards.
	RegisterScope(&ScopeDefinition{Scope: "wave3:secret", Category: "wave3", RequireRole: "Admin"})
	defer UnregisterScope("wave3:secret")
	assert.True(t, IsValidScope("wave3:secret"))
	assert.True(t, IsScopeAllowed("wave3:secret", "Admin", false))
	assert.False(t, IsScopeAllowed("wave3:secret", "Agent", false))
	assert.True(t, hasRole("Admin", "Agent"))
	assert.True(t, hasRole("agent", "Agent"), "case-insensitive")
	assert.False(t, hasRole("Agent", "Admin"))
	assert.False(t, IsScopeAllowed("wave3:secret", "Agent", true), "role check applies regardless of customer flag")

	// Custom scope appears sorted in GetAvailableScopes for Admin.
	found := false
	for _, s := range GetAvailableScopes("Admin", false) {
		if s.Scope == "wave3:secret" {
			found = true
		}
	}
	assert.True(t, found)
	UnregisterScope("wave3:secret")
	assert.False(t, IsValidScope("wave3:secret"))
	// Unregistering a missing scope is a no-op.
	UnregisterScope("wave3:missing")
	require.True(t, isValidWildcardPattern("a:*"))
	require.False(t, isValidWildcardPattern("a:b"))
	require.False(t, isValidWildcardPattern("a"))
}
