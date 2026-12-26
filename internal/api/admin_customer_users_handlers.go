package api

import (
	"database/sql"
	"encoding/csv"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/flosch/pongo2/v6"
	"github.com/gin-gonic/gin"

	"github.com/goatkit/goatflow/internal/platform/audit"
	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/sysconfig"
)

// checkCustomerPasswordPolicy enforces the customer password policy
// (CustomerPreferencesGroups###Password) on an admin-set customer password.
// It answers 400/500 and reports false when the password is rejected.
func checkCustomerPasswordPolicy(c *gin.Context, db *sql.DB, password string) bool {
	policy, err := sysconfig.LoadCustomerPasswordPolicy(db)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to load password policy",
		})
		return false
	}
	if verr := policy.ValidatePassword(password); verr != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   passwordPolicyMessage(c, verr.Code, policy),
			"code":    verr.Code,
		})
		return false
	}
	return true
}

// checkCustomerCompanyExists answers 400 when customerID names no
// customer_company row. Returns true when the company exists.
func checkCustomerCompanyExists(c *gin.Context, db *sql.DB, customerID string) bool {
	var exists bool
	if err := db.QueryRow(database.ConvertPlaceholders(
		"SELECT EXISTS(SELECT 1 FROM customer_company WHERE customer_id = ?)"), customerID).Scan(&exists); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "check customer company", err),
		})
		return false
	}
	if !exists {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Customer company not found",
		})
		return false
	}
	return true
}

func validCustomerID(v int) bool { return v == 1 || v == 2 || v == 3 }

