-- One row per (login, profile_name, profile_key, profile_value): a saved
-- search is many rows sharing login/profile_name, so the unique key must
-- include the entry itself. Prevents duplicate rows from concurrent
-- create/update races; storeSavedSearch upserts on this key.
-- Drop exact duplicates first (keeping the first row per key) so the key
-- can be added on existing data.
DELETE FROM search_profile a USING search_profile b
WHERE a.ctid > b.ctid
  AND a.login IS NOT DISTINCT FROM b.login
  AND a.profile_name IS NOT DISTINCT FROM b.profile_name
  AND a.profile_key IS NOT DISTINCT FROM b.profile_key
  AND a.profile_value IS NOT DISTINCT FROM b.profile_value;
CREATE UNIQUE INDEX IF NOT EXISTS uk_search_profile_entry
    ON search_profile (login, profile_name, profile_key, profile_value);
