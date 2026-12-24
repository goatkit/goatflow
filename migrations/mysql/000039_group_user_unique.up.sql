-- One row per (user_id, group_id, permission_key): group_user had no unique
-- key, so check-then-insert grants could duplicate a row under concurrency.
-- Drop exact duplicates first (keeping the first row per key) so the key
-- can be added on existing data. group_user has no row id, so give it a
-- temporary primary key to identify duplicate rows, then remove it.
ALTER TABLE group_user ADD COLUMN _dedup_id INT NOT NULL AUTO_INCREMENT, ADD PRIMARY KEY (_dedup_id);
DELETE gu FROM group_user gu
JOIN (
    SELECT _dedup_id,
           ROW_NUMBER() OVER (PARTITION BY user_id, group_id, permission_key ORDER BY _dedup_id) AS rn
    FROM group_user
) ranked ON ranked._dedup_id = gu._dedup_id AND ranked.rn > 1;
ALTER TABLE group_user DROP PRIMARY KEY, DROP COLUMN _dedup_id;
ALTER TABLE group_user
    ADD UNIQUE KEY uk_group_user_user_group_perm (user_id, group_id, permission_key);