// HandleAdminCustomerUsersList handles GET /admin/customer-users.
func HandleAdminCustomerUsersList(c *gin.Context) {
	qb, err := database.GetQueryBuilder()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}
	db := qb.DB().DB // Get underlying *sql.DB for compatibility

	// Get search and filter parameters
	search := c.Query("search")
	validFilter := c.Query("valid")
	customerFilter := c.Query("customer")
	page := queryInt(c, "page", 1)
	limit := queryInt(c, "limit", 50)
	offset := (page - 1) * limit

	// Build query using sqlx-based QueryBuilder (eliminates SQL injection risk)
	sb := qb.NewSelect(
		"cu.id", "cu.login", "cu.email", "cu.customer_id", "cu.first_name", "cu.last_name",
		"cu.phone", "cu.city", "cu.country", "cu.valid_id",
		"cc.name as company_name",
		"cu.create_time",
		"(SELECT COUNT(*) FROM ticket WHERE customer_user_id = cu.login) as ticket_count",
	).
		From("customer_user cu").
		LeftJoin("customer_company cc ON cu.customer_id = cc.customer_id")

	// Build count query for pagination
	countBuilder := qb.NewSelect("COUNT(*)").
		From("customer_user cu").
		LeftJoin("customer_company cc ON cu.customer_id = cc.customer_id")

	// Apply filters
	if search != "" {
		searchPattern := "%" + search + "%"
		searchWhere := "(LOWER(cu.login) LIKE LOWER(?) OR LOWER(cu.email) LIKE LOWER(?) " +
			"OR LOWER(cu.first_name) LIKE LOWER(?) OR LOWER(cu.last_name) LIKE LOWER(?) " +
			"OR LOWER(cc.name) LIKE LOWER(?))"
		sb = sb.Where(searchWhere,
			searchPattern, searchPattern, searchPattern, searchPattern, searchPattern)
		countBuilder = countBuilder.Where(searchWhere,
			searchPattern, searchPattern, searchPattern, searchPattern, searchPattern)
	}

	if validFilter != "" {
		if validID, err := strconv.Atoi(validFilter); err == nil {
			sb = sb.Where("cu.valid_id = ?", validID)
			countBuilder = countBuilder.Where("cu.valid_id = ?", validID)
		}
	}

	if customerFilter != "" {
		sb = sb.Where("cu.customer_id = ?", customerFilter)
		countBuilder = countBuilder.Where("cu.customer_id = ?", customerFilter)
	}

	// Apply ordering and pagination
	sb = sb.OrderBy("cu.last_name", "cu.first_name").Limit(limit).Offset(offset)

	// Execute count query
	countQuery, countArgs, err := countBuilder.ToSQL()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to build count query",
		})
		return
	}

	var totalCount int
	err = qb.QueryRow(countQuery, countArgs...).Scan(&totalCount)
	if err != nil {
		totalCount = 0
	}

	// Execute main query
	query, args, err := sb.ToSQL()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to build query",
		})
		return
	}

	rows, err := qb.Query(query, args...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "list customer users", err),
		})
		return
	}
	defer rows.Close()

	var customers []map[string]interface{}
	for rows.Next() {
		var customer = make(map[string]interface{})
		var companyName sql.NullString
		var firstName, lastName, phone, city, country sql.NullString
		var ticketCount int
		var id int
		var login, email, customerID string
		var validID int
		var createTime time.Time

		err := rows.Scan(
			&id,
			&login,
			&email,
			&customerID,
			&firstName,
			&lastName,
			&phone,
			&city,
			&country,
			&validID,
			&companyName,
			&createTime,
			&ticketCount,
		)

		if err != nil {
			continue
		}

		customer["id"] = id
		customer["login"] = login
		customer["email"] = email
		customer["customer_id"] = customerID
		customer["valid_id"] = validID
		customer["create_time"] = createTime
		customer["first_name"] = firstName.String
		customer["last_name"] = lastName.String
		customer["phone"] = phone.String
		customer["city"] = city.String
		customer["country"] = country.String
		customer["company_name"] = companyName.String
		customer["ticket_count"] = ticketCount
		customer["full_name"] = strings.TrimSpace(firstName.String + " " + lastName.String)

		customers = append(customers, customer)
	}
	if err := rows.Err(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "iterate customer users", err),
		})
		return
	}

	// Prefetch 2FA status for all customer users
	totp2fa := map[string]bool{}
	if tr, terr := db.Query(database.ConvertPlaceholders(`
		SELECT user_id FROM customer_preferences
		WHERE preferences_key = 'UserTOTPEnabled'
		AND preferences_value = '1'`)); terr == nil {
		defer tr.Close()
		for tr.Next() {
			var login string
			if err := tr.Scan(&login); err == nil {
				totp2fa[login] = true
			}
		}
	}
	// Add 2FA status to each customer
	for i := range customers {
		login := customers[i]["login"].(string)
		customers[i]["totp_2fa_enabled"] = totp2fa[login]
	}

	// Get companies for filter dropdown
	companiesQuery := database.ConvertPlaceholders("SELECT DISTINCT customer_id, name FROM customer_company WHERE valid_id = 1 ORDER BY name")
	companyRows, err := db.Query(companiesQuery)
	var companies []map[string]interface{}
	if err == nil && companyRows != nil {
		defer companyRows.Close()
		for companyRows.Next() {
			var company = make(map[string]interface{})
			var companyCustomerID, companyName string
			if err := companyRows.Scan(&companyCustomerID, &companyName); err != nil {
				continue
			}
			company["customer_id"] = companyCustomerID
			company["name"] = companyName
			companies = append(companies, company)
		}
		_ = companyRows.Err() //nolint:errcheck // Iteration complete, error already logged
	}

	// Check if this is an HTMX request
	if c.GetHeader("HX-Request") == "true" {
		// Return JSON for HTMX/AJAX requests
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"data":    customers,
			"pagination": gin.H{
				"current_page": page,
				"total_count":  totalCount,
				"total_pages":  (totalCount + limit - 1) / limit,
				"per_page":     limit,
			},
		})
		return
	}

	// Render template for regular HTTP requests
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/customer_users.pongo2", pongo2.Context{
		"User":           getUserFromContext(c),
		"ActivePage":     "admin",
		"Title":          "Customer User Management",
		"customers":      customers,
		"companies":      companies,
		"search":         search,
		"validFilter":    validFilter,
		"customerFilter": customerFilter,
		"totalCount":     totalCount,
		"currentPage":    page,
		"totalPages":     (totalCount + limit - 1) / limit,
		"perPage":        limit,
	})
}

