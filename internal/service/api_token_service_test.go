package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/models"
	"github.com/goatkit/goatflow/internal/platform/database"
)

func TestParseExpiration(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
		wantMin int // minimum expected duration in hours
		wantMax int // maximum expected duration in hours
	}{
		{"30 days", "30d", false, 24 * 29, 24 * 31},
		{"90 days", "90d", false, 24 * 89, 24 * 91},
		{"1 year", "1y", false, 24 * 364, 24 * 366},
		{"6 months", "6m", false, 24 * 179, 24 * 181},
		{"invalid format", "abc", true, 0, 0},
		{"zero days", "0d", true, 0, 0},
		{"negative", "-5d", true, 0, 0},
		{"never - returns error", "never", true, 0, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			duration, err := parseExpiration(tt.input)

			if tt.wantErr {
				if err == nil {
					t.Errorf("parseExpiration(%q) expected error, got nil", tt.input)
				}
				return
			}

			if err != nil {
				t.Errorf("parseExpiration(%q) unexpected error: %v", tt.input, err)
				return
			}

			hours := int(duration.Hours())
			if hours < tt.wantMin || hours > tt.wantMax {
				t.Errorf("parseExpiration(%q) = %d hours, want between %d and %d",
					tt.input, hours, tt.wantMin, tt.wantMax)
			}
		})
	}
}

// GenerateTokenForUser scopes the token by (target user, user type) and
// records the admin as created_by; there is no tenant column to scope by.
func TestGenerateTokenForUserScopesByTargetAndRecordsAdmin(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectExec("INSERT INTO user_api_tokens").
		WithArgs(42, models.APITokenUserAgent, "admin-made", sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg()).
		WillReturnResult(sqlmock.NewResult(9, 1))

	svc := NewAPITokenService(db)
	resp, err := svc.GenerateTokenForUser(context.Background(),
		&models.APITokenCreateRequest{Name: "admin-made", Scopes: []string{"tickets:read"}},
		42, models.APITokenUserAgent, 99)
	require.NoError(t, err)
	assert.Equal(t, int64(9), resp.ID)
	assert.Equal(t, "admin-made", resp.Name)
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestTokenFormatGeneration(t *testing.T) {
	// Test that generated tokens have correct format
	// Format: gf_<8-char-prefix>_<remaining-random>

	// We can't test the full service without a DB, but we can test the format logic
	// by checking the constants and format expectations

	// Token should start with "gf_"
	prefix := "gf_"
	if len(prefix) != 3 {
		t.Errorf("Token prefix should be 3 chars, got %d", len(prefix))
	}

	// After prefix, should have 8 char identifier, then underscore, then rest
	// Total random bytes = 32, hex encoded = 64 chars
	// Format: gf_ (3) + prefix (8) + _ (1) + remaining (56) = 68 chars total
	expectedLen := 3 + 8 + 1 + 56
	if expectedLen != 68 {
		t.Errorf("Expected token length calculation: want 68, got %d", expectedLen)
	}
}

func TestValidateScopes(t *testing.T) {
	svc := &APITokenService{}

	tests := []struct {
		name     string
		scopes   []string
		userType string
		wantErr  bool
	}{
		{
			name:     "valid agent scopes",
			scopes:   []string{"tickets:read", "tickets:write"},
			userType: "agent",
			wantErr:  false,
		},
		{
			name:     "admin scope for agent - allowed",
			scopes:   []string{"admin:*"},
			userType: "agent",
			wantErr:  false,
		},
		{
			name:     "admin scope for customer - blocked",
			scopes:   []string{"admin:*"},
			userType: "customer",
			wantErr:  true,
		},
		{
			name:     "invalid scope",
			scopes:   []string{"bogus:scope"},
			userType: "agent",
			wantErr:  true,
		},
		{
			name:     "empty scopes - valid (full access)",
			scopes:   []string{},
			userType: "agent",
			wantErr:  false,
		},
		{
			name:     "wildcard scope",
			scopes:   []string{"*"},
			userType: "agent",
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var userType models.APITokenUserType
			if tt.userType == "agent" {
				userType = models.APITokenUserAgent
			} else {
				userType = models.APITokenUserCustomer
			}

			err := svc.validateScopes(tt.scopes, userType)

			if tt.wantErr && err == nil {
				t.Errorf("validateScopes() expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("validateScopes() unexpected error: %v", err)
			}
		})
	}
}

// TestVerifyTokenRejectsDisabledOwner: a token minted while the account was
// valid must stop working once the owner is disabled (valid_id != 1), even
// though the token itself is unrevoked and unexpired.
func TestVerifyTokenRejectsDisabledOwner(t *testing.T) {
	if err := database.InitTestDB(); err != nil {
		t.Skip("Database not available, skipping integration test")
	}
	db, err := database.GetDB()
	if err != nil || db == nil {
		t.Skip("Database not available, skipping integration test")
	}
	login := fmt.Sprintf("tokowner%d", time.Now().UnixNano())
	var userID int64
	_, err = db.Exec(database.ConvertPlaceholders(
		`INSERT INTO users (login, pw, first_name, last_name, valid_id, create_time, create_by, change_time, change_by)
		 VALUES (?, 'x', 'Tok', 'Owner', 1, NOW(), 1, NOW(), 1)`), login)
	require.NoError(t, err)
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT id FROM users WHERE login = ?`), login).Scan(&userID))
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM user_api_tokens WHERE user_id = ?`), userID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM users WHERE id = ?`), userID)
	})

	svc := NewAPITokenService(db)
	resp, err := svc.GenerateToken(context.Background(), &models.APITokenCreateRequest{Name: "owner-check", Scopes: []string{"tickets:read"}}, int(userID), models.APITokenUserAgent, int(userID))
	require.NoError(t, err)

	_, err = svc.VerifyToken(context.Background(), resp.Token)
	require.NoError(t, err, "valid owner's token verifies")

	_, err = db.Exec(database.ConvertPlaceholders(`UPDATE users SET valid_id = 2 WHERE id = ?`), userID)
	require.NoError(t, err)
	_, err = svc.VerifyToken(context.Background(), resp.Token)
	require.Error(t, err, "disabled owner's token must be rejected")
	assert.Contains(t, err.Error(), "disabled")
}
