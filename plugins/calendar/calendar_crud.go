package main

import (
	"fmt"
	"strconv"
	"strings"
)

func handleAPIOptions(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	groups, err := dbQuery("SELECT id, name FROM groups WHERE valid_id = 1 ORDER BY name")
	if err != nil {
		return errJSON(500, err.Error())
	}
	// Resolve the caller's groups once for a non-admin: queues, users and
	// tickets below are all scoped to them. (Previously the user list was
	// returned unfiltered, leaking every agent's login and names.)
	var perms map[int64]string
	if !isAdmin {
		perms, err = loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
	}
	var users []map[string]any
	if isAdmin {
		users, err = dbQuery("SELECT id, login, first_name, last_name FROM users WHERE valid_id = 1 ORDER BY login")
	} else if len(perms) > 0 {
		ph := strings.TrimSuffix(strings.Repeat("?,", len(perms)), ",")
		var groupArgs []any
		for gid := range perms {
			groupArgs = append(groupArgs, gid)
		}
		users, err = dbQuery(`SELECT u.id, u.login, u.first_name, u.last_name
			FROM users u JOIN group_user gu ON gu.user_id = u.id
			WHERE u.valid_id = 1 AND gu.group_id IN (`+ph+`)
			GROUP BY u.id, u.login, u.first_name, u.last_name ORDER BY u.login`, groupArgs...)
	} else {
		users = []map[string]any{}
	}
	if err != nil {
		return errJSON(500, err.Error())
	}
	queues, err := dbQuery("SELECT id, name, group_id FROM queue WHERE valid_id = 1 ORDER BY name")
	if err != nil {
		return errJSON(500, err.Error())
	}
	// Filter by visible queues inside SQL, before LIMIT: applying the
	// limit first starved agents whose queues hold no recent tickets.
	var visibleGroupIDs []any
	if !isAdmin {
		var visibleQueues []map[string]any
		for _, q := range queues {
			gid := asInt64(q["group_id"])
			if perms[gid] != "" {
				visibleQueues = append(visibleQueues, q)
				visibleGroupIDs = append(visibleGroupIDs, gid)
			}
		}
		queues = visibleQueues
	}
	ticketQuery := `
		SELECT t.id, t.tn, t.title, t.queue_id
		FROM ticket t
		JOIN ticket_state ts ON ts.id = t.ticket_state_id
		JOIN ticket_state_type tst ON tst.id = ts.type_id
		JOIN queue q ON q.id = t.queue_id
		WHERE tst.name IN ('new', 'open', 'pending reminder', 'pending auto')
	`
	var ticketArgs []any
	if !isAdmin {
		if len(visibleGroupIDs) == 0 {
			return jsonString(map[string]any{
				"groups":  nonNilRows(groups),
				"users":   nonNilRows(users),
				"queues":  nonNilRows(queues),
				"tickets": []map[string]any{},
			})
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(visibleGroupIDs)), ",")
		ticketQuery += " AND q.group_id IN (" + ph + ")"
		ticketArgs = visibleGroupIDs
	}
	ticketQuery += " ORDER BY t.id DESC LIMIT 100"
	tickets, err := dbQuery(ticketQuery, ticketArgs...)
	if err != nil {
		return errJSON(500, err.Error())
	}
	return jsonString(map[string]any{
		"groups":  nonNilRows(groups),
		"users":   nonNilRows(users),
		"queues":  nonNilRows(queues),
		"tickets": nonNilRows(tickets),
	})
}

func nonNilRows(r []map[string]any) []map[string]any {
	if r == nil {
		return []map[string]any{}
	}
	return r
}