// HandleAdminCustomerUsersGet handles GET /admin/customer-users/:id.
func HandleAdminCustomerUsersGet(c *gin.Context) {
	customerID := c.Param("id")
	id, err := strconv.Atoi(customerID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid customer user ID",
		})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	// Get customer user details
	query := database.ConvertPlaceholders(`
		SELECT cu.id, cu.login, cu.email, cu.customer_id, cu.pw, cu.title,
		       cu.first_name, cu.last_name, cu.phone, cu.fax, cu.mobile,
		       cu.street, cu.zip, cu.city, cu.country, cu.comments, cu.valid_id,
		       cc.name as company_name
		FROM customer_user cu
		LEFT JOIN customer_company cc ON cu.customer_id = cc.customer_id
		WHERE cu.id = ?`)

	var customer = make(map[string]interface{})
	var companyName sql.NullString
	var pw, title, firstName, lastName, phone, fax, mobile sql.NullString
	var street, zip, city, country, comments sql.NullString
	var custID int
	var login, email, customerIDFromDB string
	var validID int

	err = db.QueryRow(query, id).Scan(
		&custID,
		&login,
		&email,
		&customerIDFromDB,
		&pw,
		&title,
		&firstName,
		&lastName,
		&phone,
		&fax,
		&mobile,
		&street,
		&zip,
		&city,
		&country,
		&comments,
		&validID,
		&companyName,
	)

	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "Customer user not found",
		})
		return
	}

	customer["id"] = custID
	customer["login"] = login
	customer["email"] = email
	customer["customer_id"] = customerIDFromDB
	customer["valid_id"] = validID
	customer["pw"] = pw.String
	customer["title"] = title.String
	customer["first_name"] = firstName.String
	customer["last_name"] = lastName.String
	customer["phone"] = phone.String
	customer["fax"] = fax.String
	customer["mobile"] = mobile.String
	customer["street"] = street.String
	customer["zip"] = zip.String
	customer["city"] = city.String
	customer["country"] = country.String
	customer["comments"] = comments.String
	customer["company_name"] = companyName.String

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    customer,
	})
}

// HandleAdminCustomerUsersCreate handles POST /admin/customer-users.
func HandleAdminCustomerUsersCreate(c *gin.Context) {
	var req struct {
		Login      string `json:"login" form:"login" binding:"required"`
		Email      string `json:"email" form:"email" binding:"required,email"`
		CustomerID string `json:"customer_id" form:"customer_id" binding:"required"`
		Password   string `json:"password" form:"password"`
		Title      string `json:"title" form:"title"`
		FirstName  string `json:"first_name" form:"first_name"`
		LastName   string `json:"last_name" form:"last_name"`
		Phone      string `json:"phone" form:"phone"`
		Fax        string `json:"fax" form:"fax"`
		Mobile     string `json:"mobile" form:"mobile"`
		Street     string `json:"street" form:"street"`
		Zip        string `json:"zip" form:"zip"`
		City       string `json:"city" form:"city"`
		Country    string `json:"country" form:"country"`
		Comments   string `json:"comments" form:"comments"`
		ValidID    int    `json:"valid_id" form:"valid_id"`
	}

	if err := c.ShouldBind(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid request data",
		})
		return
	}
	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	// Set default valid_id if not provided
	if req.ValidID == 0 {
		req.ValidID = 1
	}
	if !validCustomerID(req.ValidID) {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "valid_id must be 1, 2 or 3",
		})
		return
	}
	if !checkCustomerCompanyExists(c, db, req.CustomerID) {
		return
	}

	// Check if login already exists
	var existingID int
	checkQuery := database.ConvertPlaceholders("SELECT id FROM customer_user WHERE login = ?")
	err = db.QueryRow(checkQuery, req.Login).Scan(&existingID)
	if err == nil {
		c.JSON(http.StatusConflict, gin.H{
			"success": false,
			"error":   "Login already exists",
		})
		return
	}

	// Hash password if provided
	hashedPassword := ""
	if req.Password != "" {
		if !checkCustomerPasswordPolicy(c, db, req.Password) {
			return
		}
		hashedPassword, err = auth.NewPasswordHasher().HashPassword(req.Password)
		if err != nil {
			c.JSON(passwordHashErrorStatus(err), gin.H{"success": false, "error": "Failed to hash password"})
			return
		}
	}

	// Create customer user
	insertQuery := database.ConvertPlaceholders(`
		INSERT INTO customer_user (
			login, email, customer_id, pw, title, first_name, last_name,
			phone, fax, mobile, street, zip, city, country, comments,
			valid_id, create_time, change_time, create_by, change_by
		) VALUES (
			?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, ?, ?
		) RETURNING id`)
	newID, err := database.GetAdapter().InsertWithReturning(db, insertQuery,
		req.Login, req.Email, req.CustomerID, hashedPassword, req.Title,
		req.FirstName, req.LastName, req.Phone, req.Fax, req.Mobile,
		req.Street, req.Zip, req.City, req.Country, req.Comments, req.ValidID, actorID, actorID,
	)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "create customer user", err),
		})
		return
	}

	recordCustomerUserEvent(c, "create", newID, req.Login, map[string]any{"fields": audit.Snapshot(map[string]any{
		"login": req.Login, "email": req.Email, "customer_id": req.CustomerID, "password": customerUserPasswordMarker(req.Password),
		"title": req.Title, "first_name": req.FirstName, "last_name": req.LastName, "phone": req.Phone,
		"fax": req.Fax, "mobile": req.Mobile, "street": req.Street, "zip": req.Zip, "city": req.City,
		"country": req.Country, "comments": req.Comments, "valid_id": req.ValidID,
	})})

	// Check if this is a form submission (redirect) or API call (JSON)
	if c.GetHeader("Content-Type") == "application/x-www-form-urlencoded" ||
		c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Redirect", "/admin/customer-users")
		c.JSON(http.StatusCreated, gin.H{
			"success": true,
			"message": "Customer user created successfully",
			"id":      newID,
		})
	} else {
		c.JSON(http.StatusCreated, gin.H{
			"success": true,
			"message": "Customer user created successfully",
			"id":      newID,
		})
	}
}

