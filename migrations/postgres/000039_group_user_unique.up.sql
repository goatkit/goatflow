-- One row per (user_id, group_id, permission_key): group_user had no unique
-- key, so check-then-insert grants could duplicate a row under concurrency.
-- Drop exact duplicates first (keeping the FIRST row per key, identified by
-- the smallest ctid) so the key can be added on existing data. This matches
-- the MySQL migration, which keeps the first row by insertion order
-- (ROW_NUMBER() OVER ... ORDER BY _dedup_id, deleting rn > 1); the previous
-- PostgreSQL form kept the LAST row instead.
DELETE FROM group_user a USING group_user b
WHERE b.ctid < a.ctid
  AND a.user_id IS NOT DISTINCT FROM b.user_id
  AND a.group_id IS NOT DISTINCT FROM b.group_id
  AND a.permission_key IS NOT DISTINCT FROM b.permission_key;
CREATE UNIQUE INDEX IF NOT EXISTS uk_group_user_user_group_perm
    ON group_user (user_id, group_id, permission_key);
