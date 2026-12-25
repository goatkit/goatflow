package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
)

// Functional tests for the RequirePluginAccess gate: admin bypass, agent
// group membership, and the customer org/group binding chain
// (gk_org_plugin_access + group_customer_user).

func pluginGateRouter(pluginName, agentGroup string, set func(*gin.Context)) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if set != nil {
			set(c)
		}
		c.Next()
	})
	r.GET("/gated", RequirePluginAccess(pluginName, agentGroup), func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"passed": true})
	})
	return r
}

func pluginGateDo(t *testing.T, r *gin.Engine) (int, map[string]any) {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/gated", nil))
	out := map[string]any{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestRequirePluginAccessAdminBypass(t *testing.T) {
	r := pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Set("user_role", "Admin")
	})
	code, body := pluginGateDo(t, r)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["passed"])

	// The isInAdminGroup flag (set by group-membership middleware) bypasses too.
	r = pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_id", uint(1))
		c.Set("isInAdminGroup", true)
	})
	code, body = pluginGateDo(t, r)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["passed"])
}

func TestRequirePluginAccessAgentGroupMembership(t *testing.T) {
	db := isolatedDB(t)
	const pluginName = "gate-plugin"

	// Agent in the plugin's agent group passes.
	memberID, _ := createIsolatedAgent(t, "gate_member")
	groupID, groupName := createIsolatedGroup(t, "gate_grp")
	require.NoError(t, insertGroupUser(t, db, memberID, groupID))
	// The gate group name comes from the route config; use the created group.
	r := pluginGateRouter(pluginName, groupName, func(c *gin.Context) {
		c.Set("user_id", uint(memberID))
	})
	code, body := pluginGateDo(t, r)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["passed"])

	// Agent outside the group is refused with the group named.
	outsiderID, _ := createIsolatedAgent(t, "gate_outsider")
	r = pluginGateRouter(pluginName, groupName, func(c *gin.Context) {
		c.Set("user_id", uint(outsiderID))
	})
	code, body = pluginGateDo(t, r)
	require.Equal(t, http.StatusForbidden, code, body)
	assert.Contains(t, body["error"], "requires group "+groupName)

	// No identity at all.
	r = pluginGateRouter(pluginName, groupName, nil)
	code, body = pluginGateDo(t, r)
	require.Equal(t, http.StatusForbidden, code, body)
	assert.Equal(t, "authentication required", body["error"])
}

func insertGroupUser(t *testing.T, db *sql.DB, userID, groupID int) error {
	t.Helper()
	_, err := db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_user (user_id, group_id, permission_key, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'rw', CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), userID, groupID)
	return err
}

// pluginGateCustomerFixture wires a customer into an organisation: the
// customer_user belongs to the org through its company id, the customer is a
// member of groupID, and the org has a gk_org_plugin_access binding for
// (pluginName, groupID).
func pluginGateCustomerFixture(t *testing.T, db *sql.DB, sfx string, bind bool) (orgID int64, customerLogin string, groupID int) {
	t.Helper()
	companyID := "gate-co-" + sfx
	orgID = selfAuthzOrg(t, db, "gate-org-"+sfx, companyID)
	customerLogin = "gate-cust-" + sfx
	_, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO customer_user (login, email, customer_id, first_name, last_name, valid_id,
			create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, 'Gate', 'Customer', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`),
		customerLogin, customerLogin+"@example.test", companyID)
	require.NoError(t, err)
	groupID, _ = createIsolatedGroup(t, "gate_cust_grp")
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_customer_user (user_id, group_id, permission_key, permission_value, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'rw', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), customerLogin, groupID)
	require.NoError(t, err)
	if bind {
		_, err = db.Exec(database.ConvertPlaceholders(`
			INSERT INTO gk_org_plugin_access (org_id, plugin_name, group_id, create_time, create_by)
			VALUES (?, 'gate-plugin', ?, CURRENT_TIMESTAMP, 1)`), orgID, groupID)
		require.NoError(t, err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_org_plugin_access WHERE org_id = ?`), orgID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_customer_user WHERE user_id = ?`), customerLogin)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_user WHERE login = ?`), customerLogin)
	})
	return orgID, customerLogin, groupID
}

