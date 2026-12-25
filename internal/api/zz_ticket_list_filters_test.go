package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Filter-branch tests for handleTickets beyond the existing 403/render pair:
// status-group filtering and search must actually select the right tickets.

func TestHandleTicketsStatusAndSearchFilters(t *testing.T) {
	db := isolatedDB(t)
	actorID, _ := createIsolatedAgent(t, "ticketfilters")
	queueID, _ := createIsolatedQueue(t, "ticketfilterq")
	openTicketID, openTN := coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "new"))
	closedTicketID, closedTN := coverInsertTicket(t, db, queueID, coverStateIDByType(t, db, "closed"))
	_ = openTicketID
	_ = closedTicketID

	r := ticketListRouter(t, actorID, true, nil)

	render := func(query string) string {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tickets"+query, nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w.Body.String()
	}

	// status=open shows the new-state ticket, not the closed one.
	body := render("?status=open")
	assert.True(t, strings.Contains(body, openTN), "open ticket must render")
	assert.False(t, strings.Contains(body, closedTN), "closed ticket must not render under status=open")

	// status=closed is the inverse.
	body = render("?status=closed")
	assert.False(t, strings.Contains(body, openTN))
	assert.True(t, strings.Contains(body, closedTN))

	// search by ticket number selects exactly that ticket.
	body = render("?search=" + openTN)
	assert.True(t, strings.Contains(body, openTN))
	assert.False(t, strings.Contains(body, closedTN))
}