// HandleAdminCustomerUsersUpdate handles PUT /admin/customer-users/:id.
func HandleAdminCustomerUsersUpdate(c *gin.Context) {
	customerID := c.Param("id")
	id, err := strconv.Atoi(customerID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid customer user ID",
		})
		return
	}

	var req struct {
		Login      string `json:"login" form:"login" binding:"required"`
		Email      string `json:"email" form:"email" binding:"required,email"`
		CustomerID string `json:"customer_id" form:"customer_id" binding:"required"`
		Password   string `json:"password" form:"password"`
		Title      string `json:"title" form:"title"`
		FirstName  string `json:"first_name" form:"first_name"`
		LastName   string `json:"last_name" form:"last_name"`
		Phone      string `json:"phone" form:"phone"`
		Fax        string `json:"fax" form:"fax"`
		Mobile     string `json:"mobile" form:"mobile"`
		Street     string `json:"street" form:"street"`
		Zip        string `json:"zip" form:"zip"`
		City       string `json:"city" form:"city"`
		Country    string `json:"country" form:"country"`
		Comments   string `json:"comments" form:"comments"`
		// Pointer so an omitted valid_id can be told apart from an
		// explicit one: defaulting an omission to 1 would re-enable a
		// disabled customer on a partial update.
		ValidID *int `json:"valid_id" form:"valid_id"`
	}

	if err := c.ShouldBind(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid request data",
		})
		return
	}
	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	// Load the current row first: an omitted valid_id preserves the
	// stored value instead of forcing 1.
	before, _ := loadCustomerUserAuditFields(db, id)
	validID := 1
	if v, ok := before["valid_id"].(int); ok {
		validID = v
	}
	if req.ValidID != nil {
		validID = *req.ValidID
	}
	if !validCustomerID(validID) {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "valid_id must be 1, 2 or 3",
		})
		return
	}
	if !checkCustomerCompanyExists(c, db, req.CustomerID) {
		return
	}
	if req.Password != "" && !checkCustomerPasswordPolicy(c, db, req.Password) {
		return
	}

	// Check if login exists for another user
	var existingID int
	checkQuery := database.ConvertPlaceholders("SELECT id FROM customer_user WHERE login = ? AND id != ?")
	err = db.QueryRow(checkQuery, req.Login, id).Scan(&existingID)
	if err == nil {
		c.JSON(http.StatusConflict, gin.H{
			"success": false,
			"error":   "Login already exists for another user",
		})
		return
	}

	// Build update query
	updateQuery := `
		UPDATE customer_user SET
			login = ?, email = ?, customer_id = ?, title = ?,
			first_name = ?, last_name = ?, phone = ?, fax = ?,
			mobile = ?, street = ?, zip = ?, city = ?,
			country = ?, comments = ?, valid_id = ?,
			change_time = CURRENT_TIMESTAMP, change_by = ?`

	args := []interface{}{
		req.Login, req.Email, req.CustomerID, req.Title,
		req.FirstName, req.LastName, req.Phone, req.Fax,
		req.Mobile, req.Street, req.Zip, req.City,
		req.Country, req.Comments, validID, actorID,
	}

	// Add password if provided (hash it first)
	if req.Password != "" {
		hashedPassword, err := auth.NewPasswordHasher().HashPassword(req.Password)
		if err != nil {
			c.JSON(passwordHashErrorStatus(err), gin.H{"success": false, "error": "Failed to hash password"})
			return
		}
		updateQuery += ", pw = ? WHERE id = ?"
		args = append(args, hashedPassword, id)
	} else {
		updateQuery += " WHERE id = ?"
		args = append(args, id)
	}

	tx, err := db.BeginTx(c.Request.Context(), nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "begin customer user update", err),
		})
		return
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.Exec(database.ConvertPlaceholders(updateQuery), args...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "update customer user", err),
		})
		return
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		rowsAffected = 0
	}
	if rowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "Customer user not found",
		})
		return
	}
	if req.Password != "" {
		// A password change must invalidate the customer's live sessions,
		// which are keyed by the login they were created with.
		oldLogin, _ := before["login"].(string)
		if oldLogin == "" {
			oldLogin = req.Login
		}
		if err := killCustomerSessions(tx, oldLogin); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{
				"success": false,
				"error":   internalDBError(c, "invalidate customer sessions", err),
			})
			return
		}
	}
	if err := tx.Commit(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "commit customer user update", err),
		})
		return
	}

	after := map[string]any{
		"login": req.Login, "email": req.Email, "customer_id": req.CustomerID,
		"title": req.Title, "first_name": req.FirstName, "last_name": req.LastName, "phone": req.Phone,
		"fax": req.Fax, "mobile": req.Mobile, "street": req.Street, "zip": req.Zip, "city": req.City,
		"country": req.Country, "comments": req.Comments, "valid_id": validID,
	}
	if req.Password != "" {
		before["password"] = ""
		after["password"] = "(new)"
	}
	recordCustomerUserEvent(c, "update", int64(id), req.Login, map[string]any{"changes": audit.Changes(before, after)})

	// Check if this is a form submission (redirect) or API call (JSON)
	if c.GetHeader("Content-Type") == "application/x-www-form-urlencoded" ||
		c.GetHeader("HX-Request") == "true" {
		c.Header("HX-Redirect", "/admin/customer-users")
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "Customer user updated successfully",
		})
	} else {
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "Customer user updated successfully",
		})
	}
}

