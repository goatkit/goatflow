package dynamic

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"
)

// Updating or deleting a non-existent record must report 404, not success.
func TestDynamicUpdateDeleteMissingRecordReturns404(t *testing.T) {
	r := newModulesTestRouter(t)

	code, _ := serveDynamic(t, r, http.MethodPut, "/dynamic/valid/999999999", url.Values{
		"name": {"DoesNotExist"},
	})
	require.Equal(t, http.StatusNotFound, code)

	code, _ = serveDynamic(t, r, http.MethodDelete, "/dynamic/valid/999999999", nil)
	require.Equal(t, http.StatusNotFound, code)
}
