package main

import (
	"fmt"
	"strings"
)

func loadUserGroupPerms(userID int64) (map[int64]string, error) {
	perms := map[int64]string{}
	if userID <= 0 {
		return perms, nil
	}
	rows, err := dbQuery(`
		SELECT group_id, permission_key FROM group_user WHERE user_id = ?
		UNION ALL
		SELECT gr.group_id, gr.permission_key
		FROM group_role gr
		JOIN role_user ru ON ru.role_id = gr.role_id
		WHERE ru.user_id = ?
	`, userID, userID)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		gid := asInt64(r["group_id"])
		pk := strings.ToLower(strings.TrimSpace(asString(r["permission_key"])))
		if gid <= 0 {
			continue
		}
		if pk == "rw" {
			perms[gid] = "rw"
		} else if pk == "ro" && perms[gid] != "rw" {
			perms[gid] = "ro"
		}
	}
	return perms, nil
}

func loadCalendarRow(calID int64) (map[string]any, error) {
	rows, err := dbQuery(`
		SELECT c.id, c.group_id, g.name AS group_name, c.name, c.salt_string, c.color,
		       c.ticket_appointments, c.valid_id, c.create_by
		FROM calendar c
		LEFT JOIN groups g ON g.id = c.group_id
		WHERE c.id = ?
	`, calID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0], nil
}

func resolveCalendarAccess(row map[string]any, userID int64, isAdmin bool, groupPerms map[int64]string) (string, calendarRecord) {
	id := asInt64(row["id"])
	groupID := asInt64(row["group_id"])
	createBy := asInt64(row["create_by"])
	salt := asString(row["salt_string"])
	meta, _ := parseCalendarMeta(asString(row["ticket_appointments"]))

	access := "none"
	if isAdmin || (userID > 0 && createBy == userID) {
		access = "rw"
	} else if groupPerms != nil {
		if p, ok := groupPerms[groupID]; ok {
			access = maxAccess(access, p)
		}
		for _, su := range meta.SharedUsers {
			if su.UserID == userID {
				access = maxAccess(access, su.Permission)
			}
		}
		for _, sg := range meta.SharedGroups {
			if _, member := groupPerms[sg.GroupID]; member {
				access = maxAccess(access, sg.Permission)
			}
		}
	}

	su := meta.SharedUsers
	if su == nil {
		su = []shareGrant{}
	}
	sg := meta.SharedGroups
	if sg == nil {
		sg = []groupShareGrant{}
	}
	er := meta.EscalationRules
	if er == nil {
		er = []escalationRule{}
	}

	rec := calendarRecord{
		ID:              id,
		GroupID:         groupID,
		GroupName:       asString(row["group_name"]),
		Name:            asString(row["name"]),
		Color:           asString(row["color"]),
		SaltString:      salt,
		ValidID:         asInt64(row["valid_id"]),
		CreateBy:        createBy,
		Access:          access,
		SharedUsers:     su,
		SharedGroups:    sg,
		EscalationRules: er,
		SubscribePath:   fmt.Sprintf("/api/plugins/calendar/ical/%d/%s", id, salt),
	}
	return access, rec
}

func checkCalendarAccess(calID, userID int64, isAdmin bool) (string, calendarRecord, string, map[string]any, int) {
	row, err := loadCalendarRow(calID)
	if err != nil {
		return "none", calendarRecord{}, "", nil, 500
	}
	if row == nil || asInt64(row["valid_id"]) != 1 {
		return "none", calendarRecord{}, "", nil, 404
	}
	var perms map[int64]string
	if !isAdmin {
		perms, err = loadUserGroupPerms(userID)
		if err != nil {
			return "none", calendarRecord{}, "", nil, 500
		}
	}
	access, rec := resolveCalendarAccess(row, userID, isAdmin, perms)
	if access == "none" {
		return "none", rec, "", nil, 403
	}
	_, rawMap := parseCalendarMeta(asString(row["ticket_appointments"]))
	return access, rec, asString(row["ticket_appointments"]), rawMap, 200
}

// --- Calendar API Handlers ---