// HandleAdminCustomerUsersDelete handles DELETE /admin/customer-users/:id (soft delete).
func HandleAdminCustomerUsersDelete(c *gin.Context) {
	customerID := c.Param("id")
	id, err := strconv.Atoi(customerID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid customer user ID",
		})
		return
	}
	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	before, _ := loadCustomerUserAuditFields(db, id)

	// Soft delete by setting valid_id to 2 (invalid)
	updateQuery := database.ConvertPlaceholders(`
		UPDATE customer_user
		SET valid_id = 2, change_time = CURRENT_TIMESTAMP, change_by = ?
		WHERE id = ?`)

	result, err := db.Exec(updateQuery, actorID, id)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "delete customer user", err),
		})
		return
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		rowsAffected = 0
	}
	if rowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "Customer user not found",
		})
		return
	}
	login, _ := before["login"].(string)
	recordCustomerUserEvent(c, "delete", int64(id), login, map[string]any{"fields": audit.Snapshot(before)})

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "Customer user deleted successfully",
	})
}

// HandleAdminCustomerUsersTickets handles GET /admin/customer-users/:id/tickets.
func HandleAdminCustomerUsersTickets(c *gin.Context) {
	customerID := c.Param("id")
	id, err := strconv.Atoi(customerID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid customer user ID",
		})
		return
	}

	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	// Get customer login first
	var customerLogin string
	err = db.QueryRow(database.ConvertPlaceholders("SELECT login FROM customer_user WHERE id = ?"), id).Scan(&customerLogin)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"error":   "Customer user not found",
		})
		return
	}

	// Get tickets for this customer
	query := database.ConvertPlaceholders(`
		SELECT t.id, t.title, t.tn, t.create_time,
		       ts.name as state, tp.name as priority, q.name as queue
		FROM ticket t
		LEFT JOIN ticket_state ts ON t.ticket_state_id = ts.id
		LEFT JOIN ticket_priority tp ON t.ticket_priority_id = tp.id
		LEFT JOIN queue q ON t.queue_id = q.id
		WHERE t.customer_user_id = ?
		ORDER BY t.create_time DESC
		LIMIT 100`)

	rows, err := db.Query(query, customerLogin)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "list customer user tickets", err),
		})
		return
	}
	defer rows.Close()

	var tickets []map[string]interface{}
	for rows.Next() {
		var ticket = make(map[string]interface{})
		var state, priority, queue sql.NullString
		var ticketID int
		var title, ticketNumber string
		var createTime time.Time

		err := rows.Scan(
			&ticketID,
			&title,
			&ticketNumber,
			&createTime,
			&state,
			&priority,
			&queue,
		)

		if err != nil {
			continue
		}

		ticket["id"] = ticketID
		ticket["title"] = title
		ticket["ticket_number"] = ticketNumber
		ticket["create_time"] = createTime
		ticket["state"] = state.String
		ticket["priority"] = priority.String
		ticket["queue"] = queue.String

		tickets = append(tickets, ticket)
	}
	if err := rows.Err(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "iterate customer user tickets", err),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    tickets,
	})
}

