package api

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// A PUT omitting valid_id must preserve the stored value: the old code
// defaulted an omission to 1, re-enabling a disabled customer.
func TestCustomerUserUpdateOmittingValidIDPreservesDisabled(t *testing.T) {
	setCustomerPasswordPolicy(t, map[string]string{"PasswordMinSize": "12"})
	db := isolatedDB(t)
	companyID := fmt.Sprintf("fhpu%d", time.Now().UnixNano())
	createTestCustomerCompany(t, db, companyID)
	sfx := strconv.FormatInt(time.Now().UnixNano(), 10)
	login := "fh_pu_" + sfx + "@example.test"
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_user WHERE login = ?"), login)
		_, _ = db.Exec(database.ConvertPlaceholders("DELETE FROM customer_company WHERE customer_id = ?"), companyID)
	})

	r := fourthHuntRouter(1)
	r.POST("/admin/customer-users", HandleAdminCustomerUsersCreate)
	r.PUT("/admin/customer-users/:id", HandleAdminCustomerUsersUpdate)

	create := fmt.Sprintf(`{"login": %q, "email": %q, "customer_id": %q, "password": "LongEnoughPass1", "valid_id": 1}`, login, login, companyID)
	code, resp := fourthHuntJSON(t, r, http.MethodPost, "/admin/customer-users", create)
	require.Equal(t, http.StatusCreated, code, resp)
	custID := int(resp["id"].(float64))

	// Disable the customer explicitly.
	disable := fmt.Sprintf(`{"login": %q, "email": %q, "customer_id": %q, "valid_id": 2}`, login, login, companyID)
	code, resp = fourthHuntJSON(t, r, http.MethodPut, "/admin/customer-users/"+strconv.Itoa(custID), disable)
	require.Equal(t, http.StatusOK, code, resp)

	// Partial PUT omitting valid_id must not re-enable the customer.
	partial := fmt.Sprintf(`{"login": %q, "email": %q, "customer_id": %q, "first_name": "Partial"}`, login, login, companyID)
	code, resp = fourthHuntJSON(t, r, http.MethodPut, "/admin/customer-users/"+strconv.Itoa(custID), partial)
	require.Equal(t, http.StatusOK, code, resp)

	var validID int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		"SELECT valid_id FROM customer_user WHERE id = ?"), custID).Scan(&validID))
	assert.Equal(t, 2, validID, "omitted valid_id must preserve the disabled state")
}
