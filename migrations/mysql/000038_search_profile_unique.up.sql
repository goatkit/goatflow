-- One row per (login, profile_name, profile_key, profile_value): a saved
-- search is many rows sharing login/profile_name, so the unique key must
-- include the entry itself. Prevents duplicate rows from concurrent
-- create/update races; storeSavedSearch upserts on this key.
-- Drop exact duplicates first (keeping the first row per key) so the key
-- can be added on existing data. search_profile has no row id, so give
-- it a temporary primary key to identify duplicate rows, then remove it.
ALTER TABLE search_profile ADD COLUMN _dedup_id INT NOT NULL AUTO_INCREMENT, ADD PRIMARY KEY (_dedup_id);
DELETE sp FROM search_profile sp
JOIN (
    SELECT _dedup_id,
           ROW_NUMBER() OVER (PARTITION BY login, profile_name, profile_key, profile_value ORDER BY _dedup_id) AS rn
    FROM search_profile
) ranked ON ranked._dedup_id = sp._dedup_id AND ranked.rn > 1;
ALTER TABLE search_profile DROP PRIMARY KEY, DROP COLUMN _dedup_id;
ALTER TABLE search_profile
    ADD UNIQUE KEY uk_search_profile_entry (login, profile_name, profile_key, profile_value);