// HandleAdminCustomerUsersImportForm handles GET /admin/customer-users/import.
func HandleAdminCustomerUsersImportForm(c *gin.Context) {
	getPongo2Renderer().HTML(c, http.StatusOK, "pages/admin/customer_users_import.pongo2", pongo2.Context{
		"User":       getUserFromContext(c),
		"ActivePage": "admin",
		"Title":      "Import Customer Users",
	})
}

// HandleAdminCustomerUsersImport handles POST /admin/customer-users/import.
// maxCustomerUserImportBytes bounds the CSV import upload.
const maxCustomerUserImportBytes = 5 << 20

// maxCustomerUserImportRows bounds the number of data rows an import accepts.
const maxCustomerUserImportRows = 10000

func HandleAdminCustomerUsersImport(c *gin.Context) {
	file, header, err := c.Request.FormFile("csv_file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "No file uploaded",
		})
		return
	}
	defer file.Close()

	if header.Size > maxCustomerUserImportBytes {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{
			"success": false,
			"error":   "CSV file is too large",
		})
		return
	}

	reader := csv.NewReader(file)
	records, err := reader.ReadAll()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Failed to parse CSV",
		})
		return
	}

	if len(records) < 2 {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "CSV must contain at least a header row and one data row",
		})
		return
	}
	if len(records)-1 > maxCustomerUserImportRows {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "CSV has too many rows",
		})
		return
	}

	actorID, ok := auditUserID(c)
	if !ok {
		return
	}
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	// Parse header row to get column mapping
	headers := records[0]
	columnMap := make(map[string]int)
	for i, header := range headers {
		columnMap[strings.ToLower(strings.TrimSpace(header))] = i
	}

	var imported, failed int
	var errors []string
	importedLogins := make([]string, 0, len(records)-1)

	// Process data rows
	for i := 1; i < len(records); i++ {
		record := records[i]

		// Helper function to get column value safely
		getColumn := func(name string) string {
			if idx, exists := columnMap[name]; exists && idx < len(record) {
				return strings.TrimSpace(record[idx])
			}
			return ""
		}

		login := getColumn("login")
		email := getColumn("email")
		customerID := getColumn("customer_id")

		if login == "" || email == "" || customerID == "" {
			errors = append(errors, fmt.Sprintf("Row %d: Missing required fields (login, email, customer_id)", i+1))
			failed++
			continue
		}

		// Check if customer user already exists
		var existingID int
		checkQuery := database.ConvertPlaceholders("SELECT id FROM customer_user WHERE login = ?")
		err = db.QueryRow(checkQuery, login).Scan(&existingID)
		if err == nil {
			errors = append(errors, fmt.Sprintf("Row %d: Login %s already exists", i+1, login))
			failed++
			continue
		}

		// Insert customer user, attributed to the acting admin.
		insertQuery := database.ConvertPlaceholders(`
			INSERT INTO customer_user (
				login, email, customer_id, title, first_name, last_name,
				phone, fax, mobile, street, zip, city, country, comments,
				valid_id, create_time, create_by, change_time, change_by
			) VALUES (
				?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP, ?
			)`)

		_, err = db.Exec(insertQuery,
			login,
			email,
			customerID,
			getColumn("title"),
			getColumn("first_name"),
			getColumn("last_name"),
			getColumn("phone"),
			getColumn("fax"),
			getColumn("mobile"),
			getColumn("street"),
			getColumn("zip"),
			getColumn("city"),
			getColumn("country"),
			getColumn("comments"),
			actorID, actorID,
		)

		if err != nil {
			log.Printf("customer user import row %d: %v", i+1, err)
			errors = append(errors, fmt.Sprintf("Row %d: database error", i+1))
			failed++
		} else {
			imported++
			importedLogins = append(importedLogins, login)
		}
	}

	outcome := audit.OutcomeSuccess
	details := map[string]any{"imported": imported, "failed": failed, "logins": importedLogins}
	if imported == 0 && failed > 0 {
		outcome = audit.OutcomeFailure
		details["reason"] = "no rows imported"
	}
	audit.RecordRequest(c, audit.Event{
		Category:   audit.CategoryAdmin,
		Action:     "admin.customer_user.import",
		Outcome:    outcome,
		TargetType: "customer_user",
		Details:    details,
	})

	c.JSON(http.StatusOK, gin.H{
		"success":  true,
		"message":  fmt.Sprintf("Import completed: %d imported, %d failed", imported, failed),
		"imported": imported,
		"failed":   failed,
		"errors":   errors,
	})
}

