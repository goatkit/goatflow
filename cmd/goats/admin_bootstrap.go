// Package main — first-boot admin bootstrap.
//
// This file implements the one-shot admin bootstrap that consumes the
// GOATFLOW_ADMIN_PASSWORD environment variable.
//
// Background: migration 000002 seeds the system admin (root@localhost) with a
// random OTRS-compatible password and valid_id = 2 (disabled), so no
// credential exists that a new install can log in with. Deployments that set
// GOATFLOW_ADMIN_PASSWORD (e.g. the TrueNAS community app, where it comes from
// the "Admin Password" field in the install wizard) expect that value to become
// the initial admin password automatically.
//
// Safety model — the bootstrap is strictly first-boot-only:
//   - It only runs when the seeded admin row still exists AND is in its
//     factory-disabled state (valid_id <> 1). The UPDATE itself carries the
//     same condition, so even a race between the check and the write cannot
//     clobber a live account.
//   - After a successful application it records a marker
//     (sysconfig_modified: admin.bootstrap.applied = "true"). If the
//     environment variable is still set afterwards (or a stale wizard value
//     lingers after the user changed the password via the UI), every future
//     startup is a no-op.
//   - The marker is written only AFTER the user update succeeded, so a failed
//     or interrupted run retries on the next boot.
//
// Failure semantics: any error here is logged and ignored — the server still
// starts, exactly like a migration warning. A failed bootstrap must never take
// the app down.
package main

import (
	"database/sql"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/goatkit/goatflow/internal/platform/auth"
	"github.com/goatkit/goatflow/internal/platform/database"
	"github.com/goatkit/goatflow/internal/platform/sysconfig"
)

// bootstrapAdminLogin is the system admin account seeded by migration 000002
// (OTRS convention).
const bootstrapAdminLogin = "root@localhost"

// bootstrapMarkerName is the sysconfig flag that records a successful bootstrap
// so it never runs twice.
const bootstrapMarkerName = "admin.bootstrap.applied"

// bootstrapAdminFromEnv applies the first-boot admin bootstrap on the server
// startup path, right after migrations. It is a no-op unless
// GOATFLOW_ADMIN_PASSWORD is set and the admin account is still factory
// disabled. Without a database it cannot run; that is logged and the
// bootstrap is attempted again on the next start (the marker is unset).
func bootstrapAdminFromEnv(db *sql.DB) {
	adminPassword := strings.TrimSpace(os.Getenv("GOATFLOW_ADMIN_PASSWORD"))
	if adminPassword == "" {
		return // not a bootstrap deployment (or nothing configured)
	}
	if db == nil {
		log.Printf("⚠️  GOATFLOW_ADMIN_PASSWORD is set but the database is unavailable; admin bootstrap skipped until the next start")
		return
	}

	// 1. Already applied? The marker is authoritative: once the bootstrap has
	// succeeded, the env var is ignored for good. This also covers the case
	// where an operator later disables the admin account in the UI — we must
	// not re-enable it on the next restart.
	if adminBootstrapMarkerSet(db) {
		log.Printf("ℹ️  Admin bootstrap already applied; ignoring GOATFLOW_ADMIN_PASSWORD (admin credentials are managed in the app)")
		return
	}

	// 2. Guard: the seeded admin row must exist and still be in its factory
	// disabled state (valid_id <> 1). If the account has been enabled — by any
	// means — we refuse to touch it.
	var validID int
	err := db.QueryRow(database.ConvertPlaceholders(
		"SELECT valid_id FROM users WHERE login = ? LIMIT 1",
	), bootstrapAdminLogin).Scan(&validID)
	switch {
	case err == sql.ErrNoRows:
		log.Printf("ℹ️  Admin bootstrap skipped: user %q not found yet", bootstrapAdminLogin)
		return
	case err != nil:
		log.Printf("⚠️  Admin bootstrap skipped: could not read user state: %v", err)
		return
	}
	if validID == 1 {
		log.Printf("ℹ️  Admin bootstrap skipped: %q is already enabled; the wizard-provided password will not be applied", bootstrapAdminLogin)
		return
	}

	if policy, err := sysconfig.LoadAgentPasswordPolicy(db); err != nil {
		if len(adminPassword) < 8 {
			log.Printf("⚠️  Admin bootstrap skipped: password too short")
			return
		}
	} else if verr := policy.ValidatePassword(adminPassword); verr != nil {
		log.Printf("⚠️  Admin bootstrap skipped: password does not meet policy: %s", verr.Code) // #nosec G706 -- verr.Code is a fixed policy code, not user input
		return
	}
	// 3. Apply. The WHERE clause repeats the guard so the check-then-act cannot
	// race: only a still-disabled admin row is ever updated.
	hashed, err := auth.NewPasswordHasher().HashPassword(adminPassword)
	if err != nil {
		log.Printf("⚠️  Admin bootstrap failed: %v", err)
		return
	}
	res, err := db.Exec(database.ConvertPlaceholders(`
		UPDATE users
		SET pw = ?, valid_id = 1, change_time = NOW(), change_by = 1
		WHERE login = ? AND valid_id <> 1`), hashed, bootstrapAdminLogin)
	if err != nil {
		log.Printf("⚠️  Admin bootstrap failed: %v", err)
		return
	}
	affected, err := res.RowsAffected()
	if err != nil {
		log.Printf("⚠️  Admin bootstrap failed: %v", err)
		return
	}
	if affected == 0 {
		log.Printf("ℹ️  Admin bootstrap skipped: %q no longer in factory-disabled state", bootstrapAdminLogin)
		return
	}

	// 4. Record the marker so this never runs again. A marker failure is not
	// fatal: on the next boot the valid_id guard (step 2) makes the bootstrap a
	// no-op anyway, and the repeated log line is visible.
	if err := setAdminBootstrapMarker(db); err != nil {
		// Without the marker a later boot could re-enable an admin the
		// operator disabled in the UI. Revert to the factory-disabled
		// state so the bootstrap retries cleanly instead.
		_, _ = db.Exec(database.ConvertPlaceholders("UPDATE users SET valid_id = 2 WHERE login = ? AND valid_id = 1"), bootstrapAdminLogin)
		log.Printf("⚠️  Admin bootstrap applied but marker write failed; reverted admin to disabled: %v", err)
		return
	}

	log.Printf("✅ First-boot admin bootstrap complete: %q enabled with the password from GOATFLOW_ADMIN_PASSWORD (one-shot; ignored on future starts)", bootstrapAdminLogin)
}