func handleListCalendars(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	rows, err := dbQuery(`
		SELECT c.id, c.group_id, g.name AS group_name, c.name, c.salt_string, c.color,
		       c.ticket_appointments, c.valid_id, c.create_by
		FROM calendar c
		LEFT JOIN groups g ON g.id = c.group_id
		WHERE c.valid_id = 1
		ORDER BY c.name
	`)
	if err != nil {
		return errJSON(500, err.Error())
	}
	var perms map[int64]string
	if !isAdmin {
		perms, err = loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
	}
	out := make([]calendarRecord, 0, len(rows))
	for _, r := range rows {
		access, rec := resolveCalendarAccess(r, userID, isAdmin, perms)
		if access != "none" {
			out = append(out, rec)
		}
	}
	return jsonString(map[string]any{"calendars": out})
}

func defaultGroupID() (int64, error) {
	rows, err := dbQuery("SELECT id FROM groups WHERE name = 'users' AND valid_id = 1 LIMIT 1")
	if err == nil && len(rows) > 0 {
		return asInt64(rows[0]["id"]), nil
	}
	rows, err = dbQuery("SELECT id FROM groups WHERE valid_id = 1 ORDER BY id LIMIT 1")
	if err != nil || len(rows) == 0 {
		return 0, fmt.Errorf("no valid group available")
	}
	return asInt64(rows[0]["id"]), nil
}

func handleCreateCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		return errJSON(400, "calendar name is required")
	}
	groupID := asInt64(args["group_id"])
	if groupID <= 0 {
		gid, err := defaultGroupID()
		if err != nil {
			return errJSON(400, "valid group_id is required")
		}
		groupID = gid
	} else if !isAdmin {
		perms, err := loadUserGroupPerms(userID)
		if err != nil {
			return errJSON(500, err.Error())
		}
		if perms[groupID] == "" {
			return errJSON(403, "cannot assign calendar to a group you do not belong to")
		}
	}

	color := validColor(asString(args["color"]))
	salt := generateSaltToken(name + ":" + strconv.FormatInt(userID, 10))
	nowStr := formatWallTime(hostNow())
	meta := calendarMeta{}
	metaJSON := encodeCalendarMeta(nil, meta)

	_, err := dbExec(`
		INSERT INTO calendar (group_id, name, salt_string, color, ticket_appointments, valid_id, create_time, create_by, change_time, change_by)
		VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?)
	`, groupID, name, salt, color, metaJSON, nowStr, userID, nowStr, userID)
	if err != nil {
		return errJSON(400, "could not create calendar: "+err.Error())
	}
	rows, err := dbQuery("SELECT id FROM calendar WHERE salt_string = ? ORDER BY id DESC LIMIT 1", salt)
	if err != nil || len(rows) == 0 {
		return errJSON(500, "created calendar could not be loaded")
	}
	_, rec, _, _, status := checkCalendarAccess(asInt64(rows[0]["id"]), userID, true)
	if status != 200 {
		return errJSON(status, "created calendar inaccessible")
	}
	return jsonString(map[string]any{"calendar": rec})
}

func handleUpdateCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	name := strings.TrimSpace(asString(args["name"]))
	if name == "" {
		name = rec.Name
	}
	color := rec.Color
	if c := strings.TrimSpace(asString(args["color"])); c != "" {
		color = validColor(c)
	}
	groupID := rec.GroupID
	if gid := asInt64(args["group_id"]); gid > 0 {
		if !isAdmin {
			perms, err := loadUserGroupPerms(userID)
			if err != nil {
				return errJSON(500, err.Error())
			}
			if perms[gid] == "" {
				return errJSON(403, "cannot assign calendar to a group you do not belong to")
			}
		}
		groupID = gid
	}
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec(`
		UPDATE calendar SET name = ?, color = ?, group_id = ?, change_time = ?, change_by = ? WHERE id = ?
	`, name, color, groupID, nowStr, userID, calID); err != nil {
		return errJSON(400, "update failed: "+err.Error())
	}
	_, updated, _, _, _ := checkCalendarAccess(calID, userID, isAdmin)
	return jsonString(map[string]any{"calendar": updated})
}

func handleDeleteCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, _, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	// Null parent_id on ALL children of this calendar's appointments
	// first (they may live in other calendars); selecting IDs first
	// avoids MySQL error 1093 on self-referencing UPDATEs.
	apptRows, err := dbQuery("SELECT id FROM calendar_appointment WHERE calendar_id = ?", calID)
	if err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	if len(apptRows) > 0 {
		ids := make([]any, 0, len(apptRows))
		for _, r := range apptRows {
			ids = append(ids, asInt64(r["id"]))
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
		if _, err := dbExec("UPDATE calendar_appointment SET parent_id = NULL WHERE parent_id IN ("+ph+")", ids...); err != nil {
			return errJSON(500, "delete calendar failed: "+err.Error())
		}
	}
	if _, err := dbExec("DELETE FROM calendar_appointment_ticket WHERE calendar_id = ?", calID); err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	if _, err := dbExec("DELETE FROM calendar_appointment WHERE calendar_id = ?", calID); err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	if _, err := dbExec("DELETE FROM calendar WHERE id = ?", calID); err != nil {
		return errJSON(500, "delete calendar failed: "+err.Error())
	}
	return jsonString(map[string]any{"deleted": true, "id": calID})
}

// parseShareGrants extracts valid shared_users/shared_groups grants
// from a share payload. Entries with non-positive IDs, unknown
// permissions, or non-object shapes are dropped.
func parseShareGrants(args map[string]any) ([]shareGrant, []groupShareGrant) {
	var users []shareGrant
	var groups []groupShareGrant
	if suRaw, ok := args["shared_users"].([]any); ok {
		for _, item := range suRaw {
			if m, ok := item.(map[string]any); ok {
				uid := asInt64(m["user_id"])
				perm := strings.ToLower(strings.TrimSpace(asString(m["permission"])))
				if uid > 0 && (perm == "ro" || perm == "rw") {
					users = append(users, shareGrant{UserID: uid, Permission: perm})
				}
			}
		}
	}
	if sgRaw, ok := args["shared_groups"].([]any); ok {
		for _, item := range sgRaw {
			if m, ok := item.(map[string]any); ok {
				gid := asInt64(m["group_id"])
				perm := strings.ToLower(strings.TrimSpace(asString(m["permission"])))
				if gid > 0 && (perm == "ro" || perm == "rw") {
					groups = append(groups, groupShareGrant{GroupID: gid, Permission: perm})
				}
			}
		}
	}
	return users, groups
}

func handleShareCalendar(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, rawMap, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}

	meta := calendarMeta{
		EscalationRules: rec.EscalationRules,
	}
	meta.SharedUsers, meta.SharedGroups = parseShareGrants(args)

	encoded := encodeCalendarMeta(rawMap, meta)
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec("UPDATE calendar SET ticket_appointments = ?, change_time = ?, change_by = ? WHERE id = ?", encoded, nowStr, userID, calID); err != nil {
		return errJSON(500, err.Error())
	}
	_, updated, _, _, _ := checkCalendarAccess(calID, userID, isAdmin)
	return jsonString(map[string]any{"calendar": updated})
}

func handleRotateToken(args map[string]any) string {
	userID, isAdmin, role := callerFromArgs(args)
	if userID <= 0 || role == "Customer" {
		return errJSON(403, "agent access required")
	}
	calID := asInt64(args["id"])
	access, rec, _, _, status := checkCalendarAccess(calID, userID, isAdmin)
	if status != 200 {
		return errJSON(status, "calendar access denied")
	}
	if access != "rw" {
		return errJSON(403, "write permission required")
	}
	newSalt := generateSaltToken(rec.Name + ":rotate:" + strconv.FormatInt(calID, 10))
	nowStr := formatWallTime(hostNow())
	if _, err := dbExec("UPDATE calendar SET salt_string = ?, change_time = ?, change_by = ? WHERE id = ?", newSalt, nowStr, userID, calID); err != nil {
		return errJSON(500, err.Error())
	}
	_, updated, _, _, _ := checkCalendarAccess(calID, userID, isAdmin)
	return jsonString(map[string]any{"calendar": updated})
}