// HandleAdminCustomerUsersExport handles GET /admin/customer-users/export.
func HandleAdminCustomerUsersExport(c *gin.Context) {
	db, err := database.GetDB()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	query := database.ConvertPlaceholders(`
		SELECT cu.login, cu.email, cu.customer_id, cu.title, cu.first_name, cu.last_name,
		       cu.phone, cu.fax, cu.mobile, cu.street, cu.zip, cu.city, cu.country,
		       cu.comments, cu.valid_id, cc.name as company_name
		FROM customer_user cu
		LEFT JOIN customer_company cc ON cu.customer_id = cc.customer_id
		ORDER BY cu.last_name, cu.first_name`)

	rows, err := db.Query(query)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "list customer users", err),
		})
		return
	}
	defer rows.Close()

	c.Header("Content-Type", "text/csv")
	c.Header("Content-Disposition", "attachment; filename=customer_users.csv")

	writer := csv.NewWriter(c.Writer)
	defer writer.Flush()

	// Write header
	header := []string{
		"login", "email", "customer_id", "title", "first_name", "last_name",
		"phone", "fax", "mobile", "street", "zip", "city", "country",
		"comments", "valid_id", "company_name",
	}
	_ = writer.Write(header) //nolint:errcheck // CSV write - response already committed

	// Write data
	for rows.Next() {
		var record = make([]string, 16)
		var nullableFields = make([]*sql.NullString, 16)

		for i := range nullableFields {
			nullableFields[i] = &sql.NullString{}
		}

		err := rows.Scan(
			&record[0],         // login
			&record[1],         // email
			&record[2],         // customer_id
			nullableFields[3],  // title
			nullableFields[4],  // first_name
			nullableFields[5],  // last_name
			nullableFields[6],  // phone
			nullableFields[7],  // fax
			nullableFields[8],  // mobile
			nullableFields[9],  // street
			nullableFields[10], // zip
			nullableFields[11], // city
			nullableFields[12], // country
			nullableFields[13], // comments
			&record[14],        // valid_id
			nullableFields[15], // company_name
		)

		if err != nil {
			continue
		}

		// Convert nullable fields to strings
		for i := 3; i < 16; i++ {
			if i == 14 { // valid_id is not nullable
				continue
			}
			if nullableFields[i].Valid {
				record[i] = nullableFields[i].String
			} else {
				record[i] = ""
			}
		}

		_ = writer.Write(record) //nolint:errcheck // CSV write - response already committed
	}
	if err := rows.Err(); err != nil {
		// Log error but response is already committed
		_ = err //nolint:errcheck
	}
}