// adminBootstrapMarkerSet reports whether a previous bootstrap already
// succeeded.
func adminBootstrapMarkerSet(db *sql.DB) bool {
	var value sql.NullString
	err := db.QueryRow(database.ConvertPlaceholders(
		`SELECT effective_value FROM sysconfig_modified
         WHERE name = ? AND is_valid = 1
         ORDER BY change_time DESC
         LIMIT 1`,
	), bootstrapMarkerName).Scan(&value)
	if err != nil {
		// Absence of the marker is the expected first-boot case; a real error
		// just means "not found" for our purposes (the valid_id guard still
		// protects the account).
		return false
	}
	return value.Valid && strings.EqualFold(strings.TrimSpace(value.String), "true")
}

// setAdminBootstrapMarker persists the one-shot marker. The marker row must
// carry a valid sysconfig_default_id (FK), so we attach it to the
// setup.assistant.completed default (seeded by migration 000026) or, if that
// row is missing, to any existing sysconfig_default row.
func setAdminBootstrapMarker(db *sql.DB) error {
	var defaultID int
	err := db.QueryRow(database.ConvertPlaceholders(
		"SELECT id FROM sysconfig_default WHERE name = ? LIMIT 1",
	), "setup.assistant.completed").Scan(&defaultID)
	if err != nil {
		// Fall back to any sysconfig_default row (the marker's own meaning is
		// independent of which default it points at).
		if fallbackErr := db.QueryRow(database.ConvertPlaceholders("SELECT id FROM sysconfig_default ORDER BY id LIMIT 1")).Scan(&defaultID); fallbackErr != nil {
			return fmt.Errorf("write bootstrap marker: no sysconfig_default row available: %w", fallbackErr)
		}
	}

	_, err = db.Exec(database.ConvertPlaceholders(`
		INSERT INTO sysconfig_modified
			(sysconfig_default_id, name, user_id, is_valid, user_modification_active,
			 effective_value, is_dirty, reset_to_default,
			 create_time, create_by, change_time, change_by)
		VALUES (?, ?, NULL, 1, 0, 'true', 0, 0, NOW(), 1, NOW(), 1)`), defaultID, bootstrapMarkerName)
	if err != nil {
		return fmt.Errorf("write bootstrap marker: %w", err)
	}
	return nil
}
