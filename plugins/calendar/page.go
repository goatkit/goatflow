package main

func handlePageCalendar(args map[string]any) string {
	return jsonString(map[string]any{
		"title":       "Calendar",
		"active_page": "calendar",
		"template":    "pages/calendar/index.pongo2",
	})
}
