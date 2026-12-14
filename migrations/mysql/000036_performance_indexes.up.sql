-- Composite indexes for high-frequency ticket list/search, article timeline,
-- queue lookup, and RBAC group resolution queries (v0.12.0 performance tuning).
CREATE INDEX IF NOT EXISTS idx_ticket_queue_create ON ticket (queue_id, create_time);
CREATE INDEX IF NOT EXISTS idx_ticket_queue_state ON ticket (queue_id, ticket_state_id);
CREATE INDEX IF NOT EXISTS idx_ticket_queue_priority ON ticket (queue_id, ticket_priority_id);
CREATE INDEX IF NOT EXISTS idx_ticket_customer_create ON ticket (customer_user_id, create_time);
CREATE INDEX IF NOT EXISTS idx_article_ticket_create ON article (ticket_id, create_time);
CREATE INDEX IF NOT EXISTS idx_group_user_user_perm ON group_user (user_id, permission_key, group_id);
CREATE INDEX IF NOT EXISTS idx_group_role_role_perm ON group_role (role_id, permission_value, permission_key, group_id);
CREATE INDEX IF NOT EXISTS idx_queue_valid_group_name ON queue (valid_id, group_id, name);
