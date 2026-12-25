package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/repository"
)

// Functional tests for the postmaster-filter JSON API (untagged, using the
// shared test DB via isolatedDB). Filter names are unique per run and the
// rows are removed again at test end.

func postmasterFilterRouter(t *testing.T, actorID int) *gin.Engine {
	t.Helper()
	return adminFuncRouter(t, actorID, func(r *gin.Engine) {
		r.GET("/admin/api/postmaster-filters/:name", HandleAdminPostmasterFilterGet)
		r.POST("/admin/api/postmaster-filters", HandleCreatePostmasterFilter)
		r.PUT("/admin/api/postmaster-filters/:name", HandleUpdatePostmasterFilter)
		r.DELETE("/admin/api/postmaster-filters/:name", HandleDeletePostmasterFilter)
	})
}

func deletePostmasterFilterByName(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() {
		db, err := database.GetDB()
		if err == nil {
			_, _ = db.Exec(database.ConvertPlaceholders(`DELETE FROM postmaster_filter WHERE f_name = ?`), name)
		}
	})
}

func TestPostmasterFilterCreateGetUpdateDelete(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "pmfilteractor")
	r := postmasterFilterRouter(t, actorID)
	name := fmt.Sprintf("cov-pm-%d", time.Now().UnixNano())
	deletePostmasterFilterByName(t, name)
	renamed := name + "-renamed"
	deletePostmasterFilterByName(t, renamed)

	body := fmt.Sprintf(`{"name":%q,"stop":true,
		"matches":[{"key":"From","value":".*@example\\.test","not":false}],
		"sets":[{"key":"X-GoatFlow-Queue","value":"Postmaster"}]}`, name)
	w := adminFuncCall(t, r, "POST", "/admin/api/postmaster-filters", body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	// Row landed in the DB with its match and set rows.
	repo := repository.NewPostmasterFilterRepository(db)
	stored, err := repo.Get(t.Context(), name)
	require.NoError(t, err)
	require.Len(t, stored.Matches, 1)
	assert.Equal(t, "From", stored.Matches[0].Key)
	require.Len(t, stored.Sets, 1)
	assert.Equal(t, "Postmaster", stored.Sets[0].Value)
	assert.True(t, stored.Stop)

	// GET round-trips.
	w = adminFuncCall(t, r, "GET", "/admin/api/postmaster-filters/"+name, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, true, adminFuncJSON(t, w)["success"])

	// Duplicate create is a conflict and must not add rows.
	w = adminFuncCall(t, r, "POST", "/admin/api/postmaster-filters", body)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var cnt int
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM postmaster_filter WHERE f_name = ?`), name).Scan(&cnt))
	assert.Equal(t, 2, cnt, "one Match row + one Set row; duplicate must not add any")

	// Validation.
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/postmaster-filters",
		`{"name":"","matches":[{"key":"From","value":"x"}],"sets":[{"key":"K","value":"V"}]}`).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/postmaster-filters",
		fmt.Sprintf(`{"name":%q,"sets":[{"key":"K","value":"V"}]}`, name+"-nomatch")).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/postmaster-filters",
		fmt.Sprintf(`{"name":%q,"matches":[{"key":"From","value":"x"}]}`, name+"-noset")).Code)
	assert.Equal(t, http.StatusBadRequest, adminFuncCall(t, r, "POST", "/admin/api/postmaster-filters",
		`{broken`).Code)

	// Update (with rename) persists.
	w = adminFuncCall(t, r, "PUT", "/admin/api/postmaster-filters/"+name,
		fmt.Sprintf(`{"name":%q,"matches":[{"key":"To","value":".*","not":true}],"sets":[{"key":"X-GoatFlow-Queue","value":"Other"}]}`, renamed))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	_, err = repo.Get(t.Context(), name)
	assert.Error(t, err, "old name must be gone after rename")
	stored, err = repo.Get(t.Context(), renamed)
	require.NoError(t, err)
	assert.Equal(t, "To", stored.Matches[0].Key)
	assert.True(t, stored.Matches[0].Not)
	assert.Equal(t, "Other", stored.Sets[0].Value)
	assert.False(t, stored.Stop, "omitted stop must default to false on update")

	// Update of a missing filter is 404; GET of a missing filter is 404.
	// (name is binding:required, so the body must carry it.)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "PUT", "/admin/api/postmaster-filters/no-such-filter",
		`{"name":"no-such-filter","matches":[{"key":"From","value":"x"}],"sets":[{"key":"K","value":"V"}]}`).Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/api/postmaster-filters/no-such-filter", "").Code)

	// Delete removes the rows; second delete is 404.
	w = adminFuncCall(t, r, "DELETE", "/admin/api/postmaster-filters/"+renamed, "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.NoError(t, db.QueryRow(database.ConvertPlaceholders(
		`SELECT COUNT(*) FROM postmaster_filter WHERE f_name = ?`), renamed).Scan(&cnt))
	assert.Equal(t, 0, cnt)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "DELETE", "/admin/api/postmaster-filters/"+renamed, "").Code)
	assert.Equal(t, http.StatusNotFound, adminFuncCall(t, r, "GET", "/admin/api/postmaster-filters/"+renamed, "").Code)
}
