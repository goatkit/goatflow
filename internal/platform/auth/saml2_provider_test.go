package auth

import (
	"context"
	"database/sql"
	"testing"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/goatkit/goatflow/internal/platform/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// SAML customer provisioning must use the company id from the assertion:
// previously the email was stored in customer_id, which can never join
// customer_company.
func TestSAML2LookupOrProvisionCustomerRequiresCompanyID(t *testing.T) {
	t.Setenv("TEST_DB_DRIVER", "mysql")

	newProvider := func(db *sql.DB, autoProvision bool) *samlProvider {
		return &samlProvider{
			db:              db,
			autoProvision:   autoProvision,
			userTable:       "customer",
			claimEmail:      "email",
			claimName:       "name",
			claimGroups:     "groups",
			claimCustomerID: "customer_id",
		}
	}

	t.Run("missing customer_id attribute refuses provisioning", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectQuery("SELECT id, login, email, first_name, last_name, valid_id FROM customer_user").
			WithArgs("new@example.com", "new@example.com").WillReturnError(sql.ErrNoRows)
		provider := newProvider(db, true)
		_, err = provider.lookupOrProvisionCustomer("new@example.com", "New", "User", "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "customer_id")
		require.NoError(t, mock.ExpectationsWereMet(), "no insert must happen without a company id")
	})

	t.Run("unknown company refuses provisioning", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectQuery("FROM customer_user").
			WithArgs("new@example.com", "new@example.com").WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery("SELECT customer_id FROM customer_company").
			WithArgs("ghost-co").WillReturnError(sql.ErrNoRows)
		provider := newProvider(db, true)
		_, err = provider.lookupOrProvisionCustomer("new@example.com", "New", "User", "ghost-co")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not exist")
		require.NoError(t, mock.ExpectationsWereMet(), "no insert must happen for an unknown company")
	})

	t.Run("valid company id is stored, not the email", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectQuery("FROM customer_user").
			WithArgs("new@example.com", "new@example.com").WillReturnError(sql.ErrNoRows)
		mock.ExpectQuery("SELECT customer_id FROM customer_company").
			WithArgs("acme-co").WillReturnRows(sqlmock.NewRows([]string{"customer_id"}).AddRow("acme-co"))
		mock.ExpectExec("INSERT INTO customer_user").
			WithArgs("new@example.com", "new@example.com", "acme-co", "New", "User",
				sqlmock.AnyArg(), sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(77, 1))
		provider := newProvider(db, true)
		user, err := provider.lookupOrProvisionCustomer("new@example.com", "New", "User", "acme-co")
		require.NoError(t, err)
		assert.Equal(t, uint(77), user.ID)
		assert.Equal(t, "new@example.com", user.Login)
		assert.Equal(t, "Customer", user.Role)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("existing disabled customer is refused", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		defer db.Close()
		mock.ExpectQuery("FROM customer_user").
			WithArgs("off@example.com", "off@example.com").
			WillReturnRows(sqlmock.NewRows([]string{"id", "login", "email", "first_name", "last_name", "valid_id"}).
				AddRow(9, "off@example.com", "off@example.com", "Off", "Line", 0))
		provider := newProvider(db, true)
		_, err = provider.lookupOrProvisionCustomer("off@example.com", "Off", "Line", "acme-co")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "disabled")
	})
}

func TestSAML2LookupOrProvisionUser_GroupSyncDropsAdmin(t *testing.T) {
	repo := &recordingUserRepo{mockUserRepo: &mockUserRepo{users: map[string]*models.User{
		"a@example.com": {ID: 42, Login: "a@example.com", Email: "a@example.com"},
	}}}
	provider := &samlProvider{
		userRepo:        repo,
		autoProvision:   true,
		userTable:       "users",
		claimEmail:      "email",
		claimName:       "name",
		claimGroups:     "groups",
		claimCustomerID: "customer_id",
	}

	_, err := provider.lookupOrProvisionUser(context.Background(), "a@example.com", "A", "B", []string{"admin", "users"}, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"users"}, repo.lastSync(), "admin attribute must not grant admin without an allow-list")

	// A claim set without admin must still sync, so the authoritative
	// sync revokes a previously granted admin membership.
	_, err = provider.lookupOrProvisionUser(context.Background(), "a@example.com", "A", "B", []string{"support"}, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"support"}, repo.lastSync())
}