func TestRequirePluginAccessCustomerOrgBinding(t *testing.T) {
	db := isolatedDB(t)
	sfx := strconv.FormatInt(time.Now().UnixNano(), 36)

	// Bound customer passes through the org/company/group chain.
	_, login, _ := pluginGateCustomerFixture(t, db, sfx+"a", true)
	r := pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_role", "Customer")
		c.Set("username", login)
	})
	code, body := pluginGateDo(t, r)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["passed"])

	// Same customer, no gk_org_plugin_access binding: plugin not enabled.
	_, login2, _ := pluginGateCustomerFixture(t, db, sfx+"b", false)
	r = pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_role", "Customer")
		c.Set("username", login2)
	})
	code, body = pluginGateDo(t, r)
	require.Equal(t, http.StatusForbidden, code, body)
	assert.Equal(t, "gate-plugin is not enabled for your organisation", body["error"])

	// Customer identity missing.
	r = pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_role", "Customer")
	})
	code, body = pluginGateDo(t, r)
	require.Equal(t, http.StatusForbidden, code, body)
	assert.Equal(t, "customer identity missing", body["error"])

	// Customer with no organisation membership at all.
	lonely := "gate-lonely-" + sfx
	_, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO customer_user (login, email, customer_id, first_name, last_name, valid_id,
			create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'gate-no-such-company', 'Gate', 'Lonely', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`),
		lonely, lonely+"@example.test")
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_user WHERE login = ?`), lonely)
	})
	r = pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_role", "Customer")
		c.Set("username", lonely)
	})
	code, body = pluginGateDo(t, r)
	require.Equal(t, http.StatusForbidden, code, body)
	assert.Equal(t, "no organisation membership for this customer", body["error"])
}

// An org id already resolved into the context (active_org_id middleware) is
// honoured without the company lookup.
func TestRequirePluginAccessCustomerUsesContextOrg(t *testing.T) {
	db := isolatedDB(t)
	sfx := strconv.FormatInt(time.Now().UnixNano(), 36)
	// Org whose company id does NOT match the customer's company id: only the
	// context org can make this pass.
	orgID := selfAuthzOrg(t, db, "gate-ctx-org-"+sfx, "gate-ctx-other-"+sfx)
	customerLogin := "gate-ctx-cust-" + sfx
	companyID := "gate-ctx-co-" + sfx
	_, err := database.GetAdapter().InsertWithReturning(db, database.ConvertPlaceholders(`
		INSERT INTO customer_user (login, email, customer_id, first_name, last_name, valid_id,
			create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, 'Gate', 'Ctx', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1) RETURNING id`),
		customerLogin, customerLogin+"@example.test", companyID)
	require.NoError(t, err)
	groupID, _ := createIsolatedGroup(t, "gate_ctx_grp")
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO group_customer_user (user_id, group_id, permission_key, permission_value, create_time, create_by, change_time, change_by)
		VALUES (?, ?, 'rw', 1, CURRENT_TIMESTAMP, 1, CURRENT_TIMESTAMP, 1)`), customerLogin, groupID)
	require.NoError(t, err)
	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO gk_org_plugin_access (org_id, plugin_name, group_id, create_time, create_by)
		VALUES (?, 'gate-plugin', ?, CURRENT_TIMESTAMP, 1)`), orgID, groupID)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM gk_org_plugin_access WHERE org_id = ?`), orgID)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM group_customer_user WHERE user_id = ?`), customerLogin)
		_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM customer_user WHERE login = ?`), customerLogin)
	})

	// Without the context org the customer resolves to its (unbound) company org.
	r := pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_role", "Customer")
		c.Set("username", customerLogin)
	})
	code, _ := pluginGateDo(t, r)
	require.Equal(t, http.StatusForbidden, code)

	// With active_org_id in the context the binding is found.
	r = pluginGateRouter("gate-plugin", "gate-users", func(c *gin.Context) {
		c.Set("user_role", "Customer")
		c.Set("username", customerLogin)
		c.Set("active_org_id", orgID)
	})
	code, body := pluginGateDo(t, r)
	require.Equal(t, http.StatusOK, code, body)
	assert.Equal(t, true, body["passed"])
}