// HandleAdminCustomerUsersBulkAction handles POST /admin/customer-users/bulk-action.
func HandleAdminCustomerUsersBulkAction(c *gin.Context) {
	var req struct {
		Action string   `json:"action" form:"action" binding:"required"`
		IDs    []string `json:"ids" form:"ids" binding:"required"`
	}

	if err := c.ShouldBind(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid request data",
		})
		return
	}

	if len(req.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "No customer users selected",
		})
		return
	}
	actorID, ok := auditUserID(c)
	if !ok {
		return
	}

	qb, err := database.GetQueryBuilder()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Database connection failed",
		})
		return
	}

	var setClause string
	var message string

	switch req.Action {
	case "enable":
		setClause = "valid_id = 1, change_time = CURRENT_TIMESTAMP, change_by = ?"
		message = "Customer users enabled successfully"
	case "disable":
		setClause = "valid_id = 2, change_time = CURRENT_TIMESTAMP, change_by = ?"
		message = "Customer users disabled successfully"
	case "delete":
		setClause = "valid_id = 2, change_time = CURRENT_TIMESTAMP, change_by = ?"
		message = "Customer users deleted successfully"
	default:
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"error":   "Invalid action",
		})
		return
	}

	// Convert string IDs to integers for validation
	intIDs := make([]int, 0, len(req.IDs))
	for _, idStr := range req.IDs {
		id, err := strconv.Atoi(idStr)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"success": false,
				"error":   "Invalid customer user ID: " + idStr,
			})
			return
		}
		intIDs = append(intIDs, id)
	}

	// Use sqlx.In for safe IN clause expansion (eliminates SQL injection risk)
	query, args, err := qb.In("UPDATE customer_user SET "+setClause+" WHERE id IN (?)", actorID, intIDs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   "Failed to build query",
		})
		return
	}

	result, err := qb.Exec(query, args...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"error":   internalDBError(c, "customer user bulk action", err),
		})
		return
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		rowsAffected = 0
	}
	audit.RecordRequest(c, audit.Event{
		Category:   audit.CategoryAdmin,
		Action:     "admin.customer_user.bulk_" + req.Action,
		Outcome:    audit.OutcomeSuccess,
		TargetType: "customer_user",
		Details:    map[string]any{"targets": intIDs, "rows_affected": rowsAffected},
	})
	c.JSON(http.StatusOK, gin.H{
		"success":       true,
		"message":       message,
		"rows_affected": rowsAffected,
	})
}

func recordCustomerUserEvent(c *gin.Context, action string, id int64, login string, details map[string]any) {
	audit.RecordRequest(c, audit.Event{
		Category:    audit.CategoryAdmin,
		Action:      "admin.customer_user." + action,
		Outcome:     audit.OutcomeSuccess,
		TargetType:  "customer_user",
		TargetID:    audit.ID(id),
		TargetLabel: login,
		Details:     details,
	})
}

// customerUserPasswordMarker stands in for a supplied password in audit
// details; the "password" key is redacted, so only "set" vs unset shows.
func customerUserPasswordMarker(password string) string {
	if password == "" {
		return ""
	}
	return "(new)"
}

// loadCustomerUserAuditFields reads a customer user's stored fields (not the
// password) for the audit log. It returns an empty map when the read fails.
func loadCustomerUserAuditFields(db *sql.DB, id int) (map[string]any, error) {
	fields := map[string]any{}
	var login, email, customerID, title, firstName, lastName, phone, fax, mobile, street, zip, city, country, comments sql.NullString
	var validID int
	err := db.QueryRow(database.ConvertPlaceholders(`
		SELECT login, email, customer_id, title, first_name, last_name, phone, fax,
			mobile, street, zip, city, country, comments, valid_id
		FROM customer_user WHERE id = ?`), id).Scan(
		&login, &email, &customerID, &title, &firstName, &lastName, &phone, &fax,
		&mobile, &street, &zip, &city, &country, &comments, &validID)
	if err != nil {
		return fields, err
	}
	fields["login"] = login.String
	fields["email"] = email.String
	fields["customer_id"] = customerID.String
	fields["title"] = title.String
	fields["first_name"] = firstName.String
	fields["last_name"] = lastName.String
	fields["phone"] = phone.String
	fields["fax"] = fax.String
	fields["mobile"] = mobile.String
	fields["street"] = street.String
	fields["zip"] = zip.String
	fields["city"] = city.String
	fields["country"] = country.String
	fields["comments"] = comments.String
	fields["valid_id"] = validID
	return fields, nil
}
